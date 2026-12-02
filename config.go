package main

import (
	"bytes"
	"encoding/json"
	"errors"
)

// Configuration limits; plugin/schema.json mirrors them.
const (
	defaultPollSeconds = 60
	minPollSeconds     = 30
	maxPollSeconds     = 3600
	maxAnnouncements   = 20
	maxAnnouncementLen = 200
)

// config is the plugin configuration (all fields optional).
type config struct {
	PollSeconds    int      `json:"poll_seconds"`
	Announcements  []string `json:"announcements"`   // texts offered by the "Ansage sprechen" selection
	AsAnnouncement bool     `json:"as_announcement"` // speak with the announcement chime instead of plain speech
}

var errConfig = errors.New("invalid configuration")

// parseConfig decodes the configuration; an empty one yields the defaults.
func parseConfig(raw json.RawMessage) (config, error) {
	cfg := config{PollSeconds: defaultPollSeconds}
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return cfg, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&cfg); err != nil {
		return config{PollSeconds: defaultPollSeconds}, errConfig
	}
	if cfg.PollSeconds == 0 {
		cfg.PollSeconds = defaultPollSeconds
	}
	if cfg.PollSeconds < minPollSeconds || cfg.PollSeconds > maxPollSeconds {
		return config{PollSeconds: defaultPollSeconds}, errConfig
	}
	var list []string
	seen := map[string]bool{}
	for _, a := range cfg.Announcements {
		t, ok := cleanSpeech(a)
		if !ok || len([]rune(t)) > maxAnnouncementLen || seen[t] || len(list) >= maxAnnouncements {
			continue
		}
		seen[t] = true
		list = append(list, t)
	}
	cfg.Announcements = list
	return cfg, nil
}

func (c config) options() []string {
	return append([]string(nil), c.Announcements...)
}
