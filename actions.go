package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/mail"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

const (
	maxPending   = 5
	maxPassword  = 256
	maxDevices   = 100
	actionBudget = 8 * time.Second // the core waits 10 s for an answer
)

func errArgs(msg string) error { return pluginsdk.Errorf("invalid_args", "%s", msg) }

func decodeStrict(payload json.RawMessage, v any) error {
	if len(bytes.TrimSpace(payload)) == 0 {
		return errArgs("payload must be a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if dec.Decode(v) != nil {
		return errArgs("payload is not valid for this action")
	}
	return nil
}

// Action implements the actions of the UI pages (all admin-only, see
// plugin.yaml): status, list, remove, login_start, login_otp, devices, add,
// speak, refresh.
func (h *handler) Action(ctx context.Context, action string, payload json.RawMessage) (json.RawMessage, error) {
	var (
		res any
		err error
	)
	switch action {
	case "status":
		res = h.actionStatus()
	case "list":
		res = h.actionList()
	case "remove":
		res, err = h.actionRemove(payload)
	case "login_start":
		res, err = h.actionLoginStart(ctx, payload)
	case "login_otp":
		res, err = h.actionLoginOTP(ctx, payload)
	case "devices":
		res, err = h.actionDevices(ctx, payload)
	case "add":
		res, err = h.actionAdd(payload)
	case "speak":
		res, err = h.actionSpeak(ctx, payload)
	case "refresh":
		res = h.actionRefresh()
	default:
		return nil, pluginsdk.Errorf("unknown_action", "unknown action %q", action)
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(res)
}

type deviceView struct {
	Serial string `json:"serial"`
	Name   string `json:"name"`
	Type   string `json:"type"`
	Online *bool  `json:"online"` // null: not known yet
	Added  bool   `json:"added,omitempty"`
}

type accountView struct {
	ID      string       `json:"id"`
	Email   string       `json:"email"`
	Country string       `json:"country"`
	Health  string       `json:"health"` // "", ok, login_required, cloud_unreachable
	Devices []deviceView `json:"devices"`
}

func (h *handler) actionStatus() any {
	list := h.accountViews()
	n := 0
	for _, a := range list {
		n += len(a.Devices)
	}
	return map[string]any{"accounts": len(list), "devices": n}
}

func (h *handler) accountViews() []accountView {
	h.mu.Lock()
	accts := make([]*account, 0, len(h.accounts))
	for _, a := range h.accounts {
		accts = append(accts, a)
	}
	h.mu.Unlock()
	out := make([]accountView, 0, len(accts))
	for _, a := range accts {
		a.mu.Lock()
		v := accountView{ID: a.st.ID, Email: a.st.Email, Country: a.st.Country, Health: a.health, Devices: []deviceView{}}
		for _, ds := range a.devs {
			d := deviceView{Serial: ds.info.Serial, Name: ds.info.Name, Type: ds.info.Type}
			if ds.seen {
				on := ds.online
				d.Online = &on
			}
			v.Devices = append(v.Devices, d)
		}
		a.mu.Unlock()
		sort.SliceStable(v.Devices, func(i, j int) bool {
			x, y := strings.ToLower(v.Devices[i].Name), strings.ToLower(v.Devices[j].Name)
			if x != y {
				return x < y
			}
			return v.Devices[i].Serial < v.Devices[j].Serial
		})
		out = append(out, v)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Email != out[j].Email {
			return out[i].Email < out[j].Email
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (h *handler) actionList() any { return map[string]any{"accounts": h.accountViews()} }

func (h *handler) actionRefresh() any {
	h.mu.Lock()
	for _, a := range h.accounts {
		a.kickPoll()
	}
	h.mu.Unlock()
	return map[string]any{"ok": true}
}

// --- remove --------------------------------------------------------------------

func (h *handler) actionRemove(payload json.RawMessage) (any, error) {
	var in struct {
		Account string `json:"account"`
		Serial  string `json:"serial"`
	}
	if err := decodeStrict(payload, &in); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	a := h.accounts[in.Account]
	if a == nil {
		return nil, pluginsdk.Errorf("not_found", "unknown account")
	}
	var gone []string
	a.mu.Lock()
	if in.Serial == "" {
		for s := range a.devs {
			gone = append(gone, s)
		}
		a.devs = map[string]*devState{}
		a.st.Devices = nil
	} else {
		if _, ok := a.devs[in.Serial]; !ok {
			a.mu.Unlock()
			return nil, pluginsdk.Errorf("not_found", "unknown device")
		}
		delete(a.devs, in.Serial)
		gone = append(gone, in.Serial)
		kept := a.st.Devices[:0:0]
		for _, d := range a.st.Devices {
			if d.Serial != in.Serial {
				kept = append(kept, d)
			}
		}
		a.st.Devices = kept
	}
	empty := len(a.devs) == 0
	a.mu.Unlock()
	if empty { // an account without devices has no use: forget its token
		a.stop()
		delete(h.accounts, in.Account)
	}
	if err := h.saveLocked(); err != nil {
		return nil, pluginsdk.Errorf("store_failed", "saving failed")
	}
	for _, s := range gone {
		_ = h.out.RemoveDevice(s)
	}
	return map[string]any{"removed": len(gone)}, nil
}

// --- login -----------------------------------------------------------------------

var emailRE = regexp.MustCompile(`^[^\s@]+@[^\s@]+$`)

func (h *handler) newSession(reg region) (*loginSession, error) {
	return newLoginSession(reg, h.endpoints(reg), h.allowHost)
}

func (h *handler) prunePendingLocked() {
	for id, p := range h.pending {
		if time.Since(p.sess.created) > pendingTTL {
			delete(h.pending, id)
		}
	}
}

func loginErr(err error) error {
	var le *loginError
	if errors.As(err, &le) {
		return pluginsdk.Errorf(le.Code, "sign-in failed")
	}
	return pluginsdk.Errorf(codeCloud, "Amazon not reachable")
}

func (h *handler) actionLoginStart(ctx context.Context, payload json.RawMessage) (any, error) {
	var in struct {
		Country  string `json:"country"`
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := decodeStrict(payload, &in); err != nil {
		return nil, err
	}
	reg, ok := regionFor(in.Country)
	email := strings.TrimSpace(in.Email)
	if !ok {
		return nil, errArgs("unknown country")
	}
	if _, err := mail.ParseAddress(email); err != nil || !emailRE.MatchString(email) || len(email) > 254 {
		return nil, errArgs("email address is not valid")
	}
	if in.Password == "" || len(in.Password) > maxPassword {
		return nil, errArgs("password is missing")
	}
	sess, err := h.newSession(reg)
	if err != nil {
		return nil, pluginsdk.Errorf(codeLoginFailed, "sign-in failed")
	}
	h.mu.Lock()
	h.prunePendingLocked()
	if len(h.pending) >= maxPending {
		h.mu.Unlock()
		return nil, pluginsdk.Errorf("too_many", "too many sign-ins in progress")
	}
	h.mu.Unlock()
	cctx, cancel := context.WithTimeout(ctx, actionBudget)
	defer cancel()
	res, err := sess.start(cctx, email, in.Password)
	in.Password = ""
	if err != nil {
		return nil, loginErr(err)
	}
	return h.finishLogin(cctx, &pendingLogin{sess: sess, email: email, country: reg.Country}, res)
}

func (h *handler) actionLoginOTP(ctx context.Context, payload json.RawMessage) (any, error) {
	var in struct {
		Session string `json:"session"`
		Code    string `json:"code"`
	}
	if err := decodeStrict(payload, &in); err != nil {
		return nil, err
	}
	code := strings.NewReplacer(" ", "", "-", "").Replace(in.Code)
	if !regexp.MustCompile(`^\d{4,8}$`).MatchString(code) {
		return nil, pluginsdk.Errorf(codeBadOTP, "code must be digits")
	}
	h.mu.Lock()
	h.prunePendingLocked()
	p := h.pending[in.Session]
	h.mu.Unlock()
	if p == nil || p.done {
		return nil, pluginsdk.Errorf(codeExpired, "sign-in expired")
	}
	cctx, cancel := context.WithTimeout(ctx, actionBudget)
	defer cancel()
	res, err := p.sess.otp(cctx, code)
	if err != nil {
		var le *loginError
		if !errors.As(err, &le) || le.Code != codeBadOTP {
			h.mu.Lock()
			delete(h.pending, in.Session)
			h.mu.Unlock()
		}
		return nil, loginErr(err)
	}
	return h.finishLogin(cctx, p, res)
}

// finishLogin answers a login step: waiting for the code, or signed in with
// the list of devices.
func (h *handler) finishLogin(ctx context.Context, p *pendingLogin, res loginResult) (any, error) {
	if !res.Done {
		h.mu.Lock()
		h.pending[p.sess.id] = p
		h.mu.Unlock()
		return map[string]any{"status": "otp_required", "session": p.sess.id}, nil
	}
	reg, _ := regionFor(p.country)
	api := newAlexaAPI(reg, h.endpoints(reg), res.Serial, res.Refresh)
	devs, err := api.listDevices(ctx)
	if err != nil {
		h.mu.Lock()
		delete(h.pending, p.sess.id)
		h.mu.Unlock()
		return nil, loginErr(err)
	}
	sortedByName(devs)
	p.done, p.refresh, p.serial, p.devices = true, res.Refresh, res.Serial, devs
	h.mu.Lock()
	h.pending[p.sess.id] = p
	h.mu.Unlock()
	return map[string]any{"status": "done", "session": p.sess.id, "devices": h.viewsOf(devs, "")}, nil
}

// viewsOf marks the devices already added (to the given account, or to any).
func (h *handler) viewsOf(devs []echoDevice, accountID string) []deviceView {
	h.mu.Lock()
	added := map[string]bool{}
	for id, a := range h.accounts {
		if accountID != "" && id != accountID {
			continue
		}
		a.mu.Lock()
		for s := range a.devs {
			added[s] = true
		}
		a.mu.Unlock()
	}
	h.mu.Unlock()
	out := make([]deviceView, 0, len(devs))
	for _, d := range devs {
		on := d.Online
		out = append(out, deviceView{Serial: d.Serial, Name: d.Name, Type: d.Type, Online: &on, Added: added[d.Serial]})
	}
	return out
}

// actionDevices lists the devices of an account that is already signed in.
func (h *handler) actionDevices(ctx context.Context, payload json.RawMessage) (any, error) {
	var in struct {
		Account string `json:"account"`
	}
	if err := decodeStrict(payload, &in); err != nil {
		return nil, err
	}
	h.mu.Lock()
	a := h.accounts[in.Account]
	h.mu.Unlock()
	if a == nil {
		return nil, pluginsdk.Errorf("not_found", "unknown account")
	}
	cctx, cancel := context.WithTimeout(ctx, actionBudget)
	defer cancel()
	devs, err := a.api.listDevices(cctx)
	if err != nil {
		return nil, loginErr(loginFromAPI(err))
	}
	sortedByName(devs)
	sess := &loginSession{id: randHex(12), created: time.Now()}
	h.mu.Lock()
	h.prunePendingLocked()
	h.pending[sess.id] = &pendingLogin{sess: sess, done: true, existing: in.Account, devices: devs}
	h.mu.Unlock()
	return map[string]any{"session": sess.id, "devices": h.viewsOf(devs, in.Account)}, nil
}

func loginFromAPI(err error) error {
	if errors.Is(err, errLoginRequired) {
		return &loginError{codeExpired}
	}
	return &loginError{codeCloud}
}

// --- add ----------------------------------------------------------------------------

func (h *handler) actionAdd(payload json.RawMessage) (any, error) {
	var in struct {
		Session string   `json:"session"`
		Serials []string `json:"serials"`
	}
	if err := decodeStrict(payload, &in); err != nil {
		return nil, err
	}
	if len(in.Serials) == 0 || len(in.Serials) > maxDevices || in.Session == "" {
		return nil, errArgs("choose devices of a sign-in")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.prunePendingLocked()
	p := h.pending[in.Session]
	if p == nil || !p.done {
		return nil, pluginsdk.Errorf(codeExpired, "sign-in expired")
	}
	var acct *account
	if p.existing != "" {
		if acct = h.accounts[p.existing]; acct == nil {
			return nil, pluginsdk.Errorf("not_found", "unknown account")
		}
	} else {
		// The same Amazon account signing in again replaces the registration.
		for _, a := range h.accounts {
			if a.st.Email == p.email && a.st.Country == p.country {
				acct = a
			}
		}
		if acct == nil {
			acct = h.startAccountLocked(storedAccount{ID: randHex(4), Email: p.email, Country: p.country,
				DeviceSerial: p.serial, RefreshToken: p.refresh})
		} else {
			acct.mu.Lock()
			acct.st.DeviceSerial, acct.st.RefreshToken = p.serial, p.refresh
			acct.mu.Unlock()
			acct.api.setRegistration(p.serial, p.refresh)
		}
	}
	byS := map[string]echoDevice{}
	for _, d := range p.devices {
		byS[d.Serial] = d
	}
	added := 0
	acct.mu.Lock()
	for _, s := range in.Serials {
		d, ok := byS[s]
		if !ok {
			continue
		}
		if _, dup := acct.devs[s]; dup {
			continue
		}
		acct.devs[s] = &devState{info: d, seen: true, online: d.Online}
		acct.st.Devices = append(acct.st.Devices, storedDevice{Serial: s, Name: d.Name, Type: d.Type})
		added++
	}
	acct.mu.Unlock()
	if added == 0 {
		if p.existing == "" && len(acct.devs) == 0 { // a new account that got nothing
			acct.stop()
			delete(h.accounts, acct.st.ID)
		}
		return nil, pluginsdk.Errorf("nothing_added", "none of the devices could be added")
	}
	if err := h.saveLocked(); err != nil {
		return nil, pluginsdk.Errorf("store_failed", "saving failed")
	}
	delete(h.pending, in.Session)
	acct.kickPoll()
	return map[string]any{"added": added, "account": acct.st.ID}, nil
}

// --- speak -----------------------------------------------------------------------------

func (h *handler) actionSpeak(ctx context.Context, payload json.RawMessage) (any, error) {
	var in struct {
		Serial   string `json:"serial"`
		Text     string `json:"text"`
		Announce *bool  `json:"announce"`
	}
	if err := decodeStrict(payload, &in); err != nil {
		return nil, err
	}
	a, info, ds := h.accountOf(in.Serial)
	if a == nil {
		return nil, pluginsdk.Errorf("not_found", "unknown device")
	}
	a.mu.Lock()
	ready := ds.seen && ds.online
	a.mu.Unlock()
	if !ready || a.currentHealth() != healthOK {
		return nil, pluginsdk.ErrUnavailable
	}
	h.mu.Lock()
	announce := h.cfg.AsAnnouncement
	h.mu.Unlock()
	if in.Announce != nil {
		announce = *in.Announce
	}
	cctx, cancel := context.WithTimeout(ctx, actionBudget)
	defer cancel()
	if err := a.api.speak(cctx, info, in.Text, announce); err != nil {
		if errors.Is(err, errBadText) {
			return nil, pluginsdk.Errorf("bad_text", "text must be 1 to 250 characters")
		}
		return nil, h.commandError(a, err)
	}
	return map[string]any{"ok": true}, nil
}
