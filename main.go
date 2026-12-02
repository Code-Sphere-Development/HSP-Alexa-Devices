// Command plugin-alexadevices brings the Echo and other Alexa devices of an
// Amazon account into HomeSphere: online state, do-not-disturb, volume,
// announcements and a chime. It is unofficial: it uses the same web API as the
// Alexa app, which Amazon does not document and may change at any time.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

const pendingTTL = 15 * time.Minute

// pendingLogin is a sign-in that is not stored yet: either waiting for the
// one-time code, or signed in and waiting for the choice of devices.
type pendingLogin struct {
	sess    *loginSession
	email   string
	country string
	// Set when signed in:
	done     bool
	existing string // ID of the account whose devices are listed (no new login)
	refresh  string
	serial   string
	devices  []echoDevice
}

type handler struct {
	mu       sync.Mutex
	out      sink
	ctx      context.Context
	locale   string
	cfg      config
	dataDir  string
	accounts map[string]*account
	pending  map[string]*pendingLogin

	// Seams (zero values select the real ones).
	endpointsFor func(region) endpoints
	allowHost    func(string) bool
	pollEvery    time.Duration
	manual       bool // no polling goroutines: tests call poll themselves
}

func main() { pluginsdk.Run("alexadevices", &handler{}) }

func (h *handler) Start(ctx context.Context, c *pluginsdk.Client, raw json.RawMessage) error {
	h.mu.Lock()
	h.locale = c.Locale()
	h.mu.Unlock()
	return h.start(ctx, c, raw)
}

// start returns at once: the first contact with Amazon happens in the
// background, so the plugin is Ready even while Amazon is unreachable.
func (h *handler) start(ctx context.Context, out sink, raw json.RawMessage) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.out, h.ctx = out, ctx
	if h.dataDir == "" {
		h.dataDir = os.Getenv(pluginsdk.EnvData)
	}
	h.accounts = map[string]*account{}
	h.pending = map[string]*pendingLogin{}
	cfg, err := parseConfig(raw)
	if err != nil {
		out.Logf("warn", "Alexa plugin configuration invalid, defaults are used")
	}
	h.cfg = cfg
	stored, skipped, err := store{h.dataDir}.load()
	if err != nil {
		out.Logf("warn", "the saved Alexa accounts cannot be read: %v", err)
	}
	for _, s := range skipped {
		out.Logf("warn", "saved Alexa account skipped: %s", s)
	}
	for _, s := range stored {
		h.startAccountLocked(s)
	}
	return nil
}

func (h *handler) endpoints(r region) endpoints {
	if h.endpointsFor != nil {
		return h.endpointsFor(r)
	}
	return r.endpoints()
}

func (h *handler) sinkAndConfig() (sink, string, config) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.out, h.locale, h.cfg
}

func (h *handler) every() time.Duration {
	if h.pollEvery > 0 {
		return h.pollEvery
	}
	return time.Duration(h.cfg.PollSeconds) * time.Second
}

// startAccountLocked creates and starts the account runner. h.mu is held.
func (h *handler) startAccountLocked(s storedAccount) *account {
	reg, _ := regionFor(s.Country)
	a := newAccount(h, s, newAlexaAPI(reg, h.endpoints(reg), s.DeviceSerial, s.RefreshToken))
	h.accounts[s.ID] = a
	if !h.manual {
		ctx, cancel := context.WithCancel(h.ctx)
		a.stop = cancel
		go a.run(ctx, h.every())
	}
	return a
}

// saveLocked persists all accounts. h.mu is held.
func (h *handler) saveLocked() error {
	list := make([]storedAccount, 0, len(h.accounts))
	for _, a := range h.accounts {
		a.mu.Lock()
		s := a.st
		s.Devices = append([]storedDevice(nil), s.Devices...)
		a.mu.Unlock()
		list = append(list, s)
	}
	sortAccounts(list)
	return store{h.dataDir}.save(list)
}

// ConfigChanged applies a new configuration.
func (h *handler) ConfigChanged(_ context.Context, raw json.RawMessage) error {
	cfg, err := parseConfig(raw)
	h.mu.Lock()
	defer h.mu.Unlock()
	old := h.cfg
	h.cfg = cfg
	for id, a := range h.accounts {
		a.mu.Lock()
		for _, ds := range a.devs {
			ds.sig = "" // texts or options may have changed: report again
		}
		st := a.st
		a.mu.Unlock()
		if old.PollSeconds != cfg.PollSeconds && !h.manual {
			a.stop()
			delete(h.accounts, id)
			na := h.startAccountLocked(st)
			na.copyFrom(a)
		} else {
			a.kickPoll()
		}
	}
	return err
}

// copyFrom takes over the device knowledge of a replaced runner.
func (a *account) copyFrom(old *account) {
	old.mu.Lock()
	defer old.mu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, v := range old.devs {
		c := *v
		c.sig = ""
		a.devs[k] = &c
	}
}

// accountOf finds the account that has a device added.
func (h *handler) accountOf(serial string) (*account, echoDevice, *devState) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ids := make([]string, 0, len(h.accounts))
	for id := range h.accounts {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if e, ds, ok := h.accounts[id].device(serial); ok {
			return h.accounts[id], e, ds
		}
	}
	return nil, echoDevice{}, nil
}

func (h *handler) Command(ctx context.Context, extCapID, name string, args map[string]any) error {
	serial, key, ok := splitCapID(extCapID)
	if !ok {
		return pluginsdk.Errorf("invalid_args", "unknown capability %q", extCapID)
	}
	a, info, ds := h.accountOf(serial)
	if a == nil {
		return pluginsdk.Errorf("invalid_args", "unknown capability %q", extCapID)
	}
	a.mu.Lock()
	seen, online, dnd := ds.seen, ds.online, ds.dnd
	a.mu.Unlock()
	if !seen || !online || a.currentHealth() != healthOK {
		return pluginsdk.ErrUnavailable
	}
	h.mu.Lock()
	asAnnouncement := h.cfg.AsAnnouncement
	h.mu.Unlock()
	out, _, _ := h.sinkAndConfig()
	var err error
	switch {
	case key == keyDND && (name == "turn_on" || name == "turn_off" || name == "toggle"):
		on := name == "turn_on" || (name == "toggle" && !dnd)
		if err = a.api.setDND(ctx, info, on); err == nil {
			a.mu.Lock()
			ds.dnd = on
			a.mu.Unlock()
			_ = out.StateWithReason(extCapID, pluginsdk.Available, "", map[string]any{"on": on})
		}
	case key == keyAnnounce && name == "select_option":
		s, _ := args["option"].(string)
		err = a.api.speak(ctx, info, s, asAnnouncement)
	case key == keyBeep && name == "press":
		err = a.api.chime(ctx, info)
	case key == keyVolume && name == "set_value":
		v, isNum := args["value"].(float64)
		if !isNum || v < 0 || v > 100 {
			return pluginsdk.Errorf("invalid_args", "value must be 0 to 100")
		}
		if err = a.api.setVolume(ctx, info, int(v+0.5)); err == nil {
			a.mu.Lock()
			ds.volume = int(v + 0.5)
			a.mu.Unlock()
			_ = out.StateWithReason(extCapID, pluginsdk.Available, "", map[string]any{"value": int(v + 0.5)})
		}
	default:
		return pluginsdk.Errorf("invalid_args", "unsupported command %q for %q", name, key)
	}
	return h.commandError(a, err)
}

// commandError maps an API error to the error reported to the core and
// schedules a refresh of the states.
func (h *handler) commandError(a *account, err error) error {
	if err == nil {
		a.kickPoll()
		return nil
	}
	switch {
	case errors.Is(err, errBadText):
		return pluginsdk.Errorf("invalid_args", "%v", err)
	case errors.Is(err, errLoginRequired):
		return pluginsdk.Errorf("login_required", "sign in to Amazon again")
	}
	return pluginsdk.ErrUnavailable
}

func (h *handler) Snapshot(context.Context, string) ([]byte, string, error) {
	return nil, "", pluginsdk.Errorf("unsupported", "the Alexa plugin has no snapshots")
}
