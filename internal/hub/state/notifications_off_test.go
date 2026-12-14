package state

import (
	"os"
	"path/filepath"
	"testing"
)

// TestReadOnlyOpenOverAV21SidecarReadsNotificationsOffAsFalse: the CLI's
// read-only handle cannot migrate, so beside a hub that has not restarted on
// the build with 00022 the column is absent and reads as false.
func TestReadOnlyOpenOverAV21SidecarReadsNotificationsOffAsFalse(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hub")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO devices (device_id, name, scope, user_record_name, linked_at, signing_key, agreement_key, link_nonce)
		VALUES ('0B0B0B0B-0B0B-0B0B-0B0B-0B0B0B0B0B0B', 'phone', 'private', '', 1700000000, x'01', x'02', 'nonce1')`); err != nil {
		t.Fatal(err)
	}
	// Put the file back to v21: no column, no 00022 row.
	if _, err := s.db.Exec(`ALTER TABLE devices DROP COLUMN notifications_off`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM goose_db_version WHERE version_id = 22`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenReadOnly(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ro.Close() }()
	list, err := ro.Devices()
	if err != nil || len(list) != 1 || list[0].NotificationsOff {
		t.Fatalf("Devices = %+v %v", list, err)
	}
	d, ok, err := ro.Device("0b0b0b0b-0b0b-0b0b-0b0b-0b0b0b0b0b0b")
	if err != nil || !ok || d.NotificationsOff {
		t.Fatalf("Device = %+v %v %v", d, ok, err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
}

// TestReadOnlyOpenOverAMigratedSidecarReadsNotificationsOff: with the column
// present the read-only handle returns the stored value.
func TestReadOnlyOpenOverAMigratedSidecarReadsNotificationsOff(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hub")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO devices (device_id, name, scope, user_record_name, linked_at, signing_key, agreement_key, link_nonce, notifications_off)
		VALUES ('0B0B0B0B-0B0B-0B0B-0B0B-0B0B0B0B0B0B', 'phone', 'private', '', 1700000000, x'01', x'02', 'nonce1', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenReadOnly(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ro.Close() }()
	list, err := ro.Devices()
	if err != nil || len(list) != 1 || !list[0].NotificationsOff {
		t.Fatalf("Devices = %+v %v", list, err)
	}
}
