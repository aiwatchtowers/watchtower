package cmd

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/dbkey"
	"watchtower/internal/dbkey/dbkeytest"
)

// runDBKeyStatusCLI runs `db key status [--json]` and returns stdout.
func runDBKeyStatusCLI(t *testing.T, jsonOut bool) string {
	t.Helper()
	args := []string{"db", "key", "status"}
	if jsonOut {
		args = append(args, "--json")
	}
	stdout, _, err := runRootCmd(t, []*cobra.Command{dbKeyStatusCmd}, args...)
	require.NoError(t, err)
	return stdout
}

func decodeKeyStatus(t *testing.T, out string) dbKeyStatusJSON {
	t.Helper()
	var st dbKeyStatusJSON
	require.NoError(t, json.Unmarshal([]byte(out), &st), "stdout %q", out)
	return st
}

// sidecarOf reads w's dbkey.json.
func sidecarOf(t *testing.T, w keyWorkspace) dbkey.Sidecar {
	t.Helper()
	sc, err := dbkey.ReadSidecar(w.dir)
	require.NoError(t, err)
	return sc
}

// keyLineOf is the text's Key line for sc.
func keyLineOf(t *testing.T, sc dbkey.Sidecar) string {
	t.Helper()
	at, err := time.Parse(time.RFC3339, sc.CreatedAt)
	require.NoError(t, err)
	return "Key: " + sc.KeyID[:4] + "… created " + at.UTC().Format(time.DateOnly)
}

// TestDBKeyStatus_TextAndJSON: one case per state, its text lines and its
// JSON object.
func TestDBKeyStatus_TextAndJSON(t *testing.T) {
	const filesBoth = "Files: watchtower.db encrypted · agentlog.db encrypted"
	const filesMain = "Files: watchtower.db encrypted · agentlog.db absent"
	both := map[string]string{"watchtower.db": "encrypted", "agentlog.db": "encrypted"}
	mainOnly := map[string]string{"watchtower.db": "encrypted", "agentlog.db": "absent"}

	cases := []struct {
		name string
		// setup builds the workspace and returns the store the command runs on.
		setup    func(t *testing.T, w keyWorkspace) *dbkey.Store
		kind     string
		keyLine  bool
		lines    []string // the text without the Key line
		files    map[string]string
		keychain string
		// ownKeyOther: no readable sidecar names the workspace's own key,
		// so it lists as one other key.
		ownKeyOther bool
	}{
		{
			name: "mac key available",
			setup: func(t *testing.T, w keyWorkspace) *dbkey.Store {
				kc := dbkeytest.NewFakeKeychain(keyTestGroup)
				w.writeEncrypted(t, dbkey.NewStore(kc), "watchtower.db", "agentlog.db")
				return dbkey.NewStore(kc)
			},
			kind: "mac", keyLine: true,
			lines:    []string{"Database: encrypted, key bound to this Mac", filesBoth, "Keychain: available"},
			files:    both,
			keychain: "ok",
		},
		{
			name: "dev key",
			setup: func(t *testing.T, w keyWorkspace) *dbkey.Store {
				w.writeEncrypted(t, devKeyStore(), "watchtower.db", "agentlog.db")
				return devKeyStore()
			},
			kind: "dev", keyLine: true,
			lines:    []string{"Database: encrypted, development key (not bound to this Mac)", filesBoth, "Keychain: available"},
			files:    both,
			keychain: "ok",
		},
		{
			name: "plaintext before encryption",
			setup: func(t *testing.T, w keyWorkspace) *dbkey.Store {
				w.writePlaintext(t)
				return dbkey.NewStore(dbkeytest.NewFakeKeychain(keyTestGroup))
			},
			kind: "none",
			lines: []string{"Database: not encrypted (created before encryption)",
				"Files: watchtower.db plaintext · agentlog.db absent", "Keychain: available"},
			files:    map[string]string{"watchtower.db": "plaintext", "agentlog.db": "absent"},
			keychain: "ok",
		},
		{
			name: "no keychain on this platform",
			setup: func(t *testing.T, w keyWorkspace) *dbkey.Store {
				w.writePlaintext(t)
				return dbkey.NewStore(nil)
			},
			kind: "none",
			lines: []string{"Database: not encrypted (this platform has no keychain)",
				"Files: watchtower.db plaintext · agentlog.db absent", "Keychain: not available on this platform"},
			files:    map[string]string{"watchtower.db": "plaintext", "agentlog.db": "absent"},
			keychain: "unsupported",
		},
		{
			name: "locked",
			setup: func(t *testing.T, w keyWorkspace) *dbkey.Store {
				kc := w.macWorkspace(t)
				kc.Fail("GetWrapped", dbkey.ErrLocked)
				return dbkey.NewStore(kc)
			},
			kind: "mac", keyLine: true,
			lines:    []string{"Database: encrypted, key bound to this Mac", filesMain, "Keychain: locked until you log in after a restart"},
			files:    mainOnly,
			keychain: "locked",
		},
		{
			name: "key missing",
			setup: func(t *testing.T, w keyWorkspace) *dbkey.Store {
				kc := w.macWorkspace(t)
				kc.Wipe()
				return dbkey.NewStore(kc)
			},
			kind: "mac", keyLine: true,
			lines:    []string{"Database: encrypted, key bound to this Mac", filesMain, "Keychain: key missing — this Mac cannot unlock the database"},
			files:    mainOnly,
			keychain: "missing",
		},
		{
			name: "no entitlement",
			setup: func(t *testing.T, w keyWorkspace) *dbkey.Store {
				w.macWorkspace(t)
				return devKeyStore()
			},
			kind: "mac", keyLine: true,
			lines:    []string{"Database: encrypted, key bound to this Mac", filesMain, "Keychain: not available in this build"},
			files:    mainOnly,
			keychain: "no_entitlement",
		},
		{
			name: "damaged sidecar",
			setup: func(t *testing.T, w keyWorkspace) *dbkey.Store {
				kc := w.macWorkspace(t)
				require.NoError(t, os.WriteFile(filepath.Join(w.dir, dbkey.SidecarFile), []byte("{not json"), 0o600))
				return dbkey.NewStore(kc)
			},
			kind: "none",
			lines: []string{"Database: encrypted, its key file (dbkey.json) can't be read", filesMain,
				"Keychain: damaged key file (dbkey.json)"},
			files:       mainOnly,
			keychain:    "corrupt",
			ownKeyOther: true,
		},
		{
			name: "unreadable sidecar",
			setup: func(t *testing.T, w keyWorkspace) *dbkey.Store {
				kc := w.macWorkspace(t)
				require.NoError(t, os.Remove(filepath.Join(w.dir, dbkey.SidecarFile)))
				require.NoError(t, os.Mkdir(filepath.Join(w.dir, dbkey.SidecarFile), 0o700))
				return dbkey.NewStore(kc)
			},
			kind: "none",
			lines: []string{"Database: encrypted, its key file (dbkey.json) can't be read", filesMain,
				"Keychain: damaged key file (dbkey.json)"},
			files:       mainOnly,
			keychain:    "corrupt",
			ownKeyOther: true,
		},
		{
			name: "no sidecar beside an encrypted file",
			setup: func(t *testing.T, w keyWorkspace) *dbkey.Store {
				kc := w.macWorkspace(t)
				require.NoError(t, os.Remove(filepath.Join(w.dir, dbkey.SidecarFile)))
				return dbkey.NewStore(kc)
			},
			kind: "none",
			lines: []string{"Database: encrypted, its key file (dbkey.json) is missing", filesMain,
				"Keychain: key missing — this Mac cannot unlock the database"},
			files:       mainOnly,
			keychain:    "missing",
			ownKeyOther: true,
		},
		{
			name: "keychain error",
			setup: func(t *testing.T, w keyWorkspace) *dbkey.Store {
				kc := w.macWorkspace(t)
				kc.Fail("GetWrapped", &dbkey.OSStatusError{Op: "get", Status: -26276})
				return dbkey.NewStore(kc)
			},
			kind: "mac", keyLine: true,
			lines:    []string{"Database: encrypted, key bound to this Mac", filesMain, "Keychain: error (OSStatus -26276)"},
			files:    mainOnly,
			keychain: "error",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newKeyWorkspace(t)
			withTestKeyStore(t, c.setup(t, w))
			// It only reads, and works under an agent.
			t.Setenv("CLAUDECODE", "1")

			want := c.lines
			var sc dbkey.Sidecar
			if c.keyLine {
				sc = sidecarOf(t, w)
				want = append([]string{want[0], keyLineOf(t, sc)}, want[1:]...)
			}
			if c.kind == "mac" {
				want = append(want, "Recovery phrase: not set up")
			}
			if c.ownKeyOther {
				want = append(want, "Other Watchtower keys in this Mac's Keychain: 1. Watchtower doesn't delete them.")
			}
			assert.Equal(t, strings.Join(want, "\n")+"\n", runDBKeyStatusCLI(t, false))

			out := runDBKeyStatusCLI(t, true)
			st := decodeKeyStatus(t, out)
			assert.Equal(t, c.kind, st.Kind)
			assert.Equal(t, sc.KeyID, st.KeyID, "the full key id")
			assert.Equal(t, sc.CreatedAt, st.CreatedAt)
			assert.Equal(t, c.files, st.Files)
			assert.Equal(t, c.keychain, st.Keychain)
			if c.ownKeyOther {
				assert.Len(t, st.OtherKeys, 1)
			} else {
				assert.Contains(t, out, `"other_keys":[]`)
			}
		})
	}
}

// TestDBKeyStatus_NoKeyBytesInOutput: neither a dev key's nor a mac key's
// bytes appear in the text or JSON, as hex or base64.
func TestDBKeyStatus_NoKeyBytesInOutput(t *testing.T) {
	check := func(t *testing.T, key []byte) {
		t.Helper()
		require.Len(t, key, dbkey.KeyLen)
		out := runDBKeyStatusCLI(t, false) + runDBKeyStatusCLI(t, true)
		for _, enc := range []string{
			hex.EncodeToString(key), strings.ToUpper(hex.EncodeToString(key)),
			base64.StdEncoding.EncodeToString(key), base64.RawStdEncoding.EncodeToString(key),
			base64.URLEncoding.EncodeToString(key), base64.RawURLEncoding.EncodeToString(key),
		} {
			assert.NotContains(t, out, enc)
		}
		assert.NotContains(t, out, string(key))
	}
	t.Run("dev", func(t *testing.T) {
		w := newKeyWorkspace(t)
		w.writeEncrypted(t, devKeyStore(), "watchtower.db")
		withTestKeyStore(t, devKeyStore())
		key, err := os.ReadFile(filepath.Join(w.dir, dbkey.DevKeyFile))
		require.NoError(t, err)
		check(t, key)
	})
	t.Run("mac", func(t *testing.T) {
		w := newKeyWorkspace(t)
		kc := w.macWorkspace(t)
		store := dbkey.NewStore(kc)
		withTestKeyStore(t, store)
		key, err := store.Existing(w.dir)
		require.NoError(t, err)
		check(t, key)
	})
}

// TestDBKeyStatus_OtherKeys: other Watchtower keys in the group are counted,
// with the ones a set-aside sidecar here names; none → no line and an empty
// array.
func TestDBKeyStatus_OtherKeys(t *testing.T) {
	w := newKeyWorkspace(t)
	kc := w.macWorkspace(t)
	withTestKeyStore(t, dbkey.NewStore(kc))

	out := runDBKeyStatusCLI(t, false)
	assert.NotContains(t, out, "Other Watchtower keys")
	assert.Contains(t, runDBKeyStatusCLI(t, true), `"other_keys":[]`)

	// Two other workspaces' keys in the same group; one's sidecar set aside here.
	other := func() dbkey.Sidecar {
		dir := t.TempDir()
		key, err := dbkey.NewStore(kc).ForNew(dir)
		require.NoError(t, err)
		clear(key)
		sc, err := dbkey.ReadSidecar(dir)
		require.NoError(t, err)
		return sc
	}
	setAside, plain := other(), other()
	data, err := json.Marshal(setAside)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(w.dir, dbkey.SidecarFile+".unreadable-20261212T000000Z"), data, 0o600))

	out = runDBKeyStatusCLI(t, false)
	assert.Contains(t, out,
		"Other Watchtower keys in this Mac's Keychain: 2 (1 from a database set aside here). Watchtower doesn't delete them.\n")
	st := decodeKeyStatus(t, runDBKeyStatusCLI(t, true))
	want := []otherKeyJSON{{KeyID: setAside.KeyID, SetAside: true}, {KeyID: plain.KeyID, SetAside: false}}
	if want[0].KeyID > want[1].KeyID {
		want[0], want[1] = want[1], want[0]
	}
	assert.Equal(t, want, st.OtherKeys)
}
