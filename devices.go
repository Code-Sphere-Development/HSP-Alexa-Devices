package main

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

// Capability keys of a device. The external ID of a capability is
// <serial>-<key>; keys contain no dash.
const (
	keyOnline   = "online"
	keyDND      = "dnd"
	keyAnnounce = "announce"
	keyBeep     = "beep"
	keyVolume   = "volume"
	keyTemp     = "temperature"
	keyFirmware = "firmware"
)

func capID(serial, key string) string { return serial + "-" + key }

// splitCapID splits an external capability ID into serial and key.
func splitCapID(id string) (serial, key string, ok bool) {
	i := strings.LastIndex(id, "-")
	if i <= 0 || i == len(id)-1 {
		return "", "", false
	}
	return id[:i], id[i+1:], true
}

// features says which optional capabilities a device has; once seen they stay,
// so a failed side request does not make capabilities flicker.
type features struct{ Volume, Temp, Firmware bool }

// buildDevice describes a device with all its capabilities.
func buildDevice(locale string, e echoDevice, f features) pluginsdk.Device {
	t := func(k string) string { return text(locale, k) }
	caps := []pluginsdk.Capability{
		{ExternalID: capID(e.Serial, keyOnline), Key: keyOnline, Name: t(keyOnline), Type: pluginsdk.TypeBinarySensor, DisplayHint: "connectivity"},
		{ExternalID: capID(e.Serial, keyDND), Key: keyDND, Name: t(keyDND), Type: pluginsdk.TypeSwitch, ConfirmsState: true},
		{ExternalID: capID(e.Serial, keyAnnounce), Key: keyAnnounce, Name: t(keyAnnounce), Type: pluginsdk.TypeText,
			Attributes: map[string]any{"mode": "announce", "max_length": maxAnnounceLen}},
		{ExternalID: capID(e.Serial, keyBeep), Key: keyBeep, Name: t(keyBeep), Type: pluginsdk.TypeButton},
	}
	if f.Volume {
		caps = append(caps, pluginsdk.Capability{ExternalID: capID(e.Serial, keyVolume), Key: keyVolume, Name: t(keyVolume),
			Type: pluginsdk.TypeNumber, ConfirmsState: true, Attributes: map[string]any{"min": 0, "max": 100, "step": 1, "unit": "%"}})
	}
	if f.Temp {
		caps = append(caps, pluginsdk.Capability{ExternalID: capID(e.Serial, keyTemp), Key: keyTemp, Name: t(keyTemp),
			Type: pluginsdk.TypeSensor, DisplayHint: "temperature", Attributes: map[string]any{"unit": "°C"}})
	}
	if f.Firmware {
		caps = append(caps, pluginsdk.Capability{ExternalID: capID(e.Serial, keyFirmware), Key: keyFirmware, Name: t(keyFirmware),
			Type: pluginsdk.TypeSensor, Diagnostic: true, Attributes: map[string]any{"report_on_change": true}})
	}
	return pluginsdk.Device{ExternalID: e.Serial, Name: e.Name, Manufacturer: "Amazon", Model: e.Type,
		Identifiers: []pluginsdk.Identifier{{Kind: "serial", Value: e.Serial}}, Capabilities: caps}
}

func signature(d pluginsdk.Device) string {
	b, _ := json.Marshal(d)
	return string(b)
}

func sortedByName(list []echoDevice) {
	sort.SliceStable(list, func(i, j int) bool {
		a, b := strings.ToLower(list[i].Name), strings.ToLower(list[j].Name)
		if a != b {
			return a < b
		}
		return list[i].Serial < list[j].Serial
	})
}
