package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNames(t *testing.T) {
	for in, want := range map[string]string{"de": "de", "EN": "en", "en-GB": "en", "de_DE": "de", "": "de", "fr": "de"} {
		if got := normalizeLocale(in); got != want {
			t.Errorf("normalizeLocale(%q) = %q, want %q", in, got, want)
		}
	}
	for k := range textDE {
		if textEN[k] == "" || textDE[k] == "" {
			t.Errorf("name %s missing in a language", k)
		}
	}
	if len(textDE) != len(textEN) {
		t.Error("name tables differ")
	}
	if text("en", "dnd") != "Do not disturb" || text("de", "dnd") != "Nicht stören" || text("xx", "announce") != "Ansage sprechen" {
		t.Error("text lookup")
	}
}

func TestRegions(t *testing.T) {
	r, ok := regionFor(" DE ")
	if !ok || r.loginHost() != "www.amazon.de" || r.apiHost() != "api.amazon.de" || r.alexaHost() != "alexa.amazon.de" || r.Locale != "de-DE" {
		t.Errorf("de = %+v", r)
	}
	if _, ok := regionFor("zz"); ok {
		t.Error("unknown country accepted")
	}
	uk, _ := regionFor("uk")
	if !uk.hostAllowed("www.amazon.co.uk") || uk.hostAllowed("amazon.co.uk.evil.com") || uk.hostAllowed("evilamazon.co.uk") || uk.hostAllowed("www.amazon.de") {
		t.Error("hostAllowed")
	}
	for i := 1; i < len(regions); i++ {
		if regions[i-1].Country >= regions[i].Country {
			t.Errorf("regions not sorted at %s", regions[i].Country)
		}
	}
}

func TestConfig(t *testing.T) {
	c, err := parseConfig(nil)
	if err != nil || c.PollSeconds != defaultPollSeconds || c.AsAnnouncement {
		t.Errorf("default = %+v %v", c, err)
	}
	c, err = parseConfig(json.RawMessage(`{"poll_seconds":120,"as_announcement":true}`))
	if err != nil || c.PollSeconds != 120 || !c.AsAnnouncement {
		t.Errorf("config = %+v %v", c, err)
	}
	for _, bad := range []string{`{"poll_seconds":1}`, `{"poll_seconds":99999}`, `[1]`, `{"poll_seconds":"x"}`} {
		if c, err := parseConfig(json.RawMessage(bad)); err == nil || c.PollSeconds != defaultPollSeconds {
			t.Errorf("%s accepted: %+v", bad, c)
		}
	}
}

func TestStoreRoundTripAndSkipped(t *testing.T) {
	dir := t.TempDir()
	s := store{dir}
	if l, sk, err := s.load(); err != nil || len(l) != 0 || len(sk) != 0 {
		t.Fatalf("empty: %v %v %v", l, sk, err)
	}
	in := []storedAccount{
		{ID: "b", Email: "z@example.com", Country: "de", DeviceSerial: "S2", RefreshToken: "t2", Devices: []storedDevice{{Serial: "G1", Name: "Küche"}}},
		{ID: "a", Email: "a@example.com", Country: "us", DeviceSerial: "S1", RefreshToken: "t1"},
	}
	if err := s.save(in); err != nil {
		t.Fatal(err)
	}
	out, _, err := s.load()
	if err != nil || len(out) != 2 || out[0].ID != "a" || out[1].Devices[0].Name != "Küche" {
		t.Fatalf("load = %+v %v", out, err)
	}
	if st, _ := os.Stat(s.path()); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(m) != 0 {
		t.Errorf("temp files left: %v", m)
	}
	bad := `{"accounts":[{"id":"x","email":"e","country":"zz","device_serial":"s","refresh_token":"t"},
		{"id":"y","email":"e","country":"de","device_serial":"s","refresh_token":""},
		{"id":"a","email":"e","country":"de","device_serial":"s","refresh_token":"t"},
		{"id":"a","email":"e","country":"de","device_serial":"s","refresh_token":"t"}]}`
	if err := os.WriteFile(s.path(), []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	out, sk, err := s.load()
	if err != nil || len(out) != 1 || len(sk) != 3 {
		t.Errorf("skipped: %+v %v %v", out, sk, err)
	}
	for _, line := range sk {
		if strings.Contains(line, "refresh") || strings.Contains(line, "\"t\"") {
			t.Errorf("value in skip report: %s", line)
		}
	}
	if err := os.WriteFile(s.path(), []byte("{nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.load(); err == nil {
		t.Error("invalid JSON accepted")
	}
	if err := (store{}).save(nil); err == nil {
		t.Error("save without dir")
	}
}

func TestCleanSpeech(t *testing.T) {
	if s, ok := cleanSpeech("  Hallo\nWelt\t! "); !ok || s != "Hallo Welt !" {
		t.Errorf("clean = %q %v", s, ok)
	}
	for _, in := range []string{"", "   ", "\n\t", strings.Repeat("ä", 251)} {
		if _, ok := cleanSpeech(in); ok {
			t.Errorf("%q accepted", in)
		}
	}
	if _, ok := cleanSpeech(strings.Repeat("ä", 250)); !ok {
		t.Error("250 runes refused")
	}
}

func TestTemperaturesUnitsAndFilter(t *testing.T) {
	f := newFake(t)
	f.set(func() { f.temps["G001"] = 70.0 }) // 70 degrees is out of range: ignored
	api := newAlexaAPI(region{"de", "de", "de-DE"}, f.endpoints(region{}), "OWN", f.refresh)
	devs, err := api.listDevices(context.Background())
	if err != nil || len(devs) != 2 {
		t.Fatalf("devices = %v %v", devs, err)
	}
	got, err := api.temperatures(context.Background(), devs)
	if err != nil || len(got) != 1 || got["G001"] != 70 {
		t.Fatalf("temps = %v %v", got, err)
	}
	f.set(func() { f.temps["G001"] = -12.34 })
	got, _ = api.temperatures(context.Background(), devs)
	if got["G001"] != -12.3 {
		t.Errorf("negative rounding = %v", got["G001"])
	}
	f.set(func() { f.temps = map[string]float64{} })
	if got, err := api.temperatures(context.Background(), devs); err != nil || len(got) != 0 {
		t.Errorf("no sensors: %v %v", got, err)
	}
}

func TestAPIOwnRegistrationHiddenAndRedirectNotFollowed(t *testing.T) {
	f := newFake(t)
	api := newAlexaAPI(region{"de", "de", "de-DE"}, f.endpoints(region{}), "G002", f.refresh)
	devs, err := api.listDevices(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range devs {
		if d.Serial == "G002" {
			t.Error("own registration listed")
		}
	}
	// A redirect (sign-in page) is a rejected session, never followed.
	leak := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("redirect target was contacted: %s %q", r.URL, r.Header.Get("Cookie"))
	}))
	defer leak.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ap/exchangetoken/cookies":
			w.Write([]byte(`{"response":{"tokens":{"cookies":{".amazon.de":[{"Name":"session-id","Value":"sid1"}]}}}}`))
		default:
			http.Redirect(w, r, leak.URL+"/signin", http.StatusFound)
		}
	}))
	defer redir.Close()
	api = newAlexaAPI(region{"de", "de", "de-DE"}, endpoints{api: redir.URL, alexa: redir.URL}, "X", "tok")
	if _, err := api.listDevices(context.Background()); !errors.Is(err, errLoginRequired) {
		t.Errorf("redirect: %v", err)
	}
}

func TestAPIResponseTooLarge(t *testing.T) {
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ap/exchangetoken/cookies" {
			w.Write([]byte(`{"response":{"tokens":{"cookies":{".amazon.de":[{"Name":"session-id","Value":"sid1"}]}}}}`))
			return
		}
		w.Write([]byte(`{"devices":[],"pad":"` + strings.Repeat("a", maxResponse+10) + `"}`))
	}))
	defer big.Close()
	api := newAlexaAPI(region{"de", "de", "de-DE"}, endpoints{api: big.URL, alexa: big.URL}, "X", "tok")
	if _, err := api.listDevices(context.Background()); !errors.Is(err, errCloud) {
		t.Errorf("oversized answer: %v", err)
	}
}

func TestParsePage(t *testing.T) {
	p := parsePage([]byte(`<form action="/a"><input name="x" value="1"><input type="submit" name="go" value="Go"><input type="checkbox" name="c"></form>
		<div class="a-alert a-alert-error"></div>`))
	if len(p.Forms) != 1 || p.Forms[0].Fields["x"] != "1" || len(p.Forms[0].Fields) != 1 || !p.Error || p.Captcha {
		t.Errorf("page = %+v", p)
	}
	if !parsePage([]byte(`<img src="/captcha/1.png">`)).Captcha {
		t.Error("captcha image not detected")
	}
	if p := parsePage([]byte(`not html at all`)); len(p.Forms) != 0 {
		t.Error("garbage produced forms")
	}
}

// Amazon serves its sign-in page only for the handle of the marketplace:
// plain for amazon.com, with the country code everywhere else (404 otherwise).
func TestSigninURLUsesHandleOfMarketplace(t *testing.T) {
	want := map[string]string{"us": "amzn_dp_project_dee_ios", "de": "amzn_dp_project_dee_ios_de", "uk": "amzn_dp_project_dee_ios_uk", "jp": "amzn_dp_project_dee_ios_jp"}
	for country, handle := range want {
		reg, ok := regionFor(country)
		if !ok {
			t.Fatalf("unknown region %s", country)
		}
		s, err := newLoginSession(reg, reg.endpoints(), reg.hostAllowed)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(s.signinURL())
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		if got := q.Get("openid.assoc_handle"); got != handle {
			t.Errorf("%s: assoc_handle = %q, want %q", country, got, handle)
		}
		if got := q.Get("pageId"); got != handle {
			t.Errorf("%s: pageId = %q, want %q", country, got, handle)
		}
		if u.Host != "www.amazon."+reg.Domain {
			t.Errorf("%s: host = %q", country, u.Host)
		}
	}
}

// Amazon's sign-in page lists the "create account" form first, with email and
// password fields too: the credentials must go to the sign-in form only.
func TestFormWithSkipsRegisterForm(t *testing.T) {
	page := parsePage([]byte(`
<form action="https://www.amazon.de/ap/register"><input name="appAction" value="REGISTER"><input name="email"><input name="password"><input name="customerName"></form>
<form action="https://www.amazon.de/ap/signin"><input name="appAction" value="SIGNIN_PWD_COLLECT"><input name="email"><input type="password" name="password"></form>
<form action="get"><input name="ue_back" value="1"></form>`))
	f := page.formWith("password")
	if f == nil || !strings.HasSuffix(f.Action, "/ap/signin") {
		t.Fatalf("password form = %+v, want the sign-in form", f)
	}
	if _, ok := page.formWith("email").Fields["customerName"]; ok {
		t.Fatal("email form is the register form")
	}

	// Only a register form: nothing to sign in with.
	only := parsePage([]byte(`<form action="/ap/register"><input name="email"><input name="password"></form>`))
	if only.formWith("password") != nil {
		t.Fatal("register form chosen")
	}
	// A plain form without markers still works (one-time code page).
	otp := parsePage([]byte(`<form action="/ap/cvf/verify"><input name="otpCode"></form>`))
	if otp.formWith("otpCode") == nil {
		t.Fatal("otp form not found")
	}
}
