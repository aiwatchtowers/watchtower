package cmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/asks"
	"watchtower/internal/chat"
	"watchtower/internal/daemon"
	"watchtower/internal/db"
)

var (
	checkinRunSlot = time.Date(2026, 12, 14, 11, 0, 0, 0, time.UTC)
	checkinRunNow  = checkinRunSlot.Add(time.Minute)
)

const checkinAskReply = "All on track.\n\n```owner-ask\n{\"title\":\"Pick the index\",\"question\":\"Which index ships first?\",\"options\":[\"Trigram\",\"Full text\"]}\n```\n"

// checkinFixture is one handed-over goal with a claimed slot.
type checkinFixture struct {
	d     *db.DB
	wb    int64
	goal  int64
	claim db.WatchmanCheckinClaim
	clock time.Time // the host's now
	logs  []string
}

// newCheckinFixture hands a goal over (the project's default 30m interval),
// schedules it through the claim and claims its slot checkinRunSlot at
// checkinRunNow.
func newCheckinFixture(t *testing.T) *checkinFixture {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "watchtower.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	goal := db.SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "Ship the search")
	// Past its start turn (watchman_start_turn_test.go has that one).
	_, err = d.Exec(`INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by, start_done_at, start_tasks_state)
		VALUES (?, 'Ship the search by Friday', '2026-12-10T09:00:00Z', 'owner_ui', '2026-12-10T09:00:00Z', 'closed')`, goal)
	require.NoError(t, err)
	require.NoError(t, d.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: goal, ArmedAt: checkinRunSlot.Add(-4 * time.Hour), ArmedBy: "cli"}))
	f := &checkinFixture{d: d, wb: wb, goal: goal, clock: checkinRunNow}
	got, err := d.ClaimWatchmanCheckins(context.Background(), checkinRunSlot.Add(-5*time.Minute))
	require.NoError(t, err)
	require.Empty(t, got, "the first pass schedules")
	f.claimAt(t, checkinRunNow)
	require.Equal(t, checkinRunSlot, f.claim.Slot)
	return f
}

// claimAt claims the goal's due slot at now, as the daemon's pass does.
func (f *checkinFixture) claimAt(t *testing.T, now time.Time) {
	t.Helper()
	got, err := f.d.ClaimWatchmanCheckins(context.Background(), now)
	require.NoError(t, err)
	require.Len(t, got, 1)
	f.claim, f.clock = got[0], now
}

// finish ends the claim with res as the daemon does, and claims the next
// slot when it is due.
func (f *checkinFixture) finishAndClaimNext(t *testing.T, res daemon.CheckinResult) {
	t.Helper()
	finish := f.d.FinishWatchmanCheckin
	if res.DigestLost {
		finish = f.d.FinishWatchmanCheckinDigestLost
	}
	require.NoError(t, finish(context.Background(), f.claim, res.ReplyAt, res.DigestAt, res.ReplyID))
	f.claimAt(t, res.ReplyAt.Add(30*time.Minute))
}

func (f *checkinFixture) host(spawn checkinSpawner) checkinHost {
	return checkinHost{spawn: spawn, withTools: func() bool { return true }, now: func() time.Time { return f.clock },
		logf: func(format string, args ...any) { f.logs = append(f.logs, fmt.Sprintf(format, args...)) },
		pr:   func(context.Context, string, string) (*checkinPR, error) { return nil, nil },
		live: func(context.Context) (map[int64]bool, error) { return map[int64]bool{}, nil }}
}

func (f *checkinFixture) run(t *testing.T, spawn checkinSpawner) (daemon.CheckinResult, error) {
	t.Helper()
	return runCheckin(context.Background(), f.d, f.host(spawn), f.claim)
}

// fakeCompose stands in for the `ai query --checkin` child: it writes the
// slot's trigger (keyed, under the --turn) when missing and a reply under
// it, as compose would, unless reason refuses the turn.
type fakeCompose struct {
	d      *db.DB
	reply  string
	reason string
	exit   int
	during func()

	mu    sync.Mutex
	calls int
	argv  []string
	env   []string
}

func (c *fakeCompose) spawn(ctx context.Context, argv, env []string) (int, string, error) {
	c.mu.Lock()
	c.calls++
	c.argv, c.env = argv, env
	c.mu.Unlock()
	if c.during != nil {
		c.during()
	}
	if c.reason != "" {
		return c.exit, c.reason, nil
	}
	conv, turn, slot := flagValue(argv, "--conversation"), flagValue(argv, "--turn"), flagValue(argv, "--checkin")
	at, err := time.Parse(time.RFC3339, slot)
	if err != nil {
		return 2, "", err
	}
	var goal int64
	err = c.d.QueryRow(`SELECT CAST(context_id AS INTEGER) FROM chat_conversations WHERE id = ?`, conv).Scan(&goal)
	if errors.Is(err, sql.ErrNoRows) {
		return 1, chat.ReasonNotFound, nil
	}
	if err != nil {
		return 1, "", err
	}
	key := db.CheckinTriggerKey(goal, at)
	var trigger int64
	err = c.d.QueryRow(`SELECT id FROM chat_messages WHERE conversation_id = ? AND client_key = ?`, conv, key).Scan(&trigger)
	if errors.Is(err, sql.ErrNoRows) {
		res, ierr := c.d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, client_key) VALUES (?, 'user', ?, 1, ?, ?)`,
			conv, db.CheckinTriggerText, turn, key)
		if ierr != nil {
			return 1, "", ierr
		}
		trigger, _ = res.LastInsertId()
	} else if err != nil {
		return 1, "", err
	}
	if _, err := c.d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, parent_id) VALUES (?, 'assistant', ?, ?, ?, ?)`,
		conv, c.reply, float64(at.Add(time.Minute).Unix()), turn, trigger); err != nil { // the first slot's: checkinRunNow
		return 1, "", err
	}
	return 0, "", nil
}

func (f *checkinFixture) goalChat(t *testing.T) (conv int64, ok bool) {
	t.Helper()
	err := f.d.QueryRow(`SELECT id FROM chat_conversations WHERE context_type = ? AND context_id = ?`,
		db.WatchmanGoalContextType, fmt.Sprint(f.goal)).Scan(&conv)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false
	}
	require.NoError(t, err)
	return conv, true
}

func (f *checkinFixture) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, f.d.QueryRow(query, args...).Scan(&n))
	return n
}

func (f *checkinFixture) replyText(t *testing.T, id int64) string {
	t.Helper()
	var text string
	require.NoError(t, f.d.QueryRow(`SELECT text FROM chat_messages WHERE id = ?`, id).Scan(&text))
	return text
}

func (f *checkinFixture) askID(t *testing.T) sql.NullInt64 {
	t.Helper()
	var id sql.NullInt64
	require.NoError(t, f.d.QueryRow(`SELECT checkin_ask_id FROM watchman_goals WHERE target_id = ?`, f.goal).Scan(&id))
	return id
}

func (f *checkinFixture) openAsks(t *testing.T) int {
	return f.count(t, `SELECT COUNT(*) FROM owner_asks WHERE project_id = ? AND status = 'open'`, f.wb)
}

// TestRunCheckin_TriggerWithoutReplyRetries: a slot whose trigger has no
// done reply (a failed run) reruns under the trigger's turn id; the child is
// spawned once and no second trigger is written.
func TestRunCheckin_TriggerWithoutReplyRetries(t *testing.T) {
	f := newCheckinFixture(t)
	fail := &fakeCompose{d: f.d, reason: "provider_failed", exit: 1}
	// The first run's trigger, as compose writes it before the model fails.
	_, err := f.run(t, func(ctx context.Context, argv, env []string) (int, string, error) {
		ok := &fakeCompose{d: f.d, reply: "partial"}
		_, _, _ = ok.spawn(ctx, argv, env)
		_, err := f.d.Exec(`UPDATE chat_messages SET status = 'error' WHERE role = 'assistant'`)
		require.NoError(t, err)
		return fail.spawn(ctx, argv, env)
	})
	require.ErrorIs(t, err, errCheckinNoReply)
	conv, ok := f.goalChat(t)
	require.True(t, ok)
	var firstTurn string
	require.NoError(t, f.d.QueryRow(`SELECT turn_id FROM chat_messages WHERE client_key = ?`, db.CheckinTriggerKey(f.goal, checkinRunSlot)).Scan(&firstTurn))

	retry := &fakeCompose{d: f.d, reply: "All on track."}
	res, err := f.run(t, retry.spawn)
	require.NoError(t, err)
	assert.Equal(t, daemon.CheckinDone, res.Outcome)
	assert.Equal(t, 1, retry.calls)
	assert.Equal(t, firstTurn, flagValue(retry.argv, "--turn"), "the rerun reuses the trigger's turn id")
	assert.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ? AND client_key IS NOT NULL`, conv))
	assert.NotZero(t, res.ReplyID)
	assert.Equal(t, checkinRunNow, res.ReplyAt)
}

// TestRunCheckin_DoneReplyFinishesWithoutTurn: a slot whose reply is
// already done (the run died before the daemon wrote it) takes no turn.
func TestRunCheckin_DoneReplyFinishesWithoutTurn(t *testing.T) {
	f := newCheckinFixture(t)
	first := &fakeCompose{d: f.d, reply: "All on track."}
	want, err := f.run(t, first.spawn)
	require.NoError(t, err)

	again := &fakeCompose{d: f.d, reply: "second"}
	res, err := f.run(t, again.spawn)
	require.NoError(t, err)
	assert.Zero(t, again.calls)
	assert.Equal(t, daemon.CheckinDone, res.Outcome)
	assert.Equal(t, want.ReplyID, res.ReplyID)
	// The earlier run's digest time is unknown; any run of the slot read
	// it at or after the slot.
	assert.Equal(t, checkinRunSlot, res.DigestAt)
}

// TestRunCheckin_DoneReplyWithFenceFilesAsk: a done reply still carrying
// its block (the run died before it filed the ask) files it on the rerun,
// once; a third run files nothing.
func TestRunCheckin_DoneReplyWithFenceFilesAsk(t *testing.T) {
	f := newCheckinFixture(t)
	_, err := f.run(t, func(ctx context.Context, argv, env []string) (int, string, error) {
		c := &fakeCompose{d: f.d, reply: checkinAskReply}
		code, reason, err := c.spawn(ctx, argv, env)
		return code, reason, errors.Join(err, context.Canceled)
	})
	// The reply landed: the run is done even though its child "died".
	require.NoError(t, err)
	_, err = f.d.Exec(`UPDATE watchman_goals SET checkin_ask_id = NULL`)
	require.NoError(t, err)
	_, err = f.d.Exec(`DELETE FROM owner_asks`)
	require.NoError(t, err)
	_, err = f.d.Exec(`UPDATE chat_messages SET text = ? WHERE role = 'assistant'`, checkinAskReply)
	require.NoError(t, err)

	none := &fakeCompose{d: f.d}
	res, err := f.run(t, none.spawn)
	require.NoError(t, err)
	assert.Zero(t, none.calls)
	assert.Equal(t, 1, f.openAsks(t))
	assert.Equal(t, "All on track.", f.replyText(t, res.ReplyID))

	_, err = f.run(t, none.spawn)
	require.NoError(t, err)
	assert.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM owner_asks`))
	assert.Equal(t, "All on track.", f.replyText(t, res.ReplyID))
}

// TestRunCheckin_GoalReachedBeforeSpawnDrops: a goal reached (or taken back,
// or gone) since its claim opens no chat and takes no turn.
func TestRunCheckin_GoalReachedBeforeSpawnDrops(t *testing.T) {
	for name, change := range map[string]string{
		"reached":  `UPDATE watchman_goals SET reached_at = '2026-12-14T10:59:00Z' WHERE target_id = ?`,
		"disarmed": `DELETE FROM watchman_arming WHERE ref_id = ?`,
		"gone":     `DELETE FROM watchman_goals WHERE target_id = ?`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newCheckinFixture(t)
			_, err := f.d.Exec(change, f.goal)
			require.NoError(t, err)
			c := &fakeCompose{d: f.d, reply: "x"}
			res, err := f.run(t, c.spawn)
			require.NoError(t, err)
			assert.Equal(t, daemon.CheckinGone, res.Outcome)
			assert.Zero(t, c.calls)
			_, ok := f.goalChat(t)
			assert.False(t, ok)
		})
	}
}

// TestRunCheckin_BusyIsBusy: the child's conversation_busy refusal is busy.
func TestRunCheckin_BusyIsBusy(t *testing.T) {
	f := newCheckinFixture(t)
	c := &fakeCompose{d: f.d, reason: chat.ReasonConversationBusy, exit: 1}
	res, err := f.run(t, c.spawn)
	require.NoError(t, err)
	assert.Equal(t, daemon.CheckinBusy, res.Outcome)
}

// TestRunCheckin_StaleIsStale: checkin_stale (the owner chatted past a
// failed run) is CheckinStale; the runner writes nothing, the daemon skips
// the slot (db.SkipWatchmanCheckin).
func TestRunCheckin_StaleIsStale(t *testing.T) {
	f := newCheckinFixture(t)
	var before string
	read := func() string {
		var due, slot sql.NullString
		var failures int
		require.NoError(t, f.d.QueryRow(`SELECT checkin_due_at, checkin_slot, checkin_failures FROM watchman_goals WHERE target_id = ?`, f.goal).
			Scan(&due, &slot, &failures))
		return fmt.Sprint(due, slot, failures)
	}
	before = read()
	c := &fakeCompose{d: f.d, reason: chat.ReasonCheckinStale, exit: 1}
	res, err := f.run(t, c.spawn)
	require.NoError(t, err)
	assert.Equal(t, daemon.CheckinStale, res.Outcome)
	assert.Equal(t, before, read())
}

// TestRunCheckin_ConversationGoneIsFailure: the goal reached during the turn
// takes its chat with it: the run fails, and the next claim skips the goal.
func TestRunCheckin_ConversationGoneIsFailure(t *testing.T) {
	f := newCheckinFixture(t)
	c := &fakeCompose{d: f.d, reason: chat.ReasonNotFound, exit: 1, during: func() {
		_, err := f.d.Exec(`UPDATE watchman_goals SET reached_at = '2026-12-14T11:00:30Z' WHERE target_id = ?`, f.goal)
		require.NoError(t, err)
		_, err = f.d.Exec(`DELETE FROM chat_conversations WHERE context_type = ?`, db.WatchmanGoalContextType)
		require.NoError(t, err)
	}}
	_, err := f.run(t, c.spawn)
	require.Error(t, err)
	assert.Contains(t, err.Error(), chat.ReasonNotFound)
	claims, err := f.d.ClaimWatchmanCheckins(context.Background(), f.claim.Lease.Add(time.Hour))
	require.NoError(t, err)
	for _, cl := range claims {
		assert.NotEqual(t, f.goal, cl.TargetID)
	}
}

// TestRunCheckin_FilesOwnerAsk: the reply's block becomes a session-less
// agent question on the goal, recorded as the check-in's ask, and leaves
// the reply.
func TestRunCheckin_FilesOwnerAsk(t *testing.T) {
	f := newCheckinFixture(t)
	c := &fakeCompose{d: f.d, reply: checkinAskReply}
	res, err := f.run(t, c.spawn)
	require.NoError(t, err)
	require.Equal(t, daemon.CheckinDone, res.Outcome)
	id := f.askID(t)
	require.True(t, id.Valid)
	var kind, origin, title, payload string
	var target, session sql.NullInt64
	require.NoError(t, f.d.QueryRow(`SELECT kind, origin, title, payload, target_id, session_id FROM owner_asks WHERE id = ?`, id.Int64).
		Scan(&kind, &origin, &title, &payload, &target, &session))
	assert.Equal(t, asks.KindQuestion, kind)
	assert.Equal(t, asks.OriginAgent, origin)
	assert.Equal(t, "Pick the index", title)
	assert.Contains(t, payload, "Which index ships first?")
	assert.Equal(t, f.goal, target.Int64)
	assert.False(t, session.Valid)
	assert.Equal(t, "All on track.", f.replyText(t, res.ReplyID))
}

// TestRunCheckin_FilesOwnerAsk_OpenAskKeepsQuestionAsText: while the last
// check-in's ask is open, the next block stays in the reply as a line.
func TestRunCheckin_FilesOwnerAsk_OpenAskKeepsQuestionAsText(t *testing.T) {
	f := newCheckinFixture(t)
	res0, err := f.run(t, (&fakeCompose{d: f.d, reply: checkinAskReply}).spawn)
	require.NoError(t, err)
	first := f.askID(t)

	f.finishAndClaimNext(t, res0)
	res, err := f.run(t, (&fakeCompose{d: f.d, reply: checkinAskReply}).spawn)
	require.NoError(t, err)
	assert.Equal(t, daemon.CheckinDone, res.Outcome)
	assert.Equal(t, first, f.askID(t))
	assert.Equal(t, 1, f.openAsks(t))
	assert.Equal(t, "All on track.\n\nВопрос: Which index ships first? (Trigram / Full text)", f.replyText(t, res.ReplyID))
}

// TestRunCheckin_FilesOwnerAsk_CapKeepsQuestionAsText: at the workbench's
// open-ask cap the block stays in the reply as a line, and the run is done.
func TestRunCheckin_FilesOwnerAsk_CapKeepsQuestionAsText(t *testing.T) {
	f := newCheckinFixture(t)
	for i := range asks.MaxOpenPerWorkbench {
		require.NoError(t, f.d.WithTx(func(tx *sql.Tx) error {
			_, _, err := f.d.InsertOwnerAsk(tx, db.OwnerAsk{WorkbenchID: f.wb, Kind: asks.KindQuestion, Title: fmt.Sprint("ask ", i),
				Payload: `{"questions":[{"id":"1","question":"q","options":[{"label":"a"},{"label":"b"}]}]}`, Level: "quick", Origin: asks.OriginAgent})
			return err
		}))
	}
	res, err := f.run(t, (&fakeCompose{d: f.d, reply: checkinAskReply}).spawn)
	require.NoError(t, err)
	assert.Equal(t, daemon.CheckinDone, res.Outcome)
	assert.False(t, f.askID(t).Valid)
	assert.Equal(t, asks.MaxOpenPerWorkbench, f.openAsks(t))
	assert.Equal(t, "All on track.\n\nВопрос: Which index ships first? (Trigram / Full text)", f.replyText(t, res.ReplyID))
}

// TestRunCheckin_FilesOwnerAsk_MalformedLeftAsIs: a block that is not
// well formed files nothing and stays in the reply.
func TestRunCheckin_FilesOwnerAsk_MalformedLeftAsIs(t *testing.T) {
	f := newCheckinFixture(t)
	reply := "All on track.\n\n```owner-ask\n{\"title\":\"t\",\"question\":\"q\",\"options\":[\"only one\"]}\n```"
	res, err := f.run(t, (&fakeCompose{d: f.d, reply: reply}).spawn)
	require.NoError(t, err)
	assert.Equal(t, daemon.CheckinDone, res.Outcome)
	assert.Zero(t, f.count(t, `SELECT COUNT(*) FROM owner_asks`))
	assert.Equal(t, reply, f.replyText(t, res.ReplyID))
	assert.Len(t, f.logs, 1)
}

// TestParseOwnerAsk_LastFenceOnly: only the reply's last block counts; an
// earlier one stays as text.
func TestParseOwnerAsk_LastFenceOnly(t *testing.T) {
	text := "Intro.\n\n```owner-ask\n{\"title\":\"Old\",\"question\":\"Old one?\",\"options\":[\"a\",\"b\"]}\n```\n\nMiddle.\n\n" +
		"```owner-ask\n{\"title\":\"New\",\"question\":\"New one?\",\"options\":[\"x\",\"y\",\"z\"]}\n```\n"
	ask, rest, ok := parseOwnerAsk(text)
	require.True(t, ok)
	assert.Equal(t, "New", ask.Title)
	assert.Equal(t, []string{"x", "y", "z"}, ask.Options)
	assert.Equal(t, "Intro.\n\n```owner-ask\n{\"title\":\"Old\",\"question\":\"Old one?\",\"options\":[\"a\",\"b\"]}\n```\n\nMiddle.", rest)

	for name, bad := range map[string]string{
		"none":       "plain reply",
		"unclosed":   "x\n```owner-ask\n{\"title\":\"t\",\"question\":\"q\",\"options\":[\"a\",\"b\"]}\n",
		"bad json":   "x\n```owner-ask\n{title}\n```",
		"five opts":  "x\n```owner-ask\n{\"title\":\"t\",\"question\":\"q\",\"options\":[\"a\",\"b\",\"c\",\"d\",\"e\"]}\n```",
		"no title":   "x\n```owner-ask\n{\"title\":\"\",\"question\":\"q\",\"options\":[\"a\",\"b\"]}\n```",
		"same label": "x\n```owner-ask\n{\"title\":\"t\",\"question\":\"q\",\"options\":[\"a\",\"a\"]}\n```",
	} {
		_, rest, ok := parseOwnerAsk(bad)
		assert.False(t, ok, name)
		assert.Equal(t, bad, rest, name)
	}
}

// TestRunCheckin_SpawnSetsBackgroundOrigin: the child runs as background AI
// under the check-in purpose and the watchman turn origin, with the goal
// chat's tools bound to the goal when the provider runs an MCP child.
func TestRunCheckin_SpawnSetsBackgroundOrigin(t *testing.T) {
	f := newCheckinFixture(t)
	c := &fakeCompose{d: f.d, reply: "All on track."}
	_, err := f.run(t, c.spawn)
	require.NoError(t, err)
	assert.Contains(t, c.env, aiconsent.EnvOrigin+"=background")
	assert.Equal(t, "watchman.checkin", flagValue(c.argv, "--purpose"))
	assert.Equal(t, "watchman", flagValue(c.argv, "--turn-origin"))
	assert.Equal(t, checkinRunSlot.Format(time.RFC3339), flagValue(c.argv, "--checkin"))
	assert.Equal(t, "watchman_goal", flagValue(c.argv, "--compose"))
	assert.Equal(t, fmt.Sprint(f.goal), flagValue(c.argv, "--context-id"))
	assert.Equal(t, "watchman", flagValue(c.argv, "--surface"))

	f2 := newCheckinFixture(t)
	c2 := &fakeCompose{d: f2.d, reply: "All on track."}
	h := f2.host(c2.spawn)
	h.withTools = func() bool { return false }
	_, err = runCheckin(context.Background(), f2.d, h, f2.claim)
	require.NoError(t, err)
	assert.NotContains(t, c2.argv, "--tools")
}

// TestExecCheckinSpawner_ReadsReasonAndExit: the real spawner hands the
// child the host's flags, the origin env and the empty prompt, and answers
// its exit code and last error reason.
func TestExecCheckinSpawner_ReadsReasonAndExit(t *testing.T) {
	dir := t.TempDir()
	stub := filepath.Join(dir, "watchtower")
	out := filepath.Join(dir, "seen")
	script := "#!/bin/sh\n{ echo \"$@\"; echo \"$WATCHTOWER_AI_ORIGIN\"; cat; } > " + shQuote(out) + "\n" +
		"echo '{\"type\":\"started\"}'\necho '{\"type\":\"error\",\"reason\":\"conversation_busy\"}'\nexit 3\n"
	require.NoError(t, os.WriteFile(stub, []byte(script), 0o700))
	spawn := execCheckinSpawner(stub, "acme", "/cfg.yaml", "/w.db", time.Hour)
	code, reason, err := spawn(context.Background(), []string{"ai", "query"}, []string{aiconsent.EnvOrigin + "=background"})
	require.NoError(t, err)
	assert.Equal(t, 3, code)
	assert.Equal(t, chat.ReasonConversationBusy, reason)
	seen, err := os.ReadFile(out)
	require.NoError(t, err)
	assert.Equal(t, "ai query --workspace acme --config /cfg.yaml --db-path /w.db\nbackground\n"+checkinStdin, strings.TrimSpace(string(seen)))
}

// TestExecCheckinSpawner_CancelKillsGroupHoldingStdout: a cancelled child
// whose descendant ignores SIGTERM and keeps stdout open is killed with its
// whole group once the grace is over; the spawner returns. A regression
// fails the test at its deadline instead of hanging the package.
func TestExecCheckinSpawner_CancelKillsGroupHoldingStdout(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "ready")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	stub := filepath.Join(dir, "watchtower")
	// The subshell inherits stdout, ignores SIGTERM (and so does its
	// sleep), and says it is up on the fifo.
	script := "#!/bin/sh\n( trap '' TERM; echo up > " + shQuote(fifo) + "; while :; do sleep 1; done ) &\nwait\n"
	require.NoError(t, os.WriteFile(stub, []byte(script), 0o700))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ready, _ := watchCheckinFifo(t, fifo)
	run := startCheckinStub(t, ctx, stub, 0)
	deadline := checkinTestDeadline(t)

	select {
	case <-ready:
	case <-run.finished:
		t.Fatalf("the spawner returned before the stub was up: %v", run.err)
	case <-deadline:
		t.Fatal("the stub never came up")
	}
	cancel()
	select {
	case <-run.finished:
		require.ErrorIs(t, run.err, context.Canceled)
	case <-deadline:
		t.Fatal("the spawner did not return after the cancel")
	}
}

// TestExecCheckinSpawner_ChildClosingStdoutKeepsItsExit: a child that
// closes stdout and runs on is not killed when its stdout ends; its own exit
// code comes back. The stub stays blocked until the spawner is inside its
// non-reaping exit wait, so a kill sent any earlier would show as -1.
func TestExecCheckinSpawner_ChildClosingStdoutKeepsItsExit(t *testing.T) {
	dir := t.TempDir()
	gate, gatePath := newCheckinGate(t, dir)
	stub := filepath.Join(dir, "watchtower")
	script := "#!/bin/sh\nexec 1>&-\nread x < " + shQuote(gatePath) + "\nexit 5\n"
	require.NoError(t, os.WriteFile(stub, []byte(script), 0o700))
	checkinWaitExit = func(pid int) error {
		_, _ = gate.WriteString("go\n")
		return waitChildExit(pid)
	}
	run := startCheckinStub(t, context.Background(), stub, time.Hour, func() { _ = gate.Close() })
	select {
	case <-run.finished:
		require.NoError(t, run.err)
		assert.Equal(t, 5, run.code)
	case <-checkinTestDeadline(t):
		t.Fatal("the spawner did not return")
	}
}

// TestExecCheckinSpawner_FailedExitWatchKillsTheGroup: when the exit watch
// fails, the still unreaped child (here one that closed stdout and would
// block for ever) is killed with its whole group before the reap, so the
// spawner returns and a descendant that left stdout goes too; the failure is
// logged with the child's pid and the error.
func TestExecCheckinSpawner_FailedExitWatchKillsTheGroup(t *testing.T) {
	dir := t.TempDir()
	gate, gatePath := newCheckinGate(t, dir)
	alivePath := filepath.Join(dir, "alive")
	require.NoError(t, syscall.Mkfifo(alivePath, 0o600))
	// Open before the stub: the descendant's open for writing then never
	// blocks, and its death is the fifo's EOF.
	alive, err := os.OpenFile(alivePath, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = alive.Close() })
	stub := filepath.Join(dir, "watchtower")
	// The descendant holds the fifo, says its pid, and only then closes
	// stdout, so stdout ends after it is up. Both block on the gate.
	script := "#!/bin/sh\nsh -c 'echo $$ >&3; exec 1>&-; read x < \"$1\"' sh " + shQuote(gatePath) +
		" 3>" + shQuote(alivePath) + " &\nexec 1>&-\nread x < " + shQuote(gatePath) + "\nexit 5\n"
	require.NoError(t, os.WriteFile(stub, []byte(script), 0o700))
	var watchedPid atomic.Int64
	checkinWaitExit = func(pid int) error {
		watchedPid.Store(int64(pid))
		return errors.New("injected watch failure")
	}
	var logged strings.Builder
	var logMu sync.Mutex
	prev := log.Writer()
	log.SetOutput(writerFunc(func(b []byte) (int, error) {
		logMu.Lock()
		defer logMu.Unlock()
		return logged.Write(b)
	}))
	t.Cleanup(func() { log.SetOutput(prev) })
	run := startCheckinStub(t, context.Background(), stub, time.Hour, func() { _ = gate.Close() })
	deadline := checkinTestDeadline(t)
	select {
	case <-run.finished:
		require.NoError(t, run.err)
		assert.Equal(t, -1, run.code, "the stub ends by the group's SIGKILL")
	case <-deadline:
		t.Fatal("the spawner hung in its reap")
	}
	logMu.Lock()
	line := logged.String()
	logMu.Unlock()
	assert.Contains(t, line, fmt.Sprintf("exit watch for pid %d failed", watchedPid.Load()))
	assert.Contains(t, line, "injected watch failure")

	// The descendant wrote its pid before stdout ended; the read ends at
	// EOF only once it is dead (the gate stays open until the cleanup).
	type readResult struct {
		b   []byte
		err error
	}
	gone := make(chan readResult, 1)
	// Blocking reads from here on: the writer is open, so a read waits for
	// its end instead of failing with EAGAIN (on Darwin a fifo is not
	// polled). The cleanup's gate close ends a read stuck on a live one.
	require.NoError(t, syscall.SetNonblock(int(alive.Fd()), false))
	go func() {
		b, err := io.ReadAll(alive)
		gone <- readResult{b, err}
	}()
	select {
	case r := <-gone:
		require.NoError(t, r.err)
		assert.NotEmpty(t, strings.TrimSpace(string(r.b)), "the descendant said its pid")
	case <-deadline:
		t.Fatal("the descendant outlived the spawner")
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

// watchCheckinFifo closes ready once a line is written to fifo. It holds
// the fifo open read-write, so neither its reader nor a stub's writer ever
// blocks in an open; its cleanup closes the fifo, which ends a read still
// waiting (a stub that failed before it was up), and waits for the reader.
func watchCheckinFifo(t *testing.T, fifo string) (ready, done <-chan struct{}) {
	t.Helper()
	f, err := os.OpenFile(fifo, os.O_RDWR, 0)
	require.NoError(t, err)
	up, gone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(gone)
		if n, err := f.Read(make([]byte, 16)); err == nil && n > 0 {
			close(up)
		}
	}()
	t.Cleanup(func() {
		_ = f.Close()
		<-gone
	})
	return up, gone
}

// newCheckinGate makes a fifo the test holds open read-write. A stub's
// `read x < gate` then opens it at once (a writer exists) and waits for a
// line; writing one releases it, and closing the gate ends the read at EOF.
// No side ever blocks in an open.
func newCheckinGate(t *testing.T, dir string) (*os.File, string) {
	t.Helper()
	path := filepath.Join(dir, "gate")
	require.NoError(t, syscall.Mkfifo(path, 0o600))
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })
	return f, path
}

// shQuote quotes s as one sh word (the temp dir may hold spaces).
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// checkinStubRun is one execCheckinSpawner run of a test stub; its fields
// are set once finished is closed.
type checkinStubRun struct {
	code     int
	err      error
	finished chan struct{}
}

// startCheckinStub runs the spawner on stub in a goroutine. Its cleanup
// waits for the stub to have started or for the spawner to have returned
// without it, then kills the stub's group through the spawner's own guarded
// signal (a no-op once the stub is reaped, so a recycled group id is never
// hit), runs release (unblocking whatever the stub waits on), and waits for
// the spawner to return before the seams are reset.
func startCheckinStub(t *testing.T, ctx context.Context, stub string, grace time.Duration, release ...func()) *checkinStubRun {
	t.Helper()
	started := make(chan func(syscall.Signal), 1)
	checkinChildStarted = func(signal func(syscall.Signal)) { started <- signal }
	run := &checkinStubRun{finished: make(chan struct{})}
	t.Cleanup(func() {
		select {
		case signal := <-started:
			signal(syscall.SIGKILL)
		case <-run.finished:
		}
		for _, r := range release {
			r()
		}
		<-run.finished
		checkinChildStarted, checkinWaitExit = nil, waitChildExit
	})
	go func() {
		defer close(run.finished)
		run.code, _, run.err = execCheckinSpawner(stub, "", "/cfg.yaml", "/w.db", grace)(ctx, nil, nil)
	}()
	return run
}

// checkinTestDeadline fires shortly before the test binary's own timeout,
// so a hung spawner fails its test (and runs its cleanup) instead of the
// package panicking with the stub still alive. Never fires without one.
func checkinTestDeadline(t *testing.T) <-chan time.Time {
	d, ok := t.Deadline()
	if !ok {
		return nil
	}
	timer := time.NewTimer(time.Until(d) * 9 / 10)
	t.Cleanup(func() { timer.Stop() })
	return timer.C
}

// TestExecCheckinSpawner_CancelledBeforeStartRunsNothing: a context already
// ended starts no child: the cancel is the error, not the start's (the
// binary is missing, so any start attempt would fail differently).
func TestExecCheckinSpawner_CancelledBeforeStartRunsNothing(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "watchtower")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	code, _, err := execCheckinSpawner(missing, "", "/cfg.yaml", "/w.db", time.Hour)(ctx, nil, nil)
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, -1, code)
}

// TestRunCheckin_GoalReachedDuringTurnFilesNoAsk: the goal reached while
// the turn ran (the judge posts into the same chat): the report stays, no
// question is filed and the block leaves the reply.
func TestRunCheckin_GoalReachedDuringTurnFilesNoAsk(t *testing.T) {
	for name, change := range map[string]string{
		"reached":    `UPDATE watchman_goals SET reached_at = '2026-12-14T11:00:30Z' WHERE target_id = ?`,
		"taken back": `DELETE FROM watchman_arming WHERE ref_id = ?`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newCheckinFixture(t)
			c := &fakeCompose{d: f.d, reply: checkinAskReply, during: func() {
				_, err := f.d.Exec(change, f.goal)
				require.NoError(t, err)
			}}
			res, err := f.run(t, c.spawn)
			require.NoError(t, err)
			assert.Equal(t, daemon.CheckinDone, res.Outcome)
			assert.Zero(t, f.count(t, `SELECT COUNT(*) FROM owner_asks`))
			assert.False(t, f.askID(t).Valid)
			assert.Equal(t, "All on track.", f.replyText(t, res.ReplyID))
		})
	}
}

// TestRunCheckin_RehandoverBeforeSpawnDrops: the goal handed over again
// after its slot was claimed: the claim is the old hand-over's, nothing runs.
func TestRunCheckin_RehandoverBeforeSpawnDrops(t *testing.T) {
	f := newCheckinFixture(t)
	require.NoError(t, f.d.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: f.goal, ArmedAt: checkinRunNow, ArmedBy: "cli"}))
	c := &fakeCompose{d: f.d, reply: "x"}
	res, err := f.run(t, c.spawn)
	require.NoError(t, err)
	assert.Equal(t, daemon.CheckinGone, res.Outcome)
	assert.Zero(t, c.calls)
}

// TestRunCheckin_LostLeaseWritesNothing: a run whose slot was claimed again
// while it ran writes neither an ask nor the reply's text, in each branch.
func TestRunCheckin_LostLeaseWritesNothing(t *testing.T) {
	for _, tc := range []string{"ask", "open ask", "cap"} {
		t.Run(tc, func(t *testing.T) {
			f := newCheckinFixture(t)
			switch tc {
			case "open ask":
				res0, err := f.run(t, (&fakeCompose{d: f.d, reply: checkinAskReply}).spawn)
				require.NoError(t, err)
				f.finishAndClaimNext(t, res0)
			case "cap":
				fillAsks(t, f)
			}
			asksBefore := f.count(t, `SELECT COUNT(*) FROM owner_asks`)
			askID := f.askID(t)
			c := &fakeCompose{d: f.d, reply: checkinAskReply, during: func() {
				// Another claimer took the slot after this lease ran out.
				_, err := f.d.Exec(`UPDATE watchman_goals SET checkin_due_at = '2026-12-14T12:30:00Z' WHERE target_id = ?`, f.goal)
				require.NoError(t, err)
			}}
			res, err := f.run(t, c.spawn)
			require.ErrorIs(t, err, db.ErrWatchmanCheckinLeaseLost)
			assert.Equal(t, daemon.CheckinDone, res.Outcome)
			assert.Equal(t, checkinAskReply, f.replyText(t, res.ReplyID))
			assert.Equal(t, asksBefore, f.count(t, `SELECT COUNT(*) FROM owner_asks`))
			assert.Equal(t, askID, f.askID(t))
		})
	}
}

// TestRunCheckin_ReplyAtIsCompletion: the next check-in is scheduled from
// when the turn's reply was read, not from the reply row's insert time.
func TestRunCheckin_ReplyAtIsCompletion(t *testing.T) {
	f := newCheckinFixture(t)
	f.clock = checkinRunNow.Add(7 * time.Minute)
	res, err := f.run(t, (&fakeCompose{d: f.d, reply: "All on track."}).spawn)
	require.NoError(t, err)
	assert.Equal(t, checkinRunNow.Add(7*time.Minute), res.ReplyAt)
}

// TestRunCheckin_DigestAtIsBeforeTheTurn: the digest watermark is the host
// time before the child started (the child reads its digest after it), so a
// change made while the model wrote shows in the next check-in's digest;
// the next one is still due an interval after the turn ended.
func TestRunCheckin_DigestAtIsBeforeTheTurn(t *testing.T) {
	f := newCheckinFixture(t)
	// The digest never starts before the goal's target was made.
	_, err := f.d.Exec(`UPDATE targets SET created_at = '2026-12-01T00:00:00Z' WHERE id = ?`, f.goal)
	require.NoError(t, err)
	changedAt := checkinRunNow.Add(3 * time.Minute)
	c := &fakeCompose{d: f.d, reply: "All on track.", during: func() {
		// The child read its digest; the turn ends at +7m. Anything changed
		// in between (changedAt stands for it) must be in the next digest.
		f.clock = checkinRunNow.Add(7 * time.Minute)
	}}
	res, err := f.run(t, c.spawn)
	require.NoError(t, err)
	assert.Equal(t, checkinRunNow, res.DigestAt)
	assert.Equal(t, checkinRunNow.Add(7*time.Minute), res.ReplyAt)
	f.finishAndClaimNext(t, res)
	assert.Equal(t, checkinRunNow.Add(37*time.Minute), f.claim.Slot)
	since, err := db.WatchmanCheckinSince(context.Background(), f.d, f.goal, f.claim.Slot)
	require.NoError(t, err)
	assert.False(t, since.After(changedAt), "next digest starts at %s, after the change at %s", since, changedAt)
}

// TestRunCheckin_FilesOwnerAsk_WorkbenchMovedFilesOnCurrent: the goal moved
// to another workbench (a merge) while the turn ran: the ask lands on the
// workbench the goal is on now.
func TestRunCheckin_FilesOwnerAsk_WorkbenchMovedFilesOnCurrent(t *testing.T) {
	f := newCheckinFixture(t)
	other, err := f.d.CreateWorkbench("acme-2", t.TempDir())
	require.NoError(t, err)
	c := &fakeCompose{d: f.d, reply: checkinAskReply, during: func() {
		_, err := f.d.Exec(`UPDATE targets SET project_id = ? WHERE id = ?`, other, f.goal)
		require.NoError(t, err)
	}}
	res, err := f.run(t, c.spawn)
	require.NoError(t, err)
	require.Equal(t, daemon.CheckinDone, res.Outcome)
	assert.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM owner_asks WHERE project_id = ? AND target_id = ?`, other, f.goal))
	assert.Equal(t, "All on track.", f.replyText(t, res.ReplyID))
}

// TestParseOwnerAsk_BackticksInsideJSON: three backticks inside a JSON
// string do not close the block; only a line of its own does.
func TestParseOwnerAsk_BackticksInsideJSON(t *testing.T) {
	text := "Status.\n\n```owner-ask\n{\"title\":\"Pick\",\"question\":\"Keep the ``` fence in docs?\",\"options\":[\"Yes\",\"No\"]}\n```\n"
	ask, rest, ok := parseOwnerAsk(text)
	require.True(t, ok)
	assert.Equal(t, "Keep the ``` fence in docs?", ask.Question)
	assert.Equal(t, "Status.", rest)
}

func fillAsks(t *testing.T, f *checkinFixture) {
	t.Helper()
	for i := range asks.MaxOpenPerWorkbench {
		require.NoError(t, f.d.WithTx(func(tx *sql.Tx) error {
			_, _, err := f.d.InsertOwnerAsk(tx, db.OwnerAsk{WorkbenchID: f.wb, Kind: asks.KindQuestion, Title: fmt.Sprint("ask ", i),
				Payload: `{"questions":[{"id":"1","question":"q","options":[{"label":"a"},{"label":"b"}]}]}`, Level: "quick", Origin: asks.OriginAgent})
			return err
		}))
	}
}

// A late goal in a serial pass gets only what is left of its lease
// (#3048 codex 7): the child cannot outlive the claim.
func TestRunCheckin_ChildTimeoutIsTheLeaseLeft(t *testing.T) {
	f := newCheckinFixture(t)
	f.clock = f.claim.Lease.Add(-3 * time.Minute)
	var left time.Duration
	c := &fakeCompose{d: f.d, reply: "All on track."}
	res, err := f.run(t, func(ctx context.Context, argv, env []string) (int, string, error) {
		dl, ok := ctx.Deadline()
		require.True(t, ok)
		left = time.Until(dl)
		return c.spawn(ctx, argv, env)
	})
	require.NoError(t, err)
	assert.Equal(t, daemon.CheckinDone, res.Outcome)
	assert.LessOrEqual(t, left, 3*time.Minute)
	assert.Greater(t, left, 2*time.Minute)
}

// A claim whose lease ran out before its turn spawns nothing: another pass
// may hold the slot by now.
func TestRunCheckin_LeaseRanOutSpawnsNothing(t *testing.T) {
	f := newCheckinFixture(t)
	f.clock = f.claim.Lease
	c := &fakeCompose{d: f.d, reply: "All on track."}
	_, err := f.run(t, c.spawn)
	require.ErrorIs(t, err, errCheckinLeaseRanOut)
	assert.Equal(t, 0, c.calls)
}

// A stub that fails before it says it is up leaves no reader blocked on the
// fifo: the cleanup releases it (#3048 T4/Y2).
func TestWatchCheckinFifo_CleanupReleasesTheReader(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "ready")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	var ready, done <-chan struct{}
	t.Run("nothing writes", func(t *testing.T) {
		ready, done = watchCheckinFifo(t, fifo)
	})
	select {
	case <-done:
	case <-checkinTestDeadline(t):
		t.Fatal("the fifo reader is still blocked after its cleanup")
	}
	select {
	case <-ready:
		t.Fatal("ready without a line")
	default:
	}
}
