package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The core validates the manifest itself (make check runs market pack).
// These tests check what market pack does not: the declared values, the
// configuration schema and the texts.

func readTexts(t *testing.T) map[string]map[string]string {
	t.Helper()
	texts := map[string]map[string]string{}
	for _, lang := range []string{"de", "en"} {
		b, err := os.ReadFile(filepath.Join("plugin", "i18n", lang+".json"))
		if err != nil {
			t.Fatal(err)
		}
		tx := map[string]string{}
		if err := json.Unmarshal(b, &tx); err != nil {
			t.Fatal(err)
		}
		texts[lang] = tx
	}
	return texts
}

func TestManifest(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("plugin", "plugin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m := string(raw)
	for _, want := range []string{"id: alexadevices", "name: {de: Alexa Geräte, en: Alexa Devices}", "protocol: 1",
		"executable: plugin-alexadevices", "config_schema: schema.json", "translations: i18n",
		"element: alexa-page", "element: alexa-add-page", "script: ui/alexa-page.js", "add_device:", "page: add",
		"title: {de: Alexa-Geräte hinzufügen, en: Add Alexa devices}"} {
		if !strings.Contains(m, want) {
			t.Errorf("manifest lacks %q", want)
		}
	}
	if !regexp.MustCompile(`(?m)^version: \d+\.\d+\.\d+$`).MatchString(m) {
		t.Error("version")
	}
	actions := []string{"status", "list", "refresh", "remove", "login_start", "login_otp", "devices", "add", "speak"}
	if n := strings.Count(m, "min: admin"); n != 2+len(actions) {
		t.Errorf("%d admin-only entries, want %d", n, 2+len(actions))
	}
	for _, bad := range []string{"min: control", "min: view", "builtin", "needs:", "provides:"} {
		if strings.Contains(m, bad) {
			t.Errorf("manifest has %q", bad)
		}
	}
	for _, a := range actions {
		if !strings.Contains(m, "{id: "+a+", min: admin}") {
			t.Errorf("action %s missing or not admin-only", a)
		}
	}
	if _, err := os.Stat(filepath.Join("plugin", "ui", "alexa-page.js")); err != nil {
		t.Error(err)
	}
}

func TestSchema(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("plugin", "schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Type       string `json:"type"`
		Properties map[string]struct {
			Type     string `json:"type"`
			Title    string `json:"title"`
			Default  any    `json:"default"`
			Min      *int   `json:"minimum"`
			Max      *int   `json:"maximum"`
			MaxItems *int   `json:"maxItems"`
			Items    struct {
				MaxLength int `json:"maxLength"`
			} `json:"items"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	p := s.Properties["poll_seconds"]
	if s.Type != "object" || len(s.Properties) != 3 || p.Min == nil || *p.Min != minPollSeconds || p.Max == nil || *p.Max != maxPollSeconds || p.Default != float64(defaultPollSeconds) {
		t.Errorf("schema = %+v", s)
	}
	an := s.Properties["announcements"]
	if an.MaxItems == nil || *an.MaxItems != maxAnnouncements || an.Items.MaxLength != maxAnnouncementLen {
		t.Errorf("announcements = %+v", an)
	}
	for lang, tx := range readTexts(t) {
		for name, pr := range s.Properties {
			if pr.Title == "" || tx[pr.Title] == "" {
				t.Errorf("%s: no %s text for %q", name, lang, pr.Title)
			}
		}
	}
}

func TestTextsComplete(t *testing.T) {
	texts := readTexts(t)
	for k, v := range texts["de"] {
		if v == "" || texts["en"][k] == "" {
			t.Errorf("key %s: de %q, en %q", k, v, texts["en"][k])
		}
	}
	for k := range texts["en"] {
		if texts["de"][k] == "" {
			t.Errorf("key %s missing in de", k)
		}
	}
}

// checkUI: the pages, the add_device entry and the actions are declared,
// all admin-only, and the page script exists.
func checkUI(t *testing.T, manifest string) {
	t.Helper()
	for _, want := range []string{
		"id: alexadevices", "element: wol-page", "id: add", "element: wol-add-page", "script: ui/alexa-page.js",
		"add_device:", "page: add", "mdi:power",
		"title: {de: Rechner für Wake on LAN hinzufügen, en: Add a computer for Wake on LAN}",
	} {
		if !strings.Contains(manifest, want) {
			t.Errorf("manifest lacks %q", want)
		}
	}
	if n := strings.Count(manifest, "min: admin"); n != 9 { // 2 pages + 7 actions
		t.Errorf("%d admin-only entries, want 9", n)
	}
	for _, bad := range []string{"min: control", "min: view"} {
		if strings.Contains(manifest, bad) {
			t.Errorf("manifest has %q", bad)
		}
	}
	for _, a := range []string{"status", "list", "add", "remove", "wake", "discover", "lookup"} {
		if !strings.Contains(manifest, "{id: "+a+", min: admin}") {
			t.Errorf("action %s missing or not admin-only", a)
		}
	}
	if _, err := os.Stat(filepath.Join("plugin", "ui", "alexa-page.js")); err != nil {
		t.Error(err)
	}
}

// Every text key the page uses exists in both languages.
func TestPageTextsExist(t *testing.T) {
	js, err := os.ReadFile(filepath.Join("plugin", "ui", "alexa-page.js"))
	if err != nil {
		t.Fatal(err)
	}
	keys := regexp.MustCompile(`'(alexadevices\.(?:ui|add|val|err)\.[a-z_.]+)'`).FindAllStringSubmatch(string(js), -1)
	if len(keys) < 30 {
		t.Fatalf("found only %d keys", len(keys))
	}
	for lang, tx := range readTexts(t) {
		for _, k := range keys {
			if tx[k[1]] == "" {
				t.Errorf("%s: no text for %s", lang, k[1])
			}
		}
	}
	for _, k := range []string{"online.yes", "online.no", "online.unknown", "health.ok", "health.login_required", "health.cloud_unreachable", "health.unknown"} {
		for lang, tx := range readTexts(t) {
			if tx["alexadevices.ui."+k] == "" {
				t.Errorf("%s: %s missing", lang, k)
			}
		}
	}
}

// The page runs in a sandboxed iframe (allow-scripts only, opaque origin):
// no form submit, no window.top, no fetch except the guarded text fallback.
func TestPageWorksInSandbox(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("plugin", "ui", "alexa-page.js"))
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for _, bad := range []string{"createElement('form'", "el('form'", "addEventListener('submit'", "window.top", "window.parent", "parent.", "XMLHttpRequest", "localStorage", "document.cookie"} {
		if strings.Contains(js, bad) {
			t.Errorf("page uses %q, which does not work in the sandbox", bad)
		}
	}
	if n := strings.Count(js, "fetch("); n != 1 || !strings.Contains(js, "window.origin === 'null'") {
		t.Errorf("%d fetch calls, the only one must be the text fallback guarded against the sandbox", n)
	}
	if !strings.Contains(js, "window.smarthome.t") || strings.Index(js, "window.smarthome.t") > strings.Index(js, "texts[key]") {
		t.Error("window.smarthome.t must be asked before the fallback texts")
	}
	if !strings.Contains(js, "type: 'button'") || !strings.Contains(js, "ev.key === 'Enter'") {
		t.Error("buttons must be type=button and Enter handled by hand")
	}
	for _, call := range regexp.MustCompile(`call\('(\w+)'`).FindAllStringSubmatch(js, -1) {
		switch call[1] {
		case "list", "add", "remove", "speak", "devices", "login_start", "login_otp":
		default:
			t.Errorf("page calls action %q", call[1])
		}
	}
}

// Every text the page shows has a key in both files, and no stale keys remain.
func TestPageTextKeysBothWays(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("plugin", "ui", "alexa-page.js"))
	if err != nil {
		t.Fatal(err)
	}
	used := map[string]bool{}
	for _, m := range regexp.MustCompile(`'(alexadevices\.(?:ui|add|val|err)\.[a-z_.]+)'`).FindAllStringSubmatch(string(b), -1) {
		used[m[1]] = true
	}
	for lang, tx := range readTexts(t) {
		for k := range used {
			if tx[k] == "" {
				t.Errorf("%s: no text for %s", lang, k)
			}
		}
		for k := range tx {
			dynamic := strings.HasPrefix(k, "alexadevices.err.") || strings.HasPrefix(k, "alexadevices.ui.health.") || strings.HasPrefix(k, "alexadevices.config.")
			if !used[k] && !dynamic {
				t.Errorf("%s: key %s is not used by the page", lang, k)
			}
		}
	}
}
