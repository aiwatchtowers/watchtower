package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	gosync "sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent/aiconsenttest"
	"watchtower/internal/config"
	"watchtower/internal/dayplan"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/gittest"
	"watchtower/internal/guide"
	_ "watchtower/internal/harness/all" // the coach destination codec, installed as main installs it
	"watchtower/internal/inbox"
	"watchtower/internal/secretstore"
	"watchtower/internal/secretstore/secretstoretest"
	watchtowerslack "watchtower/internal/slack"
	"watchtower/internal/sync"
	"watchtower/internal/tracks"
)

func TestMain(m *testing.M) {
	runFakeCLIIfAsked()
	// Background AI reads allowed unless a test injects a consent reader.
	aiconsenttest.AllowByDefault()
	gittest.DisableBackgroundGit() // the coach's commit-check tests create repositories
	// Background AI allowed, so the cycle's AI phases run as before; a test
	// that needs another state injects a reader (SetConsent).
	aiconsenttest.AllowByDefault()
	// Allow sub-second poll intervals in tests for fast execution.
	minPollInterval = 1 * time.Millisecond
	// Fresh database files under t.TempDir() start from the template too:
	// each one migrated from scratch otherwise (~15 s under -race, #684).
	if err := db.InitTestFileTemplate(); err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	secretstore.SetBackend(secretstoretest.New())
	os.Exit(m.Run())
}

func testMux() *http.ServeMux {
	mux := http.NewServeMux()

	mux.HandleFunc("/team.info", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"team": map[string]any{
				"id":     "T024BE7LD",
				"name":   "test-workspace",
				"domain": "test-workspace",
			},
		})
	})

	mux.HandleFunc("/users.list", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"ok":      true,
			"members": []any{},
		})
	})

	mux.HandleFunc("/conversations.list", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"ok":       true,
			"channels": []any{},
		})
	})

	mux.HandleFunc("/search.messages", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"messages": map[string]any{
				"matches": []any{},
				"paging":  map[string]any{"count": 100, "total": 0, "page": 1, "pages": 0},
				"total":   0,
			},
		})
	})

	return mux
}

func newTestOrchestrator(t *testing.T, syncCount *atomic.Int32) (*sync.Orchestrator, *httptest.Server) {
	t.Helper()
	orch, srv, _ := newTestOrchestratorWithClient(t, syncCount)
	return orch, srv
}

// newTestOrchestratorWithClient is newTestOrchestrator plus the orchestrator's
// Slack client, so a test can make the calls a sync pass would.
func newTestOrchestratorWithClient(t *testing.T, syncCount *atomic.Int32) (*sync.Orchestrator, *httptest.Server, *watchtowerslack.Client) {
	t.Helper()

	mux := testMux()

	// Wrap mux to count how many times search.messages is called (proxy for sync runs).
	// We use search.messages because team.info is cached after the first call.
	countingMux := http.NewServeMux()
	countingMux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search.messages" {
			syncCount.Add(1)
		}
		mux.ServeHTTP(w, r)
	})

	database := db.OpenTestDB(t)

	// Pre-populate workspace so sync takes the incremental (search) path
	err := database.UpsertWorkspace(db.Workspace{ID: "T024BE7LD", Name: "test-workspace", Domain: "test-workspace"})
	require.NoError(t, err)
	// Seed slack_accounts account #1 — Orchestrator is now per-account (Task 4).
	_, err = database.CreateSlackAccount(db.SlackAccount{TeamID: "T024BE7LD", TeamName: "test-workspace", TeamDomain: "test-workspace"})
	require.NoError(t, err)

	srv := httptest.NewServer(countingMux)
	t.Cleanup(srv.Close)

	slackClient := watchtowerslack.NewClientWithAPIURLUnlimited("xoxp-test-token", srv.URL+"/")

	cfg := &config.Config{
		ActiveWorkspace: "test-workspace",
		Workspaces: map[string]*config.WorkspaceConfig{
			"test-workspace": {SlackToken: "xoxp-test-token"},
		},
		Sync: config.SyncConfig{
			Workers:            1,
			InitialHistoryDays: 1,
			SyncThreads:        false,
			PollInterval:       100 * time.Millisecond,
			SyncOnWake:         false,
		},
	}

	orch := sync.NewOrchestrator(database, slackClient, cfg, 1)
	orch.SetLogger(log.New(os.Stderr, "[test] ", 0))

	return orch, srv, slackClient
}

func TestDaemon_RunsInitialSync(t *testing.T) {
	// A sync writes last_sync.json and the heartbeat under WorkspaceDir(),
	// which is derived from HOME — keep those out of the real workspace dir.
	t.Setenv("HOME", t.TempDir())
	var syncCount atomic.Int32
	orch, _ := newTestOrchestrator(t, &syncCount)

	cfg := &config.Config{
		Sync: config.SyncConfig{
			PollInterval: 10 * time.Second, // long interval so only initial sync fires
			SyncOnWake:   false,
		},
	}

	d := newDaemon(orch, cfg)
	d.SetLogger(log.New(os.Stderr, "[test-daemon] ", 0))

	err := runDaemonCycles(t, d, 1)
	assert.NoError(t, err)
	assert.GreaterOrEqual(t, syncCount.Load(), int32(1), "daemon should run at least one initial sync")
}

func TestDaemon_PollTriggersSync(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		var syncCount atomic.Int32
		d := newBubbleDaemon(t, &syncCount)
		d.config.Sync.PollInterval = 50 * time.Millisecond
		start := time.Now()

		// The initial sync, then one poll tick's on the bubble's clock.
		require.NoError(t, runDaemonCycles(t, d, 2))
		assert.Equal(t, int32(2), syncCount.Load())
		assert.Equal(t, 50*time.Millisecond, time.Since(start), "the second sync is the first tick's")
	})
}

func TestDaemon_WakeEventTriggersSync(t *testing.T) {
	// A sync writes last_sync.json and the heartbeat under WorkspaceDir(),
	// which is derived from HOME — keep those out of the real workspace dir.
	t.Setenv("HOME", t.TempDir())
	var syncCount atomic.Int32
	orch, _ := newTestOrchestrator(t, &syncCount)

	cfg := &config.Config{
		Sync: config.SyncConfig{
			PollInterval: 10 * time.Second, // long so only wake fires, not poll
			SyncOnWake:   true,
		},
	}
	shortenWakeSettle(t)

	d := newDaemon(orch, cfg)
	d.SetLogger(log.New(os.Stderr, "[test-daemon] ", 0))

	// Inject a fake wake channel.
	wakeCh := make(chan time.Duration, 1)
	d.wakeCh = wakeCh

	// Send one wake once the initial sync is observed, then wait for the
	// wake-triggered one: initial + wake = at least 2. Only one: a wake that
	// lands mid-cycle cancels that cycle, so a stream of them would cancel
	// every cycle before it got anywhere.
	woke := false
	err := runDaemonUntil(t, d, func() bool {
		if !woke && syncCount.Load() >= 1 {
			wakeCh <- time.Hour
			woke = true
		}
		return syncCount.Load() >= 2
	})
	assert.NoError(t, err, "wake event should trigger an additional sync")
}

func TestDaemon_GracefulShutdown(t *testing.T) {
	// A sync writes last_sync.json and the heartbeat under WorkspaceDir(),
	// which is derived from HOME — keep those out of the real workspace dir.
	t.Setenv("HOME", t.TempDir())
	var syncCount atomic.Int32
	orch, _ := newTestOrchestrator(t, &syncCount)

	cfg := &config.Config{
		Sync: config.SyncConfig{
			PollInterval: 50 * time.Millisecond,
			SyncOnWake:   false,
		},
	}

	d := newDaemon(orch, cfg)
	d.SetLogger(log.New(os.Stderr, "[test-daemon] ", 0))

	// Cancelled once the first cycle has ended.
	err := runDaemonCycles(t, d, 1)
	assert.NoError(t, err, "daemon should shut down cleanly on context cancellation")
}

func TestWakeChannel_NilWhenDisabled(t *testing.T) {
	d := &Daemon{}
	ch := d.wakeChannel()
	assert.Nil(t, ch, "wake channel should be nil when not configured")
}

func TestDaemon_SetLogger(t *testing.T) {
	orch, _ := newTestOrchestrator(t, new(atomic.Int32))
	cfg := &config.Config{
		Sync: config.SyncConfig{PollInterval: time.Second},
	}
	d := newDaemon(orch, cfg)

	l := log.New(os.Stderr, "[custom] ", 0)
	d.SetLogger(l)
	assert.Equal(t, l, d.logger)
}

func TestDaemon_SetPipelines(t *testing.T) {
	orch, _ := newTestOrchestrator(t, new(atomic.Int32))
	cfg := &config.Config{
		Sync: config.SyncConfig{PollInterval: time.Second},
	}
	d := newDaemon(orch, cfg)

	// All pipeline setters should store without error.
	d.SetDigestPipeline(nil)
	d.SetTracksPipeline(nil)
	d.SetPeoplePipeline(nil)

	assert.Nil(t, d.digestPipe)
	assert.Nil(t, d.tracksPipe)
	assert.Nil(t, d.peoplePipe)
}

func TestDaemon_SetPIDPath(t *testing.T) {
	orch, _ := newTestOrchestrator(t, new(atomic.Int32))
	cfg := &config.Config{
		Sync: config.SyncConfig{PollInterval: time.Second},
	}
	d := newDaemon(orch, cfg)
	d.SetPIDPath("/tmp/test.pid")
	assert.Equal(t, "/tmp/test.pid", d.pidPath)
}

func TestDaemon_RunWithPIDFile(t *testing.T) {
	// A sync writes last_sync.json and the heartbeat under WorkspaceDir(),
	// which is derived from HOME — keep those out of the real workspace dir.
	t.Setenv("HOME", t.TempDir())
	var syncCount atomic.Int32
	orch, _ := newTestOrchestrator(t, &syncCount)

	dir := t.TempDir()
	pidPath := dir + "/daemon.pid"

	cfg := &config.Config{
		Sync: config.SyncConfig{
			PollInterval: 10 * time.Second,
			SyncOnWake:   false,
		},
	}

	d := newDaemon(orch, cfg)
	d.SetLogger(log.New(os.Stderr, "[test-daemon] ", 0))
	d.SetPIDPath(pidPath)

	err := runDaemonCycles(t, d, 1)
	assert.NoError(t, err)

	// PID file should be removed after Run completes.
	_, statErr := os.Stat(pidPath)
	assert.True(t, os.IsNotExist(statErr), "PID file should be removed after daemon stops")
}

func testDaemonWithTempHome(t *testing.T) (*sync.Orchestrator, *config.Config, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)

	wsDir := dir + "/.local/share/watchtower/test-ws"
	require.NoError(t, os.MkdirAll(wsDir, 0o755))

	orch, _ := newTestOrchestrator(t, new(atomic.Int32))
	cfg := &config.Config{
		ActiveWorkspace: "test-ws",
		Workspaces: map[string]*config.WorkspaceConfig{
			"test-ws": {SlackToken: "xoxp-test"},
		},
		Sync: config.SyncConfig{PollInterval: time.Second},
	}
	return orch, cfg, wsDir
}

// TestPhaseSlackSyncAggregatesAcrossAccounts wires two per-account
// orchestrators and asserts phaseSlackSync runs both and writes one aggregated
// last_sync.json (the multi-account fan-out).
func TestPhaseSlackSyncAggregatesAcrossAccounts(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	wsDir := dir + "/.local/share/watchtower/test-ws"
	require.NoError(t, os.MkdirAll(wsDir, 0o755))

	var count1, count2 atomic.Int32
	orch1, _ := newTestOrchestrator(t, &count1)
	orch2, _ := newTestOrchestrator(t, &count2)

	cfg := &config.Config{
		ActiveWorkspace: "test-ws",
		Workspaces: map[string]*config.WorkspaceConfig{
			"test-ws": {SlackToken: "xoxp-test"},
		},
		Sync: config.SyncConfig{PollInterval: time.Second},
	}

	d := New(cfg)
	d.SetOrchestrators([]*sync.Orchestrator{orch1, orch2})
	d.SetLogger(log.New(os.Stderr, "[test-fanout] ", 0))

	err, _ := d.phaseSlackSync(context.Background())
	require.NoError(t, err)

	// Both accounts' orchestrators ran (each hit search.messages at least once).
	assert.GreaterOrEqual(t, count1.Load(), int32(1), "account 1 orchestrator did not run")
	assert.GreaterOrEqual(t, count2.Load(), int32(1), "account 2 orchestrator did not run")

	// One aggregated last_sync.json was written for the whole fan-out.
	result, err := sync.ReadSyncResult(wsDir + "/last_sync.json")
	require.NoError(t, err)
	assert.Empty(t, result.Error)
	// Empty history from both accounts → zero messages summed.
	assert.Equal(t, 0, result.MessagesFetched)
}

// TestPhaseSlackSyncEmptySlice is the degenerate case: no connected accounts →
// phaseSlackSync returns nil immediately without touching the workspace dir,
// matching the retired d.orchestrator == nil early-return.
func TestPhaseSlackSyncEmptySlice(t *testing.T) {
	d := newQuietDaemon(t)
	d.SetOrchestrators(nil)
	syncErr, inboxErr := d.phaseSlackSync(context.Background())
	assert.NoError(t, syncErr)
	assert.NoError(t, inboxErr)
}

// TestPhaseSlackSyncOneAccountFailureDoesNotBlockSibling proves the headline
// isolation contract with an ACTUALLY failing account (TestPhaseSlackSyncAggregatesAcrossAccounts
// only ever exercises the both-succeed case): a broken account's error must
// not stop the healthy sibling's run, and each account's own status must
// reflect only its own outcome (Orchestrator.recordAuthResult).
func TestPhaseSlackSyncOneAccountFailureDoesNotBlockSibling(t *testing.T) {
	// A sync writes last_sync.json and the heartbeat under WorkspaceDir(),
	// which is derived from HOME — keep those out of the real workspace dir.
	t.Setenv("HOME", t.TempDir())
	// Healthy account.
	var healthyCount atomic.Int32
	healthyOrch, healthyDB := newStatusTrackingOrchestrator(t, testMux(), &healthyCount)

	// Broken account: team.info returns invalid_auth.
	failMux := http.NewServeMux()
	failMux.HandleFunc("/team.info", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid_auth"})
	})
	var failCount atomic.Int32
	failOrch, failDB := newStatusTrackingOrchestrator(t, failMux, &failCount)

	cfg := &config.Config{Sync: config.SyncConfig{PollInterval: time.Second}}
	d := New(cfg)
	d.SetOrchestrators([]*sync.Orchestrator{healthyOrch, failOrch})
	d.SetLogger(log.New(os.Stderr, "[test-fanout] ", 0))

	err, _ := d.phaseSlackSync(context.Background())
	require.Error(t, err, "phaseSlackSync surfaces the first account error")

	// The healthy sibling still ran, unaffected by the other's failure.
	assert.GreaterOrEqual(t, healthyCount.Load(), int32(1), "healthy account orchestrator did not run")
	healthyAcct, dbErr := healthyDB.GetSlackAccount(1)
	require.NoError(t, dbErr)
	assert.Equal(t, "ok", healthyAcct.Status, "healthy account's own status must not be affected by the sibling's failure")

	// The broken account's OWN row is flagged — not the healthy one's. The
	// helper pre-seeds a workspace, so ensureWorkspace treats team.info as
	// cached and the actual failure surfaces later from search.messages
	// hitting failMux's unregistered path — a generic error, not an
	// invalid_auth-shaped one, so this classifies as plain "error".
	failAcct, dbErr := failDB.GetSlackAccount(1)
	require.NoError(t, dbErr)
	assert.Equal(t, "error", failAcct.Status)
	assert.NotEmpty(t, failAcct.Error)
}

// TestPhaseSlackSyncRevokedTokenClassification proves the "revoked" status
// classification (IsRevokedAuthError) actually survives phaseSlackSync's
// daemon-level fan-out, not just the orchestrator-level unit tests — an
// account with NO team_id yet seeded means ensureWorkspace genuinely calls
// team.info (unlike TestPhaseSlackSyncOneAccountFailureDoesNotBlockSibling's
// pre-seeded helper, where team.info is cached and never called).
func TestPhaseSlackSyncRevokedTokenClassification(t *testing.T) {
	// A sync writes last_sync.json and the heartbeat under WorkspaceDir(),
	// which is derived from HOME — keep those out of the real workspace dir.
	t.Setenv("HOME", t.TempDir())
	mux := http.NewServeMux()
	mux.HandleFunc("/team.info", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid_auth"})
	})

	database := db.OpenTestDB(t)
	_, err := database.CreateSlackAccount(db.SlackAccount{}) // no team_id -> team.info is really called
	require.NoError(t, err)

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	orch := sync.NewOrchestrator(database, watchtowerslack.NewClientWithAPIURLUnlimited("xoxp-test-token", srv.URL+"/"),
		&config.Config{Sync: config.SyncConfig{Workers: 1, InitialHistoryDays: 1}}, 1)
	orch.SetLogger(log.New(os.Stderr, "[test-revoked] ", 0))

	d := New(&config.Config{Sync: config.SyncConfig{PollInterval: time.Second}})
	d.SetOrchestrators([]*sync.Orchestrator{orch})
	d.SetLogger(log.New(os.Stderr, "[test-fanout] ", 0))

	syncErr, _ := d.phaseSlackSync(context.Background())
	require.Error(t, syncErr)

	acct, err := database.GetSlackAccount(1)
	require.NoError(t, err)
	assert.Equal(t, "revoked", acct.Status, "invalid_auth from team.info must classify as revoked through the daemon fan-out, not just at the orchestrator layer")
}

// newStatusTrackingOrchestrator is newTestOrchestrator plus a returned *db.DB
// handle, so a test can assert on the resulting slack_accounts row.
func newStatusTrackingOrchestrator(t *testing.T, mux *http.ServeMux, syncCount *atomic.Int32) (*sync.Orchestrator, *db.DB) {
	t.Helper()

	countingMux := http.NewServeMux()
	countingMux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search.messages" {
			syncCount.Add(1)
		}
		mux.ServeHTTP(w, r)
	})

	database := db.OpenTestDB(t)

	require.NoError(t, database.UpsertWorkspace(db.Workspace{ID: "T024BE7LD", Name: "test-workspace", Domain: "test-workspace"}))
	_, err := database.CreateSlackAccount(db.SlackAccount{TeamID: "T024BE7LD", TeamName: "test-workspace", TeamDomain: "test-workspace"})
	require.NoError(t, err)

	srv := httptest.NewServer(countingMux)
	t.Cleanup(srv.Close)

	slackClient := watchtowerslack.NewClientWithAPIURLUnlimited("xoxp-test-token", srv.URL+"/")

	orch := sync.NewOrchestrator(database, slackClient, &config.Config{
		Sync: config.SyncConfig{Workers: 1, InitialHistoryDays: 1, SyncThreads: false},
	}, 1)
	orch.SetLogger(log.New(os.Stderr, "[test] ", 0))

	return orch, database
}

func TestDaemon_SaveLoadPeopleTime(t *testing.T) {
	orch, cfg, _ := testDaemonWithTempHome(t)

	d := newDaemon(orch, cfg)
	d.SetLogger(log.New(os.Stderr, "[test] ", 0))

	now := time.Now().Truncate(time.Second)
	d.lastPeople = now
	require.NoError(t, d.saveLastPeople())

	d2 := newDaemon(orch, cfg)
	d2.SetLogger(log.New(os.Stderr, "[test2] ", 0))
	d2.loadLastPeople()

	assert.Equal(t, now.Unix(), d2.lastPeople.Unix())
}

func TestDaemon_LoadPeopleMissingFile(t *testing.T) {
	orch, cfg, _ := testDaemonWithTempHome(t)

	d := newDaemon(orch, cfg)
	d.SetLogger(log.New(os.Stderr, "[test] ", 0))
	d.loadLastPeople()
	assert.True(t, d.lastPeople.IsZero())
}

func TestDaemon_LoadPeopleInvalidContent(t *testing.T) {
	orch, cfg, wsDir := testDaemonWithTempHome(t)

	require.NoError(t, os.WriteFile(wsDir+"/last_people.txt", []byte("not-a-number"), 0o600))

	d := newDaemon(orch, cfg)
	d.SetLogger(log.New(os.Stderr, "[test] ", 0))
	d.loadLastPeople()
	assert.True(t, d.lastPeople.IsZero())
}

// mockGenerator implements digest.Generator for testing.
type mockGenerator struct{}

func (m *mockGenerator) Generate(_ context.Context, _, _, _ string) (string, *digest.Usage, string, error) {
	return `{"summary":"test","topics":[],"decisions":[],"action_items":[],"key_messages":[]}`, nil, "", nil
}

func TestDaemon_RunSyncWithDigestPipeline(t *testing.T) {
	var syncCount atomic.Int32
	orch, _ := newTestOrchestrator(t, &syncCount)

	dir := t.TempDir()
	t.Setenv("HOME", dir)
	wsDir := dir + "/.local/share/watchtower/test-ws"
	require.NoError(t, os.MkdirAll(wsDir, 0o755))

	database := db.OpenTestDB(t)

	cfg := &config.Config{
		ActiveWorkspace: "test-ws",
		Workspaces: map[string]*config.WorkspaceConfig{
			"test-ws": {SlackToken: "xoxp-test"},
		},
		Sync: config.SyncConfig{
			PollInterval: 10 * time.Second,
			SyncOnWake:   false,
		},
		Digest: config.DigestConfig{
			Enabled:     true,
			MinMessages: 1,
		},
	}

	gen := &mockGenerator{}
	pipe := digest.New(database, cfg, gen, log.New(os.Stderr, "[digest-test] ", 0))

	d := newDaemon(orch, cfg)
	d.SetLogger(log.New(os.Stderr, "[test-daemon] ", 0))
	d.SetDigestPipeline(pipe)

	err := runDaemonCycles(t, d, 1)
	assert.NoError(t, err)
	assert.GreaterOrEqual(t, syncCount.Load(), int32(1))
}

func TestDaemon_RunSyncWithAllPipelines(t *testing.T) {
	var syncCount atomic.Int32
	orch, _ := newTestOrchestrator(t, &syncCount)

	dir := t.TempDir()
	t.Setenv("HOME", dir)
	wsDir := dir + "/.local/share/watchtower/test-ws"
	require.NoError(t, os.MkdirAll(wsDir, 0o755))

	database := db.OpenTestDB(t)

	cfg := &config.Config{
		ActiveWorkspace: "test-ws",
		Workspaces: map[string]*config.WorkspaceConfig{
			"test-ws": {SlackToken: "xoxp-test"},
		},
		Sync: config.SyncConfig{
			PollInterval: 10 * time.Second,
			SyncOnWake:   false,
		},
		Digest: config.DigestConfig{
			Enabled:     true,
			MinMessages: 1,
		},
	}

	gen := &mockGenerator{}
	l := log.New(os.Stderr, "[test-pipe] ", 0)

	digestPipe := digest.New(database, cfg, gen, l)
	tracksPipe := tracks.New(database, cfg, gen, l)
	peoplePipe := guide.New(database, cfg, gen, l)

	d := newDaemon(orch, cfg)
	d.SetLogger(log.New(os.Stderr, "[test-daemon] ", 0))
	d.SetDigestPipeline(digestPipe)
	d.SetTracksPipeline(tracksPipe)
	d.SetPeoplePipeline(peoplePipe)

	err := runDaemonCycles(t, d, 1)
	assert.NoError(t, err)
	assert.GreaterOrEqual(t, syncCount.Load(), int32(1))
}

func TestDaemon_AutoMarkReadAfterDigests(t *testing.T) {
	// AutoMarkReadFromSlack must run AFTER digest generation so that
	// newly created digests are marked read when the user has already
	// read those messages in Slack.
	var syncCount atomic.Int32
	orch, _ := newTestOrchestrator(t, &syncCount)

	dir := t.TempDir()
	t.Setenv("HOME", dir)
	wsDir := dir + "/.local/share/watchtower/test-ws"
	require.NoError(t, os.MkdirAll(wsDir, 0o755))

	database := db.OpenTestDB(t)

	// Seed a channel with last_read ahead of the digest period.
	require.NoError(t, database.EnsureChannel("C1", "general", "public", ""))
	// Set last_read to a timestamp after the digest period_to.
	require.NoError(t, database.UpdateChannelLastRead("C1", "9999999999.000000"))

	// Insert a channel digest whose period_to is before last_read.
	_, err := database.UpsertDigest(db.Digest{
		ChannelID:  "C1",
		Type:       "channel",
		PeriodFrom: 1000000000,
		PeriodTo:   1000086400,
		Summary:    "test digest",
		Topics:     `["testing"]`,
		Decisions:  `[{"text":"test decision","by":"@alice","importance":"high"}]`,
	})
	require.NoError(t, err)

	// Verify digest is unread initially.
	digests, err := database.GetDigests(db.DigestFilter{Type: "channel"})
	require.NoError(t, err)
	require.Len(t, digests, 1)
	assert.False(t, digests[0].ReadAt.Valid, "digest should be unread before daemon run")

	cfg := &config.Config{
		ActiveWorkspace: "test-ws",
		Workspaces: map[string]*config.WorkspaceConfig{
			"test-ws": {SlackToken: "xoxp-test"},
		},
		Sync: config.SyncConfig{
			PollInterval: 10 * time.Second,
			SyncOnWake:   false,
		},
		Digest: config.DigestConfig{Enabled: true, MinMessages: 1},
	}

	d := newDaemon(orch, cfg)
	d.SetLogger(log.New(os.Stderr, "[test-daemon] ", 0))
	d.SetDB(database)

	// Call runSync directly (not Run which starts a loop).
	d.runSync(context.Background(), context.Background())

	// Verify digest is now marked as read.
	digests, err = database.GetDigests(db.DigestFilter{Type: "channel"})
	require.NoError(t, err)
	require.Len(t, digests, 1)
	assert.True(t, digests[0].ReadAt.Valid, "digest should be marked read after daemon runSync")
}

func TestDaemon_RunSyncContextCancelled(t *testing.T) {
	// When context is cancelled during sync, pipelines should be skipped. The
	// shutdown lands while the Slack sync is searching.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	base := testMux()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search.messages" {
			cancel()
		}
		base.ServeHTTP(w, r)
	})
	var syncCount atomic.Int32
	orch, _ := newStatusTrackingOrchestrator(t, mux, &syncCount)

	dir := t.TempDir()
	t.Setenv("HOME", dir)
	wsDir := dir + "/.local/share/watchtower/test-ws"
	require.NoError(t, os.MkdirAll(wsDir, 0o755))

	cfg := &config.Config{
		ActiveWorkspace: "test-ws",
		Workspaces: map[string]*config.WorkspaceConfig{
			"test-ws": {SlackToken: "xoxp-test"},
		},
		Sync: config.SyncConfig{
			PollInterval: 10 * time.Second,
			SyncOnWake:   false,
		},
		Digest: config.DigestConfig{Enabled: true, MinMessages: 1},
	}

	d := newDaemon(orch, cfg)
	logs := &lockedLog{}
	d.SetLogger(log.New(logs, "", 0))

	err := d.Run(ctx)
	assert.NoError(t, err)
	assert.Equal(t, int32(1), syncCount.Load(), "the one cycle the shutdown cut")
	assert.Equal(t, 1, logs.count("source syncs stopped by shutdown, skipping pipelines"))
}

func TestDaemon_RunSyncWithPeopleThrottle(t *testing.T) {
	// Test that people pipeline respects the 24h throttle.
	var syncCount atomic.Int32
	orch, _ := newTestOrchestrator(t, &syncCount)

	dir := t.TempDir()
	t.Setenv("HOME", dir)
	wsDir := dir + "/.local/share/watchtower/test-ws"
	require.NoError(t, os.MkdirAll(wsDir, 0o755))

	database := db.OpenTestDB(t)

	cfg := &config.Config{
		ActiveWorkspace: "test-ws",
		Workspaces: map[string]*config.WorkspaceConfig{
			"test-ws": {SlackToken: "xoxp-test"},
		},
		Sync: config.SyncConfig{
			PollInterval: 10 * time.Second,
			SyncOnWake:   false,
		},
		Digest: config.DigestConfig{Enabled: true, MinMessages: 1},
	}

	gen := &mockGenerator{}
	l := log.New(os.Stderr, "[test] ", 0)
	peoplePipe := guide.New(database, cfg, gen, l)

	d := newDaemon(orch, cfg)
	d.SetLogger(l)
	d.SetPeoplePipeline(peoplePipe)
	// Set lastPeople to recent time — pipeline should be skipped
	d.lastPeople = time.Now()

	err := runDaemonCycles(t, d, 1)
	assert.NoError(t, err)
}

func TestDaemon_MinPollInterval(t *testing.T) {
	// A sync writes last_sync.json and the heartbeat under WorkspaceDir(),
	// which is derived from HOME — keep those out of the real workspace dir.
	t.Setenv("HOME", t.TempDir())
	var syncCount atomic.Int32
	orch, _ := newTestOrchestrator(t, &syncCount)

	cfg := &config.Config{
		Sync: config.SyncConfig{
			PollInterval: 1 * time.Nanosecond, // too small, should use default
			SyncOnWake:   false,
		},
	}

	d := newDaemon(orch, cfg)
	d.SetLogger(log.New(os.Stderr, "[test-daemon] ", 0))

	err := runDaemonCycles(t, d, 1)
	assert.NoError(t, err)
	// Should still have run at least the initial sync
	assert.GreaterOrEqual(t, syncCount.Load(), int32(1))
}

func TestDaemon_UnsnoozeExpiredTasks(t *testing.T) {
	var syncCount atomic.Int32
	orch, _ := newTestOrchestrator(t, &syncCount)

	dir := t.TempDir()
	t.Setenv("HOME", dir)
	wsDir := dir + "/.local/share/watchtower/test-ws"
	require.NoError(t, os.MkdirAll(wsDir, 0o755))

	database := db.OpenTestDB(t)

	// Create a snoozed task with expired snooze_until.
	_, err := database.CreateTarget(db.Target{
		Text:        "Expired snooze",
		Status:      "snoozed",
		Priority:    "medium",
		Ownership:   "mine",
		SnoozeUntil: "2020-01-01",
		SourceType:  "manual",
	})
	require.NoError(t, err)

	// Create a snoozed task with future snooze_until.
	_, err = database.CreateTarget(db.Target{
		Text:        "Future snooze",
		Status:      "snoozed",
		Priority:    "medium",
		Ownership:   "mine",
		SnoozeUntil: "2099-12-31",
		SourceType:  "manual",
	})
	require.NoError(t, err)

	cfg := &config.Config{
		ActiveWorkspace: "test-ws",
		Workspaces: map[string]*config.WorkspaceConfig{
			"test-ws": {SlackToken: "xoxp-test"},
		},
		Sync: config.SyncConfig{
			PollInterval: 10 * time.Second,
			SyncOnWake:   false,
		},
	}

	d := newDaemon(orch, cfg)
	d.SetLogger(log.New(os.Stderr, "[test-daemon] ", 0))
	d.SetDB(database)

	err = runDaemonCycles(t, d, 1)
	assert.NoError(t, err)

	// Verify: expired task should be unsnoozed.
	task1, err := database.GetTargetByID(1)
	require.NoError(t, err)
	assert.Equal(t, "todo", task1.Status)
	assert.Equal(t, "", task1.SnoozeUntil)

	// Verify: future task should still be snoozed.
	task2, err := database.GetTargetByID(2)
	require.NoError(t, err)
	assert.Equal(t, "snoozed", task2.Status)
	assert.Equal(t, "2099-12-31", task2.SnoozeUntil)
}

func TestDaemon_NotifiesDueTargets(t *testing.T) {
	var syncCount atomic.Int32
	orch, _ := newTestOrchestrator(t, &syncCount)

	dir := t.TempDir()
	t.Setenv("HOME", dir)
	wsDir := dir + "/.local/share/watchtower/test-ws"
	require.NoError(t, os.MkdirAll(wsDir, 0o755))

	database := db.OpenTestDB(t)

	id, err := database.CreateTarget(db.Target{
		Text:       "Send reminder",
		Status:     "todo",
		Priority:   "high",
		Ownership:  "mine",
		DueDate:    "2020-01-01T12:00",
		SourceType: "manual",
	})
	require.NoError(t, err)

	cfg := &config.Config{
		ActiveWorkspace: "test-ws",
		Workspaces: map[string]*config.WorkspaceConfig{
			"test-ws": {SlackToken: "xoxp-test"},
		},
		Sync: config.SyncConfig{
			PollInterval: 10 * time.Second,
			SyncOnWake:   false,
		},
	}

	d := newDaemon(orch, cfg)
	d.SetLogger(log.New(os.Stderr, "[test-daemon] ", 0))
	d.SetDB(database)

	err = runDaemonCycles(t, d, 1)
	assert.NoError(t, err)

	// Inbox should now contain a target_due row pointing back to the target.
	var trigger string
	var targetID int64
	err = database.QueryRow(
		`SELECT trigger_type, target_id FROM inbox_items WHERE target_id = ?`, id,
	).Scan(&trigger, &targetID)
	require.NoError(t, err)
	assert.Equal(t, "target_due", trigger)
	assert.Equal(t, id, targetID)
}

// fakeDayPlanRunner implements DayPlanRunner for testing. Run inserts a real
// plan row into database so the dedup check in shouldRunDayPlan fires on the
// second call. Setting alwaysFail makes Run return an error instead — a real
// failure that persists no plan row, exercising the backoff-budget path
// (see daemon_backoff_test.go).
type fakeDayPlanRunner struct {
	database    *db.DB
	runCalls    int
	detectCalls int
	syncCalls   int
	alwaysFail  bool
}

func (f *fakeDayPlanRunner) Run(_ context.Context, opts dayplan.RunOptions) (*db.DayPlan, error) {
	f.runCalls++
	if f.alwaysFail {
		return nil, fmt.Errorf("fake day-plan generation failure")
	}
	if f.database != nil {
		plan := &db.DayPlan{
			UserID:          opts.UserID,
			PlanDate:        opts.Date,
			Status:          "active",
			GeneratedAt:     time.Now(),
			FeedbackHistory: "[]",
		}
		_, _ = f.database.UpsertDayPlan(plan)
	}
	return nil, nil
}

func (f *fakeDayPlanRunner) DetectConflicts(_ context.Context, _, _ string) error {
	f.detectCalls++
	return nil
}

func (f *fakeDayPlanRunner) SyncCalendarItemsForDate(_ context.Context, _, _ string) error {
	f.syncCalls++
	return nil
}

func (f *fakeDayPlanRunner) AccumulatedUsage() (int, int, float64, int) {
	return 0, 0, 0, 0
}

func (f *fakeDayPlanRunner) LastPromptNote() string { return "" }

func TestDaemon_RunsDayPlanAfterBriefing(t *testing.T) {
	orch, cfg, _ := testDaemonWithTempHome(t)

	dir := t.TempDir()
	t.Setenv("HOME", dir)
	wsDir := dir + "/.local/share/watchtower/test-ws"
	require.NoError(t, os.MkdirAll(wsDir, 0o755))

	database := db.OpenTestDB(t)

	// Seed workspace + current user so shouldRunDayPlan can resolve a userID.
	require.NoError(t, database.UpsertWorkspace(db.Workspace{
		ID:     "T024BE7LD",
		Name:   "test-ws",
		Domain: "test-ws",
	}))
	_, acctErr := database.CreateSlackAccount(db.SlackAccount{CurrentUserID: "U001"})
	require.NoError(t, acctErr)
	cfg.DayPlan = config.DayPlanConfig{Enabled: true}

	fp := &fakeDayPlanRunner{database: database}

	d := newDaemon(orch, cfg)
	d.SetLogger(log.New(os.Stderr, "[test-dayplan] ", 0))
	d.SetDB(database)
	d.SetDayPlanPipeline(fp)

	testTime := time.Date(2026, 4, 23, 8, 0, 0, 0, time.Local)

	// First call: hour matches, no plan → Run should be called once.
	d.runDayPlanPhase(context.Background(), testTime, d.dayPlanOwner(testTime))
	assert.Equal(t, 1, fp.runCalls, "Run should be called once on first invocation")

	// Second call same day: plan now exists (fake inserted it) → dedup, not called again.
	d.runDayPlanPhase(context.Background(), testTime.Add(time.Hour), d.dayPlanOwner(testTime.Add(time.Hour)))
	assert.Equal(t, 1, fp.runCalls, "Run should not be called again on same day")
}

func TestDaemon_DayPlanConflictPhase(t *testing.T) {
	orch, cfg, _ := testDaemonWithTempHome(t)
	cfg.DayPlan.Enabled = true

	dir := t.TempDir()
	t.Setenv("HOME", dir)
	wsDir := dir + "/.local/share/watchtower/test-ws"
	require.NoError(t, os.MkdirAll(wsDir, 0o755))

	database := db.OpenTestDB(t)

	require.NoError(t, database.UpsertWorkspace(db.Workspace{
		ID:     "T024BE7LD",
		Name:   "test-ws",
		Domain: "test-ws",
	}))
	_, acctErr := database.CreateSlackAccount(db.SlackAccount{CurrentUserID: "U001"})
	require.NoError(t, acctErr)
	// Insert a plan so conflict phase has something to work on.
	testDate := "2026-04-23"
	plan := &db.DayPlan{
		UserID:          "U001",
		PlanDate:        testDate,
		Status:          "active",
		GeneratedAt:     time.Now(),
		FeedbackHistory: "[]",
	}
	_, err := database.UpsertDayPlan(plan)
	require.NoError(t, err)

	fp := &fakeDayPlanRunner{database: database}

	d := newDaemon(orch, cfg)
	d.SetLogger(log.New(os.Stderr, "[test-dayplan-conflict] ", 0))
	d.SetDB(database)
	d.SetDayPlanPipeline(fp)

	testTime := time.Date(2026, 4, 23, 10, 0, 0, 0, time.Local)
	d.runDayPlanConflictPhase(context.Background(), testTime, d.dayPlanOwner(testTime))

	assert.Equal(t, 1, fp.syncCalls, "SyncCalendarItemsForDate should be called once")
	assert.Equal(t, 1, fp.detectCalls, "DetectConflicts should be called once")
}

func TestDaemon_DayPlanNilPipeline(t *testing.T) {
	orch, cfg, _ := testDaemonWithTempHome(t)

	d := newDaemon(orch, cfg)
	d.SetLogger(log.New(os.Stderr, "[test-nil-dayplan] ", 0))

	// Should not panic when pipeline is nil.
	testTime := time.Date(2026, 4, 23, 8, 0, 0, 0, time.Local)
	d.runDayPlanPhase(context.Background(), testTime, d.dayPlanOwner(testTime))
	d.runDayPlanConflictPhase(context.Background(), testTime, d.dayPlanOwner(testTime))
}

// TestDaemon_RunSyncInvokesAllTrackedPhases is a regression guard against
// silent removal of phase methods from runSync. It wires every pipeline that
// records to pipeline_runs (digests, tracks, people, inbox) and asserts each
// shows up in pipeline_runs after a single runSync — so deleting a phase call
// (or breaking trackedPipelineRun) fails this test instead of slipping through.
//
// briefing/day_plan are not asserted here because they have additional
// runtime gates (Hour, lastBriefing, current user, prior plan absence) that
// have their own focused tests; this test concentrates on the four phases
// that should always run on a fresh DB with messages present (people also
// needs active users and a situation in its window, or it skips untracked).
func TestDaemon_RunSyncInvokesAllTrackedPhases(t *testing.T) {
	var syncCount atomic.Int32
	orch, _ := newTestOrchestrator(t, &syncCount)

	dir := t.TempDir()
	t.Setenv("HOME", dir)
	wsDir := dir + "/.local/share/watchtower/test-ws"
	require.NoError(t, os.MkdirAll(wsDir, 0o755))

	database := db.OpenTestDB(t)

	// Seed a workspace + channel + a single message so phaseChannelDigests
	// has work; tracks/people then run on the resulting digest signals.
	require.NoError(t, database.UpsertWorkspace(db.Workspace{
		ID: "T024BE7LD", Name: "test-ws", Domain: "test-ws",
	}))
	_, acctErr := database.CreateSlackAccount(db.SlackAccount{CurrentUserID: "U001"})
	require.NoError(t, acctErr)
	require.NoError(t, database.EnsureChannel("C1", "general", "public", ""))
	require.NoError(t, database.UpsertMessage(db.Message{
		ChannelID: "C1", TS: "1700000000.000001", TSUnix: 1700000000.000001,
		UserID: "U002", Text: "hello world",
	}))
	// Active users and a digest situation inside people's window: a people
	// cycle with no data skips before trackedPipelineRun.
	seedFirstRunMessages(t, database)
	seedFirstRunSituation(t, database)

	cfg := &config.Config{
		ActiveWorkspace: "test-ws",
		Workspaces: map[string]*config.WorkspaceConfig{
			"test-ws": {SlackToken: "xoxp-test"},
		},
		Sync:   config.SyncConfig{PollInterval: 10 * time.Second},
		Digest: config.DigestConfig{Enabled: true, MinMessages: 1},
		// Tracks/People/Inbox now each need their own Enabled flag (Task 3
		// demoted digest.enabled from a master switch to a per-phase gate) —
		// without these, the phases below stay wired but the daemon gate
		// skips them before trackedPipelineRun ever runs.
		Tracks: config.TracksConfig{Enabled: true},
		People: config.PeopleConfig{Enabled: true},
		Inbox:  config.InboxConfig{Enabled: true},
	}

	gen := &mockGenerator{}
	l := log.New(os.Stderr, "[phase-test] ", 0)

	d := newDaemon(orch, cfg)
	d.SetLogger(l)
	d.SetDB(database)
	d.SetDigestPipeline(digest.New(database, cfg, gen, l))
	d.SetTracksPipeline(tracks.New(database, cfg, gen, l))
	d.SetPeoplePipeline(guide.New(database, cfg, gen, l))
	d.SetInboxPipeline(inbox.New(database, cfg, gen, l))

	// Force people pipeline past its 24h throttle.
	d.lastPeople = time.Time{}

	d.runSync(context.Background(), context.Background())

	// phaseSlackSync must have run.
	assert.GreaterOrEqual(t, syncCount.Load(), int32(1), "phaseSlackSync did not run")

	runs, err := database.GetPipelineRuns(50)
	require.NoError(t, err)
	seen := make(map[string]bool, len(runs))
	for _, r := range runs {
		seen[r.Pipeline] = true
	}
	for _, name := range []string{"digests", "tracks", "people", "inbox"} {
		assert.Truef(t, seen[name], "expected pipeline_runs row for %q (phase method missing from runSync?)", name)
	}
}

func TestPhaseGmailSyncNilGuard(t *testing.T) {
	d := newQuietDaemon(t)
	// No syncer set — must be a no-op, not a panic.
	d.phaseGmailSync(context.Background())
}

// TestDaemon_ManualTriggerCausesSync covers the `watchtower sync --now` path
// end to end at the loop level: a trigger arriving between polls must start a
// sync, and the heartbeat file the tray reads must be left idle afterwards.
// HOME is redirected because config.WorkspaceDir() is derived from it.
func TestDaemon_ManualTriggerCausesSync(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	var syncCount atomic.Int32
	orch, _ := newTestOrchestrator(t, &syncCount)

	cfg := &config.Config{
		Sync: config.SyncConfig{
			PollInterval: 10 * time.Second, // long, so only the trigger fires
			SyncOnWake:   false,
		},
	}

	d := newDaemon(orch, cfg)
	d.SetLogger(log.New(os.Stderr, "[test-daemon] ", 0))

	triggerCh := make(chan struct{}, 1)
	d.triggerCh = triggerCh

	// Trigger once the initial sync is observed, then wait for the triggered
	// sync. runDaemonUntil returns only after Run has, so the heartbeat
	// read below sees the finished sync.
	require.NoError(t, runDaemonUntil(t, d, func() bool {
		if syncCount.Load() >= 1 {
			select {
			case triggerCh <- struct{}{}:
			default:
			}
		}
		return syncCount.Load() >= 2
	}), "manual trigger should cause an additional sync")

	progress, err := sync.ReadSyncProgress(filepath.Join(cfg.WorkspaceDir(), "sync_progress.json"))
	require.NoError(t, err, "a sync must publish the heartbeat the tray reads")
	assert.False(t, progress.IsSyncing(time.Now()), "heartbeat must be idle once the sync finished")
}

// TestDaemon_ClosedTriggerChannelDoesNotSpinSyncs pins the shutdown shape:
// WatchTrigger and WatchWake close their channel once ctx is cancelled, and a
// closed channel is always ready in a select. Before this, the loop drew
// "trigger received" on every iteration until the random select pick finally
// landed on ctx.Done(), re-entering runSync several times on the dead ctx —
// each one writing a "context canceled" pipeline_runs row and overwriting
// last_sync.json with a bogus result. The channel is closed while ctx is
// still alive: a correct loop drops it and runs exactly the initial sync.
func TestDaemon_ClosedTriggerChannelDoesNotSpinSyncs(t *testing.T) {
	for _, tc := range []struct {
		name    string
		wire    func(d *Daemon, ch chan struct{})
		dropped func(d *Daemon) bool
	}{
		{"trigger", func(d *Daemon, ch chan struct{}) { d.triggerCh = ch }, func(d *Daemon) bool { return d.triggerCh == nil }},
		{"wake", func(d *Daemon, _ chan struct{}) {
			wake := make(chan time.Duration)
			close(wake)
			d.wakeCh = wake
		}, func(d *Daemon) bool { return d.wakeCh == nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())

			var syncCount atomic.Int32
			orch, _ := newTestOrchestrator(t, &syncCount)
			cfg := &config.Config{Sync: config.SyncConfig{PollInterval: 10 * time.Second}}
			d := newDaemon(orch, cfg)
			d.SetLogger(log.New(io.Discard, "", 0))

			ch := make(chan struct{}, 1)
			tc.wire(d, ch)
			close(ch)

			// No time window: the loop sits in its select while the initial
			// cycle runs, with the closed channel the only ready case, so it
			// drops the channel before the cycle ends. A loop that kept
			// reading it never drops it — and starts a cycle per read.
			require.NoError(t, runDaemonCycles(t, d, 1))
			assert.True(t, tc.dropped(d), "the closed %s channel is dropped, not read as an endless stream of events", tc.name)
			assert.Equal(t, int32(1), syncCount.Load(), "a closed %s channel must not be read as an endless stream of events", tc.name)
		})
	}
}

// TestSyncHeartbeat_PublishesLiveProgress pins the other half: while a sync is
// running the file says so, with the phase named. Before this, a sync in
// progress was invisible outside the daemon process.
func TestSyncHeartbeat_PublishesLiveProgress(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	orch, _ := newTestOrchestrator(t, new(atomic.Int32))
	cfg := &config.Config{Sync: config.SyncConfig{PollInterval: time.Second}}
	d := newDaemon(orch, cfg)
	d.SetLogger(log.New(io.Discard, "", 0))

	stop := d.startSyncHeartbeat(orch)
	progress, err := sync.ReadSyncProgress(d.syncProgressPath())
	stop()
	require.NoError(t, err, "starting a sync must publish a heartbeat immediately")
	assert.True(t, progress.IsSyncing(time.Now()), "heartbeat should report an active sync")
	assert.NotEmpty(t, progress.Phase, "heartbeat should name the phase")

	d.writeSyncProgress(sync.IdleProgress())
	progress, err = sync.ReadSyncProgress(d.syncProgressPath())
	require.NoError(t, err)
	assert.False(t, progress.IsSyncing(time.Now()))
}

// startGatedHeartbeat starts d's sync heartbeat with each ticker beat handed
// to the test: next returns once the beat after the call has written — so its
// write saw everything the test did before calling next. stop ends the
// heartbeat; the cleanup calls it too.
func startGatedHeartbeat(t *testing.T, d *Daemon, o *sync.Orchestrator) (next, stop func()) {
	t.Helper()
	beats, quit := make(chan struct{}), make(chan struct{})
	d.heartbeatBeat = func() {
		select {
		case beats <- struct{}{}:
		case <-quit:
		}
	}
	stopBeat := d.startSyncHeartbeat(o)
	var once gosync.Once
	stop = func() { once.Do(func() { close(quit); stopBeat() }) }
	t.Cleanup(stop)
	// A beat blocked in the hand-off may have written before the call; the
	// one after it wrote after the call.
	next = func() { <-beats; <-beats }
	return next, stop
}

// A heartbeat whose Slack progress moved stamps the cycle's fetch progress,
// so Sync Now never restarts a long sync that is still moving; a beat with
// nothing new leaves the stamp, so a stuck one still reads as stalled.
func TestSyncHeartbeat_StampsFetchProgressOnlyWhenItMoves(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	prev := syncHeartbeatInterval
	syncHeartbeatInterval = 2 * time.Millisecond
	t.Cleanup(func() { syncHeartbeatInterval = prev })

	orch, _ := newTestOrchestrator(t, new(atomic.Int32))
	d := newDaemon(orch, &config.Config{Sync: config.SyncConfig{PollInterval: time.Second}})
	d.SetLogger(log.New(io.Discard, "", 0))
	mono := &fakeMono{}
	d.loopMono = mono.now

	nextBeat, _ := startGatedHeartbeat(t, d, orch)
	assert.Zero(t, d.fetchStalledFor(), "the first beat stamps the progress")

	mono.advance(time.Minute)
	for range 3 {
		nextBeat() // beats with nothing new
	}
	assert.Equal(t, time.Minute, d.fetchStalledFor(), "a beat with nothing new leaves the stamp")

	orch.Progress().AddMessages(1)
	nextBeat()
	assert.Zero(t, d.fetchStalledFor(), "a beat stamping the moved progress")
}

// A Retry-After hold the run waits on counts as progress on every beat (the
// run is waiting, not stuck); once the hold has ended it no longer does, so
// a run stuck after it reads as stalled again.
func TestSyncHeartbeat_ExpiredHoldIsNoProgress(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	prev := syncHeartbeatInterval
	syncHeartbeatInterval = 2 * time.Millisecond
	t.Cleanup(func() { syncHeartbeatInterval = prev })

	orch, _ := newTestOrchestrator(t, new(atomic.Int32))
	var hold atomic.Pointer[time.Time]
	live := time.Now().Add(time.Hour)
	hold.Store(&live)
	orch.Progress().SetRateLimitHold(func() time.Time { return *hold.Load() })
	d := newDaemon(orch, &config.Config{Sync: config.SyncConfig{PollInterval: time.Second}})
	d.SetLogger(log.New(io.Discard, "", 0))
	mono := &fakeMono{}
	d.loopMono = mono.now

	nextBeat, _ := startGatedHeartbeat(t, d, orch)
	mono.advance(time.Minute)
	nextBeat()
	assert.Zero(t, d.fetchStalledFor(), "a beat inside a live hold stamps the progress")

	ended := time.Now().Add(-time.Second)
	hold.Store(&ended)
	nextBeat() // the hold's end changed the snapshot once
	mono.advance(time.Minute)
	for range 3 {
		nextBeat()
	}
	assert.Equal(t, time.Minute, d.fetchStalledFor(), "an ended hold is no progress")
}

// The Slack passes that move no Progress counter — the read-state refresh
// (one conversations.info per channel, minutes at the rate limit), the
// deletion sweep, the inbox reactions — still make progress: every call
// Slack answers stamps it, even across a ResetAPIStats, so Sync Now never
// restarts (and repeated presses never livelock) such a pass.
func TestSyncHeartbeat_StampsFetchProgressOnAnsweredSlackCalls(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	prev := syncHeartbeatInterval
	syncHeartbeatInterval = 2 * time.Millisecond
	t.Cleanup(func() { syncHeartbeatInterval = prev })

	orch, _, client := newTestOrchestratorWithClient(t, new(atomic.Int32))
	d := newDaemon(orch, &config.Config{Sync: config.SyncConfig{PollInterval: time.Second}})
	d.SetLogger(log.New(io.Discard, "", 0))
	mono := &fakeMono{}
	d.loopMono = mono.now

	nextBeat, _ := startGatedHeartbeat(t, d, orch)
	snap := orch.Progress().Snapshot()
	for i := range 3 {
		mono.advance(manualRestartAfter)
		_, _ = client.GetChannelReadCursor(context.Background(), "C001") // answered, here with an error
		client.ResetAPIStats()
		nextBeat()
		assert.Zero(t, d.fetchStalledFor(), "a beat stamping read-state call %d", i+1)
	}
	assert.Equal(t, snap, orch.Progress().Snapshot(), "only API calls moved")
}

// A Slack sync cancelled by the loop (a sleep, a Sync Now restart) is no sync
// result: no last_sync.json, whose mtime the Desktop reads as "a sync
// finished", and no error row in pipeline_runs.
func TestPhaseSlackSync_CancelledRunWritesNoResult(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	orch, _ := newTestOrchestrator(t, new(atomic.Int32))
	cfg := &config.Config{
		ActiveWorkspace: "test-workspace",
		Workspaces:      map[string]*config.WorkspaceConfig{"test-workspace": {SlackToken: "xoxp-test-token"}},
	}
	d := newDaemon(orch, cfg)
	logs := &lockedLog{}
	d.SetLogger(log.New(logs, "", 0))
	d.db = db.OpenTestDB(t)

	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(errCycleSlept)
	syncErr, _ := d.phaseSlackSync(ctx)
	require.ErrorIs(t, syncErr, context.Canceled)

	_, err := os.Stat(filepath.Join(cfg.WorkspaceDir(), "last_sync.json"))
	assert.True(t, os.IsNotExist(err), "a cancelled run writes no last_sync.json")
	var errMsg string
	require.NoError(t, d.db.QueryRow(`SELECT COALESCE(error_msg, '') FROM pipeline_runs WHERE pipeline = 'slack-sync'`).Scan(&errMsg))
	assert.Empty(t, errMsg, "a cancelled run is no failed run")
	assert.Equal(t, 1, logs.count("slack sync: stopped by sleep"))
}

// TestInbox09_RevokedAccountSyncErrorDoesNotFreeze guards INBOX-09's
// revoked-token carve-out (owner-approved 2026-10-01): a revoked Slack
// account's sync error does not freeze the shared inbox watermark — it fails
// every cycle until reconnected, so freezing on it would stop every other
// account for good — while any other account's sync error still does.
func TestInbox09_RevokedAccountSyncErrorDoesNotFreeze(t *testing.T) {
	// BEHAVIOR INBOX-09 — see docs/inventory/inbox-pulse.md
	// Do not weaken or remove without explicit owner approval.
	t.Setenv("HOME", t.TempDir())
	revokedMux := http.NewServeMux()
	revokedMux.HandleFunc("/team.info", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid_auth"})
	})
	revokedDB := db.OpenTestDB(t)
	_, err := revokedDB.CreateSlackAccount(db.SlackAccount{}) // no team_id -> team.info is really called
	require.NoError(t, err)
	srv := httptest.NewServer(revokedMux)
	t.Cleanup(srv.Close)
	revokedOrch := sync.NewOrchestrator(revokedDB, watchtowerslack.NewClientWithAPIURLUnlimited("xoxp-test-token", srv.URL+"/"),
		&config.Config{Sync: config.SyncConfig{Workers: 1, InitialHistoryDays: 1}}, 1)
	revokedOrch.SetLogger(log.New(os.Stderr, "[test-revoked] ", 0))

	d := New(&config.Config{Sync: config.SyncConfig{PollInterval: time.Second}})
	d.SetLogger(log.New(os.Stderr, "[test-fanout] ", 0))
	d.SetOrchestrators([]*sync.Orchestrator{revokedOrch})
	syncErr, inboxErr := d.phaseSlackSync(context.Background())
	require.Error(t, syncErr)
	assert.NoError(t, inboxErr, "a revoked account alone must not freeze the inbox watermark")

	// A sibling failing for any other reason still freezes it.
	var failCount atomic.Int32
	failOrch, _ := newStatusTrackingOrchestrator(t, http.NewServeMux(), &failCount)
	d.SetOrchestrators([]*sync.Orchestrator{revokedOrch, failOrch})
	_, inboxErr = d.phaseSlackSync(context.Background())
	require.Error(t, inboxErr, "a non-revoked account's sync error must freeze the inbox watermark")
	assert.NotContains(t, inboxErr.Error(), "invalid_auth")
}

// TestInbox09_TeamMismatchSyncErrorDoesNotFreeze guards INBOX-09's
// team-mismatch carve-out (amended 2026-11-03, owner decision in ask #454):
// an account whose token is for another Slack team than its data
// (sync.ErrSlackTeamMismatch) fails every cycle until a Re-login, exactly
// like a revoked one, so its error alone does not freeze the shared inbox
// watermark — while a sibling's other sync error still does.
func TestInbox09_TeamMismatchSyncErrorDoesNotFreeze(t *testing.T) {
	// BEHAVIOR INBOX-09 — see docs/inventory/inbox-pulse.md
	// Do not weaken or remove without explicit owner approval.
	t.Setenv("HOME", t.TempDir())
	mux := http.NewServeMux()
	mux.HandleFunc("/team.info", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "team": map[string]any{"id": "T_OTHER", "name": "other", "domain": "other"}})
	})
	mismatchDB := db.OpenTestDB(t)
	// The legacy workspace names the home team; the row has no cached team,
	// so team.info is really called and answers another team.
	require.NoError(t, mismatchDB.UpsertWorkspace(db.Workspace{ID: "T_HOME", Name: "home"}))
	_, err := mismatchDB.CreateSlackAccount(db.SlackAccount{})
	require.NoError(t, err)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	mismatchOrch := sync.NewOrchestrator(mismatchDB, watchtowerslack.NewClientWithAPIURLUnlimited("xoxp-test-token", srv.URL+"/"),
		&config.Config{Sync: config.SyncConfig{Workers: 1, InitialHistoryDays: 1}}, 1)
	mismatchOrch.SetLogger(log.New(os.Stderr, "[test-mismatch] ", 0))

	d := New(&config.Config{Sync: config.SyncConfig{PollInterval: time.Second}})
	d.SetLogger(log.New(os.Stderr, "[test-fanout] ", 0))
	d.SetOrchestrators([]*sync.Orchestrator{mismatchOrch})
	syncErr, inboxErr := d.phaseSlackSync(context.Background())
	require.ErrorIs(t, syncErr, sync.ErrSlackTeamMismatch)
	assert.NoError(t, inboxErr, "a team-mismatched account alone must not freeze the inbox watermark")

	// A sibling failing for any other reason still freezes it.
	var failCount atomic.Int32
	failOrch, _ := newStatusTrackingOrchestrator(t, http.NewServeMux(), &failCount)
	d.SetOrchestrators([]*sync.Orchestrator{mismatchOrch, failOrch})
	_, inboxErr = d.phaseSlackSync(context.Background())
	require.Error(t, inboxErr, "a sibling's other sync error must freeze the inbox watermark")
	assert.NotErrorIs(t, inboxErr, sync.ErrSlackTeamMismatch)
}

// TestInbox09_RateLimitedSearchFreezes: a Slack-throttled search ends the
// account's sync with no error but with messages left unfetched — that must
// still freeze the inbox watermark, or the retried messages land behind it.
func TestInbox09_RateLimitedSearchFreezes(t *testing.T) {
	// BEHAVIOR INBOX-09 — see docs/inventory/inbox-pulse.md
	// Do not weaken or remove without explicit owner approval.
	t.Setenv("HOME", t.TempDir())
	mux := http.NewServeMux()
	mux.HandleFunc("/search.messages", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	var count atomic.Int32
	orch, _ := newStatusTrackingOrchestrator(t, mux, &count)
	d := New(&config.Config{Sync: config.SyncConfig{PollInterval: time.Second}})
	d.SetLogger(log.New(os.Stderr, "[test-ratelimit] ", 0))
	d.SetOrchestrators([]*sync.Orchestrator{orch})

	syncErr, inboxErr := d.phaseSlackSync(context.Background())
	require.NoError(t, syncErr, "a rate limit ends the cycle cleanly")
	require.Error(t, inboxErr)
	assert.Contains(t, inboxErr.Error(), "search sync incomplete")
}

// TestInbox09_RunSyncBoundsAndFreezesInboxWatermark drives the daemon cycle
// end to end: runSync hands the inbox the instant the cycle's sync started
// (captured before any source synced), so the watermark stops at that − 30
// min however long the cycle ran, and a failed account sync freezes it.
func TestInbox09_RunSyncBoundsAndFreezesInboxWatermark(t *testing.T) {
	// BEHAVIOR INBOX-09 — see docs/inventory/inbox-pulse.md
	// Do not weaken or remove without explicit owner approval.
	t.Setenv("HOME", t.TempDir())
	// The sync-start clock is the test's: the Slack search moves it 2 s, as a
	// slow sync would move the real one, so a start read after any source
	// synced would land past base.
	// An hour back, so a watermark read off the real clock cannot match.
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	var clock atomic.Int64
	clock.Store(base.UnixNano())
	slow := http.NewServeMux()
	baseMux := testMux()
	slow.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search.messages" {
			clock.Add(int64(2 * time.Second))
		}
		baseMux.ServeHTTP(w, r)
	})
	newCycle := func(mux *http.ServeMux) (*Daemon, *db.DB) {
		var count atomic.Int32
		orch, database := newStatusTrackingOrchestrator(t, mux, &count)
		_, err := database.Exec(`UPDATE slack_accounts SET current_user_id = 'U001'`)
		require.NoError(t, err)
		require.NoError(t, database.SetInboxLastProcessedTS(1000))
		cfg := &config.Config{
			Sync:  config.SyncConfig{PollInterval: time.Second},
			Inbox: config.InboxConfig{Enabled: true},
		}
		l := log.New(os.Stderr, "[test-inbox-cycle] ", 0)
		d := newDaemon(orch, cfg)
		d.SetLogger(l)
		d.SetDB(database)
		d.SetInboxPipeline(inbox.New(database, cfg, nil, l))
		d.syncStartClock = func() time.Time { return time.Unix(0, clock.Load()) }
		return d, database
	}

	d, database := newCycle(slow)
	d.runSync(context.Background(), context.Background())
	require.Greater(t, clock.Load(), base.UnixNano(), "the Slack sync searched, moving the clock")
	wm, err := database.GetInboxLastProcessedTS()
	require.NoError(t, err)
	assert.Equal(t, float64(base.Add(-30*time.Minute).Unix()), wm,
		"a clean cycle advances the watermark to the cycle's sync start − 30 min, not to a later instant − 30 min")

	d, database = newCycle(http.NewServeMux()) // every Slack call fails
	d.runSync(context.Background(), context.Background())
	wm, err = database.GetInboxLastProcessedTS()
	require.NoError(t, err)
	assert.Equal(t, 1000.0, wm, "a failed account sync freezes the watermark")
}

// A daemon start fails the pipeline_runs rows a killed process left in
// 'running': every earlier daemon run whatever its age (the daemon is a
// singleton, so nothing else writes those), and another source's run only once
// it is past stalePipelineRunAfter (a live CLI may still own a recent one).
func TestDaemon_StartReapsAbandonedPipelineRuns(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	database := db.OpenTestDB(t)
	create := func(source string, age time.Duration) int64 {
		id, err := database.CreatePipelineRun("memory", source, "auto")
		require.NoError(t, err)
		_, err = database.Exec(`UPDATE pipeline_runs SET started_at=? WHERE id=?`,
			time.Now().Add(-age).UTC().Format("2006-01-02T15:04:05Z"), id)
		require.NoError(t, err)
		return id
	}
	daemonRecent := create("daemon", time.Minute)
	cliOld := create("cli", stalePipelineRunAfter+time.Hour)
	cliRecent := create("cli", time.Hour)

	d := newDaemon(nil, &config.Config{Sync: config.SyncConfig{PollInterval: 10 * time.Second}})
	d.SetLogger(log.New(io.Discard, "", 0))
	d.SetDB(database)
	require.NoError(t, runDaemonCycles(t, d, 1)) // the reap runs before the first cycle

	status := func(id int64) string {
		var s string
		require.NoError(t, database.QueryRow(`SELECT status FROM pipeline_runs WHERE id=?`, id).Scan(&s))
		return s
	}
	assert.Equal(t, "error", status(daemonRecent), "a previous daemon's run is an orphan however young")
	assert.Equal(t, "error", status(cliOld), "an abandoned CLI run is failed once past the window")
	assert.Equal(t, "running", status(cliRecent), "a recent CLI run is left to the process that may own it")
}

// Sync Now while the Slack sync waits out a long Retry-After hold — no call
// answered, no counter moving for minutes — is queued: the heartbeat counts
// a run held by the rate limit as progressing, so the restart never kills a
// fetch that is only waiting for its turn.
func TestManualTrigger_DoesNotRestartWhileRateLimited(t *testing.T) {
	prev := syncHeartbeatInterval
	syncHeartbeatInterval = 2 * time.Millisecond
	t.Cleanup(func() { syncHeartbeatInterval = prev })
	h := startLoop(t, loopOpts{syncOnWake: true, blockFirst: true})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "600")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	t.Cleanup(srv.Close)
	client := watchtowerslack.NewClientWithAPIURLUnlimited("xoxp-test-token", srv.URL+"/")
	orch := sync.NewOrchestrator(db.OpenTestDB(t), client, &config.Config{}, 1)

	recv(t, h.probe.started, "the initial cycle")
	h.probe.block.Store(false)
	h.inSlackSync()
	// The 429 sets a 10-minute hold; a deadline already reached returns at
	// once instead of waiting it out.
	client.SetDeadline(time.Now())
	_, err := client.GetChannelReadCursor(context.Background(), "C001")
	require.ErrorIs(t, err, watchtowerslack.ErrFetchDeadline)
	require.False(t, client.HoldUntil().IsZero())

	nextBeat, stopBeat := startGatedHeartbeat(t, h.d, orch)
	for range 3 {
		h.mono.advance(manualRestartAfter)
		nextBeat()
		require.Zero(t, h.d.fetchStalledFor(), "a beat stamping the held run")
		h.pressSyncNow(t, logQueuedFetching)
	}
	stopBeat()
	assert.Zero(t, h.logs.count("afresh"), "a run held by the rate limit is not restarted")

	h.releaseProbe(t)
	recv(t, h.probe.started, "the queued cycle")
	h.stop(t)
	assert.Empty(t, h.probe.cancelled, "no cycle was cancelled before shutdown")
}
