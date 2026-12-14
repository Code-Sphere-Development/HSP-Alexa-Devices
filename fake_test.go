package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

// fakeAmazon is a loopback stand-in for the sign-in pages, the registration
// and token endpoints and the Alexa web API. All three base URLs of a region
// point at it.
type fakeAmazon struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	email    string
	password string
	mode     string // "plain", "otp", "captcha", "approval", "foreign"
	otp      string
	refresh  string
	devices  []map[string]any
	dnd      map[string]bool
	volumes  map[string]float64
	temps    map[string]float64 // serial -> degrees Celsius
	down     bool               // answer every Alexa API request with 503
	expired  bool               // reject the refresh token
	reject   int                // reject this many Alexa API requests with 401 (session expired)

	challenge  string
	registered map[string]string // serial -> device_serial of the registration
	seenForm   []url.Values
	behaviors  []map[string]any
	calls      []string // "METHOD path"
	volumeSet  map[string]float64
}

func newFake(t *testing.T) *fakeAmazon {
	f := &fakeAmazon{t: t, email: "user@example.com", password: "s3cret-Pass", mode: "plain", otp: "123456",
		refresh: "Atnr|refresh-token-1", dnd: map[string]bool{}, volumes: map[string]float64{}, temps: map[string]float64{},
		volumeSet: map[string]float64{}}
	f.devices = []map[string]any{
		fakeDevice("G001", "Küche", "A4ZXE0RM7LQ7A", "ECHO", true),
		fakeDevice("G002", "Arbeitszimmer", "A3S5BH2HU6VAYF", "ECHO", false),
		fakeDevice("G900", "Alexa App", "A2TF17PFR55MTB", "MOBILE_APP", true),
	}
	delete(f.devices[1], "softwareVersion") // G002 reports no firmware
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func fakeDevice(serial, name, typ, family string, online bool) map[string]any {
	return map[string]any{"accountName": name, "serialNumber": serial, "deviceType": typ, "deviceFamily": family,
		"softwareVersion": "1234567", "online": online, "deviceOwnerCustomerId": "CUST1"}
}

func (f *fakeAmazon) endpoints(region) endpoints {
	return endpoints{login: f.srv.URL, api: f.srv.URL, alexa: f.srv.URL}
}

func (f *fakeAmazon) host() string {
	u, _ := url.Parse(f.srv.URL)
	return u.Hostname()
}

func (f *fakeAmazon) allow(h string) bool { return h == f.host() }

const signinPage = `<html><body>%s<form name="signIn" method="post" action="/ap/signin">
<input type="hidden" name="appActionToken" value="tok123"><input type="text" name="email"><input type="password" name="password">
<input type="submit" id="signInSubmit"></form></body></html>`

func (f *fakeAmazon) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	switch {
	case r.URL.Path == "/ap/signin" && r.Method == http.MethodGet:
		f.challenge = r.URL.Query().Get("openid.oa2.code_challenge")
		if r.URL.Query().Get("openid.oa2.client_id") == "" || r.URL.Query().Get("openid.oa2.code_challenge_method") != "S256" {
			http.Error(w, "bad", 400)
			return
		}
		fmt.Fprintf(w, signinPage, "")
	case r.URL.Path == "/ap/signin" && r.Method == http.MethodPost:
		_ = r.ParseForm()
		f.seenForm = append(f.seenForm, r.PostForm)
		if r.PostForm.Get("appActionToken") != "tok123" {
			http.Error(w, "missing hidden field", 400)
			return
		}
		if r.PostForm.Get("email") != f.email || r.PostForm.Get("password") != f.password {
			fmt.Fprintf(w, signinPage, `<div id="auth-error-message-box">There was a problem</div>`)
			return
		}
		switch f.mode {
		case "otp":
			fmt.Fprint(w, `<html><body><form id="auth-mfa-form" method="post" action="/ap/mfa"><input type="hidden" name="mfaToken" value="m1"><input type="text" name="otpCode"><input type="checkbox" name="rememberDevice"></form></body></html>`)
		case "captcha":
			fmt.Fprint(w, `<html><body><img src="https://images/captcha/abc.jpg"><form action="/ap/signin" method="post"><input name="guess"><input name="password"></form></body></html>`)
		case "approval":
			http.Redirect(w, r, "/ap/cvf/approval?x=1", http.StatusFound)
		case "foreign":
			http.Redirect(w, r, "https://evil.example/steal", http.StatusFound)
		default:
			http.Redirect(w, r, "/ap/maplanding?openid.oa2.authorization_code=CODE1", http.StatusFound)
		}
	case r.URL.Path == "/ap/cvf/approval":
		fmt.Fprint(w, "<html><body>approve on your phone</body></html>")
	case r.URL.Path == "/ap/mfa":
		_ = r.ParseForm()
		if r.PostForm.Get("mfaToken") != "m1" {
			http.Error(w, "bad", 400)
			return
		}
		if r.PostForm.Get("otpCode") != f.otp {
			fmt.Fprint(w, `<html><body><div id="auth-error-message-box">wrong</div><form method="post" action="/ap/mfa"><input type="hidden" name="mfaToken" value="m1"><input name="otpCode"></form></body></html>`)
			return
		}
		http.Redirect(w, r, "/ap/maplanding?openid.oa2.authorization_code=CODE1", http.StatusFound)
	case r.URL.Path == "/auth/register":
		var b struct {
			Auth struct {
				Code     string `json:"authorization_code"`
				Verifier string `json:"code_verifier"`
			} `json:"auth_data"`
			Reg struct {
				Serial string `json:"device_serial"`
			} `json:"registration_data"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &b)
		sum := sha256.Sum256([]byte(b.Auth.Verifier))
		if b.Auth.Code != "CODE1" || base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge {
			http.Error(w, `{"response":{"error":{}}}`, 400)
			return
		}
		f.registered = map[string]string{"serial": b.Reg.Serial}
		fmt.Fprintf(w, `{"response":{"success":{"tokens":{"bearer":{"refresh_token":%q}}}}}`, f.refresh)
	case r.URL.Path == "/ap/exchangetoken/cookies":
		_ = r.ParseForm()
		if f.expired || r.PostForm.Get("source_token") != f.refresh || r.PostForm.Get("requested_token_type") != "auth_cookies" {
			http.Error(w, `{"error":"invalid_grant"}`, 400)
			return
		}
		fmt.Fprint(w, `{"response":{"tokens":{"cookies":{".amazon.de":[{"Name":"session-id","Value":"sid1"},{"Name":"at-acbde","Value":"atc"}]}}}}`)
	default:
		f.alexa(w, r)
	}
}

func (f *fakeAmazon) alexa(w http.ResponseWriter, r *http.Request) {
	if f.down {
		http.Error(w, "down", 503)
		return
	}
	if f.reject > 0 && r.URL.Path != "/api/language" {
		f.reject--
		http.Error(w, "no", 401)
		return
	}
	if r.URL.Path == "/api/language" {
		http.SetCookie(w, &http.Cookie{Name: "csrf", Value: "csrf-1"})
		fmt.Fprint(w, `{}`)
		return
	}
	if !strings.Contains(r.Header.Get("Cookie"), "session-id=sid1") || r.Header.Get("csrf") != "csrf-1" {
		f.t.Errorf("%s %s without cookies/csrf: %q %q", r.Method, r.URL.Path, r.Header.Get("Cookie"), r.Header.Get("csrf"))
		http.Error(w, "no", 401)
		return
	}
	switch {
	case r.URL.Path == "/api/devices-v2/device":
		_ = json.NewEncoder(w).Encode(map[string]any{"devices": f.devices})
	case r.URL.Path == "/api/dnd/device-status-list":
		var list []map[string]any
		for _, d := range f.devices {
			s := d["serialNumber"].(string)
			list = append(list, map[string]any{"deviceSerialNumber": s, "enabled": f.dnd[s]})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"doNotDisturbDeviceStatusList": list})
	case r.URL.Path == "/api/dnd/status" && r.Method == http.MethodPut:
		var b struct {
			Serial  string `json:"deviceSerialNumber"`
			Enabled bool   `json:"enabled"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		f.dnd[b.Serial] = b.Enabled
		fmt.Fprint(w, `{}`)
	case r.URL.Path == "/api/devices/deviceType/dsn/audio/v1/allDeviceVolumes":
		var list []map[string]any
		for s, v := range f.volumes {
			list = append(list, map[string]any{"dsn": s, "speakerVolume": v})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"volumes": list})
	case r.URL.Path == "/api/np/command":
		var b struct {
			Level float64 `json:"volumeLevel"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		f.volumeSet[r.URL.Query().Get("deviceSerialNumber")] = b.Level
		f.volumes[r.URL.Query().Get("deviceSerialNumber")] = b.Level
		fmt.Fprint(w, `{}`)
	case r.URL.Path == "/api/behaviors/preview":
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		f.behaviors = append(f.behaviors, b)
		fmt.Fprint(w, ``)
	case r.URL.Path == "/api/phoenix":
		f.phoenix(w)
	case r.URL.Path == "/api/phoenix/state":
		var b struct {
			Reqs []struct {
				ID string `json:"entityId"`
			} `json:"stateRequests"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		var states []map[string]any
		for _, q := range b.Reqs {
			serial := strings.TrimPrefix(q.ID, "ent-")
			cs, _ := json.Marshal(map[string]any{"namespace": "Alexa.TemperatureSensor", "name": "temperature",
				"value": map[string]any{"value": f.temps[serial], "scale": "CELSIUS"}})
			states = append(states, map[string]any{"entityId": q.ID, "capabilityStates": []string{string(cs)}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"deviceStates": states})
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeAmazon) phoenix(w http.ResponseWriter) {
	appl := map[string]any{}
	for s := range f.temps {
		appl["a-"+s] = map[string]any{"entityId": "ent-" + s,
			"alexaDeviceIdentifierList": []any{map[string]any{"dmsDeviceSerialNumber": s}},
			"capabilities":              []any{map[string]any{"interfaceName": "Alexa.TemperatureSensor"}}}
	}
	appl["light"] = map[string]any{"entityId": "ent-light", "capabilities": []any{map[string]any{"interfaceName": "Alexa.PowerController"}}}
	detail := map[string]any{"locationDetails": map[string]any{"locationDetails": map[string]any{"Default_Location": map[string]any{
		"amazonBridgeDetails": map[string]any{"amazonBridgeDetails": map[string]any{"LambdaBridge_X": map[string]any{
			"applianceDetails": map[string]any{"applianceDetails": appl}}}}}}}}
	nd, _ := json.Marshal(detail)
	_ = json.NewEncoder(w).Encode(map[string]any{"networkDetail": string(nd)})
}

func (f *fakeAmazon) set(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

// --- sink -----------------------------------------------------------------

type stateRec struct {
	avail  pluginsdk.Availability
	reason string
	rep    map[string]any
}

type fakeSink struct {
	mu      sync.Mutex
	devices map[string]pluginsdk.Device
	upserts int
	removed []string
	states  map[string]stateRec
	logs    []string
}

func newSink() *fakeSink {
	return &fakeSink{devices: map[string]pluginsdk.Device{}, states: map[string]stateRec{}}
}

func (s *fakeSink) UpsertDevice(d pluginsdk.Device) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.devices[d.ExternalID] = d
	s.upserts++
	return nil
}

func (s *fakeSink) RemoveDevice(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removed = append(s.removed, id)
	delete(s.devices, id)
	return nil
}

func (s *fakeSink) StateWithReason(id string, a pluginsdk.Availability, reason string, rep any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var m map[string]any
	if rep != nil {
		b, _ := json.Marshal(rep)
		_ = json.Unmarshal(b, &m)
	}
	s.states[id] = stateRec{a, reason, m}
	return nil
}

func (s *fakeSink) Logf(level, format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logs = append(s.logs, level+": "+fmt.Sprintf(format, args...))
}

func (s *fakeSink) state(id string) stateRec {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.states[id]
}

func (s *fakeSink) warns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, l := range s.logs {
		if strings.HasPrefix(l, "warn") {
			n++
		}
	}
	return n
}

func (s *fakeSink) allLogs() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.logs, "\n")
}
