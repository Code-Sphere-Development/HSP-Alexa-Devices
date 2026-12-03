package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Limits and timings of the Amazon requests.
const (
	requestTimeout = 20 * time.Second
	maxResponse    = 4 << 20 // bytes read from any response
	cookieLifetime = 6 * time.Hour
	maxSpeakRunes  = 250

	appName    = "Amazon Alexa"
	appVersion = "2.2.663733"
	userAgent  = "AmazonWebView/Amazon Alexa/2.2.663733.0/iOS/18.5/iPhone"
	// deviceType is the device type of the Alexa app itself, under which this
	// plugin registers (like the mobile app does).
	appDeviceType = "A2IVLV5VM2W81"
)

// Error values of the Amazon access.
var (
	// errLoginRequired: the refresh token is no longer accepted; the user has
	// to sign in again.
	errLoginRequired = errors.New("amazon login required")
	// errCloud: Amazon cannot be reached or answered unexpectedly.
	errCloud = errors.New("amazon not reachable")
)

// endpoints are the base URLs (scheme and host) of one marketplace; tests
// point them at loopback servers.
type endpoints struct{ login, api, alexa string }

func (r region) endpoints() endpoints {
	return endpoints{"https://" + r.loginHost(), "https://" + r.apiHost(), "https://" + r.alexaHost()}
}

// echoDevice is one device of the account as Amazon lists it.
type echoDevice struct {
	Name     string `json:"accountName"`
	Serial   string `json:"serialNumber"`
	Type     string `json:"deviceType"`
	Family   string `json:"deviceFamily"`
	Software string `json:"softwareVersion"`
	Online   bool   `json:"online"`
	Owner    string `json:"deviceOwnerCustomerId"`
}

// alexaAPI talks to the Alexa web API of one account with the cookies it
// exchanges from the refresh token. Safe for concurrent use.
type alexaAPI struct {
	hc      *http.Client
	ep      endpoints
	reg     region
	serial  string // serial of the device this plugin registered
	refresh string

	mu        sync.Mutex
	cookieHdr string
	csrf      string
	cookiesAt time.Time
}

func newAlexaAPI(reg region, ep endpoints, serial, refresh string) *alexaAPI {
	return &alexaAPI{
		hc: &http.Client{Timeout: requestTimeout,
			// A redirect means the session is gone (sign-in page): never follow it,
			// so the cookies are not sent anywhere else.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		ep: ep, reg: reg, serial: serial, refresh: refresh,
	}
}

// setRegistration replaces the device registration (a new sign-in of the same
// account) and drops the cookies of the old one.
func (a *alexaAPI) setRegistration(serial, refresh string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.serial, a.refresh, a.cookieHdr, a.csrf = serial, refresh, "", ""
}

func (a *alexaAPI) ownSerial() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.serial
}

func readLimited(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxResponse+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxResponse {
		return nil, errors.New("response too large")
	}
	return b, nil
}

// exchangeCookies turns the refresh token into website cookies.
func (a *alexaAPI) exchangeCookies(ctx context.Context) (hdr string, err error) {
	form := url.Values{
		"di.os.name": {"iOS"}, "di.os.version": {"18.5"}, "di.hw.version": {"iPhone"}, "di.sdk.version": {"6.12.4"},
		"app_name": {appName}, "app_version": {appVersion},
		"domain": {".amazon." + a.reg.Domain}, "source_token_type": {"refresh_token"},
		"source_token": {a.refresh}, "requested_token_type": {"auth_cookies"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.ep.api+"/ap/exchangetoken/cookies", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("x-amzn-identity-auth-domain", a.reg.apiHost())
	resp, err := a.hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: %s", errCloud, scrubErr(err))
	}
	defer resp.Body.Close()
	body, err := readLimited(resp.Body)
	if err != nil {
		return "", fmt.Errorf("%w: %v", errCloud, err)
	}
	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", errLoginRequired
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: cookie exchange HTTP %d", errCloud, resp.StatusCode)
	}
	var out struct {
		Response struct {
			Tokens struct {
				Cookies map[string][]struct {
					Name  string `json:"Name"`
					Value string `json:"Value"`
				} `json:"cookies"`
			} `json:"tokens"`
		} `json:"response"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("%w: cookie exchange answer", errCloud)
	}
	var parts []string
	for _, list := range out.Response.Tokens.Cookies {
		for _, c := range list {
			if c.Name != "" && !strings.ContainsAny(c.Name+c.Value, ";\r\n") {
				parts = append(parts, c.Name+"="+c.Value)
			}
		}
	}
	if len(parts) == 0 {
		return "", errLoginRequired
	}
	return strings.Join(parts, "; "), nil
}

// scrubErr describes a transport error without the URL (which may carry
// parameters) of the *url.Error.
func scrubErr(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err.Error()
	}
	return err.Error()
}

// ensureSession makes sure valid cookies and a CSRF token are present.
func (a *alexaAPI) ensureSession(ctx context.Context, force bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !force && a.cookieHdr != "" && time.Since(a.cookiesAt) < cookieLifetime {
		return nil
	}
	hdr, err := a.exchangeCookies(ctx)
	if err != nil {
		return err
	}
	a.cookieHdr, a.csrf, a.cookiesAt = hdr, "", time.Now()
	// The csrf cookie comes with any call of the web API.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.ep.alexa+"/api/language", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Cookie", hdr)
	req.Header.Set("User-Agent", userAgent)
	resp, err := a.hc.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %s", errCloud, scrubErr(err))
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponse))
	for _, c := range resp.Cookies() {
		if c.Name == "csrf" && c.Value != "" {
			a.csrf = c.Value
		}
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden ||
		(resp.StatusCode >= 300 && resp.StatusCode < 400) {
		a.cookieHdr = ""
		return errLoginRequired
	}
	return nil
}

func (a *alexaAPI) session() (hdr, csrf string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cookieHdr, a.csrf
}

// do sends one request to the Alexa web API (path with query), retrying once
// with fresh cookies when the session was rejected. in is encoded as JSON.
func (a *alexaAPI) do(ctx context.Context, method, path string, in, out any) error {
	var payload []byte
	if in != nil {
		var err error
		if payload, err = json.Marshal(in); err != nil {
			return err
		}
	}
	for attempt := 0; ; attempt++ {
		if err := a.ensureSession(ctx, attempt > 0); err != nil {
			return err
		}
		hdr, csrf := a.session()
		var body io.Reader
		if payload != nil {
			body = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, a.ep.alexa+path, body)
		if err != nil {
			return err
		}
		cookie := hdr
		if csrf != "" && !strings.Contains(hdr, "csrf=") {
			cookie += "; csrf=" + csrf
		}
		req.Header.Set("Cookie", cookie)
		req.Header.Set("csrf", csrf)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set("Referer", a.ep.alexa+"/spa/index.html")
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := a.hc.Do(req)
		if err != nil {
			return fmt.Errorf("%w: %s", errCloud, scrubErr(err))
		}
		raw, rerr := readLimited(resp.Body)
		resp.Body.Close()
		rejected := resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden ||
			(resp.StatusCode >= 300 && resp.StatusCode < 400)
		if rejected {
			if attempt == 0 {
				continue
			}
			return errLoginRequired
		}
		if rerr != nil {
			return fmt.Errorf("%w: %v", errCloud, rerr)
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			return fmt.Errorf("%w: HTTP %d", errCloud, resp.StatusCode)
		}
		if out == nil || len(bytes.TrimSpace(raw)) == 0 {
			return nil
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("%w: unexpected answer", errCloud)
		}
		return nil
	}
}

// listDevices returns the speakers and displays of the account, without the
// plugin's own registration and without things that are no Alexa devices.
func (a *alexaAPI) listDevices(ctx context.Context) ([]echoDevice, error) {
	var out struct {
		Devices []echoDevice `json:"devices"`
	}
	if err := a.do(ctx, http.MethodGet, "/api/devices-v2/device?cached=false", nil, &out); err != nil {
		return nil, err
	}
	var devs []echoDevice
	own := a.ownSerial()
	for _, d := range out.Devices {
		if d.Serial == "" || d.Serial == own || skipFamily[strings.ToUpper(d.Family)] {
			continue
		}
		if strings.TrimSpace(d.Name) == "" {
			d.Name = d.Serial
		}
		devs = append(devs, d)
	}
	return devs, nil
}

// skipFamily are device families of the account list that are not devices
// that speak (phones with the app, unknown entries).
var skipFamily = map[string]bool{"UNKNOWN": true, "MOBILE_APP": true, "AMAZON_APP": true}

// dndStates returns the do-not-disturb flag per serial number.
func (a *alexaAPI) dndStates(ctx context.Context) (map[string]bool, error) {
	var out struct {
		List []struct {
			Serial  string `json:"deviceSerialNumber"`
			Enabled bool   `json:"enabled"`
		} `json:"doNotDisturbDeviceStatusList"`
	}
	if err := a.do(ctx, http.MethodGet, "/api/dnd/device-status-list", nil, &out); err != nil {
		return nil, err
	}
	m := map[string]bool{}
	for _, d := range out.List {
		m[d.Serial] = d.Enabled
	}
	return m, nil
}

func (a *alexaAPI) setDND(ctx context.Context, d echoDevice, on bool) error {
	return a.do(ctx, http.MethodPut, "/api/dnd/status", map[string]any{
		"deviceSerialNumber": d.Serial, "deviceType": d.Type, "enabled": on}, nil)
}

// volumes returns the speaker volume (0-100) per serial number.
func (a *alexaAPI) volumes(ctx context.Context) (map[string]int, error) {
	var out struct {
		Volumes []struct {
			DSN    string   `json:"dsn"`
			Volume *float64 `json:"speakerVolume"`
		} `json:"volumes"`
	}
	if err := a.do(ctx, http.MethodGet, "/api/devices/deviceType/dsn/audio/v1/allDeviceVolumes", nil, &out); err != nil {
		return nil, err
	}
	m := map[string]int{}
	for _, v := range out.Volumes {
		if v.DSN != "" && v.Volume != nil && *v.Volume >= 0 && *v.Volume <= 100 {
			m[v.DSN] = int(*v.Volume + 0.5)
		}
	}
	return m, nil
}

func (a *alexaAPI) setVolume(ctx context.Context, d echoDevice, level int) error {
	q := url.Values{"deviceSerialNumber": {d.Serial}, "deviceType": {d.Type}}
	return a.do(ctx, http.MethodPost, "/api/np/command?"+q.Encode(),
		map[string]any{"type": "VolumeLevelCommand", "volumeLevel": level, "contentFocusClientId": nil}, nil)
}

// cleanSpeech removes control characters, trims and limits the text.
func cleanSpeech(s string) (string, bool) {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) {
			r = ' '
		}
		b.WriteRune(r)
	}
	t := strings.TrimSpace(b.String())
	if t == "" || len([]rune(t)) > maxSpeakRunes {
		return "", false
	}
	return t, true
}

// behavior runs a one-node sequence on a device (the way the Alexa app
// previews routines).
func (a *alexaAPI) behavior(ctx context.Context, nodeType string, payload map[string]any) error {
	seq := map[string]any{
		"@type": "com.amazon.alexa.behaviors.model.Sequence",
		"startNode": map[string]any{
			"@type":            "com.amazon.alexa.behaviors.model.OpaquePayloadOperationNode",
			"type":             nodeType,
			"operationPayload": payload,
		},
	}
	sj, err := json.Marshal(seq)
	if err != nil {
		return err
	}
	return a.do(ctx, http.MethodPost, "/api/behaviors/preview",
		map[string]any{"behaviorId": "PREVIEW", "sequenceJson": string(sj), "status": "ENABLED"}, nil)
}

// speak lets the device read the text aloud; as an announcement (with the
// chime, like "Announce") if announce is set.
func (a *alexaAPI) speak(ctx context.Context, d echoDevice, txt string, announce bool) error {
	t, ok := cleanSpeech(txt)
	if !ok {
		return errBadText
	}
	if announce {
		return a.behavior(ctx, "AlexaAnnouncement", map[string]any{
			"expireAfter": "PT5S",
			"content": []any{map[string]any{"locale": a.reg.Locale,
				"display": map[string]any{"title": "HomeSphere", "body": t},
				"speak":   map[string]any{"type": "text", "value": t}}},
			"target": map[string]any{"customerId": d.Owner,
				"devices": []any{map[string]any{"deviceSerialNumber": d.Serial, "deviceTypeId": d.Type}}},
			"skillId": "amzn1.ask.1p.routines.messaging",
		})
	}
	return a.behavior(ctx, "Alexa.Speak", map[string]any{"deviceType": d.Type, "deviceSerialNumber": d.Serial,
		"locale": a.reg.Locale, "customerId": d.Owner, "textToSpeak": t})
}

const chimeSound = "amzn_sfx_doorbell_chime_02"

func (a *alexaAPI) chime(ctx context.Context, d echoDevice) error {
	return a.behavior(ctx, "Alexa.Sound", map[string]any{"deviceType": d.Type, "deviceSerialNumber": d.Serial,
		"locale": a.reg.Locale, "customerId": d.Owner, "soundStringId": chimeSound})
}

var errBadText = errors.New("text must be 1 to 250 characters")

// temperatures reads the built-in temperature sensors some Echo models have,
// in degrees Celsius per serial number. Everything about this is best effort:
// a device without a sensor (or a changed answer) simply yields no entry.
func (a *alexaAPI) temperatures(ctx context.Context, devs []echoDevice) (map[string]float64, error) {
	var net struct {
		NetworkDetail string `json:"networkDetail"`
	}
	if err := a.do(ctx, http.MethodGet, "/api/phoenix", nil, &net); err != nil {
		return nil, err
	}
	var detail struct {
		Location struct {
			Location struct {
				Default struct {
					Bridges struct {
						Bridges map[string]struct {
							Appliances struct {
								Appliances map[string]applianceInfo `json:"applianceDetails"`
							} `json:"applianceDetails"`
						} `json:"amazonBridgeDetails"`
					} `json:"amazonBridgeDetails"`
				} `json:"Default_Location"`
			} `json:"locationDetails"`
		} `json:"locationDetails"`
	}
	if err := json.Unmarshal([]byte(net.NetworkDetail), &detail); err != nil {
		return nil, nil // no usable smart-home network: no sensors
	}
	bySerial := map[string]echoDevice{}
	for _, d := range devs {
		bySerial[d.Serial] = d
	}
	entities := map[string]string{} // entity ID -> serial
	for _, br := range detail.Location.Location.Default.Bridges.Bridges {
		for _, ap := range br.Appliances.Appliances {
			if ap.EntityID == "" {
				continue
			}
			serial := ap.serial()
			if _, ok := bySerial[serial]; ok && serial != "" && ap.hasTemperature() {
				entities[ap.EntityID] = serial
			}
		}
	}
	if len(entities) == 0 {
		return nil, nil
	}
	var reqs []any
	for id := range entities {
		reqs = append(reqs, map[string]any{"entityId": id, "entityType": "APPLIANCE"})
	}
	var st struct {
		States []struct {
			EntityID string   `json:"entityId"`
			Caps     []string `json:"capabilityStates"`
		} `json:"deviceStates"`
	}
	if err := a.do(ctx, http.MethodPost, "/api/phoenix/state", map[string]any{"stateRequests": reqs}, &st); err != nil {
		return nil, err
	}
	out := map[string]float64{}
	for _, s := range st.States {
		serial, ok := entities[s.EntityID]
		if !ok {
			continue
		}
		for _, raw := range s.Caps {
			var c struct {
				Namespace string `json:"namespace"`
				Name      string `json:"name"`
				Value     struct {
					Value float64 `json:"value"`
					Scale string  `json:"scale"`
				} `json:"value"`
			}
			if json.Unmarshal([]byte(raw), &c) != nil || c.Namespace != "Alexa.TemperatureSensor" || c.Name != "temperature" {
				continue
			}
			v := c.Value.Value
			switch strings.ToUpper(c.Value.Scale) {
			case "FAHRENHEIT":
				v = (v - 32) * 5 / 9
			case "KELVIN":
				v -= 273.15
			}
			if v > -60 && v < 100 {
				out[serial] = float64(int(v*10+signHalf(v))) / 10
			}
		}
	}
	return out, nil
}

func signHalf(v float64) float64 {
	if v < 0 {
		return -0.5
	}
	return 0.5
}

type applianceInfo struct {
	EntityID    string `json:"entityId"`
	Identifiers []struct {
		Serial string `json:"dmsDeviceSerialNumber"`
	} `json:"alexaDeviceIdentifierList"`
	Capabilities []struct {
		Interface string `json:"interfaceName"`
	} `json:"capabilities"`
}

func (a applianceInfo) serial() string {
	for _, id := range a.Identifiers {
		if id.Serial != "" {
			return id.Serial
		}
	}
	return ""
}

func (a applianceInfo) hasTemperature() bool {
	for _, c := range a.Capabilities {
		if c.Interface == "Alexa.TemperatureSensor" {
			return true
		}
	}
	return false
}
