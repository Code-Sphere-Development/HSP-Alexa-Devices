package main

import "strings"

// defaultLocale is used when the core sends no or an unknown language.
const defaultLocale = "de"

// normalizeLocale reduces the system language sent by the core ("de", "en",
// perhaps "de-DE") to a supported one; anything else becomes "de".
func normalizeLocale(locale string) string {
	l := strings.ToLower(strings.TrimSpace(locale))
	if i := strings.IndexAny(l, "-_"); i > 0 {
		l = l[:i]
	}
	if l == "de" || l == "en" {
		return l
	}
	return defaultLocale
}

var textDE = map[string]string{
	"online": "Online", "dnd": "Nicht stören", "announce": "Ansage sprechen",
	"beep": "Signalton", "volume": "Lautstärke", "temperature": "Temperatur", "firmware": "Firmware",
	"no_response": "Gerät nicht erreichbar", "cloud_unreachable": "Amazon nicht erreichbar",
	"login_required": "Anmeldung abgelaufen – bitte neu anmelden",
}

var textEN = map[string]string{
	"online": "Online", "dnd": "Do not disturb", "announce": "Speak announcement",
	"beep": "Chime", "volume": "Volume", "temperature": "Temperature", "firmware": "Firmware",
	"no_response": "Device not reachable", "cloud_unreachable": "Amazon not reachable",
	"login_required": "Login expired – please sign in again",
}

// text returns the name with the given key in the locale (normalized here).
func text(locale, key string) string {
	if normalizeLocale(locale) == "en" {
		return textEN[key]
	}
	return textDE[key]
}
