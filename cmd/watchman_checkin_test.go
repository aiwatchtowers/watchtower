package cmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	logs  []string
}

func newCheckinFixture(t *testing.T) *checkinFixture {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "watchtower.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	goal := db.SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "Ship the search")
	_, err = d.Exec(`INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by) VALUES (?, 'Ship the search by Friday', '2026-12-10T09:00:00Z', 'owner_ui')`, goal)
	require.NoError(t, err)
	require.NoError(t, d.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: goal, ArmedAt: checkinRunSlot.Add(-4 * time.Hour), ArmedBy: "cli"}))
	f := &checkinFixture{d: d, wb: wb, goal: goal}
	f.claimSlot(t, checkinRunSlot)
	return f
}

// claimSlot puts the goal's slot at slot, leased as the daemon's claim does.
func (f *checkinFixture) claimSlot(t *testing.T, slot time.Time) {
	t.Helper()
	f.claim = db.WatchmanCheckinClaim{TargetID: f.goal, WorkbenchID: f.wb, Slot: slot,
		Lease: checkinRunNow.Add(db.WatchmanCheckinLease), Interval: 2 * time.Hour}
	_, err := f.d.Exec(`UPDATE watchman_goals SET checkin_slot = ?, checkin_due_at = ? WHERE target_id = ?`,
		checkinTime(slot), checkinTime(f.claim.Lease), f.goal)
	require.NoError(t, err)
}

func (f *checkinFixture) host(spawn checkinSpawner) checkinHost {
	return checkinHost{spawn: spawn, withTools: func() bool { return true }, now: func() time.Time { return checkinRunNow },
		logf: func(format string, args ...any) { f.logs = append(f.logs, fmt.Sprintf(format, args...)) }}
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
		conv, c.reply, float64(checkinRunNow.Unix()), turn, trigger); err != nil {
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

// TestRunCheckin_StaleSkipsSlot: checkin_stale skips the slot to an interval
// after now without counting a failure; the daemon's Drop then matches
// nothing.
func TestRunCheckin_StaleSkipsSlot(t *testing.T) {
	f := newCheckinFixture(t)
	_, err := f.d.Exec(`UPDATE watchman_goals SET checkin_failures = 1 WHERE target_id = ?`, f.goal)
	require.NoError(t, err)
	c := &fakeCompose{d: f.d, reason: chat.ReasonCheckinStale, exit: 1}
	res, err := f.run(t, c.spawn)
	require.NoError(t, err)
	assert.Equal(t, daemon.CheckinGone, res.Outcome)
	var slot, due sql.NullString
	var failures int
	require.NoError(t, f.d.QueryRow(`SELECT checkin_slot, checkin_due_at, checkin_failures FROM watchman_goals WHERE target_id = ?`, f.goal).
		Scan(&slot, &due, &failures))
	assert.False(t, slot.Valid)
	assert.Equal(t, checkinTime(checkinRunNow.Add(2*time.Hour)), due.String)
	assert.Zero(t, failures)
	require.NoError(t, f.d.DropWatchmanCheckin(context.Background(), f.claim))
	require.NoError(t, f.d.QueryRow(`SELECT checkin_due_at FROM watchman_goals WHERE target_id = ?`, f.goal).Scan(&due))
	assert.Equal(t, checkinTime(checkinRunNow.Add(2*time.Hour)), due.String)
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
	_, err := f.run(t, (&fakeCompose{d: f.d, reply: checkinAskReply}).spawn)
	require.NoError(t, err)
	first := f.askID(t)

	f.claimSlot(t, checkinRunSlot.Add(2*time.Hour))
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
	script := "#!/bin/sh\n{ echo \"$@\"; echo \"$WATCHTOWER_AI_ORIGIN\"; cat; } > " + out + "\n" +
		"echo '{\"type\":\"started\"}'\necho '{\"type\":\"error\",\"reason\":\"conversation_busy\"}'\nexit 3\n"
	require.NoError(t, os.WriteFile(stub, []byte(script), 0o700))
	spawn := execCheckinSpawner(stub, "acme", "/cfg.yaml", "/w.db")
	code, reason, err := spawn(context.Background(), []string{"ai", "query"}, []string{aiconsent.EnvOrigin + "=background"})
	require.NoError(t, err)
	assert.Equal(t, 3, code)
	assert.Equal(t, chat.ReasonConversationBusy, reason)
	seen, err := os.ReadFile(out)
	require.NoError(t, err)
	assert.Equal(t, "ai query --workspace acme --config /cfg.yaml --db-path /w.db\nbackground\n"+checkinStdin, strings.TrimSpace(string(seen)))
}
