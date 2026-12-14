package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

func newHandler(t *testing.T, f *fakeAmazon, dir string, cfg string) (*handler, *fakeSink) {
	t.Helper()
	h := &handler{dataDir: dir, endpointsFor: f.endpoints, allowHost: f.allow, manual: true, locale: "de"}
	out := newSink()
	if err := h.start(context.Background(), out, json.RawMessage(cfg)); err != nil {
		t.Fatal(err)
	}
	return h, out
}

func act(t *testing.T, h *handler, action string, payload any) (map[string]any, error) {
	t.Helper()
	raw, _ := json.Marshal(payload)
	res, err := h.Action(context.Background(), action, raw)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(res, &m); err != nil {
		t.Fatalf("%s: %v (%s)", action, err, res)
	}
	return m, nil
}

func mustAct(t *testing.T, h *handler, action string, payload any) map[string]any {
	t.Helper()
	m, err := act(t, h, action, payload)
	if err != nil {
		t.Fatalf("%s: %v", action, err)
	}
	return m
}

func errCodeOf(err error) string {
	var e *pluginsdk.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func login(t *testing.T, f *fakeAmazon, h *handler) string {
	t.Helper()
	res := mustAct(t, h, "login_start", map[string]any{"country": "de", "email": f.email, "password": f.password})
	if res["status"] == "otp_required" {
		res = mustAct(t, h, "login_otp", map[string]any{"session": res["session"], "code": f.otp})
	}
	if res["status"] != "done" {
		t.Fatalf("login = %v", res)
	}
	return res["session"].(string)
}

// addAll signs in and adds both Echo devices; the account runner is driven by hand.
func addAll(t *testing.T, f *fakeAmazon, h *handler) *account {
	t.Helper()
	sess := login(t, f, h)
	mustAct(t, h, "add", map[string]any{"session": sess, "serials": []string{"G001", "G002"}})
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, a := range h.accounts {
		return a
	}
	t.Fatal("no account")
	return nil
}

func TestFlowLoginAddPollCommands(t *testing.T) {
	f := newFake(t)
	f.set(func() {
		f.mode = "otp"
		f.dnd["G001"] = false
		f.volumes["G001"] = 35
		f.temps["G001"] = 21.54
	})
	dir := t.TempDir()
	h, out := newHandler(t, f, dir, `{}`)

	// Step 1 asks for the code, the password never reaches a log or result.
	res := mustAct(t, h, "login_start", map[string]any{"country": "de", "email": f.email, "password": f.password})
	if res["status"] != "otp_required" {
		t.Fatalf("status = %v", res)
	}
	sess := res["session"].(string)
	// Wrong code: error, the session stays usable.
	if _, err := act(t, h, "login_otp", map[string]any{"session": sess, "code": "000000"}); errCodeOf(err) != "bad_otp" {
		t.Fatalf("wrong otp: %v", err)
	}
	res = mustAct(t, h, "login_otp", map[string]any{"session": sess, "code": "123 456"})
	if res["status"] != "done" {
		t.Fatalf("otp: %v", res)
	}
	devs := res["devices"].([]any)
	if len(devs) != 2 { // the app entry is filtered out
		t.Fatalf("devices = %v", devs)
	}
	if devs[0].(map[string]any)["name"] != "Arbeitszimmer" { // sorted by name
		t.Errorf("not sorted: %v", devs)
	}
	mustAct(t, h, "add", map[string]any{"session": sess, "serials": []string{"G001", "G002"}})

	// Persisted with the token, mode 0600, never the password.
	raw, err := os.ReadFile(filepath.Join(dir, storeFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), f.refresh) || strings.Contains(string(raw), f.password) {
		t.Errorf("store content: %s", raw)
	}
	if st, _ := os.Stat(filepath.Join(dir, storeFile)); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}
	if f.registered["serial"] == "" {
		t.Error("no registration serial")
	}

	// Poll: devices with their capabilities and states.
	a := h.accounts[onlyKey(h)]
	a.poll(context.Background())
	k := out.devices["G001"]
	if k.Name != "Küche" || k.Manufacturer != "Amazon" || len(k.Capabilities) != 7 {
		t.Fatalf("device = %+v", k)
	}
	if got := out.devices["G002"]; len(got.Capabilities) != 4 { // no volume, no temperature, no firmware
		t.Errorf("G002 caps = %d", len(got.Capabilities))
	}
	an := k.Capabilities[2]
	if an.Key != "announce" || an.Type != pluginsdk.TypeText || an.Attributes["mode"] != "announce" || an.Attributes["max_length"] != maxAnnounceLen {
		t.Errorf("announce capability = %+v", an)
	}
	if s := out.state("G001-online"); s.avail != pluginsdk.Available || s.rep["on"] != true {
		t.Errorf("online = %+v", s)
	}
	if s := out.state("G001-volume"); s.rep["value"] != float64(35) {
		t.Errorf("volume = %+v", s)
	}
	if s := out.state("G001-temperature"); s.rep["value"] != 21.5 {
		t.Errorf("temperature = %+v", s)
	}
	fw := k.Capabilities[6]
	if fw.Key != "firmware" || fw.Type != pluginsdk.TypeSensor || !fw.Diagnostic || fw.Name != "Firmware" || fw.Attributes["report_on_change"] != true {
		t.Errorf("firmware capability = %+v", fw)
	}
	if s := out.state("G001-firmware"); s.avail != pluginsdk.Available || s.rep["value"] != "1234567" {
		t.Errorf("firmware = %+v", s)
	}
	for _, c := range out.devices["G002"].Capabilities {
		if c.Key == "firmware" {
			t.Error("G002 reports no firmware but has the capability")
		}
	}
	for i, key := range []string{"online", "dnd", "announce", "beep", "volume", "temperature"} { // existing keys unchanged
		if k.Capabilities[i].Key != key {
			t.Errorf("capability %d = %s, want %s", i, k.Capabilities[i].Key, key)
		}
	}
	if s := out.state("G002-online"); s.rep["on"] != false {
		t.Errorf("G002 online = %+v", s)
	}
	if s := out.state("G002-dnd"); s.avail != pluginsdk.Unavailable || s.reason != pluginsdk.ReasonNoResponse {
		t.Errorf("offline device dnd = %+v", s)
	}

	// Commands.
	ctx := context.Background()
	if err := h.Command(ctx, "G001-dnd", "turn_on", nil); err != nil {
		t.Fatal(err)
	}
	if !f.dnd["G001"] || out.state("G001-dnd").rep["on"] != true {
		t.Errorf("dnd not set: %v %+v", f.dnd, out.state("G001-dnd"))
	}
	if err := h.Command(ctx, "G001-dnd", "toggle", nil); err != nil || f.dnd["G001"] {
		t.Errorf("toggle: %v %v", err, f.dnd)
	}
	if err := h.Command(ctx, "G001-volume", "set_value", map[string]any{"value": 60.0}); err != nil || f.volumeSet["G001"] != 60 {
		t.Errorf("volume: %v %v", err, f.volumeSet)
	}
	if err := h.Command(ctx, "G001-volume", "set_value", map[string]any{"value": 160.0}); errCodeOf(err) != "invalid_args" {
		t.Errorf("volume range: %v", err)
	}
	if err := h.Command(ctx, "G001-announce", "set_value", map[string]any{"value": "Das Essen ist fertig"}); err != nil {
		t.Fatal(err)
	}
	if err := h.Command(ctx, "G001-beep", "press", nil); err != nil {
		t.Fatal(err)
	}
	if len(f.behaviors) != 2 {
		t.Fatalf("behaviors = %d", len(f.behaviors))
	}
	var seq map[string]any
	_ = json.Unmarshal([]byte(f.behaviors[0]["sequenceJson"].(string)), &seq)
	node := seq["startNode"].(map[string]any)
	pl := node["operationPayload"].(map[string]any)
	if node["type"] != "Alexa.Speak" || pl["textToSpeak"] != "Das Essen ist fertig" || pl["deviceSerialNumber"] != "G001" || pl["locale"] != "de-DE" || pl["customerId"] != "CUST1" {
		t.Errorf("speak node = %v", node)
	}
	// An offline device and unknown capabilities are refused.
	if err := h.Command(ctx, "G002-beep", "press", nil); !errors.Is(err, pluginsdk.ErrUnavailable) {
		t.Errorf("offline: %v", err)
	}
	if err := h.Command(ctx, "G999-beep", "press", nil); errCodeOf(err) != "invalid_args" {
		t.Errorf("unknown: %v", err)
	}
	if err := h.Command(ctx, "G001-announce", "set_value", map[string]any{"value": "  "}); errCodeOf(err) != "invalid_args" {
		t.Errorf("empty text: %v", err)
	}

	// The password appears nowhere in logs.
	if strings.Contains(out.allLogs(), f.password) || strings.Contains(out.allLogs(), f.refresh) {
		t.Errorf("secret in logs: %s", out.allLogs())
	}

	// Restart: the stored account comes back and reports again.
	h2, out2 := newHandler(t, f, dir, `{}`)
	h2.accounts[onlyKey(h2)].poll(context.Background())
	if out2.devices["G001"].Name != "Küche" || out2.state("G001-online").rep["on"] != true {
		t.Errorf("after restart: %+v", out2.devices)
	}
}

func onlyKey(h *handler) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	for k := range h.accounts {
		return k
	}
	return ""
}

func TestListSortedAndRemove(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()
	h, out := newHandler(t, f, dir, `{}`)
	a := addAll(t, f, h)
	a.poll(context.Background())
	list := mustAct(t, h, "list", nil)["accounts"].([]any)
	devs := list[0].(map[string]any)["devices"].([]any)
	if len(devs) != 2 || devs[0].(map[string]any)["name"] != "Arbeitszimmer" || devs[1].(map[string]any)["name"] != "Küche" {
		t.Errorf("list order: %v", devs)
	}
	if mustAct(t, h, "status", nil)["devices"] != float64(2) {
		t.Error("status")
	}
	id := list[0].(map[string]any)["id"]
	mustAct(t, h, "remove", map[string]any{"account": id, "serial": "G002"})
	if len(out.removed) != 1 || out.removed[0] != "G002" {
		t.Errorf("removed = %v", out.removed)
	}
	if _, err := act(t, h, "remove", map[string]any{"account": id, "serial": "G002"}); errCodeOf(err) != "not_found" {
		t.Errorf("remove twice: %v", err)
	}
	// Removing the last device forgets the account and its token.
	mustAct(t, h, "remove", map[string]any{"account": id, "serial": "G001"})
	raw, _ := os.ReadFile(filepath.Join(dir, storeFile))
	if strings.Contains(string(raw), f.refresh) {
		t.Errorf("token kept: %s", raw)
	}
	h2, _ := newHandler(t, f, dir, `{}`)
	if len(h2.accounts) != 0 {
		t.Error("account survived")
	}
}

func TestAddMoreDevicesOfExistingAccount(t *testing.T) {
	f := newFake(t)
	h, _ := newHandler(t, f, t.TempDir(), `{}`)
	sess := login(t, f, h)
	mustAct(t, h, "add", map[string]any{"session": sess, "serials": []string{"G001"}})
	id := onlyKey(h)
	res := mustAct(t, h, "devices", map[string]any{"account": id})
	var added int
	for _, d := range res["devices"].([]any) {
		if d.(map[string]any)["added"] == true {
			added++
		}
	}
	if added != 1 {
		t.Errorf("added flags = %v", res["devices"])
	}
	mustAct(t, h, "add", map[string]any{"session": res["session"], "serials": []string{"G001", "G002"}})
	if n := len(h.accounts[id].devs); n != 2 {
		t.Errorf("devices = %d", n)
	}
	// A second sign-in of the same account does not create a second account.
	sess = login(t, f, h)
	if _, err := act(t, h, "add", map[string]any{"session": sess, "serials": []string{"G001"}}); errCodeOf(err) != "nothing_added" {
		t.Errorf("duplicate: %v", err)
	}
	if len(h.accounts) != 1 {
		t.Errorf("accounts = %d", len(h.accounts))
	}
}

func TestLoginErrors(t *testing.T) {
	f := newFake(t)
	h, out := newHandler(t, f, t.TempDir(), `{}`)
	start := func(pw string) error {
		_, err := act(t, h, "login_start", map[string]any{"country": "de", "email": f.email, "password": pw})
		return err
	}
	if err := start("wrong-password-xyz"); errCodeOf(err) != "bad_credentials" {
		t.Errorf("wrong password: %v", err)
	}
	for mode, want := range map[string]string{"captcha": "captcha_required", "approval": "approval_required", "foreign": "login_failed"} {
		f.set(func() { f.mode = mode })
		if err := start(f.password); errCodeOf(err) != want {
			t.Errorf("%s: %v, want %s", mode, err, want)
		}
	}
	f.set(func() { f.mode = "plain" })
	// Bad input is refused before anything is sent.
	for _, p := range []map[string]any{
		{"country": "xx", "email": f.email, "password": "p"},
		{"country": "de", "email": "no-address", "password": "p"},
		{"country": "de", "email": f.email, "password": ""},
		{"country": "de", "email": f.email, "password": "p", "extra": 1},
	} {
		if _, err := act(t, h, "login_start", p); errCodeOf(err) != "invalid_args" {
			t.Errorf("%v: %v", p, err)
		}
	}
	if _, err := act(t, h, "login_otp", map[string]any{"session": "nope", "code": "123456"}); errCodeOf(err) != "session_expired" {
		t.Errorf("unknown session: %v", err)
	}
	if _, err := act(t, h, "login_otp", map[string]any{"session": "nope", "code": "abc"}); errCodeOf(err) != "bad_otp" {
		t.Errorf("bad code: %v", err)
	}
	if _, err := act(t, h, "add", map[string]any{"session": "nope", "serials": []string{"G001"}}); errCodeOf(err) != "session_expired" {
		t.Errorf("add without session: %v", err)
	}
	if _, err := act(t, h, "bogus", nil); errCodeOf(err) != "unknown_action" {
		t.Errorf("unknown action: %v", err)
	}
	// Whatever happened, no password in any log or error text.
	for _, l := range out.logs {
		if strings.Contains(l, "wrong-password-xyz") || strings.Contains(l, f.password) {
			t.Errorf("password in log: %s", l)
		}
	}
}

func TestAmazonUnreachableAndLoginExpired(t *testing.T) {
	f := newFake(t)
	h, out := newHandler(t, f, t.TempDir(), `{}`)
	a := addAll(t, f, h)
	ctx := context.Background()
	a.poll(ctx)
	if out.state("G001-online").avail != pluginsdk.Available {
		t.Fatal("not available at first")
	}
	// Amazon down: unavailable with a reason, one warning for the whole outage.
	f.set(func() { f.down = true })
	warns := out.warns()
	a.poll(ctx)
	a.poll(ctx)
	a.poll(ctx)
	if s := out.state("G001-dnd"); s.avail != pluginsdk.Unavailable || s.reason != "Amazon nicht erreichbar" {
		t.Errorf("down: %+v", s)
	}
	if out.warns() != warns+1 {
		t.Errorf("warnings = %d, want %d", out.warns(), warns+1)
	}
	if err := h.Command(ctx, "G001-beep", "press", nil); !errors.Is(err, pluginsdk.ErrUnavailable) {
		t.Errorf("command while down: %v", err)
	}
	// Recovery.
	f.set(func() { f.down = false })
	a.poll(ctx)
	if out.state("G001-online").avail != pluginsdk.Available {
		t.Error("no recovery")
	}
	// A session rejected once is renewed transparently.
	f.set(func() { f.reject = 1 })
	a.poll(ctx)
	if out.state("G001-online").avail != pluginsdk.Available || a.currentHealth() != healthOK {
		t.Errorf("session renewal: %+v", out.state("G001-online"))
	}
	// The refresh token stops working: the user has to sign in again.
	f.set(func() { f.expired = true })
	a.api.mu.Lock()
	a.api.cookieHdr = ""
	a.api.mu.Unlock()
	a.poll(ctx)
	if s := out.state("G001-online"); s.avail != pluginsdk.Unavailable || !strings.Contains(s.reason, "neu anmelden") {
		t.Errorf("expired: %+v", s)
	}
	if a.currentHealth() != healthLogin {
		t.Errorf("health = %q", a.currentHealth())
	}
	view := mustAct(t, h, "list", nil)["accounts"].([]any)[0].(map[string]any)
	if view["health"] != "login_required" {
		t.Errorf("list health = %v", view["health"])
	}
	if err := h.Command(ctx, "G001-beep", "press", nil); !errors.Is(err, pluginsdk.ErrUnavailable) {
		t.Errorf("command after expiry: %v", err)
	}
	if strings.Contains(out.allLogs(), f.refresh) {
		t.Error("token in logs")
	}
}

func TestSpeakAction(t *testing.T) {
	f := newFake(t)
	h, _ := newHandler(t, f, t.TempDir(), `{"as_announcement":true}`)
	a := addAll(t, f, h)
	a.poll(context.Background())
	mustAct(t, h, "speak", map[string]any{"serial": "G001", "text": "Hallo"})
	var seq map[string]any
	_ = json.Unmarshal([]byte(f.behaviors[0]["sequenceJson"].(string)), &seq)
	node := seq["startNode"].(map[string]any)
	if node["type"] != "AlexaAnnouncement" {
		t.Errorf("config as_announcement ignored: %v", node)
	}
	no := false
	mustAct(t, h, "speak", map[string]any{"serial": "G001", "text": "Hallo", "announce": no})
	_ = json.Unmarshal([]byte(f.behaviors[1]["sequenceJson"].(string)), &seq)
	if seq["startNode"].(map[string]any)["type"] != "Alexa.Speak" {
		t.Error("announce=false ignored")
	}
	if _, err := act(t, h, "speak", map[string]any{"serial": "G001", "text": strings.Repeat("a", 251)}); errCodeOf(err) != "bad_text" {
		t.Errorf("long text: %v", err)
	}
	if _, err := act(t, h, "speak", map[string]any{"serial": "G002", "text": "x"}); !errors.Is(err, pluginsdk.ErrUnavailable) {
		t.Errorf("offline device: %v", err)
	}
	if _, err := act(t, h, "speak", map[string]any{"serial": "NOPE", "text": "x"}); errCodeOf(err) != "not_found" {
		t.Errorf("unknown device: %v", err)
	}
}

func TestConfigChanged(t *testing.T) {
	f := newFake(t)
	h, out := newHandler(t, f, t.TempDir(), `{}`)
	a := addAll(t, f, h)
	a.poll(context.Background())
	before := out.upserts
	a.poll(context.Background())
	if out.upserts != before {
		t.Error("unchanged devices were reported again")
	}
	if err := h.ConfigChanged(context.Background(), json.RawMessage(`{"poll_seconds":5}`)); err == nil {
		t.Error("poll_seconds below the minimum accepted")
	}
}

func TestSplitCapID(t *testing.T) {
	for in, want := range map[string][2]string{"G001-dnd": {"G001", "dnd"}, "a-b-c-volume": {"a-b-c", "volume"}} {
		s, k, ok := splitCapID(in)
		if !ok || s != want[0] || k != want[1] {
			t.Errorf("%s -> %s %s %v", in, s, k, ok)
		}
	}
	for _, in := range []string{"", "x", "-x", "x-"} {
		if _, _, ok := splitCapID(in); ok {
			t.Errorf("%q accepted", in)
		}
	}
}
