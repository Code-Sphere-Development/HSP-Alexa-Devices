package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/html"
)

// Login error codes, shown to the user in plain language by the page.
const (
	codeBadCredentials = "bad_credentials"
	codeBadOTP         = "bad_otp"
	codeCaptcha        = "captcha_required"
	codeApproval       = "approval_required"
	codeVerification   = "verification_required"
	codeLoginFailed    = "login_failed"
	codeCloud          = "cloud_unreachable"
	codeExpired        = "session_expired"
)

// loginError is a login failure with a code the page can translate. The
// message never contains the entered values or page contents.
type loginError struct{ Code string }

func (e *loginError) Error() string { return "login: " + e.Code }

// formInfo is one HTML form of a sign-in page.
type formInfo struct {
	Action string
	Fields map[string]string // all named inputs with their default value
}

// pageInfo is what the plugin needs to know about an Amazon sign-in page.
type pageInfo struct {
	Forms   []formInfo
	Error   bool // an error box is shown
	Captcha bool
}

// formWith returns the sign-in form that has field. Amazon's sign-in page also
// carries the "create account" form (/ap/register, appAction REGISTER) with
// email and password fields, listed first: it is never chosen. A form that
// is clearly the sign-in (/ap/signin or appAction SIGNIN…) wins over others.
func (p pageInfo) formWith(field string) *formInfo {
	var other *formInfo
	for i := range p.Forms {
		f := &p.Forms[i]
		if _, ok := f.Fields[field]; !ok || f.register() {
			continue
		}
		if f.signin() {
			return f
		}
		if other == nil {
			other = f
		}
	}
	return other
}

// register reports whether f creates an account instead of signing in.
func (f *formInfo) register() bool {
	return strings.Contains(strings.ToLower(f.Action), "/ap/register") || strings.EqualFold(f.Fields["appAction"], "REGISTER")
}

// signin reports whether f is clearly the sign-in form.
func (f *formInfo) signin() bool {
	return strings.Contains(strings.ToLower(f.Action), "/ap/signin") || strings.HasPrefix(strings.ToUpper(f.Fields["appAction"]), "SIGNIN")
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// parsePage extracts forms, error box and captcha marker from a page.
func parsePage(body []byte) pageInfo {
	var info pageInfo
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return info
	}
	var cur *formInfo
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			id, class := attr(n, "id"), attr(n, "class")
			switch n.Data {
			case "form":
				info.Forms = append(info.Forms, formInfo{Action: attr(n, "action"), Fields: map[string]string{}})
				cur = &info.Forms[len(info.Forms)-1]
			case "input":
				if name := attr(n, "name"); name != "" && cur != nil {
					t := strings.ToLower(attr(n, "type"))
					if t != "submit" && t != "button" && t != "image" && t != "checkbox" && t != "radio" {
						cur.Fields[name] = attr(n, "value")
					}
				}
				if strings.Contains(attr(n, "name"), "captcha") || attr(n, "name") == "guess" {
					info.Captcha = true
				}
			case "img":
				if strings.Contains(strings.ToLower(attr(n, "src")), "captcha") || strings.Contains(id, "captcha") {
					info.Captcha = true
				}
			}
			if id == "auth-error-message-box" || (strings.Contains(class, "a-alert-error") && !strings.Contains(class, "aok-hidden")) {
				info.Error = true
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if n.Type == html.ElementNode && n.Data == "form" {
			cur = nil
		}
	}
	walk(doc)
	return info
}

// loginSession is one sign-in in progress (between the password step and the
// one-time code). It never stores the password.
type loginSession struct {
	id       string
	reg      region
	ep       endpoints
	hc       *http.Client
	allow    func(host string) bool
	serial   string
	clientID string
	verifier string
	created  time.Time

	pageURL *url.URL // page waiting for the one-time code
	page    pageInfo
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func newLoginSession(reg region, ep endpoints, allow func(string) bool) (*loginSession, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	if allow == nil {
		allow = reg.hostAllowed
	}
	serial := strings.ToUpper(randHex(16))
	vb := make([]byte, 32)
	_, _ = rand.Read(vb)
	return &loginSession{
		id: randHex(12), reg: reg, ep: ep, allow: allow, created: time.Now(), serial: serial,
		clientID: hex.EncodeToString([]byte(serial + "#" + appDeviceType)),
		verifier: base64.RawURLEncoding.EncodeToString(vb),
		hc: &http.Client{Timeout: requestTimeout, Jar: jar,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}, nil
}

func (s *loginSession) signinURL() string {
	sum := sha256.Sum256([]byte(s.verifier))
	q := url.Values{
		"openid.oa2.response_type":         {"code"},
		"openid.oa2.code_challenge_method": {"S256"},
		"openid.oa2.code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"openid.return_to":                 {"https://www.amazon." + s.reg.Domain + "/ap/maplanding"},
		"openid.assoc_handle":              {s.reg.assocHandle()},
		"openid.identity":                  {"http://specs.openid.net/auth/2.0/identifier_select"},
		"pageId":                           {s.reg.assocHandle()},
		"accountStatusPolicy":              {"P1"},
		"openid.claimed_id":                {"http://specs.openid.net/auth/2.0/identifier_select"},
		"openid.mode":                      {"checkid_setup"},
		"openid.ns.oa2":                    {"http://www.amazon.com/ap/ext/oauth/2"},
		"openid.oa2.client_id":             {"device:" + s.clientID},
		"openid.ns.pape":                   {"http://specs.openid.net/extensions/pape/1.0"},
		"openid.oa2.scope":                 {"device_auth_access"},
		"forceMobileLayout":                {"true"},
		"openid.ns":                        {"http://specs.openid.net/auth/2.0"},
		"openid.pape.max_auth_age":         {"0"},
	}
	return s.ep.login + "/ap/signin?" + q.Encode()
}

// authCode returns the authorization code if u is the final redirect of the
// sign-in.
func authCode(u *url.URL) string {
	if strings.HasSuffix(u.Path, "/ap/maplanding") {
		return u.Query().Get("openid.oa2.authorization_code")
	}
	return ""
}

// step is the outcome of one request of the sign-in.
type step struct {
	code string   // authorization code: signed in
	url  *url.URL // final page otherwise
	page pageInfo
}

// send performs req and follows redirects within the marketplace, stopping
// at the final redirect that carries the authorization code.
func (s *loginSession) send(req *http.Request) (step, error) {
	for i := 0; i < 12; i++ {
		resp, err := s.hc.Do(req)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return step{}, err
			}
			return step{}, &loginError{codeCloud}
		}
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponse))
			resp.Body.Close()
			loc, err := resp.Request.URL.Parse(resp.Header.Get("Location"))
			if err != nil || resp.Header.Get("Location") == "" {
				return step{}, &loginError{codeLoginFailed}
			}
			if c := authCode(loc); c != "" {
				return step{code: c}, nil
			}
			if !s.allow(loc.Hostname()) && !s.allow(loc.Host) {
				return step{}, &loginError{codeLoginFailed}
			}
			req, err = http.NewRequestWithContext(req.Context(), http.MethodGet, loc.String(), nil)
			if err != nil {
				return step{}, &loginError{codeLoginFailed}
			}
			req.Header.Set("User-Agent", userAgent)
			continue
		}
		body, err := readLimited(resp.Body)
		resp.Body.Close()
		if err != nil {
			return step{}, &loginError{codeCloud}
		}
		if c := authCode(resp.Request.URL); c != "" {
			return step{code: c}, nil
		}
		if resp.StatusCode >= 500 {
			return step{}, &loginError{codeCloud}
		}
		return step{url: resp.Request.URL, page: parsePage(body)}, nil
	}
	return step{}, &loginError{codeLoginFailed}
}

func (s *loginSession) post(ctx context.Context, base *url.URL, f *formInfo, values map[string]string) (step, error) {
	target, err := base.Parse(f.Action)
	if err != nil || !s.allow(target.Hostname()) && !s.allow(target.Host) {
		return step{}, &loginError{codeLoginFailed}
	}
	form := url.Values{}
	for k, v := range f.Fields {
		form.Set(k, v)
	}
	for k, v := range values {
		form.Set(k, v)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return step{}, &loginError{codeLoginFailed}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Referer", base.String())
	return s.send(req)
}

// loginResult: Done with the refresh token and the serial of the registration,
// or the session waits for a one-time code.
type loginResult struct {
	Done    bool
	Refresh string
	Serial  string
}

// start submits email and password. The password is used for this call only.
func (s *loginSession) start(ctx context.Context, email, password string) (loginResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.signinURL(), nil)
	if err != nil {
		return loginResult{}, &loginError{codeLoginFailed}
	}
	req.Header.Set("User-Agent", userAgent)
	st, err := s.send(req)
	if err != nil {
		return loginResult{}, err
	}
	if st.code == "" {
		f := st.page.formWith("password")
		if f == nil {
			return loginResult{}, s.classify(st)
		}
		st, err = s.post(ctx, st.url, f, map[string]string{"email": email, "password": password})
		if err != nil {
			return loginResult{}, err
		}
	}
	return s.advance(ctx, st, true)
}

// otp submits the one-time code of the pending sign-in.
func (s *loginSession) otp(ctx context.Context, code string) (loginResult, error) {
	f := s.page.formWith("otpCode")
	if f == nil || s.pageURL == nil {
		return loginResult{}, &loginError{codeExpired}
	}
	st, err := s.post(ctx, s.pageURL, f, map[string]string{"otpCode": code, "rememberDevice": "false"})
	if err != nil {
		return loginResult{}, err
	}
	return s.advance(ctx, st, false)
}

// classify maps a page that is not the end of the sign-in to its error.
func (s *loginSession) classify(st step) error {
	p := strings.ToLower(st.url.Path)
	switch {
	case st.page.Captcha:
		return &loginError{codeCaptcha}
	case strings.Contains(p, "approval") || strings.Contains(p, "transactionapproval"):
		return &loginError{codeApproval}
	case strings.Contains(p, "/cvf/") || strings.Contains(p, "claimspicker") || strings.Contains(p, "/ax/claim"):
		return &loginError{codeVerification}
	case st.page.formWith("password") != nil && st.page.Error:
		return &loginError{codeBadCredentials}
	}
	return &loginError{codeLoginFailed}
}

func (s *loginSession) advance(ctx context.Context, st step, first bool) (loginResult, error) {
	if st.code != "" {
		return s.register(ctx, st.code)
	}
	if st.page.Captcha {
		return loginResult{}, &loginError{codeCaptcha}
	}
	if st.page.formWith("otpCode") != nil {
		if !first && st.page.Error {
			s.pageURL, s.page = st.url, st.page
			return loginResult{}, &loginError{codeBadOTP}
		}
		s.pageURL, s.page = st.url, st.page
		return loginResult{}, nil
	}
	return loginResult{}, s.classify(st)
}

// register turns the authorization code into a device registration and
// returns its refresh token.
func (s *loginSession) register(ctx context.Context, code string) (loginResult, error) {
	body := map[string]any{
		"requested_extensions": []string{"device_info", "customer_info"},
		"cookies":              map[string]any{"website_cookies": []any{}, "domain": ".amazon." + s.reg.Domain},
		"registration_data": map[string]any{"domain": "Device", "app_version": appVersion, "device_type": appDeviceType,
			"device_name": "HomeSphere", "os_version": "18.5", "device_serial": s.serial, "device_model": "iPhone",
			"app_name": appName, "software_version": "1"},
		"auth_data": map[string]any{"use_global_authentication": "true", "client_id": s.clientID, "authorization_code": code,
			"code_verifier": s.verifier, "code_algorithm": "SHA-256", "client_domain": "DeviceLegacy"},
		"user_context_map":     map[string]any{"frc": base64.StdEncoding.EncodeToString([]byte(randHex(24)))},
		"requested_token_type": []string{"bearer", "mac_dms", "website_cookies"},
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return loginResult{}, &loginError{codeLoginFailed}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.ep.api+"/auth/register", bytes.NewReader(raw))
	if err != nil {
		return loginResult{}, &loginError{codeLoginFailed}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("x-amzn-identity-auth-domain", s.reg.apiHost())
	resp, err := s.hc.Do(req)
	if err != nil {
		return loginResult{}, &loginError{codeCloud}
	}
	defer resp.Body.Close()
	out, err := readLimited(resp.Body)
	if err != nil {
		return loginResult{}, &loginError{codeCloud}
	}
	if resp.StatusCode >= 500 {
		return loginResult{}, &loginError{codeCloud}
	}
	var r struct {
		Response struct {
			Success struct {
				Tokens struct {
					Bearer struct {
						Refresh string `json:"refresh_token"`
					} `json:"bearer"`
				} `json:"tokens"`
			} `json:"success"`
		} `json:"response"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(out, &r) != nil || r.Response.Success.Tokens.Bearer.Refresh == "" {
		return loginResult{}, &loginError{codeLoginFailed}
	}
	return loginResult{Done: true, Refresh: r.Response.Success.Tokens.Bearer.Refresh, Serial: s.serial}, nil
}
