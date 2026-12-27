package dbkey_test

import (
	"bytes"
	"errors"
	"maps"
	"testing"

	"watchtower/internal/dbkey"
)

// F26: a run nobody asked for never replaces a key. Whatever key file is
// there and does not load, ForEncryptionKeepingKey returns the load error and
// changes no file; ForEncryption replaces the key in the same state.
func TestForEncryptionKeepingKeyChangesNoKeyFile(t *testing.T) {
	devKey := bytes.Repeat([]byte{0x6b}, dbkey.KeyLen)
	devSidecar, macSidecar := sidecarJSON(t, testKeyID, dbkey.KindDev), sidecarJSON(t, testKeyID, dbkey.KindMac)
	for _, tc := range []struct {
		name  string
		files map[string][]byte
		want  error
	}{
		{"no key file", map[string][]byte{dbkey.SidecarFile: devSidecar}, dbkey.ErrKeyFileMissing},
		{"a lone key file", map[string][]byte{dbkey.DevKeyFile: devKey}, dbkey.ErrKeyMissing},
		{"a damaged sidecar", map[string][]byte{dbkey.SidecarFile: []byte(`{"format":`), dbkey.DevKeyFile: devKey}, dbkey.ErrSidecarCorrupt},
		{"a damaged key file", map[string][]byte{dbkey.SidecarFile: devSidecar, dbkey.DevKeyFile: []byte("short")}, dbkey.ErrSidecarCorrupt},
		{"another computer's sidecar", map[string][]byte{dbkey.SidecarFile: macSidecar}, dbkey.ErrOtherPlatform},
		{"a pending file whose key is gone", map[string][]byte{dbkey.PendingFile: devSidecar}, dbkey.ErrKeyFileMissing},
		{"a torn pending file", map[string][]byte{dbkey.PendingFile: []byte(`{"for`)}, dbkey.ErrKeyMissing},
		{"another computer's pending file", map[string][]byte{dbkey.PendingFile: macSidecar}, dbkey.ErrOtherPlatform},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, "watchtower.db", plaintextPage)
			for name, data := range tc.files {
				writeFile(t, dir, name, data)
			}
			before := dirState(t, dir)
			s := dbkey.NewStore(nil)
			key, pending, err := s.ForEncryptionKeepingKey(dir)
			if !errors.Is(err, tc.want) || key != nil || pending != nil {
				t.Fatalf("ForEncryptionKeepingKey = %d bytes, %v, %v; want %v alone", len(key), pending, err, tc.want)
			}
			if after := dirState(t, dir); !maps.Equal(before, after) {
				t.Fatalf("dir changed: %d files before, %d after", len(before), len(after))
			}
			if _, pending, err := s.ForEncryption(dir); err != nil || pending == nil {
				t.Fatalf("ForEncryption = %v, %v; want a new key in the same state", pending, err)
			}
		})
	}
	t.Run("an encrypted database without key files", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "agentlog.db", encryptedPage)
		before := dirState(t, dir)
		if _, _, err := newDevStore().ForEncryptionKeepingKey(dir); !errors.Is(err, dbkey.ErrKeyMissing) {
			t.Fatalf("ForEncryptionKeepingKey = %v, want ErrKeyMissing", err)
		}
		if after := dirState(t, dir); !maps.Equal(before, after) {
			t.Fatalf("dir changed: %d files before, %d after", len(before), len(after))
		}
	})
}

// With a key that loads, or none at all, it answers as ForEncryption does.
func TestForEncryptionKeepingKeyReturnsTheKey(t *testing.T) {
	t.Run("the current key", func(t *testing.T) {
		dir := t.TempDir()
		want := seedDev(t, dir)
		key, pending, err := newDevStore().ForEncryptionKeepingKey(dir)
		if err != nil || pending != nil || !bytes.Equal(key, want) {
			t.Fatalf("ForEncryptionKeepingKey = %v, %v; want the current key", pending, err)
		}
	})
	t.Run("the pending key", func(t *testing.T) {
		dir := t.TempDir()
		want := bytes.Repeat([]byte{0x6b}, dbkey.KeyLen)
		writeFile(t, dir, dbkey.PendingFile, sidecarJSON(t, testKeyID, dbkey.KindDev))
		writeFile(t, dir, dbkey.DevKeyFile, want)
		_, pending, err := newDevStore().ForEncryptionKeepingKey(dir)
		if err != nil || pending == nil || !bytes.Equal(pending.Key(), want) || pending.Sidecar().KeyID != testKeyID {
			t.Fatalf("ForEncryptionKeepingKey = %v, %v; want the pending key", pending, err)
		}
	})
	t.Run("a new key", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "watchtower.db", plaintextPage)
		_, pending, err := newDevStore().ForEncryptionKeepingKey(dir)
		if err != nil || pending == nil {
			t.Fatalf("ForEncryptionKeepingKey = %v, %v; want a new key", pending, err)
		}
		if exists(t, dir, dbkey.SidecarFile) {
			t.Error("the new key is committed before the caller's swap")
		}
		// The next run resumes it.
		_, again, err := newDevStore().ForEncryptionKeepingKey(dir)
		if err != nil || again == nil || again.Sidecar().KeyID != pending.Sidecar().KeyID {
			t.Fatalf("second call = %v, %v; want the same pending key", again, err)
		}
	})
}
