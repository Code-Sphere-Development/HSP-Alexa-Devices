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
	maxAnnounceLen     = maxSpeakRunes // max_length of the announce text capability (same limit as the speak action)
)

// config is the plugin configuration (all fields optional).
type config struct {
	PollSeconds    int  `json:"poll_seconds"`
	AsAnnouncement bool `json:"as_announcement"` // speak with the announcement chime instead of plain speech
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
	return cfg, nil
}
