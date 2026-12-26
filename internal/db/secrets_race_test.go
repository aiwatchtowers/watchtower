package db

import (
	"context"
	"errors"
	"testing"
	"time"

	"watchtower/internal/dbkey"
	"watchtower/internal/secretstore"
)

const secretSample3 = `{"access_token":"acme-3"}`

func wantUnavailable(t *testing.T, i secretstore.Item) {
	t.Helper()
	if got, err := i.Load(); !errors.Is(err, secretstore.ErrUnavailable) || got != nil {
		t.Fatalf("Load = %q, %v; want ErrUnavailable", got, err)
	}
}

// setRowTime makes every row be from that time.
func setRowTime(t *testing.T, f *moveFixture, at time.Time) {
	t.Helper()
	if _, err := f.db.Exec(`UPDATE account_secrets SET updated_at = ?`, at.UTC().Format(secretTimeLayout)); err != nil {
		t.Fatal(err)
	}
}

// An older Watchtower refreshes without the lock: what it writes during the
// move is newer than what the move saves.
func TestMoveFileRewrittenDuringTheMove(t *testing.T) {
	f := newMoveFixture(t)
	writeOldFile(t, f.item, secretSample, hourAgo())
	f.hook.put = func(dir string, k secretstore.Kind, id int64, value []byte, at time.Time) (bool, error) {
		f.hook.put = nil
		writeOldFile(t, f.item, secretSample2, time.Now().Add(-time.Second))
		return f.hook.Backend.Put(dir, k, id, value, at)
	}
	if _, err := f.item.Load(); err != nil {
		t.Fatal(err)
	}
	wantLoad(t, f.item, secretSample2)
	wantOldFile(t, f.item, "")
	f.wantRow(t, secretSample2)
}

// As above, during the save that proves the store is writable.
func TestCheckWritableKeepsAFileWrittenMeanwhile(t *testing.T) {
	f := newMoveFixture(t)
	writeOldFile(t, f.item, secretSample, hourAgo())
	wantLoad(t, f.item, secretSample)
	f.hook.put = func(dir string, k secretstore.Kind, id int64, value []byte, at time.Time) (bool, error) {
		f.hook.put = nil
		writeOldFile(t, f.item, secretSample2, time.Now().Add(-time.Second))
		return f.hook.Backend.Put(dir, k, id, value, at)
	}
	if err := f.item.CheckWritable(); err != nil {
		t.Fatal(err)
	}
	wantLoad(t, f.item, secretSample2)
}

// The row that no longer opens is replaced, a sign-in saved since is not.
func TestMoveKeepsASignInSavedOverALostRow(t *testing.T) {
	f := newMoveFixture(t)
	writeOldFile(t, f.item, secretSample, hourAgo())
	mustPut(t, f.hook, f.item.Dir, f.item.Kind, f.item.AccountID, secretSample2)
	if _, err := f.db.Exec(`UPDATE account_secrets SET sealed = x'01'`); err != nil {
		t.Fatal(err)
	}
	setRowTime(t, f, time.Now().Add(-time.Minute))
	f.hook.get = func(dir string, k secretstore.Kind, id int64) ([]byte, time.Time, error) {
		f.hook.get = nil
		value, at, err := f.hook.Backend.Get(dir, k, id)
		if !errors.Is(err, secretstore.ErrSignInAgain) {
			t.Fatalf("Get = %v, want ErrSignInAgain", err)
		}
		mustPut(t, f.hook.Backend, dir, k, id, secretSample3)
		return value, at, err
	}
	wantLoad(t, f.item, secretSample3)
	wantOldFile(t, f.item, "")
	f.wantRow(t, secretSample3)
}

// With the lock taken nothing moves, and an older file is no substitute for a
// row that cannot be read now.
func TestLoadUnderOwnLockWithAnUnreadableRow(t *testing.T) {
	for _, tc := range []struct {
		name            string
		rowAt           time.Duration // from now; 0: no row
		corrupt, locked bool
		want            string // "" for ErrUnavailable
	}{
		{name: "no row, key locked", locked: true, want: secretSample},
		{name: "older row, key locked", rowAt: -2 * time.Hour, locked: true, want: secretSample},
		{name: "newer row, key locked", rowAt: -time.Minute, locked: true},
		{name: "newer row that does not open", rowAt: -time.Minute, corrupt: true, want: secretSample},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMoveFixture(t)
			if tc.rowAt != 0 {
				mustPut(t, f.hook, f.item.Dir, f.item.Kind, f.item.AccountID, secretSample2)
				setRowTime(t, f, time.Now().Add(tc.rowAt))
			}
			if tc.corrupt {
				if _, err := f.db.Exec(`UPDATE account_secrets SET sealed = x'01'`); err != nil {
					t.Fatal(err)
				}
			}
			writeOldFile(t, f.item, secretSample, hourAgo())
			unlock, err := f.item.Lock(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			if tc.locked {
				f.keys.existingErr, f.keys.forNewErr = dbkey.ErrLocked, dbkey.ErrLocked
			}
			if tc.want == "" {
				wantUnavailable(t, f.item)
			} else {
				wantLoad(t, f.item, tc.want)
			}
			wantOldFile(t, f.item, secretSample)
		})
	}
}
