package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"watchtower/internal/secretstore"
)

// legacyFile is the path of a sign-in file from before there were accounts:
// one per service, moved into the first account's sign-in by the
// ensureLegacy steps and never written again.
type legacyFile string

// Exists reports whether the file is there.
func (f legacyFile) Exists() (bool, error) {
	_, err := os.Lstat(string(f))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// Delete removes the file; nil when there is none.
func (f legacyFile) Delete() error {
	if err := os.Remove(string(f)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// DeleteIfMoved deletes the file when item already holds its grant: a move
// that was stopped after the save left it, and it would sign the account in
// again after a removal. A file with another grant stays, and so does one
// that cannot be compared now (the error says why).
func (f legacyFile) DeleteIfMoved(item secretstore.Item) (deleted bool, err error) {
	old, err := os.ReadFile(string(f))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	saved, err := item.Load()
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil || !sameGrant(old, saved) {
		return false, err
	}
	return true, f.Delete()
}

// sameGrant reports whether two saved OAuth tokens are of one grant: equal,
// or with the same refresh token (a refresh renews only the access token).
func sameGrant(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	var ta, tb struct {
		RefreshToken string `json:"refresh_token"`
	}
	if json.Unmarshal(a, &ta) != nil || json.Unmarshal(b, &tb) != nil {
		return false
	}
	return ta.RefreshToken != "" && ta.RefreshToken == tb.RefreshToken
}

// legacyImport is what an ensureLegacy step returned: the account the old
// single-account sign-in belongs to, and why it could not be moved there.
type legacyImport struct {
	accountID int64
	err       error
}

// unavailable is the reason account id has no saved sign-in although it is
// signed in: the store could not take the old one (locked key, busy or full
// database). The wiring then leaves the account's row as it is. Nil for
// every other account and failure.
func (l legacyImport) unavailable(id int64) error {
	if l.accountID != id || !errors.Is(l.err, secretstore.ErrUnavailable) {
		return nil
	}
	return l.err
}

// unavailableSignIns is, by account id, why a sign-in could not be read now
// (secretstore.ErrUnavailable).
type unavailableSignIns map[int64]error

// first is the error of the oldest account in u, nil when u is empty.
func (u unavailableSignIns) first() error {
	var first int64
	for id := range u {
		if first == 0 || id < first {
			first = id
		}
	}
	if first == 0 {
		return nil
	}
	return u.of(first)
}

// of is account id's error, nil when it has none.
func (u unavailableSignIns) of(id int64) error {
	if u[id] == nil {
		return nil
	}
	return fmt.Errorf("slack account %d cannot sync now: %w", id, u[id])
}
