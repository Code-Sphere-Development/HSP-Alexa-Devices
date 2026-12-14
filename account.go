package main

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

// sink is the part of pluginsdk.Client the plugin uses.
type sink interface {
	UpsertDevice(pluginsdk.Device) error
	RemoveDevice(string) error
	StateWithReason(extCapID string, avail pluginsdk.Availability, reason string, reported any) error
	Logf(level, format string, args ...any)
}

// Health of an account's connection.
const (
	healthUnknown = ""
	healthOK      = "ok"
	healthLogin   = "login_required"
	healthCloud   = "cloud_unreachable"
)

// devState is what the plugin knows about one added device.
type devState struct {
	info   echoDevice
	seen   bool // listed by Amazon at least once
	online bool
	dnd    bool
	volume int
	temp   *float64
	feat   features
	sig    string // signature of the last reported device
}

// account is one signed-in Amazon account and the devices added from it.
type account struct {
	h      *handler
	api    *alexaAPI
	stop   context.CancelFunc
	kick   chan struct{}
	pollMu sync.Mutex // one poll at a time

	mu     sync.Mutex
	st     storedAccount
	health string
	devs   map[string]*devState
}

func newAccount(h *handler, st storedAccount, api *alexaAPI) *account {
	a := &account{h: h, st: st, api: api, kick: make(chan struct{}, 1), devs: map[string]*devState{}, stop: func() {}}
	for _, d := range st.Devices {
		a.devs[d.Serial] = &devState{info: echoDevice{Serial: d.Serial, Name: d.Name, Type: d.Type}}
	}
	return a
}

func (a *account) run(ctx context.Context, every time.Duration) {
	a.pollNow(ctx)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-a.kick:
		}
		a.pollNow(ctx)
	}
}

func (a *account) kickPoll() {
	select {
	case a.kick <- struct{}{}:
	default:
	}
}

func (a *account) pollNow(ctx context.Context) {
	a.pollMu.Lock()
	defer a.pollMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	a.poll(ctx)
}

func (a *account) setHealth(h string) (changed bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	changed = a.health != h
	a.health = h
	return changed
}

func (a *account) currentHealth() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.health
}

// poll reads the account once and reports devices and states.
func (a *account) poll(ctx context.Context) {
	out, locale, _ := a.h.sinkAndConfig()
	if out == nil {
		return
	}
	list, err := a.api.listDevices(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		h, reason, msg := healthCloud, text(locale, "cloud_unreachable"), "Amazon is not reachable"
		if errors.Is(err, errLoginRequired) {
			h, reason, msg = healthLogin, text(locale, "login_required"), "the Amazon login is no longer valid, sign in again"
		}
		if a.setHealth(h) { // one warning per change of state
			out.Logf("warn", "Alexa account: %s", msg)
		}
		a.markAll(out, reason)
		return
	}
	if a.setHealth(healthOK) {
		out.Logf("info", "Alexa account connected")
	}
	dnd, derr := a.api.dndStates(ctx)
	vols, verr := a.api.volumes(ctx)
	temps, terr := a.api.temperatures(ctx, list)
	_, _, _ = derr, verr, terr // a failed side request keeps the last values

	live := map[string]echoDevice{}
	for _, d := range list {
		live[d.Serial] = d
	}
	a.mu.Lock()
	serials := make([]string, 0, len(a.devs))
	for s := range a.devs {
		serials = append(serials, s)
	}
	a.mu.Unlock()
	for _, serial := range serials {
		a.mu.Lock()
		ds := a.devs[serial]
		a.mu.Unlock()
		if ds == nil {
			continue
		}
		e, ok := live[serial]
		a.mu.Lock()
		if ok {
			ds.info, ds.seen, ds.online = e, true, e.Online
			if e.Software != "" {
				ds.feat.Firmware = true
			}
			if derr == nil {
				if v, has := dnd[serial]; has {
					ds.dnd = v
				}
			}
			if verr == nil {
				if v, has := vols[serial]; has {
					ds.volume, ds.feat.Volume = v, true
				}
			}
			if terr == nil {
				if v, has := temps[serial]; has {
					ds.temp, ds.feat.Temp = &v, true
				}
			}
		} else {
			ds.online = false
		}
		a.mu.Unlock()
		a.report(out, locale, ds, ok)
	}
}

// report sends the device (when it changed) and the states of its capabilities.
func (a *account) report(out sink, locale string, ds *devState, listed bool) {
	a.mu.Lock()
	info, online, dnd, vol, temp, feat, seen := ds.info, ds.online, ds.dnd, ds.volume, ds.temp, ds.feat, ds.seen
	a.mu.Unlock()
	dev := buildDevice(locale, info, feat)
	if sig := signature(dev); sig != ds.sig {
		if err := out.UpsertDevice(dev); err != nil {
			out.Logf("warn", "Alexa device report failed: %v", err)
			return
		}
		a.mu.Lock()
		ds.sig = sig
		a.mu.Unlock()
	}
	st := func(key string, avail pluginsdk.Availability, reason string, v any) {
		_ = out.StateWithReason(capID(info.Serial, key), avail, reason, v)
	}
	if !listed || !seen {
		st(keyOnline, pluginsdk.Unavailable, pluginsdk.ReasonNoResponse, nil)
		a.unavailableExceptOnline(st, feat, pluginsdk.ReasonNoResponse)
		return
	}
	st(keyOnline, pluginsdk.Available, "", map[string]any{"on": online})
	if !online {
		a.unavailableExceptOnline(st, feat, pluginsdk.ReasonNoResponse)
		return
	}
	st(keyDND, pluginsdk.Available, "", map[string]any{"on": dnd})
	st(keyAnnounce, pluginsdk.Available, "", nil)
	st(keyBeep, pluginsdk.Available, "", nil)
	if feat.Volume {
		st(keyVolume, pluginsdk.Available, "", map[string]any{"value": vol})
	}
	if feat.Firmware {
		st(keyFirmware, pluginsdk.Available, "", map[string]any{"value": info.Software})
	}
	if feat.Temp {
		if temp != nil {
			st(keyTemp, pluginsdk.Available, "", map[string]any{"value": *temp})
		} else {
			st(keyTemp, pluginsdk.Unavailable, pluginsdk.ReasonNoResponse, nil)
		}
	}
}

func (a *account) unavailableExceptOnline(st func(string, pluginsdk.Availability, string, any), f features, reason string) {
	keys := []string{keyDND, keyAnnounce, keyBeep}
	if f.Volume {
		keys = append(keys, keyVolume)
	}
	if f.Temp {
		keys = append(keys, keyTemp)
	}
	if f.Firmware {
		keys = append(keys, keyFirmware)
	}
	for _, k := range keys {
		st(k, pluginsdk.Unavailable, reason, nil)
	}
}

// markAll makes every capability of the account unavailable with a reason
// (device descriptions are reported first so they exist in the core).
func (a *account) markAll(out sink, reason string) {
	_, locale, _ := a.h.sinkAndConfig()
	a.mu.Lock()
	list := make([]*devState, 0, len(a.devs))
	for _, ds := range a.devs {
		list = append(list, ds)
	}
	a.mu.Unlock()
	for _, ds := range list {
		a.mu.Lock()
		info, feat := ds.info, ds.feat
		a.mu.Unlock()
		dev := buildDevice(locale, info, feat)
		if sig := signature(dev); sig != ds.sig {
			if out.UpsertDevice(dev) != nil {
				continue
			}
			a.mu.Lock()
			ds.sig = sig
			a.mu.Unlock()
		}
		for _, c := range dev.Capabilities {
			_ = out.StateWithReason(c.ExternalID, pluginsdk.Unavailable, reason, nil)
		}
	}
}

// device returns the device state and its current description, or false.
func (a *account) device(serial string) (echoDevice, *devState, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	ds, ok := a.devs[serial]
	if !ok {
		return echoDevice{}, nil, false
	}
	return ds.info, ds, true
}
