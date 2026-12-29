package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// feedNow is the pass's time; the goals here are handed over at checkinT0.
var feedNow = checkinT0.Add(10 * time.Minute)

// feedEnv is a handed-over goal with one task under it and a session on that task.
type feedEnv struct {
	t                       *testing.T
	d                       *DB
	wb, goal, task, session int64
}

func newFeedEnv(t *testing.T) *feedEnv {
	t.Helper()
	d := openTestDB(t)
	e := &feedEnv{t: t, d: d}
	e.wb, e.goal = checkinGoal(t, d)
	e.task = childTarget(t, d, e.wb, e.goal)
	e.session = e.newSession(e.task)
	e.forgetCreation()
	return e
}

func (e *feedEnv) exec(query string, args ...any) int64 {
	e.t.Helper()
	res, err := e.d.Exec(query, args...)
	require.NoError(e.t, err)
	id, err := res.LastInsertId()
	require.NoError(e.t, err)
	return id
}

func (e *feedEnv) newSession(target int64) int64 {
	e.t.Helper()
	return e.exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id)
		VALUES (?, 'claude', 's', '/tmp/acme', 'uuid', ?)`, e.wb, target)
}

// forgetCreation drops the history the seeding wrote at the real clock.
func (e *feedEnv) forgetCreation() {
	e.t.Helper()
	e.exec(`DELETE FROM target_status_history`)
}

func (e *feedEnv) child(parent int64) int64 {
	e.t.Helper()
	id := childTarget(e.t, e.d, e.wb, parent)
	e.forgetCreation()
	return id
}

// command is a finished guard item of the env's session, a minute after the hand-over.
func (e *feedEnv) command(outcome, choice, errText, limit string) int64 {
	e.t.Helper()
	return e.item(e.session, e.task, "guard", "done", outcome, choice, errText, limit, checkinT0.Add(time.Minute))
}

func (e *feedEnv) item(session, target int64, kind, state, outcome, choice, errText, limit string, at time.Time) int64 {
	e.t.Helper()
	return e.exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, outcome, choice, error, question, park_reason, created_at, decided_at)
		VALUES (?, ?, ?, ?, ?4, (SELECT COALESCE(MAX(id), 0) + 1 FROM watchman_items), ?, ?, ?, ?, ?, ?, ?, ?11)`,
		e.wb, session, wmNullID(target), kind, state, outcome, choice, errText, limit+" — Bash: make deploy --to /srv/acme", limit, wmTime(at))
}

func (e *feedEnv) change(target int64, from, to, actor string, at time.Time) int64 {
	e.t.Helper()
	return e.exec(`INSERT INTO target_status_history (target_id, from_status, to_status, changed_at, actor) VALUES (?, NULLIF(?, ''), ?, ?, ?)`,
		target, from, to, wmTime(at), actor)
}

func (e *feedEnv) feed() []WatchmanFeedGoal {
	e.t.Helper()
	got, err := e.d.WatchmanFeed(context.Background(), feedNow, func(s string) string { return s })
	require.NoError(e.t, err)
	return got
}

// lines are the lines of the env's goal, the only one that may have any.
func (e *feedEnv) lines() []WatchmanFeedLine {
	e.t.Helper()
	got := e.feed()
	if len(got) == 0 {
		return nil
	}
	require.Len(e.t, got, 1)
	require.Equal(e.t, e.goal, got[0].Goal)
	return got[0].Lines
}

func (e *feedEnv) texts() (out []string) {
	e.t.Helper()
	for _, l := range e.lines() {
		out = append(out, l.Text)
	}
	return out
}

// note plants a Watchman note in the goal's chat, creating it when there is none.
func (e *feedEnv) note(key string) {
	e.t.Helper()
	var conv int64
	err := e.d.QueryRow(`SELECT id FROM chat_conversations WHERE context_type = ? AND context_id = ?`, WatchmanGoalContextType, fmt.Sprint(e.goal)).Scan(&conv)
	if err != nil {
		require.ErrorIs(e.t, err, sql.ErrNoRows)
		conv = insertChatConversation(e.t, e.d, WatchmanGoalContextType, fmt.Sprint(e.goal))
	}
	require.NoError(e.t, e.d.WithTx(func(tx *sql.Tx) error {
		_, err := InsertWatchmanChatNoteTx(tx, conv, "note", key)
		return err
	}))
}

func TestFeed_CommandCounts(t *testing.T) {
	e := newFeedEnv(t)
	for range 3 {
		e.command("answered", "allow", "", "unreadable")
	}
	e.command("answered", "rewrite", "", "unreadable")
	e.command("answered", "deny", "", "system_files")
	last := e.command("parked", "", "", "key_files")
	got := e.feed()
	require.Len(t, got, 1)
	assert.Equal(t, WatchmanFeedGoal{Goal: e.goal, Lines: []WatchmanFeedLine{{
		Key:  fmt.Sprintf("watchman:guard:%d", last),
		Text: "**Commands** · 3 allowed once · 1 sent back to rewrite · 1 refused (Bash · system_files) · 1 left for you (Bash · key_files)",
	}}}, got[0])
}

func TestFeed_CommandLineNamesAtMostThree(t *testing.T) {
	e := newFeedEnv(t)
	for _, limit := range []string{"tag", "release", "main_ref", "owner", "outward"} {
		e.command("answered", "deny", "", limit)
	}
	assert.Equal(t, []string{"**Commands** · 5 refused (Bash · tag, Bash · release, Bash · main_ref, +2 more)"}, e.texts())
}

// Nothing of a question but its tool and limit is shown, and those only when
// the question is the guard's own: the owner's unsent first prompt is one too.
func TestFeed_CommandLineHoldsNoCommand(t *testing.T) {
	e := newFeedEnv(t)
	e.command("answered", "deny", "", "tag")
	e.command("parked", "", "", "key_files")
	odd := e.command("answered", "deny", "", "tag")
	e.exec(`UPDATE watchman_items SET question = 'rename — Billing: the ledger' WHERE id = ?`, odd)
	prompt := e.command("parked", "", "", HeldPromptNotSent)
	e.exec(`UPDATE watchman_items SET question = 'rename — Billing: the ledger' WHERE id = ?`, prompt)
	texts := e.texts()
	assert.Equal(t, []string{"**Commands** · 2 refused (Bash · tag, +1 more) · 1 left for you (Bash · key_files)"}, texts)
	for _, part := range []string{"make", "deploy", "--to", "/srv", "acme", "rename", "Billing", "ledger"} {
		assert.NotContains(t, strings.Join(texts, "\n"), part)
	}
}

func TestFeed_CommandCursor(t *testing.T) {
	e := newFeedEnv(t)
	var ids []int64
	for range 12 {
		ids = append(ids, e.command("answered", "allow", "", "unreadable"))
	}
	e.note("watchman:guard:9")
	e.note("watchman:guard:10") // the highest by number, not by text
	got := e.feed()
	require.Len(t, got, 1)
	assert.Equal(t, int64(10), got[0].GuardCursor)
	assert.Equal(t, []WatchmanFeedLine{{Key: fmt.Sprintf("watchman:guard:%d", ids[11]), Text: "**Commands** · 2 allowed once"}}, got[0].Lines)
	e.note(got[0].Lines[0].Key)
	assert.Empty(t, e.feed())
}

// With no line yet the count starts at the hand-over.
func TestFeed_CommandsBeforeTheHandOver(t *testing.T) {
	e := newFeedEnv(t)
	e.item(e.session, e.task, "guard", "done", "answered", "allow", "", "tag", checkinT0.Add(-time.Minute))
	assert.Empty(t, e.feed())
	e.command("answered", "allow", "", "tag")
	assert.Equal(t, []string{"**Commands** · 1 allowed once"}, e.texts())
}

// armedAgain hands the env's goal over anew at at.
func (e *feedEnv) armedAgain(at time.Time) {
	e.t.Helper()
	e.exec(`UPDATE watchman_arming SET armed_at = ?`, wmArmTime(at))
}

// With no line yet no more than the last 15 minutes count, so a goal handed
// over long before the lines came gets no old decisions.
func TestFeed_FirstCommandLineLooksBack(t *testing.T) {
	for name, c := range map[string]struct {
		handover, decided time.Duration // before the pass
		counted           bool
	}{
		"16 minutes old":       {48 * time.Hour, 16 * time.Minute, false},
		"14 minutes old":       {48 * time.Hour, 14 * time.Minute, true},
		"before the hand-over": {2 * time.Minute, 3 * time.Minute, false},
	} {
		t.Run(name, func(t *testing.T) {
			e := newFeedEnv(t)
			e.armedAgain(feedNow.Add(-c.handover))
			e.item(e.session, e.task, "guard", "done", "answered", "allow", "", "tag", feedNow.Add(-c.decided))
			var want []string
			if c.counted {
				want = []string{"**Commands** · 1 allowed once"}
			}
			assert.Equal(t, want, e.texts())
		})
	}
}

// A line that covered a later command would hide the open check for good.
func TestFeed_OpenCheckHoldsTheCountBack(t *testing.T) {
	for _, state := range []string{"queued", "deciding"} {
		t.Run(state, func(t *testing.T) {
			e := newFeedEnv(t)
			at := checkinT0.Add(time.Minute)
			outside := e.child(0)
			e.item(e.newSession(outside), outside, "guard", state, "", "", "", "tag", at) // another goal's holds nothing
			open := e.item(e.session, e.task, "guard", state, "", "", "", "tag", at)
			last := e.command("answered", "allow", "", "tag")
			assert.Empty(t, e.feed())

			e.exec(`UPDATE watchman_items SET state = 'done', outcome = 'answered', choice = 'deny' WHERE id = ?`, open)
			assert.Equal(t, []WatchmanFeedLine{{Key: fmt.Sprintf("watchman:guard:%d", last),
				Text: "**Commands** · 1 allowed once · 1 refused (Bash · tag)"}}, e.lines())
		})
	}
}

// A check nobody answers (its session was taken back) holds the count for ten
// minutes; what it held is still in the first line's window then.
func TestFeed_OldOpenCheckHoldsNothingBack(t *testing.T) {
	for name, c := range map[string]struct {
		queued time.Duration // before the pass; the next command is decided a minute later
		cursor bool
		held   bool
	}{
		"11 minutes, first line": {11 * time.Minute, false, false},
		"11 minutes, a line":     {11 * time.Minute, true, false},
		"9 minutes":              {9 * time.Minute, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newFeedEnv(t)
			e.armedAgain(feedNow.Add(-48 * time.Hour))
			queued := feedNow.Add(-c.queued)
			if c.cursor {
				e.note(fmt.Sprintf("watchman:guard:%d", e.item(e.session, e.task, "guard", "done", "answered", "allow", "", "tag", queued)))
			}
			e.item(e.session, e.task, "guard", "queued", "", "", "", "tag", queued)
			last := e.item(e.session, e.task, "guard", "done", "answered", "allow", "", "tag", queued.Add(time.Minute))
			var want []WatchmanFeedLine
			if !c.held {
				want = []WatchmanFeedLine{{Key: fmt.Sprintf("watchman:guard:%d", last), Text: "**Commands** · 1 allowed once"}}
			}
			assert.Equal(t, want, e.lines())
		})
	}
}

// A line already covers a check opened below it, so waiting for that check
// gains nothing; one opened above the line still holds what follows it.
func TestFeed_OpenCheckBelowTheCursorHoldsNothingBack(t *testing.T) {
	e := newFeedEnv(t)
	at := checkinT0.Add(time.Minute)
	e.item(e.session, e.task, "guard", "queued", "", "", "", "tag", at)
	e.note(fmt.Sprintf("watchman:guard:%d", e.command("answered", "allow", "", "tag")))
	last := e.command("answered", "allow", "", "tag")
	want := []WatchmanFeedLine{{Key: fmt.Sprintf("watchman:guard:%d", last), Text: "**Commands** · 1 allowed once"}}
	assert.Equal(t, want, e.lines(), "the check below the line")

	e.item(e.session, e.task, "guard", "queued", "", "", "", "tag", at)
	e.command("answered", "allow", "", "tag")
	assert.Equal(t, want, e.lines(), "the check above the line")
}

// Status changes and decisions are stamped in whole seconds, the hand-over in
// nanoseconds: what falls in its own second counts as after it.
func TestFeed_TheHandOversOwnSecondCounts(t *testing.T) {
	e := newFeedEnv(t)
	e.armedAgain(checkinT0.Add(700 * time.Millisecond))
	guard := e.item(e.session, e.task, "guard", "done", "answered", "allow", "", "tag", checkinT0)
	change := e.change(e.task, "todo", "in_progress", "agent", checkinT0)
	e.item(e.session, e.task, "guard", "done", "answered", "deny", "", "tag", checkinT0.Add(-time.Second))
	e.change(e.task, "in_progress", "todo", "agent", checkinT0.Add(-time.Second))
	assert.Equal(t, []WatchmanFeedLine{
		{Key: fmt.Sprintf("watchman:guard:%d", guard), Text: "**Commands** · 1 allowed once"},
		{Key: fmt.Sprintf("watchman:status:%d", change), Text: fmt.Sprintf("**In progress** · #%d task", e.task)},
	}, e.lines())
}

func TestFeed_CommandsBelowTheOpenCheckCount(t *testing.T) {
	e := newFeedEnv(t)
	first := e.command("answered", "allow", "", "tag")
	e.item(e.session, 0, "guard", "queued", "", "", "", "tag", checkinT0.Add(time.Minute))
	e.command("answered", "allow", "", "tag")
	assert.Equal(t, []WatchmanFeedLine{{Key: fmt.Sprintf("watchman:guard:%d", first), Text: "**Commands** · 1 allowed once"}}, e.lines())
}

// A merge check waits for CI, up to a day.
func TestFeed_OpenMergeCheckHoldsNothingBack(t *testing.T) {
	e := newFeedEnv(t)
	open := e.item(e.session, e.task, "guard", "queued", "", "", "", "main_ref", checkinT0.Add(time.Minute))
	e.exec(`UPDATE watchman_items SET merge_pr = '{"repo":"acme/app","number":1}' WHERE id = ?`, open)
	last := e.command("answered", "allow", "", "tag")
	assert.Equal(t, []WatchmanFeedLine{{Key: fmt.Sprintf("watchman:guard:%d", last), Text: "**Commands** · 1 allowed once"}}, e.lines())
}

// What was decided between a take-back and the next hand-over is in no count,
// with a cursor too.
func TestFeed_CommandsBetweenTwoHandOvers(t *testing.T) {
	e := newFeedEnv(t)
	e.note(fmt.Sprintf("watchman:guard:%d", e.command("answered", "allow", "", "tag")))
	e.exec(`DELETE FROM watchman_arming`)
	e.item(e.session, e.task, "guard", "done", "answered", "deny", "", "tag", checkinT0.Add(3*time.Minute))
	armCheckinTarget(t, e.d, e.goal, checkinT0.Add(5*time.Minute))
	assert.Empty(t, e.feed())
	last := e.item(e.session, e.task, "guard", "done", "answered", "allow", "", "tag", checkinT0.Add(6*time.Minute))
	assert.Equal(t, []WatchmanFeedLine{{Key: fmt.Sprintf("watchman:guard:%d", last), Text: "**Commands** · 1 allowed once"}}, e.lines())
}

// A goal that cannot be read costs no other goal its lines.
func TestFeed_AnUnreadableGoalKeepsTheOthers(t *testing.T) {
	e := newFeedEnv(t)
	e.command("answered", "allow", "", "tag")
	broken := e.child(0)
	plantGoal(t, e.d, broken)
	armCheckinTarget(t, e.d, broken, checkinT0)
	e.exec(`UPDATE watchman_arming SET armed_at = 'soon' WHERE scope = 'target' AND ref_id = ?`, broken)
	got, err := e.d.WatchmanFeed(context.Background(), feedNow, strings.TrimSpace)
	require.ErrorContains(t, err, fmt.Sprintf("goal %d", broken))
	require.Len(t, got, 1)
	assert.Equal(t, e.goal, got[0].Goal)
}

func TestFeed_CommandsOfOtherSessionsDoNotCount(t *testing.T) {
	e := newFeedEnv(t)
	at := checkinT0.Add(time.Minute)
	outside := e.child(0)
	nested := e.child(e.goal)
	plantGoal(t, e.d, nested)
	e.exec(`UPDATE watchman_goals SET reached_at = ? WHERE target_id = ?`, wmTime(at), nested)
	for _, target := range []int64{outside, nested} {
		e.item(e.newSession(target), target, "guard", "done", "answered", "allow", "", "tag", at)
		e.item(e.newSession(target), 0, "guard", "done", "answered", "allow", "", "tag", at)
	}
	assert.Empty(t, e.feed())
	e.item(e.session, 0, "guard", "done", "answered", "allow", "", "tag", at) // no target of its own: its session's
	assert.Equal(t, []string{"**Commands** · 1 allowed once"}, e.texts())
}

func TestFeed_OnlyTheTwinsDecisionsCount(t *testing.T) {
	e := newFeedEnv(t)
	at := checkinT0.Add(time.Minute)
	e.command("owner_first", "", "", "tag")
	e.command("superseded", "", "", "tag")
	e.item(e.session, e.task, "guard", "queued", "", "", "", "tag", at)
	e.item(e.session, e.task, "guard", "deciding", "", "", "", "tag", at)
	e.item(e.session, e.task, "ask", "done", "answered", "SQLite", "", "tag", at)
	assert.Empty(t, e.feed())

	// An open check holds later commands back, so the two end first.
	e.exec(`UPDATE watchman_items SET state = 'done', outcome = 'superseded' WHERE state != 'done'`)
	stop := ownerStop(t, e.d, e.session, "k", at, func(it *WatchmanItem) { it.WorkbenchID, it.TargetID = e.wb, e.task })
	want := []string{"**Commands** · 1 left for you (Bash · main_ref)"}
	assert.Equal(t, want, e.texts())
	key := e.lines()[0].Key
	require.False(t, allowStop(t, e.d, stop, "k", at.Add(time.Minute)))
	assert.Equal(t, want, e.texts(), "the owner's answer is no second decision")
	e.note(key)
	assert.Empty(t, e.feed())
}

func TestFeed_SentBackPromptCounts(t *testing.T) {
	e := newFeedEnv(t)
	at := checkinT0.Add(time.Minute)
	e.item(e.session, e.task, "permission", "done", "answered", "rewrite", "", "tag", at)
	e.item(e.session, e.task, "permission", "done", "answered", "allow", "", "tag", at)
	last := e.command("answered", "deny", "the model failed", "tag")
	got := e.lines()
	assert.Equal(t, []WatchmanFeedLine{{Key: fmt.Sprintf("watchman:guard:%d", last),
		Text: "**Commands** · 1 sent back to rewrite · 1 left for you (Bash · tag)"}}, got)
}

func TestFeed_StatusLines(t *testing.T) {
	e := newFeedEnv(t)
	var want []WatchmanFeedLine
	for i, c := range []struct{ from, to, actor, text string }{
		{"", "todo", "agent", "**New task** · #%d task"},
		{"", "in_progress", "system", "**New task** · #%d task · automatic"},
		{"todo", "in_progress", "agent", "**In progress** · #%d task"},
		{"in_progress", "in_review", "agent", "**In review** · #%d task"},
		{"in_review", "done", "system", "**Done** · #%d task · automatic"},
		{"done", "blocked", "agent", "**Blocked** · #%d task"},
		{"blocked", "dismissed", "agent", "**Dismissed** · #%d task"},
		{"dismissed", "todo", "system", "**Back to to-do** · #%d task · automatic"},
	} {
		id := e.change(e.task, c.from, c.to, c.actor, checkinT0.Add(time.Duration(i)*time.Second))
		want = append(want, WatchmanFeedLine{Key: fmt.Sprintf("watchman:status:%d", id), Text: fmt.Sprintf(c.text, e.task)})
	}
	e.change(e.task, "todo", "snoozed", "agent", feedNow) // no line of its own
	got := e.lines()
	assert.Equal(t, want, got)
	for _, l := range got {
		assert.NotContains(t, l.Text, "Watchman")
	}
}

func TestFeed_StatusSkips(t *testing.T) {
	e := newFeedEnv(t)
	at := checkinT0.Add(time.Minute)
	parent, outside, nested := e.child(e.goal), e.child(0), e.child(e.goal)
	leaf := e.child(parent)
	plantGoal(t, e.d, nested)
	e.exec(`UPDATE watchman_goals SET reached_at = ? WHERE target_id = ?`, wmTime(at), nested)
	underNested := e.child(nested)

	e.change(e.task, "todo", "in_progress", "owner", at)
	e.change(e.task, "todo", "in_progress", "agent", checkinT0.Add(-time.Second))
	for _, target := range []int64{e.goal, parent, outside, nested, underNested} {
		e.change(target, "todo", "in_progress", "agent", at)
	}
	e.note(fmt.Sprintf("watchman:status:%d", e.change(e.task, "todo", "done", "agent", at)))
	assert.Empty(t, e.feed())

	e.change(leaf, "todo", "in_progress", "agent", at)
	assert.Equal(t, []string{fmt.Sprintf("**In progress** · #%d task", leaf)}, e.texts())
}

func TestFeed_StatusCap(t *testing.T) {
	e := newFeedEnv(t)
	var ids []int64
	for i := range 25 {
		ids = append(ids, e.change(e.task, "todo", "in_progress", "agent", checkinT0.Add(time.Duration(i)*time.Second)))
	}
	for _, want := range [][]int64{ids[:20], ids[20:]} {
		var keys []string
		for _, l := range e.lines() {
			keys = append(keys, l.Key)
		}
		require.Len(t, keys, len(want))
		for i, id := range want {
			assert.Equal(t, fmt.Sprintf("watchman:status:%d", id), keys[i])
			e.note(keys[i])
		}
	}
	assert.Empty(t, e.feed())
}

func TestFeed_UndoneChangeGivesASecondLine(t *testing.T) {
	e := newFeedEnv(t)
	e.change(e.task, "todo", "in_progress", "agent", checkinT0.Add(time.Second))
	e.note(e.lines()[0].Key)
	e.change(e.task, "in_progress", "done", "agent", checkinT0.Add(2*time.Second))
	e.note(e.lines()[0].Key)
	e.change(e.task, "done", "in_progress", "agent", checkinT0.Add(3*time.Second))
	assert.Equal(t, []string{fmt.Sprintf("**In progress** · #%d task", e.task)}, e.texts())
}

func TestFeed_TitlesAreOneLine(t *testing.T) {
	e := newFeedEnv(t)
	for _, from := range []string{"", "todo"} {
		for _, to := range []string{"todo", "in_progress", "in_review", "done", "blocked", "dismissed"} {
			for _, actor := range []string{"agent", "system"} {
				e.change(e.task, from, to, actor, checkinT0.Add(time.Minute))
			}
		}
	}
	got, err := e.d.WatchmanFeed(context.Background(), feedNow, func(s string) string { return "‹" + s + "›" })
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Len(t, got[0].Lines, 20)
	for _, l := range got[0].Lines {
		assert.Contains(t, l.Text, fmt.Sprintf(" · #%d ‹task›", e.task))
	}
}

// The command line stands among the status lines by the time of its last command.
func TestFeed_LinesAreOldestFirst(t *testing.T) {
	e := newFeedEnv(t)
	e.change(e.task, "todo", "in_progress", "agent", checkinT0.Add(30*time.Second))
	e.command("answered", "allow", "", "tag") // at one minute
	e.change(e.task, "in_progress", "done", "agent", checkinT0.Add(90*time.Second))
	assert.Equal(t, []string{
		fmt.Sprintf("**In progress** · #%d task", e.task),
		"**Commands** · 1 allowed once",
		fmt.Sprintf("**Done** · #%d task", e.task),
	}, e.texts())
}

// A goal handed over by its session is one too, from that session's hand-over.
func TestFeed_GoalArmedByItsSession(t *testing.T) {
	e := newFeedEnv(t)
	at := checkinT0.Add(5 * time.Minute)
	e.exec(`DELETE FROM watchman_arming`)
	require.NoError(t, e.d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: e.session, ArmedAt: at, ArmedBy: "desktop"}))
	e.change(e.task, "todo", "in_progress", "agent", at.Add(-time.Second))
	assert.Empty(t, e.feed())
	e.change(e.task, "in_progress", "done", "agent", at.Add(time.Second))
	assert.Equal(t, []string{fmt.Sprintf("**Done** · #%d task", e.task)}, e.texts())
}

func TestFeed_UnarmedOrReachedGoalGivesNothing(t *testing.T) {
	for name, stmt := range map[string]string{
		"unarmed": `DELETE FROM watchman_arming`,
		"reached": `UPDATE watchman_goals SET reached_at = '2026-12-14T09:05:00Z'`,
	} {
		t.Run(name, func(t *testing.T) {
			e := newFeedEnv(t)
			e.command("answered", "allow", "", "tag")
			e.change(e.task, "todo", "in_progress", "agent", checkinT0.Add(time.Minute))
			require.Len(t, e.lines(), 2)
			valid := func(cursor int64) (armed, holds bool) {
				require.NoError(t, e.d.WithTx(func(tx *sql.Tx) (err error) {
					armed, holds, err = WatchmanFeedStillValidTx(context.Background(), tx, e.goal, cursor)
					return err
				}))
				return armed, holds
			}
			armed, holds := valid(0)
			assert.True(t, armed && holds)
			e.note("watchman:guard:1")
			armed, holds = valid(0)
			assert.True(t, armed)
			assert.False(t, holds, "the cursor moved")

			e.exec(stmt)
			assert.Empty(t, e.feed())
			armed, _ = valid(1)
			assert.False(t, armed)
		})
	}
}

// setSession sets columns of the env's session; a time is written as the
// workbench hooks write it.
func (e *feedEnv) setSession(assignments string, args ...any) {
	e.t.Helper()
	for i, a := range args {
		if at, ok := a.(time.Time); ok {
			args[i] = AgentStateStamp(at)
		}
	}
	e.exec(`UPDATE terminal_sessions SET `+assignments+` WHERE id = ?`, append(args, e.session)...)
}

func (e *feedEnv) finished(at time.Time, summary string) {
	e.t.Helper()
	e.setSession(`agent_state = 'waiting', agent_state_at = ?, finished_at = ?, finish_summary = ?`, at, at, summary)
}

func (e *feedEnv) failed(at time.Time, reason string) {
	e.t.Helper()
	e.setSession(`agent_state = 'waiting', agent_state_at = ?, agent_failed_at = ?, agent_error = ?`, at, at, reason)
}

func (e *feedEnv) waiting(at time.Time) {
	e.t.Helper()
	e.setSession(`agent_state = 'waiting', agent_state_at = ?`, at)
}

func (e *feedEnv) sessionLine(what string, at time.Time, text string) WatchmanFeedLine {
	return WatchmanFeedLine{Key: fmt.Sprintf("watchman:session:%d:%s:%s", e.session, what, AgentStateStamp(at)), Text: text}
}

func TestFeed_SessionFinished(t *testing.T) {
	e := newFeedEnv(t)
	at := checkinT0.Add(time.Minute + 250*time.Millisecond)
	e.finished(at, "\nThe ledger is ready.\nDetails: two files.")
	assert.Equal(t, []WatchmanFeedLine{e.sessionLine("finished", at, "**Session finished** · s · The ledger is ready.")}, e.lines())
}

// A failed turn is stored as waiting too: one stop, one line.
func TestFeed_SessionFailed(t *testing.T) {
	e := newFeedEnv(t)
	at := checkinT0.Add(time.Minute)
	e.failed(at, "rate_limit")
	assert.Equal(t, []WatchmanFeedLine{e.sessionLine("failed", at, "**Session stopped with an error** · s · rate_limit")}, e.lines())
}

// A finished session whose turn then ended on an error did both.
func TestFeed_SessionFinishedAndFailed(t *testing.T) {
	e := newFeedEnv(t)
	done, failed := checkinT0.Add(time.Minute), checkinT0.Add(2*time.Minute)
	e.finished(done, "Ready.")
	e.failed(failed, "rate_limit")
	assert.Equal(t, []WatchmanFeedLine{
		e.sessionLine("finished", done, "**Session finished** · s · Ready."),
		e.sessionLine("failed", failed, "**Session stopped with an error** · s · rate_limit"),
	}, e.lines())
}

func TestFeed_SessionTextIsOneClippedLine(t *testing.T) {
	at := checkinT0.Add(time.Minute)
	for name, c := range map[string]struct {
		set  func(e *feedEnv)
		want string
	}{
		"finished":         {func(e *feedEnv) { e.finished(at, "Ready.\r\nMore.") }, "**Session finished** · ‹s› · ‹Ready.›"},
		"no summary":       {func(e *feedEnv) { e.finished(at, " \n") }, "**Session finished** · ‹s›"},
		"failed":           {func(e *feedEnv) { e.failed(at, "bad\ngateway") }, "**Session stopped with an error** · ‹s› · ‹bad\ngateway›"},
		"no error":         {func(e *feedEnv) { e.failed(at, "") }, "**Session stopped with an error** · ‹s›"},
		"waiting, a title": {func(e *feedEnv) { e.waiting(at) }, "**Session is waiting** · ‹s›"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newFeedEnv(t)
			c.set(e)
			got, err := e.d.WatchmanFeed(context.Background(), feedNow, func(s string) string { return "‹" + s + "›" })
			require.NoError(t, err)
			require.Len(t, got, 1)
			require.Len(t, got[0].Lines, 1)
			assert.Equal(t, c.want, got[0].Lines[0].Text)
		})
	}
}

func TestFeed_SessionWaiting(t *testing.T) {
	long := feedNow.Add(-3 * time.Minute)
	for name, c := range map[string]struct {
		at    time.Time
		set   string
		lines []string
	}{
		"3 minutes":              {long, "", []string{"**Session is waiting** · s"}},
		"2 minutes 59 seconds":   {long.Add(time.Second), "", nil},
		"nothing in flight":      {long, "agent_background = 0, agent_background_shells = 0", []string{"**Session is waiting** · s"}},
		"agents in flight":       {long, "agent_background = 1", nil},
		"shells in flight":       {long, "agent_background = 0, agent_background_shells = 1", nil},
		"waits for a permission": {long, "agent_state = 'approval'", nil},
		"works":                  {long, "agent_state = 'working'", nil},
		"finished":               {long, "finished_at = agent_state_at", []string{"**Session finished** · s"}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newFeedEnv(t)
			e.waiting(c.at)
			if c.set != "" {
				e.setSession(c.set)
			}
			assert.Equal(t, c.lines, e.texts())
		})
	}
	e := newFeedEnv(t)
	e.waiting(long)
	assert.Equal(t, []WatchmanFeedLine{e.sessionLine("waiting", long, "**Session is waiting** · s")}, e.lines())
}

func TestFeed_SessionStateBeforeTheHandOverGivesNothing(t *testing.T) {
	for name, set := range map[string]func(e *feedEnv, at time.Time){
		"finished": func(e *feedEnv, at time.Time) { e.finished(at, "Ready.") },
		"failed":   func(e *feedEnv, at time.Time) { e.failed(at, "rate_limit") },
		"waiting":  func(e *feedEnv, at time.Time) { e.waiting(at) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newFeedEnv(t)
			set(e, checkinT0.Add(-time.Second))
			assert.Empty(t, e.feed())
			set(e, checkinT0)
			assert.Len(t, e.lines(), 1)
		})
	}
}

func TestFeed_SameStateAddsNothing(t *testing.T) {
	e := newFeedEnv(t)
	for _, set := range []func(){
		func() { e.waiting(checkinT0.Add(time.Minute)) },
		func() { e.failed(checkinT0.Add(2*time.Minute), "rate_limit") },
		func() { e.finished(checkinT0.Add(3*time.Minute), "Ready.") },
	} {
		set()
		got := e.lines()
		require.Len(t, got, 1)
		e.note(got[0].Key)
		assert.Empty(t, e.feed())
	}
}

func TestFeed_NewStopAfterResumeGivesANewLine(t *testing.T) {
	e := newFeedEnv(t)
	first, second := checkinT0.Add(time.Minute), checkinT0.Add(5*time.Minute)
	e.waiting(first)
	e.note(e.sessionLine("waiting", first, "").Key)
	e.setSession(`agent_state = 'working', agent_state_at = ?`, checkinT0.Add(2*time.Minute))
	assert.Empty(t, e.feed())
	e.waiting(second)
	assert.Equal(t, []WatchmanFeedLine{e.sessionLine("waiting", second, "**Session is waiting** · s")}, e.lines())
}

// Background work that ends leaves the state's stamp at the old stop, and the
// agent goes on a moment later: the wait counts from the end of that work.
func TestFeed_SessionWaitingAfterBackgroundWork(t *testing.T) {
	stopped := feedNow.Add(-10 * time.Minute)
	for name, c := range map[string]struct {
		ended   time.Time
		waiting bool
	}{
		"1 minute ago":             {feedNow.Add(-time.Minute), false},
		"2 minutes 59 seconds ago": {feedNow.Add(-3*time.Minute + time.Second), false},
		"3 minutes ago":            {feedNow.Add(-3 * time.Minute), true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newFeedEnv(t)
			e.waiting(stopped)
			e.setSession(`agent_background = 0, agent_background_shells = 0, agent_background_at = ?`, c.ended)
			if !c.waiting {
				assert.Empty(t, e.feed())
				return
			}
			assert.Equal(t, []WatchmanFeedLine{e.sessionLine("waiting", stopped, "**Session is waiting** · s")}, e.lines())
		})
	}
}

// A status line tells of a task, whatever happens to its session.
func TestFeed_DeletingSessionIsSkipped(t *testing.T) {
	e := newFeedEnv(t)
	at := checkinT0.Add(time.Minute)
	e.finished(at, "Ready.")
	e.command("answered", "allow", "", "tag")
	e.item(e.session, 0, "guard", "done", "answered", "allow", "", "tag", at)
	e.change(e.task, "todo", "done", "agent", at)
	require.Len(t, e.lines(), 3)
	e.setSession(`delete_requested_at = ?`, feedNow)
	status := fmt.Sprintf("**Done** · #%d task", e.task)
	assert.Equal(t, []string{status}, e.texts())

	// Its open check holds nothing back.
	e.item(e.session, e.task, "guard", "queued", "", "", "", "tag", at)
	e.item(e.newSession(e.task), e.task, "guard", "done", "answered", "deny", "", "tag", at)
	assert.ElementsMatch(t, []string{status, "**Commands** · 1 refused (Bash · tag)"}, e.texts())
}

func TestFeed_SessionOutsideTheGoalGivesNothing(t *testing.T) {
	e := newFeedEnv(t)
	at := checkinT0.Add(time.Minute)
	nested := e.child(e.goal)
	plantGoal(t, e.d, nested)
	e.exec(`UPDATE watchman_goals SET reached_at = ? WHERE target_id = ?`, wmTime(at), nested)
	for _, target := range []int64{e.child(0), nested, e.child(nested)} {
		e.setSession(`target_id = ?`, target)
		e.finished(at, "Ready.")
		assert.Empty(t, e.feed())
	}
	e.setSession(`target_id = NULL`)
	assert.Empty(t, e.feed())
	e.setSession(`target_id = ?`, e.goal)
	assert.Len(t, e.lines(), 1)
}
