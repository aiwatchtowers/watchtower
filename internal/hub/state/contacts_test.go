package state

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func linkPlain(t *testing.T, s *Store, d Device) {
	t.Helper()
	if d.Name == "" {
		d.Name, d.Scope, d.LinkedAt = "p", "private", time.Unix(1, 0)
	}
	if err := s.WithTx(context.Background(), func(tx *sql.Tx) error { return LinkDevice(tx, d) }); err != nil {
		t.Fatal(err)
	}
}

func contactOf(t *testing.T, s *Store, id string) time.Time {
	t.Helper()
	d, ok, err := s.Device(id)
	if err != nil || !ok {
		t.Fatalf("Device(%s): ok %v, %v", id, ok, err)
	}
	return d.LastContactAt
}

func TestSavePhoneContactMatchesIdCaseInsensitively(t *testing.T) {
	s := openTest(t)
	linkPlain(t, s, Device{ID: "ABC-1"})
	at := time.Unix(1_800_000_000, 0).UTC()
	if err := s.SavePhoneContacts(time.Time{}, map[string]time.Time{"abc-1": at}); err != nil {
		t.Fatal(err)
	}
	if got := contactOf(t, s, "ABC-1"); !got.Equal(at) {
		t.Fatalf("LastContactAt = %v, want %v", got, at)
	}
	if _, ok, err := s.Meta(MetaPhoneContactAt); err != nil || ok {
		t.Fatalf("a zero hub-wide time writes no hub_meta (ok %v, %v)", ok, err)
	}
}

func TestSavePhoneContactsKeepsNewer(t *testing.T) {
	s := openTest(t)
	linkPlain(t, s, Device{ID: "ABC-1"})
	t1, t2 := time.Unix(1_800_000_000, 0).UTC(), time.Unix(1_800_000_600, 0).UTC()
	if err := s.SavePhoneContacts(time.Time{}, map[string]time.Time{"ABC-1": t2}); err != nil {
		t.Fatal(err)
	}
	if err := s.SavePhoneContacts(time.Time{}, map[string]time.Time{"ABC-1": t1}); err != nil {
		t.Fatal(err)
	}
	if got := contactOf(t, s, "ABC-1"); !got.Equal(t2) {
		t.Fatalf("LastContactAt = %v, want the newer %v", got, t2)
	}
}

func TestSavePhoneContactsSkipsUnlinkedDevice(t *testing.T) {
	s := openTest(t)
	linkPlain(t, s, Device{ID: "A"})
	at := time.Unix(1_800_000_000, 0).UTC()
	if err := s.SavePhoneContacts(time.Time{}, map[string]time.Time{"A": at, "B": at}); err != nil {
		t.Fatalf("an unlinked device is skipped, not an error: %v", err)
	}
	if got := contactOf(t, s, "A"); !got.Equal(at) {
		t.Fatalf("LastContactAt = %v, want %v", got, at)
	}
	if _, ok, err := s.Device("B"); err != nil || ok {
		t.Fatalf("no row for the unlinked device (ok %v, %v)", ok, err)
	}
}

func TestSavePhoneContactsOneTransaction(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hub")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	linkPlain(t, s, Device{ID: "A"})
	t1 := time.Unix(1_800_000_000, 0).UTC()
	if err := s.SavePhoneContacts(t1, map[string]time.Time{"A": t1}); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := s.Meta(MetaPhoneContactAt); err != nil || !ok || v != t1.Format(time.RFC3339) {
		t.Fatalf("hub_meta = %q (ok %v, %v), want %s", v, ok, err, t1.Format(time.RFC3339))
	}
	if got := contactOf(t, s, "A"); !got.Equal(t1) {
		t.Fatalf("LastContactAt = %v, want %v", got, t1)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	t2 := t1.Add(time.Hour)
	if err := s.SavePhoneContacts(t2, map[string]time.Time{"A": t2}); err == nil {
		t.Fatal("a closed store's save must fail")
	}
	s = reopen(t, dir)
	if v, _, err := s.Meta(MetaPhoneContactAt); err != nil || v != t1.Format(time.RFC3339) {
		t.Fatalf("hub_meta after a failed save = %q (%v), want unchanged %s", v, err, t1.Format(time.RFC3339))
	}
	if got := contactOf(t, s, "A"); !got.Equal(t1) {
		t.Fatalf("LastContactAt after a failed save = %v, want unchanged %v", got, t1)
	}
}

func TestLinkDeviceStoresModelAndVersion(t *testing.T) {
	s := openTest(t)
	linkPlain(t, s, Device{ID: "A", Name: "p", Scope: "private", LinkedAt: time.Unix(1, 0),
		Model: "iPhone 18 Pro", AppVersion: "0.31.0"})
	d, ok, err := s.Device("A")
	if err != nil || !ok {
		t.Fatalf("Device: ok %v, %v", ok, err)
	}
	if d.Model != "iPhone 18 Pro" || d.AppVersion != "0.31.0" {
		t.Fatalf("Model %q AppVersion %q", d.Model, d.AppVersion)
	}
	if !d.LastContactAt.IsZero() {
		t.Fatalf("a new link has no contact yet: %v", d.LastContactAt)
	}
}
