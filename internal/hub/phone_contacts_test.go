package hub

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"watchtower/internal/hub/state"
)

// contactStore opens a sidecar in dir with phones A and B linked.
func contactStore(t *testing.T, dir string) *state.Store {
	t.Helper()
	st, err := state.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func linkContactPhones(t *testing.T, st *state.Store, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if err := st.WithTx(context.Background(), func(tx *sql.Tx) error {
			return state.LinkDevice(tx, state.Device{ID: id, Name: "p", Scope: "private", LinkedAt: time.Unix(1, 0)})
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func wantContact(t *testing.T, st *state.Store, id string, want time.Time) {
	t.Helper()
	d, ok, err := st.Device(id)
	if err != nil || !ok {
		t.Fatalf("Device(%s): ok %v, %v", id, ok, err)
	}
	if !d.LastContactAt.Equal(want) {
		t.Fatalf("%s LastContactAt = %v, want %v", id, d.LastContactAt, want)
	}
}

func wantMetaContact(t *testing.T, st *state.Store, want time.Time) {
	t.Helper()
	v, ok, err := st.Meta(metaPhoneContactAt)
	if err != nil || !ok || v != want.UTC().Format(time.RFC3339) {
		t.Fatalf("hub_meta contact = %q (ok %v, %v), want %s", v, ok, err, want.UTC().Format(time.RFC3339))
	}
}

// TestSavePhoneContactPerDevice: each phone's own last contact lands on its
// row and hub_meta keeps the newest of them; a cycle with nothing new writes
// nothing, so a closed store then logs no failure (#2865).
func TestSavePhoneContactPerDevice(t *testing.T) {
	logs := captureLog(t)
	st := contactStore(t, filepath.Join(t.TempDir(), "hub"))
	linkContactPhones(t, st, "A", "B")
	h := &hubRuntime{st: st}
	t1 := time.Unix(1_800_000_000, 0).UTC()
	t2 := t1.Add(time.Minute)
	h.noteContact("a", t1)
	h.noteContact("B", t2)
	h.savePhoneContact()
	wantContact(t, st, "A", t1)
	wantContact(t, st, "B", t2)
	wantMetaContact(t, st, t2)

	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	h.savePhoneContact()
	if strings.Contains(logs(), "storing the last phone contact failed") {
		t.Fatalf("a cycle with no new contact wrote: %q", logs())
	}
}

// TestSavePhoneContactRetriesAfterFailure: a failed save keeps what it could
// not store, and the next cycle on a working store writes it.
func TestSavePhoneContactRetriesAfterFailure(t *testing.T) {
	logs := captureLog(t)
	dir := filepath.Join(t.TempDir(), "hub")
	st := contactStore(t, dir)
	linkContactPhones(t, st, "A", "B")
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	h := &hubRuntime{st: st}
	t1 := time.Unix(1_800_000_000, 0).UTC()
	t2 := t1.Add(time.Minute)
	h.noteContact("A", t1)
	h.noteContact("B", t2)
	h.savePhoneContact()
	if !strings.Contains(logs(), "storing the last phone contact failed") {
		t.Fatalf("the failed save was not logged: %q", logs())
	}
	h.mu.Lock()
	stored, saved := h.storedContact, len(h.savedContacts)
	h.mu.Unlock()
	if !stored.IsZero() || saved != 0 {
		t.Fatalf("a failed save moved the saved times: stored %v, %d devices", stored, saved)
	}

	h.st = contactStore(t, dir)
	h.savePhoneContact()
	wantContact(t, h.st, "A", t1)
	wantContact(t, h.st, "B", t2)
	wantMetaContact(t, h.st, t2)
}
