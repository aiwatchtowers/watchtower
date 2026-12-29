package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	gosync "sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/gmail"
	"watchtower/internal/guide"
	"watchtower/internal/harness/copilot"
	"watchtower/internal/historybackfill"
	"watchtower/internal/ideas"
	"watchtower/internal/inbox"
	"watchtower/internal/llmusage"
	"watchtower/internal/memory"
	"watchtower/internal/providers"
	watchtowerslack "watchtower/internal/slack"
	"watchtower/internal/sync"
)

// newBackfillDaemon is a daemon over a test DB with a temp HOME and an
// existing workspace dir (the stamp file and the digest lock live there).
func newBackfillDaemon(t *testing.T) (*Daemon, *db.DB, *bytes.Buffer) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test-ws"}
	cfg.Sync.BackfillDays = 30
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o755))
	database := db.OpenTestDB(t)
	d := New(cfg)
	var buf bytes.Buffer
	d.SetLogger(log.New(&buf, "", 0))
	d.SetDB(database)
	return d, database, &buf
}

func pipelineRunNames(t *testing.T, database *db.DB) []string {
	t.Helper()
	rows, err := database.Query(`SELECT pipeline FROM pipeline_runs ORDER BY id`)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name))
		out = append(out, name)
	}
	require.NoError(t, rows.Err())
	return out
}

func TestStartHistoryBackfill_FromFirstSync(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	from := time.Now().Add(-3 * 24 * time.Hour).Truncate(time.Second)

	before := time.Now()
	d.startHistoryBackfill("slack", 1, from)

	rows, err := database.ListHistoryBackfills()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	r := rows[0]
	assert.Equal(t, "slack", r.SourceKind)
	assert.Equal(t, int64(1), r.AccountID)
	assert.Equal(t, float64(from.Unix()), r.UpperTS)
	assert.Equal(t, float64(from.Unix()), r.ReachedTS)
	assert.Equal(t, "running", r.Status)
	wantFloor := float64(before.AddDate(0, 0, -30).Unix())
	assert.InDelta(t, wantFloor, r.FloorTS, 5, "floor is now − backfill_days")

	// A repeat (R13: every first-sync report) is harmless.
	d.startHistoryBackfill("slack", 1, from.Add(time.Hour))
	rows, err = database.ListHistoryBackfills()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, float64(from.Unix()), rows[0].UpperTS)
}

func TestStartHistoryBackfill_OffOrAlreadyDeep(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)

	d.config.Sync.BackfillDays = 0
	d.startHistoryBackfill("slack", 1, time.Now().Add(-3*24*time.Hour))

	d.config.Sync.BackfillDays = 30
	d.startHistoryBackfill("gmail", 2, time.Now().AddDate(0, 0, -31))

	rows, err := database.ListHistoryBackfills()
	require.NoError(t, err)
	assert.Empty(t, rows)
}

func TestPhaseMemory_SkipsWhileBackfillActive(t *testing.T) {
	d, database, buf := newBackfillDaemon(t)
	d.config.Memory = enabledMemoryConfig()
	opens := 0
	d.SetMemoryPipelineOpener(func() (*memory.Pipeline, error) {
		opens++
		return nil, fmt.Errorf("vault unavailable in test")
	})
	_, err := database.StartHistoryBackfill("slack", 1, 0, 100, time.Now())
	require.NoError(t, err)

	d.phaseMemory(context.Background())
	assert.Equal(t, 0, opens, "memory waits while a backfill runs")
	assert.Equal(t, 1, strings.Count(buf.String(), "memory: waiting for the history backfill"))

	rows, err := database.ListHistoryBackfills()
	require.NoError(t, err)
	require.NoError(t, database.AdvanceHistoryBackfill(rows[0].ID, 0, time.Now()))
	d.phaseMemory(context.Background())
	assert.Equal(t, 1, opens, "a done backfill lets memory run")
}

// #578: a paused row (a revoked account) never holds memory, and a running
// row holds it for at most memoryBackfillWaitMax after it started.
func TestPhaseMemory_NoWaitForPausedOrOverdueBackfill(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	d.config.Memory = enabledMemoryConfig()
	opens := 0
	d.SetMemoryPipelineOpener(func() (*memory.Pipeline, error) {
		opens++
		return nil, fmt.Errorf("vault unavailable in test")
	})
	started := time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)
	now := started.Add(time.Hour)
	d.memoryNow = func() time.Time { return now }
	_, err := database.StartHistoryBackfill("slack", 1, 0, 100, started)
	require.NoError(t, err)
	rows, err := database.ListHistoryBackfills()
	require.NoError(t, err)

	require.NoError(t, database.SetHistoryBackfillStatus(rows[0].ID, "paused", now))
	d.phaseMemory(context.Background())
	assert.Equal(t, 1, opens, "a paused backfill does not hold memory")

	require.NoError(t, database.SetHistoryBackfillStatus(rows[0].ID, "running", now))
	now = started.Add(memoryBackfillWaitMax - time.Minute)
	d.phaseMemory(context.Background())
	assert.Equal(t, 1, opens, "a running backfill holds memory inside the window")

	now = started.Add(memoryBackfillWaitMax + time.Minute)
	d.phaseMemory(context.Background())
	assert.Equal(t, 2, opens, "memory stops waiting after memoryBackfillWaitMax")
}

// #578: the cap is a literal dual-path value (FeatureReadiness.memoryBackfillWaitMax).
func TestMemoryBackfillWaitMax_Is24h(t *testing.T) {
	assert.Equal(t, 24*time.Hour, memoryBackfillWaitMax)
}

// #578: once a memory run has succeeded its watermark is past anything a
// backfill lands, so a source connected later never holds memory; neither
// does a running row under the kill switch.
func TestPhaseMemory_NoWaitAfterFirstRunOrWithKillSwitch(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	d.config.Memory = enabledMemoryConfig()
	opens := 0
	d.SetMemoryPipelineOpener(func() (*memory.Pipeline, error) {
		opens++
		return nil, fmt.Errorf("vault unavailable in test")
	})
	_, err := database.StartHistoryBackfill("slack", 1, 0, 100, time.Now())
	require.NoError(t, err)

	d.config.Sync.BackfillDays = 0
	d.phaseMemory(context.Background())
	assert.Equal(t, 1, opens, "the kill switch never holds memory")

	d.config.Sync.BackfillDays = 30
	d.phaseMemory(context.Background())
	assert.Equal(t, 1, opens, "a fresh install waits for the running row")

	failed, err := database.CreatePipelineRun("memory", "daemon", "auto")
	require.NoError(t, err)
	require.NoError(t, database.CompletePipelineRun(failed, 0, 0, 0, 0, 0, nil, nil, "boom"))
	d.phaseMemory(context.Background())
	assert.Equal(t, 1, opens, "a failed memory run is not a first run")

	done, err := database.CreatePipelineRun("memory", "daemon", "auto")
	require.NoError(t, err)
	require.NoError(t, database.CompletePipelineRun(done, 0, 0, 0, 0, 0, nil, nil, ""))
	d.phaseMemory(context.Background())
	assert.Equal(t, 2, opens, "an established install never waits for a new source")
}

// F3: a failing backfill query must not fail open — memory skips the cycle
// and the error is logged.
func TestPhaseMemory_SkipsWhenBackfillQueryFails(t *testing.T) {
	d, database, buf := newBackfillDaemon(t)
	d.config.Memory = enabledMemoryConfig()
	opens := 0
	d.SetMemoryPipelineOpener(func() (*memory.Pipeline, error) {
		opens++
		return nil, fmt.Errorf("vault unavailable in test")
	})
	_, err := database.Exec(`ALTER TABLE history_backfill RENAME TO history_backfill_gone`)
	require.NoError(t, err)

	d.phaseMemory(context.Background())
	assert.Equal(t, 0, opens, "memory does not run when the backfill state is unknown")
	assert.Contains(t, buf.String(), "memory: skipping cycle, history backfill check failed")
}

// countingGenerator answers every call with a valid digest and counts calls.
type countingGenerator struct {
	mu    gosync.Mutex
	calls int
}

func (g *countingGenerator) Generate(_ context.Context, _, _, _ string) (string, *digest.Usage, string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls++
	return `{"summary":"s","topics":[{"title":"t","summary":"s","decisions":[],"action_items":[],"situations":[],"key_messages":[]}]}`,
		&digest.Usage{Model: "m", Tokens: llmusage.Tokens{Input: 1, Output: 1}}, "", nil
}

func (g *countingGenerator) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls
}

// seedBackfillChunk seeds a two-day chunk 20 days back: five C1 messages for
// the window to digest and a C2 channel digest so the day's rollup has two.
func seedBackfillChunk(t *testing.T, database *db.DB) (from, to time.Time) {
	t.Helper()
	from = time.Now().UTC().AddDate(0, 0, -20).Truncate(24 * time.Hour)
	to = from.Add(48 * time.Hour)
	require.NoError(t, database.UpsertChannel(db.Channel{ID: "1:C1", Name: "alpha", Type: "public"}))
	require.NoError(t, database.UpsertUser(db.User{ID: "U1", Name: "alice", DisplayName: "Alice"}))
	for i := range 5 {
		require.NoError(t, database.UpsertMessage(db.Message{
			ChannelID: "1:C1", TS: fmt.Sprintf("%d.%06d", from.Unix()+3600+int64(i*60), i),
			UserID: "U1", Text: fmt.Sprintf("alpha-%d", i),
		}))
	}
	_, err := database.UpsertDigest(db.Digest{
		ChannelID: "1:C2", Type: "channel", PeriodFrom: float64(from.Unix()) + 7200,
		PeriodTo: float64(from.Unix()) + 7300, Summary: "s", MessageCount: 3, Model: "m",
	})
	require.NoError(t, err)
	return from, to
}

func TestHistoryBackfill_SlackSourceProcess(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	d.config.Digest = config.DigestConfig{Enabled: true, MinMessages: 3}
	gen := &countingGenerator{}
	d.SetDigestPipeline(digest.New(database, d.config, gen, d.logger))
	from, to := seedBackfillChunk(t, database)

	src := slackSource{id: 1, d: d}
	complete, err := src.Process(context.Background(), from, to)
	require.NoError(t, err)
	assert.True(t, complete)

	ch, err := database.GetDigests(db.DigestFilter{ChannelID: "1:C1", Type: "channel"})
	require.NoError(t, err)
	require.Len(t, ch, 1, "the window digested C1")
	daily, err := database.GetDigests(db.DigestFilter{Type: "daily"})
	require.NoError(t, err)
	assert.NotEmpty(t, daily, "the rollups ran after the window")
	calls := gen.count()

	d.config.Digest.Enabled = false
	complete, err = src.Process(context.Background(), from, to)
	require.NoError(t, err)
	assert.True(t, complete)
	assert.Equal(t, calls, gen.count(), "digests off: no AI call")
}

// A held ideas lock holds the chunk for the next cycle; any other lock
// error is a chunk failure.
func TestHistoryBackfill_GmailSourceLockErrors(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	d.config.Streams.Enabled = true
	d.SetIdeasPipeline(ideas.New(database, d.config, &mockGenerator{}, d.logger))
	src := gmailSource{d: d}
	from := time.Now().AddDate(0, 0, -20)

	release, err := ideas.AcquireBackfillLock(d.config.WorkspaceDir(), "CLI backfill")
	require.NoError(t, err)
	complete, err := src.Process(context.Background(), from, from.Add(48*time.Hour))
	require.NoError(t, err, "held lock: no failure")
	assert.False(t, complete, "held lock: retry the chunk")
	release()

	require.NoError(t, os.RemoveAll(d.config.WorkspaceDir())) // the lock file cannot be written
	complete, err = src.Process(context.Background(), from, from.Add(48*time.Hour))
	require.Error(t, err)
	assert.False(t, complete)
}

func TestHistoryBackfill_AccountState(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)

	ok, err := database.CreateSlackAccount(db.SlackAccount{TeamID: "T1"})
	require.NoError(t, err)
	revoked, err := database.CreateSlackAccount(db.SlackAccount{TeamID: "T2"})
	require.NoError(t, err)
	require.NoError(t, database.SetSlackAccountAuthState(revoked, "revoked", "token revoked"))
	removed, err := database.CreateSlackAccount(db.SlackAccount{TeamID: "T3"})
	require.NoError(t, err)
	require.NoError(t, database.SetSlackAccountRemoved(removed))

	assert.Equal(t, historybackfill.AccountOK, d.accountState("slack", ok))
	assert.Equal(t, historybackfill.AccountRevoked, d.accountState("slack", revoked))
	assert.Equal(t, historybackfill.AccountGone, d.accountState("slack", removed))
	assert.Equal(t, historybackfill.AccountGone, d.accountState("slack", 999))

	d.config.Gmail.Enabled = true
	g, err := database.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", GmailEnabled: true})
	require.NoError(t, err)
	assert.Equal(t, historybackfill.AccountOK, d.accountState("gmail", g))
	require.NoError(t, database.SetGoogleAccountAuthState(g, "revoked", "grant gone"))
	assert.Equal(t, historybackfill.AccountRevoked, d.accountState("gmail", g))
	assert.Equal(t, historybackfill.AccountGone, d.accountState("gmail", 999))

	m, err := database.CreateEmailAccount(db.EmailAccount{Provider: "imap", EmailAddress: "b@example.com", Host: "imap.example.com", Port: 993, Security: "ssl", Folder: "INBOX"})
	require.NoError(t, err)
	assert.Equal(t, historybackfill.AccountOK, d.accountState("imap", m))
	assert.Equal(t, historybackfill.AccountGone, d.accountState("imap", 999))
}

// R15: an account whose source is turned off is never wired, so its row
// would otherwise stay running forever and hold memory back.
func TestHistoryBackfill_AccountStateSourceTurnedOff(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	d.config.Gmail.Enabled = true

	s, err := database.CreateSlackAccount(db.SlackAccount{TeamID: "T1"})
	require.NoError(t, err)
	require.NoError(t, database.SetSlackAccountEnabled(s, false))
	assert.Equal(t, historybackfill.AccountGone, d.accountState("slack", s), "a disabled slack account")

	g, err := database.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", GmailEnabled: true})
	require.NoError(t, err)
	assert.Equal(t, historybackfill.AccountOK, d.accountState("gmail", g))
	d.config.Gmail.Enabled = false
	assert.Equal(t, historybackfill.AccountGone, d.accountState("gmail", g), "gmail.enabled=false")

	d.config.Gmail.Enabled = true
	g2, err := database.CreateGoogleAccount(db.GoogleAccount{Email: "b@example.com", CalendarEnabled: true})
	require.NoError(t, err)
	assert.Equal(t, historybackfill.AccountGone, d.accountState("gmail", g2), "the account's gmail_enabled=0")
}

func TestPhaseHistoryBackfill_TurnedOffGmailRowStopsAndMemoryRuns(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	d.config.Gmail.Enabled = false
	d.config.Memory = enabledMemoryConfig()
	opens := 0
	d.SetMemoryPipelineOpener(func() (*memory.Pipeline, error) {
		opens++
		return nil, fmt.Errorf("vault unavailable in test")
	})
	g, err := database.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", GmailEnabled: true})
	require.NoError(t, err)
	_, err = database.StartHistoryBackfill("gmail", g, 0, 3*86400, time.Now())
	require.NoError(t, err)

	d.phaseHistoryBackfill(context.Background()) // no gmail syncer is wired
	rows, err := database.ListHistoryBackfills()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "off", rows[0].Status)

	d.phaseMemory(context.Background())
	assert.Equal(t, 1, opens, "memory runs once the row is off")
}

// newBackfillOrchestrator is a Slack orchestrator for account 1 over
// database, against the test Slack API (search returns no matches).
func newBackfillOrchestrator(t *testing.T, database *db.DB, cfg *config.Config) *sync.Orchestrator {
	t.Helper()
	_, err := database.CreateSlackAccount(db.SlackAccount{TeamID: "T1", TeamName: "acme", TeamDomain: "acme"})
	require.NoError(t, err)
	// team.info answers the row's own team: a full-sync fallback must not
	// read as a sign-in into another team (#915).
	mux := http.NewServeMux()
	mux.Handle("/", testMux())
	mux.HandleFunc("/team.info", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true,
			"team": map[string]any{"id": "T1", "name": "acme", "domain": "acme"}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	o := sync.NewOrchestrator(database, watchtowerslack.NewClientWithAPIURLUnlimited("xoxp-test-token", srv.URL+"/"), cfg, 1)
	o.SetLogger(log.New(io.Discard, "", 0))
	return o
}

// R16: the phase's AI usage lands on its pipeline_runs row.
func TestPhaseHistoryBackfill_RecordsUsage(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	d.config.Digest = config.DigestConfig{Enabled: true, MinMessages: 3}
	gen := &countingGenerator{}
	d.SetDigestPipeline(digest.New(database, d.config, gen, d.logger))
	d.SetOrchestrators([]*sync.Orchestrator{newBackfillOrchestrator(t, database, d.config)})
	from, to := seedBackfillChunk(t, database)
	_, err := database.StartHistoryBackfill("slack", 1, float64(from.Unix()), float64(to.Unix()), time.Now())
	require.NoError(t, err)

	d.phaseHistoryBackfill(context.Background())
	require.Positive(t, gen.count(), "the chunk was digested")

	var inTok, outTok int
	var status string
	require.NoError(t, database.QueryRow(`SELECT input_tokens, output_tokens, status FROM pipeline_runs
		WHERE pipeline = 'history-backfill'`).Scan(&inTok, &outTok, &status))
	assert.Equal(t, "done", status)
	assert.Equal(t, gen.count(), inTok, "one input token per AI call")
	assert.Equal(t, gen.count(), outTok)
}

// wirePeopleBackfill turns people cards on with a real pipeline, so the
// one-time hook's people run is observable as a "people-backfill" row.
func wirePeopleBackfill(t *testing.T, d *Daemon, database *db.DB) {
	t.Helper()
	d.config.People.Enabled = true
	d.config.Digest.Enabled = true
	d.SetPeoplePipeline(guide.New(database, d.config, &mockGenerator{}, d.logger))
}

func TestOnSlackBackfillDone_RunsOnceThenStamp(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	wirePeopleBackfill(t, d, database)
	floor := time.Now().AddDate(0, 0, -30)

	require.NoError(t, d.onSlackBackfillDone(context.Background(), floor))
	assert.Equal(t, []string{"people-backfill"}, pipelineRunNames(t, database))
	_, err := os.Stat(d.historyBackfillHooksStampPath())
	require.NoError(t, err, "both hooks succeeded: stamp written")

	require.NoError(t, d.onSlackBackfillDone(context.Background(), floor))
	assert.Equal(t, []string{"people-backfill"}, pipelineRunNames(t, database), "the stamp blocks a rerun")
}

func TestOnSlackBackfillDone_FailedPeopleRunLeavesNoStamp(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	wirePeopleBackfill(t, d, database)
	floor := time.Now().AddDate(0, 0, -30)

	_, err := database.Exec(`ALTER TABLE people_cards RENAME TO people_cards_hidden`)
	require.NoError(t, err)
	require.Error(t, d.onSlackBackfillDone(context.Background(), floor))
	_, err = os.Stat(d.historyBackfillHooksStampPath())
	assert.True(t, os.IsNotExist(err), "a failed people run writes no stamp")

	_, err = database.Exec(`ALTER TABLE people_cards_hidden RENAME TO people_cards`)
	require.NoError(t, err)
	require.NoError(t, d.onSlackBackfillDone(context.Background(), floor), "the next Step retries")
	assert.Equal(t, []string{"people-backfill", "people-backfill"}, pipelineRunNames(t, database))
	_, err = os.Stat(d.historyBackfillHooksStampPath())
	require.NoError(t, err)
}

func TestPhaseHistoryBackfill_DoneSlackRowsRunUntilStamped(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	_, err := database.StartHistoryBackfill("slack", 1, 0, 100, time.Now())
	require.NoError(t, err)
	rows, err := database.ListHistoryBackfills()
	require.NoError(t, err)
	require.NoError(t, database.AdvanceHistoryBackfill(rows[0].ID, 0, time.Now()))

	d.phaseHistoryBackfill(context.Background())
	assert.Equal(t, []string{"history-backfill"}, pipelineRunNames(t, database), "done slack rows, no stamp: the phase runs")
	_, err = os.Stat(d.historyBackfillHooksStampPath())
	require.NoError(t, err, "nothing wired: the hooks have nothing to do and stamp")

	d.phaseHistoryBackfill(context.Background())
	assert.Equal(t, []string{"history-backfill"}, pipelineRunNames(t, database), "stamped and nothing active: skipped")
}

func TestPhaseHistoryBackfill_NoRowsNoRun(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	d.phaseHistoryBackfill(context.Background())
	assert.Empty(t, pipelineRunNames(t, database))
	_, err := os.Stat(filepath.Join(d.config.WorkspaceDir(), "history_backfill_hooks_done.txt"))
	assert.True(t, os.IsNotExist(err))
}

// R20: sync.backfill_days <= 0 pauses running backfills — the phase does
// not run and the rows stay as they are; setting it back resumes them.
func TestPhaseHistoryBackfill_BackfillDaysZeroPauses(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	_, err := database.StartHistoryBackfill("slack", 7, 0, 3*86400, time.Now()) // no such account: Gone once it runs
	require.NoError(t, err)

	d.config.Sync.BackfillDays = 0
	d.phaseHistoryBackfill(context.Background())
	assert.Empty(t, pipelineRunNames(t, database), "paused: no Step")
	rows, err := database.ListHistoryBackfills()
	require.NoError(t, err)
	assert.Equal(t, "running", rows[0].Status, "the row is left as it is")

	d.config.Sync.BackfillDays = 30
	d.phaseHistoryBackfill(context.Background())
	assert.Equal(t, []string{"history-backfill"}, pipelineRunNames(t, database), "resumed")
}

// R24: slack rows that are all off (none done) leave the hooks nothing to
// do, so the phase is not due.
func TestPhaseHistoryBackfill_OnlyOffSlackRowsNotDue(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	_, err := database.StartHistoryBackfill("slack", 1, 0, 100, time.Now())
	require.NoError(t, err)
	rows, err := database.ListHistoryBackfills()
	require.NoError(t, err)
	require.NoError(t, database.SetHistoryBackfillStatus(rows[0].ID, "off", time.Now()))

	d.phaseHistoryBackfill(context.Background())
	assert.Empty(t, pipelineRunNames(t, database))
}

// Ask #655: the one-time hooks never wait on the Claude plan; a projected
// limit changes nothing.
func TestOnSlackBackfillDone_NoPlanGate(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	wirePeopleBackfill(t, d, database)
	floor := time.Now().AddDate(0, 0, -30)

	require.NoError(t, database.UpsertPlanUsageStatus(db.PlanUsageStatus{State: "ok", UpdatedAt: time.Now(),
		LimitsJSON: `[{"key":"session","group":"x","percent":90,"projection":{"state":"will_hit"}}]`}))
	require.NoError(t, d.onSlackBackfillDone(context.Background(), floor))
	assert.Equal(t, []string{"people-backfill"}, pipelineRunNames(t, database))
	_, err := os.Stat(d.historyBackfillHooksStampPath())
	require.NoError(t, err)
}

// R23: an incomplete Slack search (rate limit) maps to the runner's hold.
func TestHistoryBackfill_SlackSourceIncompleteIsHold(t *testing.T) {
	assert.ErrorIs(t, backfillErr(fmt.Errorf("x: %w", sync.ErrBackfillIncomplete)), historybackfill.ErrHold)
	other := fmt.Errorf("boom")
	assert.Equal(t, other, backfillErr(other))
	assert.NoError(t, backfillErr(nil))
}

// F8: the rollups' digest-lock contention is a hold; any other rollup error
// is a strike.
func TestHistoryBackfill_SlackRollupLockContentionIsHold(t *testing.T) {
	assert.ErrorIs(t, backfillErr(fmt.Errorf("x: %w", digest.ErrDigestLocked)), historybackfill.ErrHold)
	other := fmt.Errorf("opening digest lock: boom")
	assert.Equal(t, other, backfillErr(other))
	assert.NoError(t, backfillErr(nil))
}

// installationFault is a harness module's failure that hits every call alike,
// as the daemon's bounded generator returns it: here a call with no workspace
// to put the private home in.
func installationFault(t *testing.T) error {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "copilot")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\nexit 1\n"), 0o700))
	cfg := &config.Config{Agents: map[string]config.AgentConfig{"copilot": {Path: bin}}}
	gen := digest.WithCallTimeout(copilot.NewGenerator("", "", cfg), time.Minute)
	_, _, _, err := gen.Generate(context.Background(), "s", "u", "")
	require.ErrorIs(t, err, copilot.ErrIsolationUnavailable)
	var failure *providers.Failure
	require.ErrorAs(t, err, &failure)
	require.Equal(t, providers.Capability, failure.Category)
	return err
}

// #580: transport-level failures map to the runner's hold (retried, no
// strike); errors about the chunk's data pass through as a strike, and a
// chunk failure mixing both is a strike.
func TestHistoryBackfill_TransientErrorsAreHolds(t *testing.T) {
	aiTransport := digest.WithCause(errors.New("claude CLI not found"), exec.ErrNotFound)
	_, _, _, aiErr := digest.WithCallTimeout(errGenerator{aiTransport}, time.Minute).Generate(context.Background(), "s", "u", "")
	require.ErrorIs(t, aiErr, digest.ErrAICall)
	parse := errors.New("parsing ideas.digest_email JSON: unexpected end")
	busy := busyErr(t)

	// As the generator's decorator passes it on: no transport marker, and no
	// stored wait for a provider without plan numbers.
	_, _, _, quotaErr := digest.WithCallTimeout(errGenerator{providers.WithFailure("opencode", providers.Quota, errors.New("free usage limit reached"))},
		time.Minute).Generate(context.Background(), "s", "u", "")
	require.NotErrorIs(t, quotaErr, digest.ErrAICall)

	holds := map[string]error{
		"spent limit":     fmt.Errorf("drain: %w", quotaErr),
		"ai transport":    fmt.Errorf("drain: %w", aiErr),
		"timeout":         fmt.Errorf("x: %w", context.DeadlineExceeded),
		"dial":            fmt.Errorf("listing: %w", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("no route to host")}),
		"dns":             fmt.Errorf("x: %w", &net.DNSError{Err: "no such host", Name: "imap.example.com"}),
		"url timeout":     &url.Error{Op: "Get", URL: "https://example.com", Err: timeoutErr{}},
		"url reset":       &url.Error{Op: "Get", URL: "https://example.com", Err: syscall.ECONNRESET},
		"url EOF":         fmt.Errorf("gmail GET /users/me/messages: %w", &url.Error{Op: "Get", URL: "https://example.com", Err: io.EOF}),
		"cut body":        fmt.Errorf("reading response: %w", io.ErrUnexpectedEOF),
		"busy db":         fmt.Errorf("upsert m1: %w", busy),
		"gmail 503":       fmt.Errorf("x: %w", &gmail.StatusError{Op: "gmail GET /users/me/messages", Code: 503}),
		"gmail 429":       fmt.Errorf("x: %w", &gmail.StatusError{Op: "gmail GET /users/me/messages", Code: 429}),
		"gmail quota 403": &gmail.StatusError{Op: "gmail GET /users/me/messages", Code: 403, Body: `{"error":{"errors":[{"reason":"userRateLimitExceeded"}]}}`},
		"refresh 502":     fmt.Errorf("token refresh on 401: %w", &gmail.StatusError{Op: "token refresh failed", Code: 502}),
		"chunk all ai":    &digest.ChunkErrors{Msg: "2 channel(s) failed", Errs: []error{aiErr, fmt.Errorf("x: %w", context.DeadlineExceeded)}},
		"no private home": fmt.Errorf("drain: %w", installationFault(t)),
		"already a hold":  fmt.Errorf("x: %w", historybackfill.ErrHold),
	}
	for name, err := range holds {
		assert.ErrorIs(t, backfillErr(err), historybackfill.ErrHold, name)
	}
	strikes := map[string]error{
		"parse":           parse,
		"ai reply":        errors.New("claude returned error (subtype=error_max_turns): too many turns"),
		"x509":            &url.Error{Op: "Get", URL: "https://example.com", Err: errors.New("x509: certificate signed by unknown authority")},
		"bad scheme":      &url.Error{Op: "Get", URL: "ftp://example.com", Err: errors.New("unsupported protocol scheme")},
		"gmail 400":       &gmail.StatusError{Op: "gmail GET /users/me/messages", Code: 400},
		"gmail plain 403": &gmail.StatusError{Op: "gmail GET /users/me/messages", Code: 403, Body: `{"error":{"errors":[{"reason":"forbidden"}]}}`},
		"chunk mixed":     &digest.ChunkErrors{Msg: "2 channel(s) failed", Errs: []error{aiErr, parse}},
		"limit and parse": &digest.ChunkErrors{Msg: "2 channel(s) failed", Errs: []error{quotaErr, parse}},
	}
	for name, err := range strikes {
		assert.Equal(t, err, backfillErr(err), name)
	}
}

type errGenerator struct{ err error }

func (g errGenerator) Generate(context.Context, string, string, string) (string, *digest.Usage, string, error) {
	return "", nil, "", g.err
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

// busyErr returns a real SQLITE_BUSY: a second connection writing while the
// first holds the write lock.
func busyErr(t *testing.T) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "busy.db")
	a, err := db.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { a.Close() })
	b, err := db.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { b.Close() })
	require.NoError(t, b.SetBusyTimeout(0))
	tx, err := a.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	_, err = tx.Exec(`CREATE TABLE busy_probe (x INTEGER)`)
	require.NoError(t, err)
	_, err = b.Exec(`CREATE TABLE busy_probe2 (x INTEGER)`)
	require.Error(t, err)
	require.True(t, db.IsBusy(err), "want SQLITE_BUSY, got %v", err)
	return err
}

// stageGen answers stage-1 stream digest calls and stage-2 consolidator
// calls, counting each and recording the stage-1 prompts.
type stageGen struct {
	mu             gosync.Mutex
	stage1, stage2 int
	prompts        []string
}

func (g *stageGen) Generate(_ context.Context, _, user, _ string) (string, *digest.Usage, string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if strings.Contains(user, "=== REGISTRY ===") {
		g.stage2++
		return `{"ops":[]}`, &digest.Usage{}, "", nil
	}
	g.stage1++
	g.prompts = append(g.prompts, user)
	return `{"topics":[{"title":"t","summary":"s","ideas":[],"decisions":[]}]}`, &digest.Usage{}, "", nil
}

// saw reports whether any stage-1 prompt contained s, and how many prompts
// there were.
func (g *stageGen) saw(s string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, p := range g.prompts {
		if strings.Contains(p, s) {
			return true
		}
	}
	return false
}

// seedGmailAccountForIdeas seeds a Gmail account whose ideas floor is already
// initialized at now (the forward pass ran), and returns its id.
func seedGmailAccountForIdeas(t *testing.T, database *db.DB, email string) int64 {
	t.Helper()
	res, err := database.Exec(`INSERT INTO google_accounts (email, label, gmail_enabled, gmail_last_internal_date, ideas_email_floor)
		VALUES (?, 'Test', 1, ?, ?)`, email, float64(time.Now().Unix()), float64(time.Now().Unix()))
	require.NoError(t, err)
	acct, err := res.LastInsertId()
	require.NoError(t, err)
	return acct
}

func seedGmailMail(t *testing.T, database *db.DB, acct int64, id, body string, at time.Time) {
	t.Helper()
	_, err := database.Exec(`INSERT INTO gmail_messages (account_id, id, thread_id, from_email, from_name, subject, body_text, internal_date)
		VALUES (?, ?, ?, 'b@example.com', 'Ann', 'Subj', ?, ?)`, acct, id, "thr-"+id, body, at.UTC().Format(time.RFC3339))
	require.NoError(t, err)
}

// #615: an IMAP/Outlook chunk mines its mailbox's stream digests like a
// Gmail chunk — stage 1 only, gated on streams.enabled.
func TestHistoryBackfill_ImapSourceRunsStage1(t *testing.T) {
	for _, streams := range []bool{false, true} {
		d, database, _ := newBackfillDaemon(t)
		d.config.Streams.Enabled = streams
		d.config.Ideas.Enabled = true
		gen := &stageGen{}
		d.SetIdeasPipeline(ideas.New(database, d.config, gen, d.logger))
		from := time.Now().AddDate(0, 0, -20).Truncate(time.Second)
		acct, err := database.CreateEmailAccount(db.EmailAccount{Provider: "imap", EmailAddress: "me@example.com",
			Host: "imap.example.com", Port: 993, Security: "ssl", Folder: "INBOX"})
		require.NoError(t, err)
		require.NoError(t, database.SetImapWatermark(acct, 1, 1))
		at := from.Add(time.Hour).UTC().Format(time.RFC3339)
		require.NoError(t, database.UpsertImapMessage(db.ImapMessage{AccountID: acct, UID: 1, UIDValidity: 1,
			Subject: "Subj", BodyText: "we should try X", InternalDate: at}, at))

		complete, err := imapSource{id: acct, d: d}.Process(context.Background(), from, from.Add(48*time.Hour))
		require.NoError(t, err)
		assert.True(t, complete)
		assert.Equal(t, streams, gen.saw("we should try X"), "stage 1 runs only with streams on")
		assert.Zero(t, gen.stage2, "no consolidator call from the backfill")
	}
}

// R17/R28: the Gmail chunk runs only stage 1, gated on streams.enabled; the
// consolidator is the regular ideas run's job, whatever ideas.enabled says.
func TestHistoryBackfill_GmailSourceFlags(t *testing.T) {
	cases := []struct {
		name             string
		streams, ideasOn bool
		wantStage1       bool
	}{
		{"streams off", false, true, false},
		{"ideas off", true, false, true},
		{"both on", true, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, database, _ := newBackfillDaemon(t)
			d.config.Streams.Enabled = tc.streams
			d.config.Ideas.Enabled = tc.ideasOn
			gen := &stageGen{}
			d.SetIdeasPipeline(ideas.New(database, d.config, gen, d.logger))
			from := time.Now().AddDate(0, 0, -20)
			acct := seedGmailAccountForIdeas(t, database, "a@example.com")
			seedGmailMail(t, database, acct, "m1", "we should try X", from.Add(time.Hour))

			complete, err := gmailSource{id: acct, d: d}.Process(context.Background(), from, from.Add(48*time.Hour))
			require.NoError(t, err)
			assert.True(t, complete)
			assert.Equal(t, tc.wantStage1, gen.stage1 > 0, "stage 1")
			assert.Zero(t, gen.stage2, "no consolidator call from the backfill")
		})
	}
}

// cuttingStageGen answers stage-1 calls, counts the ones that succeeded, and
// cancels the chunk's ctx after cutAfter of them (0 = never) — the budget
// deadline passing mid-drain.
type cuttingStageGen struct {
	cutAfter int
	cancel   context.CancelFunc
	ok       int
}

func (g *cuttingStageGen) Generate(ctx context.Context, _, _, _ string) (string, *digest.Usage, string, error) {
	if err := ctx.Err(); err != nil {
		return "", nil, "", err
	}
	g.ok++
	if g.cutAfter > 0 && g.ok == g.cutAfter {
		g.cancel()
	}
	return `{"topics":[{"title":"t","summary":"s","ideas":[],"decisions":[]}]}`, &digest.Usage{}, "", nil
}

// F2: a Gmail chunk held mid-drain resumes where it got to on the next
// attempt, so the two attempts together pay the stage-1 calls of one
// uninterrupted drain; the resume point is dropped once the chunk completes.
func TestHistoryBackfill_GmailChunkResumesWhereItStopped(t *testing.T) {
	from := time.Now().AddDate(0, 0, -20).Truncate(time.Second)
	to := from.Add(48 * time.Hour)
	setup := func(t *testing.T, gen digest.Generator) (*Daemon, int64) {
		d, database, _ := newBackfillDaemon(t)
		d.config.Streams.Enabled = true
		d.config.Ideas.MaxPromptChars = 1 // one thread per stage-1 window
		d.SetIdeasPipeline(ideas.New(database, d.config, gen, d.logger))
		acct := seedGmailAccountForIdeas(t, database, "a@example.com")
		for i := range 4 {
			seedGmailMail(t, database, acct, fmt.Sprintf("m%d", i), fmt.Sprintf("mail %d", i),
				from.Add(time.Duration(i+1)*time.Hour))
		}
		return d, acct
	}

	whole := &cuttingStageGen{}
	d, acct := setup(t, whole)
	complete, err := gmailSource{id: acct, d: d}.Process(context.Background(), from, to)
	require.NoError(t, err)
	require.True(t, complete)
	require.Greater(t, whole.ok, 2, "the chunk takes several passes")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cut := &cuttingStageGen{cutAfter: 2, cancel: cancel}
	d, acct = setup(t, cut)
	src := gmailSource{id: acct, d: d}
	complete, err = src.Process(ctx, from, to)
	require.Error(t, err)
	assert.False(t, complete)
	assert.Len(t, d.backfillResume, 1, "the held chunk keeps its resume point")

	cut.cutAfter = 0
	complete, err = src.Process(context.Background(), from, to)
	require.NoError(t, err)
	assert.True(t, complete)
	assert.Equal(t, whole.ok, cut.ok, "the retry pays no stage-1 call twice")
	assert.Empty(t, d.backfillResume, "a completed chunk drops its resume point")
}

// fetchingGmail is the daemon's gmailSource with a scripted Fetch, so a test
// can make an account's mail arrive only with its own row's fetch.
type fetchingGmail struct {
	gmailSource
	fetch func()
}

func (f fetchingGmail) Fetch(context.Context, time.Time, time.Time) error {
	f.fetch()
	return nil
}

// R28 regression: two Gmail rows in one Step, A then B, with B's mail
// arriving only with B's fetch. A's chunk must not drain B's account (which
// would move B's floor past the window before B's mail exists), and each
// row's Process mines only its own account.
func TestHistoryBackfill_TwoGmailRowsOneStep(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	d.config.Gmail.Enabled = true
	d.config.Streams.Enabled = true
	gen := &stageGen{}
	d.SetIdeasPipeline(ideas.New(database, d.config, gen, d.logger))

	a := seedGmailAccountForIdeas(t, database, "a@example.com")
	b := seedGmailAccountForIdeas(t, database, "b@example.com")
	upper := time.Now().AddDate(0, 0, -10).Truncate(time.Second)
	floor := upper.Add(-48 * time.Hour) // one chunk
	for _, acct := range []int64{a, b} {
		_, err := database.StartHistoryBackfill("gmail", acct, float64(floor.Unix()), float64(upper.Unix()), time.Now())
		require.NoError(t, err)
	}
	seedGmailMail(t, database, b, "old-b", "bravo pending forward mail", time.Now().Add(-time.Hour)) // above the window

	srcA := fetchingGmail{gmailSource{id: a, d: d}, func() {
		seedGmailMail(t, database, a, "ma", "alpha backfilled mail", floor.Add(time.Hour))
	}}
	var aSawB bool
	srcB := fetchingGmail{gmailSource{id: b, d: d}, func() {
		aSawB = gen.saw("bravo")
		seedGmailMail(t, database, b, "mb", "bravo backfilled mail", floor.Add(2*time.Hour))
	}}
	r := &historybackfill.Runner{
		Store: database, Sources: []historybackfill.Source{srcA, srcB}, Account: d.accountState,
		Budget: time.Minute, Now: time.Now, Logger: d.logger,
	}
	require.NoError(t, r.Step(context.Background()))

	assert.True(t, gen.saw("alpha backfilled mail"))
	assert.True(t, gen.saw("bravo backfilled mail"), "B's mail, fetched after A's chunk ran, is mined")
	assert.False(t, aSawB, "A's chunk did no AI work for B's account")
	assert.False(t, gen.saw("bravo pending forward mail"), "B's chunk stays inside its window")
	rows, err := database.ListHistoryBackfills()
	require.NoError(t, err)
	for _, row := range rows {
		assert.Equal(t, "done", row.Status)
	}
}

// R30: a fresh Gmail account's first-sync window — which the forward stream
// pass skipped by initializing the ideas floor at the newest synced message
// — is stream-digested by the backfill's first chunk.
func TestHistoryBackfill_GmailFirstSyncWeekIsMined(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	d.config.Gmail.Enabled = true
	d.config.Streams.Enabled = true
	gen := &stageGen{}
	d.SetIdeasPipeline(ideas.New(database, d.config, gen, d.logger))

	acct := seedGmailAccountForIdeas(t, database, "a@example.com")
	newest := time.Now().Add(-24 * time.Hour)
	seedGmailMail(t, database, acct, "m1", "first sync week mail", newest)
	// The forward pass's initEmailFloor: the floor sits at the newest message.
	_, err := database.Exec(`UPDATE google_accounts SET gmail_last_internal_date = ?, ideas_email_floor = ? WHERE id = ?`,
		float64(newest.Unix()), float64(newest.Unix()), acct)
	require.NoError(t, err)

	syncStart := time.Now() // what gmail.Syncer.FirstSyncFrom now reports
	d.startHistoryBackfill("gmail", acct, syncStart)
	rows, err := database.ListHistoryBackfills()
	require.NoError(t, err)
	require.Len(t, rows, 1, "upper = sync start is never below the floor: the row starts")

	src := fetchingGmail{gmailSource{id: acct, d: d}, func() {}}
	r := &historybackfill.Runner{
		Store: database, Sources: []historybackfill.Source{src}, Account: d.accountState,
		Budget: time.Minute, Now: time.Now, Logger: d.logger,
	}
	require.NoError(t, r.Step(context.Background()))
	assert.True(t, gen.saw("first sync week mail"), "the first-sync window is mined by the first chunk")
	floor, err := database.IdeasEmailFloor(acct)
	require.NoError(t, err)
	assert.Equal(t, float64(newest.Unix()), floor, "the forward floor is restored")
}

func seedJiraIssueForIdeas(t *testing.T, database *db.DB, acct int64, key, desc string, updated time.Time) {
	t.Helper()
	u := db.FormatJiraTime(updated)
	_, err := database.Exec(`INSERT INTO jira_issues
		(account_id, key, id, project_key, board_id, summary, description_text, status, status_category, sprint_id, created_at, updated_at, synced_at)
		VALUES (?, ?, ?, 'PRJ', 0, 'Summary', ?, 'Open', 'new', 0, ?, ?, ?)`, acct, key, key, desc, u, u, u)
	require.NoError(t, err)
}

// R29: a Jira row's Process digests only its own account's issues.
func TestHistoryBackfill_JiraSourceProcessOwnAccountOnly(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	d.config.Streams.Enabled = true
	gen := &stageGen{}
	d.SetIdeasPipeline(ideas.New(database, d.config, gen, d.logger))
	now := db.FormatJiraTime(time.Now())
	a, err := database.CreateJiraAccount(db.JiraAccount{CloudID: "cloud-a"})
	require.NoError(t, err)
	b, err := database.CreateJiraAccount(db.JiraAccount{CloudID: "cloud-b"})
	require.NoError(t, err)
	_, err = database.Exec(`UPDATE jira_accounts SET ideas_jira_floor = ?`, now)
	require.NoError(t, err)
	from := time.Now().AddDate(0, 0, -20)
	seedJiraIssueForIdeas(t, database, a, "AA-1", "alpha issue", from.Add(time.Hour))
	seedJiraIssueForIdeas(t, database, b, "BB-1", "bravo issue", from.Add(time.Hour))

	complete, err := jiraSource{id: a, d: d}.Process(context.Background(), from, from.Add(48*time.Hour))
	require.NoError(t, err)
	assert.True(t, complete)
	assert.True(t, gen.saw("AA-1"))
	assert.False(t, gen.saw("BB-1"), "only the row's own account")
	assert.Zero(t, gen.stage2)

	d.config.Streams.Enabled = false
	n := gen.stage1
	complete, err = jiraSource{id: b, d: d}.Process(context.Background(), from, from.Add(48*time.Hour))
	require.NoError(t, err)
	assert.True(t, complete)
	assert.Equal(t, n, gen.stage1, "streams off: no AI")
}

// R29: a Jira account's first sync starts a jira row; a later sync does not.
func TestPhaseJiraSync_FirstSyncStartsBackfill(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	acct, err := database.CreateJiraAccount(db.JiraAccount{CloudID: "cloud-a"})
	require.NoError(t, err)
	existing, err := database.CreateJiraAccount(db.JiraAccount{CloudID: "cloud-b"})
	require.NoError(t, err)
	started := time.Now().Add(-time.Minute).Truncate(time.Second)
	d.jiraSyncers = []jiraAccountSyncer{
		&stubJiraSyncer{accountID: acct, firstSync: started},
		&stubJiraSyncer{accountID: existing},
	}

	d.phaseJiraSync(context.Background())
	rows, err := database.ListHistoryBackfills()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "jira", rows[0].SourceKind)
	assert.Equal(t, acct, rows[0].AccountID)
	assert.Equal(t, float64(started.Unix()), rows[0].UpperTS)
}

// F4: phaseSlackSync starts a backfill for an account's first sync (no
// search watermark, no stored messages) and none for an account that
// already synced.
func TestPhaseSlackSync_FirstSyncStartsBackfill(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	d.config.Sync.InitialHistoryDays = 3
	require.NoError(t, database.UpsertWorkspace(db.Workspace{ID: "T1", Name: "acme", Domain: "acme"}))
	d.SetOrchestrators([]*sync.Orchestrator{newBackfillOrchestrator(t, database, d.config)})

	syncErr, _ := d.phaseSlackSync(context.Background())
	require.NoError(t, syncErr)
	rows, err := database.ListHistoryBackfills()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "slack", rows[0].SourceKind)
	assert.Equal(t, int64(1), rows[0].AccountID)

	// The watermark now exists: a later cycle starts nothing new.
	_, err = database.Exec(`DELETE FROM history_backfill`)
	require.NoError(t, err)
	syncErr, _ = d.phaseSlackSync(context.Background())
	require.NoError(t, syncErr)
	rows, err = database.ListHistoryBackfills()
	require.NoError(t, err)
	assert.Empty(t, rows)
}

// #915: an account whose sync refused its team this cycle pauses its
// backfill row like a revoked one, instead of holding chunks until MaxHold
// turns the holds into strikes and skips.
func TestHistoryBackfill_TeamMismatchPausesTheRow(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	o := newBackfillOrchestrator(t, database, d.config) // account #1 on T1
	require.NoError(t, database.UpsertWorkspace(db.Workspace{ID: "T_HOME", Name: "home"}))
	d.SetOrchestrators([]*sync.Orchestrator{o})
	assert.Equal(t, historybackfill.AccountOK, d.accountState("slack", 1), "before any run")

	syncErr, _ := d.phaseSlackSync(context.Background())
	require.ErrorIs(t, syncErr, sync.ErrSlackTeamMismatch)
	assert.True(t, o.TeamMismatch())
	assert.Equal(t, historybackfill.AccountRevoked, d.accountState("slack", 1))
}

// stubMailSyncer is a mailSyncer whose Sync reports a scripted first sync.
type stubMailSyncer struct {
	accountID int64
	firstSync time.Time // zero: not a first sync
	syncErr   error
}

func (s *stubMailSyncer) Sync(context.Context) (int, error) { return 0, s.syncErr }
func (s *stubMailSyncer) FetchRange(context.Context, time.Time, time.Time) (int, error) {
	return 0, nil
}
func (s *stubMailSyncer) AccountID() int64 { return s.accountID }
func (s *stubMailSyncer) FirstSyncFrom() (time.Time, bool) {
	return s.firstSync, !s.firstSync.IsZero()
}

// F4: phaseGmailSync and phaseImapSync start a backfill for an account's
// first sync — also when the sync then errs (R13) — and none for an account
// that already synced.
func TestPhaseMailSync_FirstSyncStartsBackfill(t *testing.T) {
	for _, tc := range []struct {
		kind string
		wire func(d *Daemon, s []mailSyncer)
		run  func(d *Daemon)
	}{
		{"gmail", func(d *Daemon, s []mailSyncer) { d.gmailSyncers = s }, func(d *Daemon) { d.phaseGmailSync(context.Background()) }},
		{"imap", func(d *Daemon, s []mailSyncer) { d.imapSyncers = s }, func(d *Daemon) { d.phaseImapSync(context.Background()) }},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			d, database, _ := newBackfillDaemon(t)
			started := time.Now().Add(-time.Minute).Truncate(time.Second)
			tc.wire(d, []mailSyncer{
				&stubMailSyncer{accountID: 7, firstSync: started, syncErr: fmt.Errorf("late failure")},
				&stubMailSyncer{accountID: 8},
			})

			tc.run(d)
			rows, err := database.ListHistoryBackfills()
			require.NoError(t, err)
			require.Len(t, rows, 1)
			assert.Equal(t, tc.kind, rows[0].SourceKind)
			assert.Equal(t, int64(7), rows[0].AccountID)
			assert.Equal(t, float64(started.Unix()), rows[0].UpperTS)
		})
	}
}

func TestHistoryBackfill_AccountStateJira(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	d.config.Jira.Enabled = true
	ok, err := database.CreateJiraAccount(db.JiraAccount{CloudID: "c1"})
	require.NoError(t, err)
	revoked, err := database.CreateJiraAccount(db.JiraAccount{CloudID: "c2"})
	require.NoError(t, err)
	require.NoError(t, database.SetJiraAccountAuthState(revoked, "revoked", "grant gone"))
	removed, err := database.CreateJiraAccount(db.JiraAccount{CloudID: "c3"})
	require.NoError(t, err)
	require.NoError(t, database.SetJiraAccountRemoved(removed))
	disabled, err := database.CreateJiraAccount(db.JiraAccount{CloudID: "c4"})
	require.NoError(t, err)
	require.NoError(t, database.SetJiraAccountEnabled(disabled, false))

	assert.Equal(t, historybackfill.AccountOK, d.accountState("jira", ok))
	assert.Equal(t, historybackfill.AccountRevoked, d.accountState("jira", revoked))
	assert.Equal(t, historybackfill.AccountGone, d.accountState("jira", removed))
	assert.Equal(t, historybackfill.AccountGone, d.accountState("jira", disabled))
	assert.Equal(t, historybackfill.AccountGone, d.accountState("jira", 999))

	d.config.Jira.Enabled = false
	assert.Equal(t, historybackfill.AccountGone, d.accountState("jira", ok), "jira.enabled=false: never wired")
}

// A sleep cancelling the Step mid-chunk (runSync passes the cycle's fetch
// context) is no strike and no hold, even when the source reports the cut as
// a network error, and leaves no error on the history-backfill row.
func TestPhaseHistoryBackfill_SleepCancelIsNoFailure(t *testing.T) {
	d, database, logs := newBackfillDaemon(t)
	acct, err := database.CreateEmailAccount(db.EmailAccount{Provider: "imap", EmailAddress: "me@example.com",
		Host: "imap.example.com", Port: 993, Security: "ssl", Folder: "INBOX"})
	require.NoError(t, err)
	now := time.Now()
	_, err = database.StartHistoryBackfill("imap", acct, float64(now.AddDate(0, 0, -30).Unix()),
		float64(now.AddDate(0, 0, -3).Unix()), now)
	require.NoError(t, err)

	fetchCtx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	probe := newCycleProbe()
	probe.fetchRange = func(context.Context) error {
		cancel(errCycleSlept)
		return &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	}
	d.imapSyncers = []mailSyncer{probe}

	d.phaseHistoryBackfill(fetchCtx)

	rows, err := database.ListHistoryBackfills()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Zero(t, rows[0].ChunkFailures, "a cancelled chunk is no strike")
	assert.Nil(t, rows[0].HeldSince, "a cancelled chunk is no hold")
	assert.Empty(t, rows[0].LastError)
	var status, errMsg string
	require.NoError(t, database.QueryRow(`SELECT status, COALESCE(error_msg, '') FROM pipeline_runs
		WHERE pipeline = 'history-backfill'`).Scan(&status, &errMsg))
	assert.Empty(t, errMsg, "cancelled, not failed")
	assert.Contains(t, logs.String(), "history backfill: stopped by sleep")
}

// cutGenerator is a people-card generator whose call waits until its ctx is
// done, after running cut (nil = nothing): a cut the test makes, or the
// ctx's own deadline.
type cutGenerator struct{ cut func() }

func (g *cutGenerator) Generate(ctx context.Context, _, _, _ string) (string, *digest.Usage, string, error) {
	if g.cut != nil {
		g.cut()
	}
	<-ctx.Done()
	return "", nil, "", ctx.Err()
}

// The Slack-done hook's people run: a cut by the loop (a sleep, here) or the
// shutdown is cancelled, not failed — no error on the people-backfill row —,
// while the backfill budget's own deadline is a failure recorded as before.
// Neither writes the stamp.
func TestOnSlackBackfillDone_PeopleRowLoopCancelVsBudget(t *testing.T) {
	for _, tc := range []struct {
		name    string
		hookCtx func(t *testing.T, gen *cutGenerator) context.Context
		wantErr bool
	}{
		{"sleep", func(t *testing.T, gen *cutGenerator) context.Context {
			fetchCtx, cancel := context.WithCancelCause(context.Background())
			t.Cleanup(func() { cancel(nil) })
			bctx, cancelBudget := context.WithTimeout(fetchCtx, time.Hour) // as Runner.Step does
			t.Cleanup(cancelBudget)
			gen.cut = func() { cancel(errCycleSlept) }
			return bctx
		}, false},
		{"shutdown", func(t *testing.T, gen *cutGenerator) context.Context {
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			fetchCtx, cancelFetch := context.WithCancelCause(ctx)
			t.Cleanup(func() { cancelFetch(nil) })
			bctx, cancelBudget := context.WithTimeout(fetchCtx, time.Hour)
			t.Cleanup(cancelBudget)
			gen.cut = cancel
			return bctx
		}, false},
		{"budget", func(t *testing.T, _ *cutGenerator) context.Context {
			fetchCtx, cancel := context.WithCancelCause(context.Background())
			t.Cleanup(func() { cancel(nil) })
			bctx, cancelBudget := context.WithTimeout(fetchCtx, 20*time.Millisecond)
			t.Cleanup(cancelBudget)
			return bctx
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// In a bubble: the budget case's deadline is on its clock.
			synctest.Test(t, func(t *testing.T) {
				d, database := firstRunTestSetup(t)
				seedFirstRunMessages(t, database)
				seedFirstRunSituation(t, database)
				gen := &cutGenerator{}
				d.SetPeoplePipeline(guide.New(database, d.config, gen, d.logger))
				ctx := tc.hookCtx(t, gen)

				require.Error(t, d.onSlackBackfillDone(ctx, firstRunDayStart().AddDate(0, 0, -30)))
				var errMsg string
				require.NoError(t, database.QueryRow(`SELECT COALESCE(error_msg, '') FROM pipeline_runs
					WHERE pipeline = 'people-backfill'`).Scan(&errMsg))
				if tc.wantErr {
					assert.Contains(t, errMsg, context.DeadlineExceeded.Error(), "the budget's deadline is a failure")
				} else {
					assert.Empty(t, errMsg, "cancelled, not failed")
				}
				assert.NoFileExists(t, d.historyBackfillHooksStampPath(), "no stamp: retried on a later Step")
			})
		})
	}
}

// The daemon's own mention backfill runs once the Slack history is loaded.
// After the Inbox was cleared it leaves out an account whose history stopped
// loading before that: its messages carry no storing time that would tell
// they are old. An account that finished later is swept.
func TestHistoryBackfill_NoMentionsLoadedBeforeTheFreshStart(t *testing.T) {
	cleared := time.Now().Add(-time.Hour).Truncate(time.Second)
	before, after := cleared.Add(-time.Hour), cleared.Add(time.Minute)
	for _, c := range []struct {
		name   string
		status [2]string // of accounts 1 and 2
		at     [2]time.Time
		want   []string // channels with an item
	}{
		{"finished before", [2]string{"done", "done"}, [2]time.Time{before, before}, nil},
		{"off before", [2]string{"off", "off"}, [2]time.Time{before, before}, nil},
		{"finished after", [2]string{"done", "done"}, [2]time.Time{after, after}, []string{"1:C1", "2:C1"}},
		{"in the second of the clearing", [2]string{"done", "off"}, [2]time.Time{cleared, cleared}, []string{"1:C1", "2:C1"}},
		{"one of each", [2]string{"done", "done"}, [2]time.Time{before, after}, []string{"2:C1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, database, _ := newBackfillDaemon(t)
			d.config.Inbox.Enabled = true
			d.SetInboxPipeline(inbox.New(database, d.config, nil, d.logger))
			posted := time.Now().AddDate(0, 0, -10).Unix()
			for i := range 2 {
				id, err := database.CreateSlackAccount(db.SlackAccount{CurrentUserID: fmt.Sprintf("%d:U_ME", i+1)})
				require.NoError(t, err)
				require.NoError(t, database.UpsertMessage(db.Message{ChannelID: fmt.Sprintf("%d:C1", id), TS: fmt.Sprintf("%d.000100", posted),
					UserID: fmt.Sprintf("%d:U_BOB", id), Text: "<@U_ME> loaded history", SyncedAt: float64(posted)}))
				_, err = database.StartHistoryBackfill("slack", id, 0, 100, c.at[i])
				require.NoError(t, err)
				rows, err := database.ListHistoryBackfills()
				require.NoError(t, err)
				if c.status[i] == "done" {
					require.NoError(t, database.AdvanceHistoryBackfill(rows[i].ID, 0, c.at[i]))
				} else {
					require.NoError(t, database.SetHistoryBackfillStatus(rows[i].ID, c.status[i], c.at[i]))
				}
			}
			_, err := database.Exec(`UPDATE inbox_setup SET fresh_start_at = ?`, cleared.Unix())
			require.NoError(t, err)
			floor := time.Now().AddDate(0, 0, -30)

			channels := func() []string {
				items, err := database.GetInboxItems(db.InboxFilter{})
				require.NoError(t, err)
				var out []string
				for _, it := range items {
					out = append(out, it.ChannelID)
				}
				slices.Sort(out)
				return out
			}
			// What the clearing did cannot be read: no stamp, nothing made.
			_, err = database.Exec(`ALTER TABLE inbox_setup RENAME TO inbox_setup_hidden`)
			require.NoError(t, err)
			require.Error(t, d.onSlackBackfillDone(context.Background(), floor))
			assert.NoFileExists(t, d.historyBackfillHooksStampPath())
			assert.Empty(t, channels())
			_, err = database.Exec(`ALTER TABLE inbox_setup_hidden RENAME TO inbox_setup`)
			require.NoError(t, err)

			require.NoError(t, d.onSlackBackfillDone(context.Background(), floor), "the next Step runs it")
			assert.FileExists(t, d.historyBackfillHooksStampPath())
			assert.Equal(t, c.want, channels())

			// A restart that lost the stamp runs the step again.
			require.NoError(t, os.Remove(d.historyBackfillHooksStampPath()))
			d.mentionsBackfilled = ""
			require.NoError(t, d.onSlackBackfillDone(context.Background(), floor))
			assert.Equal(t, c.want, channels())
		})
	}
}
