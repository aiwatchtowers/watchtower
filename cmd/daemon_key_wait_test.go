package cmd

import (
	"bytes"
	"context"
	"io"
	"log"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/dbkey"
	"watchtower/internal/dbkey/dbkeytest"
	watchtowerslack "watchtower/internal/slack"
)

// plaintextKeyWorkspace is a workspace with a plaintext database and a mac
// key on a fresh fake Keychain, which the installed store reads.
func plaintextKeyWorkspace(t *testing.T) (keyWorkspace, *dbkeytest.FakeKeychain) {
	t.Helper()
	w := newKeyWorkspace(t)
	withTestKeyStore(t, nil)
	w.writePlaintext(t)
	kc := newFakeKeychain()
	key, err := dbkey.NewStore(kc).ForNew(w.dir)
	require.NoError(t, err)
	clear(key)
	withTestKeyStore(t, dbkey.NewStore(kc))
	return w, kc
}

// A key locked at daemon start is waited for on a plaintext database too, so
// what is wired once at start (Slack, IMAP and CalDAV among it) is wired.
func TestOpenDaemonDatabase_PlaintextWaitsForALockedKey(t *testing.T) {
	setDaemonGOOS(t, "darwin") // a plaintext database stays plaintext
	for _, tc := range signInCases() {
		if !slices.Contains([]string{"slack", "google", "imap", "caldav"}, tc.name) {
			continue // the others are wired without their sign-in
		}
		t.Run(tc.name, func(t *testing.T) {
			w, kc := plaintextKeyWorkspace(t)
			setDaemonKeyRetry(t, time.Millisecond)
			t.Setenv("WATCHTOWER_GOOGLE_CLIENT_ID", "dev-google-client")
			cfg, err := config.Load(w.cfgPath)
			require.NoError(t, err)
			cfg.Calendar.Enabled, cfg.Gmail.Enabled = true, true
			orig := newSlackClientForToken
			t.Cleanup(func() { newSlackClientForToken = orig })
			newSlackClientForToken = func(token string) *watchtowerslack.Client {
				return watchtowerslack.NewClientWithAPIURLUnlimited(token, "://offline/")
			}
			seeded, err := db.Open(w.dbPath)
			require.NoError(t, err)
			defer seeded.Close()
			state, use := tc.setup(t, cfg, seeded)

			withTestKeyStore(t, dbkey.NewStore(kc)) // nothing cached
			before := keychainCalls(kc, "GetWrapped")
			kc.FailNext("GetWrapped", dbkey.ErrLocked)
			kc.FailNext("Unwrap", dbkey.ErrLocked)
			var logBuf bytes.Buffer
			database, err := openDaemonDatabase(context.Background(), w.dbPath, log.New(&logBuf, "", 0))
			require.NoError(t, err)
			defer database.Close()
			assert.False(t, database.Keyed())
			wired, err := use(quietTestLogger())
			require.NoError(t, err)

			assert.True(t, wired)
			status, msg := state()
			assert.Equal(t, "ok", status)
			assert.Empty(t, msg)
			assert.Equal(t, 3, keychainCalls(kc, "GetWrapped")-before, "locked, locked at the unwrap, then there")
			assert.Equal(t, keySentenceLocked+" Retrying every 1ms.\n"+daemonKeyWaitOver+"\n", logBuf.String())
		})
	}
}

// A stop while it waits is a clean exit, as on an encrypted database.
func TestOpenDaemonDatabase_PlaintextWaitStops(t *testing.T) {
	setDaemonGOOS(t, "darwin") // a plaintext database stays plaintext
	w, kc := plaintextKeyWorkspace(t)
	setDaemonKeyRetry(t, time.Hour)
	kc.Fail("GetWrapped", dbkey.ErrLocked)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The wait's one log line stops it.
	stop := writerFunc(func(p []byte) (int, error) { cancel(); return len(p), nil })

	database, err := openDaemonDatabase(ctx, w.dbPath, log.New(stop, "", 0))
	require.ErrorIs(t, err, errStoppedWaitingForKey)
	assert.Nil(t, database)
}

// Only a locked key is waited for, and the question never makes a key.
func TestOpenDaemonDatabase_PlaintextStartsAtOnce(t *testing.T) {
	setDaemonGOOS(t, "darwin") // a plaintext database stays plaintext
	for name, setup := range map[string]func(t *testing.T) keyWorkspace{
		"no key yet": func(t *testing.T) keyWorkspace {
			w := newKeyWorkspace(t)
			withTestKeyStore(t, nil)
			w.writePlaintext(t)
			withTestKeyStore(t, dbkey.NewStore(newFakeKeychain()))
			return w
		},
		"no key source": func(t *testing.T) keyWorkspace {
			w := newKeyWorkspace(t)
			withTestKeyStore(t, nil)
			w.writePlaintext(t)
			return w
		},
		"lost key": func(t *testing.T) keyWorkspace {
			w, kc := plaintextKeyWorkspace(t)
			kc.Wipe()
			return w
		},
		"no entitlement": func(t *testing.T) keyWorkspace {
			w, _ := plaintextKeyWorkspace(t)
			withTestKeyStore(t, devKeyStore())
			return w
		},
		"key there": func(t *testing.T) keyWorkspace {
			w, _ := plaintextKeyWorkspace(t)
			return w
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := setup(t)
			setDaemonKeyRetry(t, time.Hour)
			before := dirContents(t, w.dir)
			var logBuf bytes.Buffer
			database, err := openDaemonDatabase(context.Background(), w.dbPath, log.New(io.Writer(&logBuf), "", 0))
			require.NoError(t, err)
			require.NoError(t, database.Close())
			assert.Empty(t, logBuf.String())
			after := dirContents(t, w.dir)
			for name := range after {
				if !strings.HasPrefix(name, "watchtower.db") {
					assert.Equal(t, before[name], after[name], "%s", name)
				}
			}
			assert.Equal(t, before["watchtower.db"], after["watchtower.db"])
		})
	}
}
