package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// storeFile holds the signed-in accounts and the devices added from them, in
// the plugin's data directory. It contains the long-lived refresh tokens, so
// it is written atomically with mode 0600. Passwords are never stored.
const storeFile = "accounts.json"

type storedDevice struct {
	Serial string `json:"serial"`
	Name   string `json:"name"` // name at the time of adding, shown while Amazon is unreachable
	Type   string `json:"type,omitempty"`
}

type storedAccount struct {
	ID           string         `json:"id"`
	Email        string         `json:"email"` // label only
	Country      string         `json:"country"`
	DeviceSerial string         `json:"device_serial"` // serial of the registration made by this plugin
	RefreshToken string         `json:"refresh_token"`
	Devices      []storedDevice `json:"devices"`
}

type storedList struct {
	Accounts []storedAccount `json:"accounts"`
}

// store persists the accounts. A zero dir means no storage.
type store struct{ dir string }

func (s store) path() string { return filepath.Join(s.dir, storeFile) }

// load reads the accounts, sorted by email then ID. A missing file is an
// empty list; records that are unusable are skipped and reported in skipped
// (without values).
func (s store) load() (accts []storedAccount, skipped []string, err error) {
	if s.dir == "" {
		return nil, nil, nil
	}
	raw, err := os.ReadFile(s.path())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var l storedList
	if err := json.Unmarshal(raw, &l); err != nil {
		return nil, nil, fmt.Errorf("%s is not valid JSON: %w", storeFile, err)
	}
	seen := map[string]bool{}
	for i, a := range l.Accounts {
		_, regionOK := regionFor(a.Country)
		if a.ID == "" || seen[a.ID] || a.RefreshToken == "" || a.DeviceSerial == "" || !regionOK {
			skipped = append(skipped, fmt.Sprintf("#%d: incomplete or repeated account", i+1))
			continue
		}
		seen[a.ID] = true
		accts = append(accts, a)
	}
	sortAccounts(accts)
	return accts, skipped, nil
}

func sortAccounts(a []storedAccount) {
	sort.SliceStable(a, func(i, j int) bool {
		if a[i].Email != a[j].Email {
			return a[i].Email < a[j].Email
		}
		return a[i].ID < a[j].ID
	})
}

// save writes the list atomically (temporary file in the same directory,
// synced, then renamed) with mode 0600.
func (s store) save(accts []storedAccount) error {
	if s.dir == "" {
		return errors.New("no data directory")
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	if accts == nil {
		accts = []storedAccount{}
	}
	raw, err := json.MarshalIndent(storedList{Accounts: accts}, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, storeFile+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path())
}
