package cmd

import (
	"bytes"
	"context"
	"io"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chatengine"
	"watchtower/internal/config"
	"watchtower/internal/daemon"
	"watchtower/internal/db"
	"watchtower/internal/dbkey"
	"watchtower/internal/dbkey/dbkeytest"
	"watchtower/internal/tower"
)

// setDaemonKeyRetry sets the daemon's locked-key retry interval for the test.
func setDaemonKeyRetry(t *testing.T, d time.Duration) {
	t.Helper()
	prev := daemonKeyRetry
	daemonKeyRetry = d
	t.Cleanup(func() { daemonKeyRetry = prev })
}

// keychainCalls counts kc's calls to op.
func keychainCalls(kc *dbkeytest.FakeKeychain, op string) int {
	n := 0
	for _, c := range kc.Calls() {
		if c == op || strings.HasPrefix(c, op+":") {
			n++
		}
	}
	return n
}

// TestSyncDaemon_LockedRetriesThenRuns: a locked key (twice: the item read,
// then the unwrap) is retried at the injected interval with one log line,
// and the daemon then opens its encrypted database and runs.
func TestSyncDaemon_LockedRetriesThenRuns(t *testing.T) {
	w := newKeyWorkspace(t)
	kc := w.macWorkspace(t)
	withTestKeyStore(t, dbkey.NewStore(kc))
	setDaemonKeyRetry(t, time.Millisecond)
	kc.FailNext("GetWrapped", dbkey.ErrLocked)
	kc.FailNext("Unwrap", dbkey.ErrLocked)

	var logBuf bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	database, err := openDaemonDatabase(ctx, w.dbPath, log.New(&logBuf, "", 0))
	require.NoError(t, err)
	defer database.Close()
	assert.True(t, database.Keyed())
	assert.Equal(t, 3, keychainCalls(kc, "GetWrapped"), "locked, locked at the unwrap, then open")
	assert.Equal(t, 1, strings.Count(logBuf.String(), "\n"), "one log line: %q", logBuf.String())
	assert.Contains(t, logBuf.String(), keySentenceLocked)

	cfg, err := config.Load(w.cfgPath)
	require.NoError(t, err)
	origChat, origHub := startChatEngineFn, startGoHubFn
	t.Cleanup(func() { startChatEngineFn, startGoHubFn = origChat, origHub })
	startChatEngineFn = func(context.Context, *config.Config, *log.Logger) (*chatengine.Engine, func()) {
		return nil, func() {}
	}
	startGoHubFn = func(context.Context, *config.Config, *db.DB, *tower.Tower, *chatengine.Engine, *log.Logger) func() {
		return func() {}
	}
	runCtx, runCancel := context.WithCancel(context.Background())
	runCancel()
	require.NoError(t, runSyncDaemon(runCtx, cfg, database, log.New(io.Discard, "", 0), nil))
	assert.Equal(t, db.CacheDaemon, database.CacheBudget(), "the daemon ran on the encrypted handle")
}

// TestSyncDaemon_LockedStopsWhileWaiting: a stop while the key stays locked
// ends the wait cleanly.
func TestSyncDaemon_LockedStopsWhileWaiting(t *testing.T) {
	w := newKeyWorkspace(t)
	kc := w.macWorkspace(t)
	withTestKeyStore(t, dbkey.NewStore(kc))
	setDaemonKeyRetry(t, time.Millisecond)
	kc.Fail("GetWrapped", dbkey.ErrLocked)

	var logBuf bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	database, err := openDaemonDatabase(ctx, w.dbPath, log.New(&logBuf, "", 0))
	require.ErrorIs(t, err, errStoppedWaitingForKey)
	assert.Nil(t, database)
	assert.Greater(t, keychainCalls(kc, "GetWrapped"), 1, "retried")
	assert.Equal(t, 1, strings.Count(logBuf.String(), "\n"), "still one log line: %q", logBuf.String())
}

// runDaemonCLI runs `sync --daemon` as the detached child (stderr is
// daemon.log) through Execute.
func runDaemonCLI(t *testing.T) (code int, stdout, stderr string) {
	t.Helper()
	t.Setenv(daemon.DetachEnvKey, "1")
	return execKeyCLI(t, []*cobra.Command{syncCmd}, "", "sync", "--daemon")
}

// TestSyncDaemon_KeyMissingExits1: a missing key is never retried; the
// daemon exits 1 with the sentence on its stderr (daemon.log).
func TestSyncDaemon_KeyMissingExits1(t *testing.T) {
	w := newKeyWorkspace(t)
	kc := w.macWorkspace(t)
	kc.Wipe()
	withTestKeyStore(t, dbkey.NewStore(kc))
	setDaemonKeyRetry(t, time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var logBuf bytes.Buffer
	_, err := openDaemonDatabase(ctx, w.dbPath, log.New(&logBuf, "", 0))
	require.ErrorIs(t, err, dbkey.ErrKeyMissing)
	assert.Equal(t, 1, keychainCalls(kc, "GetWrapped"), "not retried")
	assert.Empty(t, logBuf.String())

	code, stdout, stderr := runDaemonCLI(t)
	assert.Equal(t, 1, code)
	assert.Equal(t, keySentenceKeyMissing+"\n", stderr)
	assert.Empty(t, stdout)
}

// TestSyncDaemon_NoKeySourceExits1: an encrypted database met with no key
// source is never retried; exit 1 with its own sentence.
func TestSyncDaemon_NoKeySourceExits1(t *testing.T) {
	w := newKeyWorkspace(t)
	w.writeEncrypted(t, devKeyStore(), "watchtower.db")
	withTestKeyStore(t, nil)
	setDaemonKeyRetry(t, time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := openDaemonDatabase(ctx, w.dbPath, log.New(io.Discard, "", 0))
	require.ErrorIs(t, err, db.ErrNoKeySource)

	code, stdout, stderr := runDaemonCLI(t)
	assert.Equal(t, 1, code)
	assert.Equal(t, keySentenceNoKeySource+"\n", stderr)
	assert.Empty(t, stdout)
}

// TestSyncDaemon_LockedSchemaUpgradeRetries: when the root's schema upgrade
// (schema_format behind) meets a locked key, the daemon does not exit: the
// upgrade waits in the same retry loop as the open, with one log line in
// all, and then both run. Any other command still fails at once.
func TestSyncDaemon_LockedSchemaUpgradeRetries(t *testing.T) {
	w := newKeyWorkspace(t)
	kc := w.macWorkspace(t)
	behind := "active_workspace: " + keyWorkspaceName + "\ndb:\n  schema_format: 0\n"
	require.NoError(t, os.WriteFile(w.cfgPath, []byte(behind), 0o600))
	withTestKeyStore(t, dbkey.NewStore(kc))
	setDaemonKeyRetry(t, time.Millisecond)
	prevDaemon := syncFlagDaemon
	t.Cleanup(func() {
		syncFlagDaemon = prevDaemon
		schemaUpgradeDeferred.Store(false)
	})
	schemaFormat := func() int {
		cfg, err := config.Load(w.cfgPath)
		require.NoError(t, err)
		return cfg.DB.SchemaFormat
	}

	// Another command: the locked key fails the pre-run.
	syncFlagDaemon = false
	kc.FailNext("GetWrapped", dbkey.ErrLocked)
	require.ErrorIs(t, ensureSchemaFormat(syncCmd, nil), dbkey.ErrLocked)
	require.False(t, schemaUpgradeDeferred.Load())

	// The daemon: deferred, nothing bumped yet.
	syncFlagDaemon = true
	kc.FailNext("GetWrapped", dbkey.ErrLocked)
	require.NoError(t, ensureSchemaFormat(syncCmd, nil))
	require.True(t, schemaUpgradeDeferred.Load())
	require.Zero(t, schemaFormat())

	kc.FailNext("GetWrapped", dbkey.ErrLocked)
	var logBuf bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	database, err := openDaemonDatabase(ctx, w.dbPath, log.New(&logBuf, "", 0))
	require.NoError(t, err)
	defer database.Close()
	assert.True(t, database.Keyed())
	assert.Equal(t, db.CurrentSchemaFormat, schemaFormat(), "the deferred upgrade ran")
	assert.False(t, schemaUpgradeDeferred.Load())
	assert.Equal(t, 1, strings.Count(logBuf.String(), "\n"), "one log line: %q", logBuf.String())
}
