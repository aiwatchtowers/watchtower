package watchmangoal

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

var digestSince = time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)

func at8601(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func addHistory(t *testing.T, d *db.DB, target int64, from, to string, at time.Time) {
	t.Helper()
	exec(t, d, `INSERT INTO target_status_history (target_id, from_status, to_status, changed_at, actor) VALUES (?, ?, ?, ?, 'owner')`,
		target, from, to, at8601(at))
}

// forgetCreation drops the history rows target creation wrote at the real
// clock, so a test sets every change time itself.
func forgetCreation(t *testing.T, d *db.DB) {
	t.Helper()
	exec(t, d, `DELETE FROM target_status_history`)
}

func readDigest(t *testing.T, d *db.DB, goal int64, limit int) CheckinDigest {
	t.Helper()
	c, err := ReadCheckinDigest(context.Background(), d, goal, digestSince, limit)
	require.NoError(t, err)
	return c
}

// prState writes the PR cache row of ref in the workbench's first folder.
func prState(t *testing.T, d *db.DB, wb int64, ref, state string, mergedAt time.Time) {
	t.Helper()
	db.SeedTestHomeFolders(t, d)
	merged := ""
	if !mergedAt.IsZero() {
		merged = at8601(mergedAt)
	}
	exec(t, d, `INSERT INTO workbench_pr_states (project_id, workbench_folder_id, ref, state, merged_at, checked_at)
		VALUES (?, (SELECT id FROM workbench_folders WHERE workbench_id = ? ORDER BY id LIMIT 1), ?, ?, ?, '2026-12-10T12:00:00Z')`,
		wb, wb, ref, state, merged)
}

func TestReadCheckinDigest_SinceFilters(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	forgetCreation(t, d)
	old, fresh := newTarget(t, d, wb, goal), newTarget(t, d, wb, goal)
	forgetCreation(t, d)
	addHistory(t, d, old, "todo", "in_progress", digestSince.Add(-time.Hour))
	addHistory(t, d, fresh, "in_progress", "done", digestSince.Add(time.Hour))

	c := readDigest(t, d, goal, 10)
	require.Len(t, c.Targets, 1)
	assert.Equal(t, fresh, c.Targets[0].ID)
	assert.Equal(t, "in_progress", c.Targets[0].From)
	assert.Equal(t, "done", c.Targets[0].To)
	assert.Contains(t, c.Render(), "in_progress → done")
}

func TestReadCheckinDigest_GoalSubtreeOnly(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	forgetCreation(t, d)
	inside := newTarget(t, d, wb, goal)
	outside := newTarget(t, d, wb, 0)
	forgetCreation(t, d)
	for _, id := range []int64{inside, outside} {
		addHistory(t, d, id, "todo", "done", digestSince.Add(time.Hour))
		exec(t, d, `UPDATE targets SET pr = '42' WHERE id = ?`, id)
		exec(t, d, `INSERT INTO owner_asks (project_id, target_id, kind, title, payload) VALUES (?, ?, 'question', 'Which?', '{}')`, wb, id)
	}
	prState(t, d, wb, "pr:42", "merged", digestSince.Add(time.Hour))
	c := readDigest(t, d, goal, 10)
	require.Len(t, c.Targets, 1)
	assert.Equal(t, inside, c.Targets[0].ID)
	require.Len(t, c.PRs, 1)
	assert.Equal(t, inside, c.PRs[0].TargetID)
	require.Len(t, c.Asks, 1)
	assert.Equal(t, inside, c.Asks[0].TargetID)
}

func TestReadCheckinDigest_AnsweredAskCarriesAnswer(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	forgetCreation(t, d)
	exec(t, d, `INSERT INTO owner_asks (project_id, target_id, kind, title, payload, status, answer, answered_at, created_at)
		VALUES (?, ?, 'question', 'Which?', ?, 'answered', ?, ?, ?)`, wb, goal,
		`{"questions":[{"id":"q1","question":"Which one?","options":[{"label":"Red"},{"label":"Blue"}]}]}`,
		`{"answers":[{"id":"q1","labels":["Blue"],"other":""}],"note":"go on"}`,
		at8601(digestSince.Add(time.Hour)), at8601(digestSince.Add(-time.Hour)))
	c := readDigest(t, d, goal, 10)
	require.Len(t, c.Asks, 1)
	assert.Contains(t, c.Asks[0].Answer, "Blue")
	assert.Contains(t, c.Render(), "Blue")
}

func TestReadCheckinDigest_SessionsAndDecisions(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	forgetCreation(t, d)
	exec(t, d, `INSERT INTO terminal_sessions (project_id, kind, title, target_id, folder_path, agent_session_id, last_active_at, finish_summary)
		VALUES (?, 'claude', 'Fix it', ?, '/tmp/x', 'abc', ?, 'done the fix')`, wb, goal, at8601(digestSince.Add(time.Hour)))
	exec(t, d, `INSERT INTO session_decisions (workbench_id, target_id, decided_by, decision, created_at) VALUES (?, ?, 'owner', 'use sqlite', ?)`,
		wb, goal, at8601(digestSince.Add(time.Hour)))
	c := readDigest(t, d, goal, 10)
	require.Len(t, c.Sessions, 1)
	assert.Equal(t, "done the fix", c.Sessions[0].Summary)
	assert.Equal(t, []string{"owner: use sqlite"}, c.Decisions)
}

func TestReadCheckinDigest_TopN(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	forgetCreation(t, d)
	for i := range 30 {
		addHistory(t, d, goal, "todo", "in_progress", digestSince.Add(time.Duration(i+1)*time.Minute))
	}
	c := readDigest(t, d, goal, 10)
	assert.Len(t, c.Targets, 10)
	assert.Equal(t, 20, c.MoreTargets)
	assert.Contains(t, c.Render(), "… and 20 more")
}

func TestCheckinDigest_RenderEmpty(t *testing.T) {
	assert.Equal(t, "Ничего не изменилось.", CheckinDigest{}.Render())
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	forgetCreation(t, d)
	assert.Equal(t, "Ничего не изменилось.", readDigest(t, d, goal, 10).Render())
}

func TestCheckinDigest_RenderHeadings(t *testing.T) {
	c := CheckinDigest{Targets: []DigestTarget{{ID: 1, Text: "a", To: "done"}},
		Sessions: []DigestSession{{ID: 2, Title: "s"}}, PRs: []DigestPR{{TargetID: 1, PR: "7"}},
		Asks: []DigestAsk{{ID: 3, Title: "q"}}, Decisions: []string{"x"}}
	out := c.Render()
	for _, h := range []string{"Targets:", "Sessions:", "PRs:", "Asks:", "Decisions:"} {
		assert.Contains(t, out, h)
	}
}

func TestReadCheckinDigest_PRsFromTheCache(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	merged, edited, outside := newTarget(t, d, wb, goal), newTarget(t, d, wb, goal), newTarget(t, d, wb, 0)
	forgetCreation(t, d)
	exec(t, d, `UPDATE targets SET pr = '#41' WHERE id = ?`, merged)
	exec(t, d, `UPDATE targets SET pr = 'https://example.com/acme/x/pull/42', text = 'renamed', updated_at = ? WHERE id = ?`,
		at8601(digestSince.Add(time.Hour)), edited)
	exec(t, d, `UPDATE targets SET pr = '43' WHERE id = ?`, outside)
	prState(t, d, wb, "pr:41", "merged", digestSince.Add(time.Hour)) // merged, its target not edited
	prState(t, d, wb, "pr:42", "open", time.Time{})                  // only the target's text changed
	prState(t, d, wb, "pr:43", "merged", digestSince.Add(time.Hour)) // not under the goal

	c := readDigest(t, d, goal, 10)
	require.Len(t, c.PRs, 1)
	assert.Equal(t, merged, c.PRs[0].TargetID)
	assert.Equal(t, "merged", c.PRs[0].State)
	assert.Contains(t, c.Render(), "merged")
}

// The PR cache may see a merge only after the report that followed it. The
// slot's hash moves then, so the turn must read that merge, though it is older
// than the last report: the digest names every merge CheckinDigestData counts
// since the hand-over, each earlier one with its time.
func TestReadCheckinDigest_NamesAMergeSeenLate(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	handOver(t, d, goal, digestSince.Add(-time.Hour))
	late, fresh := newTarget(t, d, wb, goal), newTarget(t, d, wb, goal)
	forgetCreation(t, d)
	exec(t, d, `UPDATE targets SET pr = '#41' WHERE id = ?`, late)
	exec(t, d, `UPDATE targets SET pr = '#42' WHERE id = ?`, fresh)
	prState(t, d, wb, "pr:41", "open", time.Time{})
	require.Equal(t, NothingChanged, readDigest(t, d, goal, 10).Render())

	exec(t, d, `UPDATE workbench_pr_states SET state = 'merged', merged_at = ?`, at8601(digestSince.Add(-time.Minute)))
	c := readDigest(t, d, goal, 10)
	assert.Empty(t, c.PRs)
	require.Len(t, c.EarlierPRs, 1)
	assert.Equal(t, late, c.EarlierPRs[0].TargetID)
	line := fmt.Sprintf("PRs merged earlier: #41 (target #%d, merged 2026-12-10T07:59:00Z)", late)
	assert.Equal(t, line, c.Render(), "never «nothing changed»: this may be the news")

	prState(t, d, wb, "pr:42", "merged", digestSince.Add(time.Hour))
	c = readDigest(t, d, goal, 10)
	require.Len(t, c.PRs, 1)
	assert.Equal(t, fresh, c.PRs[0].TargetID)
	assert.Contains(t, c.Render(), "#42 merged")
	assert.Contains(t, c.Render(), line)

	tx, err := d.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	hashed, err := goalMergedPRs(context.Background(), tx, goal)
	require.NoError(t, err)
	assert.Len(t, hashed, len(c.PRs)+len(c.EarlierPRs), "every merge the hash counts since the hand-over")
}

// handOver writes goal's row with the hand-over the claim stamped.
func handOver(t *testing.T, d *db.DB, goal int64, at time.Time) {
	t.Helper()
	exec(t, d, `INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by, checkin_armed_at) VALUES (?, 'ship it', ?, 'owner_ui', ?)`,
		goal, at8601(at), at.UTC().Format(time.RFC3339Nano))
}

// A merge from before the goal was handed over is no news of Watchman's: it is
// neither named nor counted. One in the hand-over's own second stays (the
// merge stamps are whole seconds).
func TestReadCheckinDigest_EarlierMergesStartAtTheHandover(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	armed := digestSince.Add(-time.Hour)
	for i, at := range []time.Time{armed.Add(-time.Second), armed, armed.Add(time.Minute)} {
		task := newTarget(t, d, wb, goal)
		exec(t, d, `UPDATE targets SET pr = ? WHERE id = ?`, fmt.Sprint(41+i), task)
		prState(t, d, wb, fmt.Sprintf("pr:%d", 41+i), "merged", at)
	}
	forgetCreation(t, d)
	named := func() (prs []string) {
		t.Helper()
		c := readDigest(t, d, goal, 10)
		assert.Zero(t, c.MoreEarlierPRs)
		for _, p := range c.EarlierPRs {
			prs = append(prs, p.PR)
		}
		return prs
	}

	assert.Empty(t, named(), "no hand-over known: no old merge is offered as news")
	assert.Equal(t, NothingChanged, readDigest(t, d, goal, 10).Render())
	handOver(t, d, goal, armed.Add(500*time.Millisecond))
	assert.Equal(t, []string{"43", "42"}, named())

	// Armed only through a session: its arming is the floor.
	exec(t, d, `UPDATE watchman_goals SET checkin_armed_at = 'sessions' WHERE target_id = ?`, goal)
	s := newSession(t, d, wb, "claude", goal)
	require.NoError(t, d.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: s, ArmedAt: armed.Add(30 * time.Second), ArmedBy: "desktop"}))
	assert.Equal(t, []string{"43"}, named())
}

// The first slot of a goal armed only through its sessions starts an interval
// back (db.WatchmanCheckinSince), which may be before the hand-over: a merge
// between the two is not named under PRs either.
func TestReadCheckinDigest_FirstSlotStartsAtTheSessionsHandover(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	exec(t, d, `UPDATE targets SET created_at = ? WHERE id = ?`, at8601(digestSince.Add(-24*time.Hour)), goal)
	armed := digestSince.Add(25 * time.Minute)
	handOver(t, d, goal, armed)
	exec(t, d, `UPDATE watchman_goals SET checkin_armed_at = 'sessions' WHERE target_id = ?`, goal)
	s := newSession(t, d, wb, "claude", goal)
	require.NoError(t, d.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: s, ArmedAt: armed, ArmedBy: "desktop"}))
	for i, at := range []time.Time{armed.Add(-time.Minute), armed.Add(time.Minute)} {
		task := newTarget(t, d, wb, goal)
		exec(t, d, `UPDATE targets SET pr = ? WHERE id = ?`, fmt.Sprint(41+i), task)
		prState(t, d, wb, fmt.Sprintf("pr:%d", 41+i), "merged", at)
	}
	forgetCreation(t, d)
	since, err := db.WatchmanCheckinSince(context.Background(), d, goal, digestSince.Add(30*time.Minute))
	require.NoError(t, err)
	require.Equal(t, digestSince, since, "the default interval back, before the hand-over")

	c := readDigest(t, d, goal, 10)
	require.Len(t, c.PRs, 1)
	assert.Equal(t, "42", c.PRs[0].PR)
	assert.Zero(t, c.MorePRs)
	assert.Empty(t, c.EarlierPRs)

	// After a report a merge since it is news, though the session that made it
	// closed and a later one's arming is all that is left.
	exec(t, d, `UPDATE watchman_goals SET checkin_at = ? WHERE target_id = ?`, at8601(digestSince), goal)
	c = readDigest(t, d, goal, 10)
	require.Len(t, c.PRs, 2)
	assert.Equal(t, "41", c.PRs[1].PR)
	assert.Empty(t, c.EarlierPRs)
}

// sessionsGoal is a goal armed only through its sessions, checked in on by the
// real claim pass; every time is a minute after digestSince.
type sessionsGoal struct {
	t        *testing.T
	d        *db.DB
	wb, goal int64
	prs      int
}

func newSessionsGoal(t *testing.T) *sessionsGoal {
	t.Helper()
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	exec(t, d, `UPDATE targets SET created_at = ? WHERE id = ?`, at8601(digestSince.Add(-24*time.Hour)), goal)
	exec(t, d, `INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by) VALUES (?, 'ship it', ?, 'owner_ui')`, goal, at8601(digestSince))
	return &sessionsGoal{t: t, d: d, wb: wb, goal: goal, prs: 40}
}

func (g *sessionsGoal) at(minute int) time.Time {
	return digestSince.Add(time.Duration(minute) * time.Minute)
}

func (g *sessionsGoal) arm(minute int) (session int64) {
	g.t.Helper()
	session = newSession(g.t, g.d, g.wb, "claude", g.goal)
	require.NoError(g.t, g.d.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: session, ArmedAt: g.at(minute), ArmedBy: "desktop"}))
	return session
}

func (g *sessionsGoal) disarm(session int64) {
	g.t.Helper()
	n, err := g.d.DeleteWatchmanArming("session", session)
	require.NoError(g.t, err)
	require.True(g.t, n)
}

func (g *sessionsGoal) merge(minute int) (pr string) {
	g.t.Helper()
	g.prs++
	pr = fmt.Sprint(g.prs)
	task := newTarget(g.t, g.d, g.wb, g.goal)
	exec(g.t, g.d, `UPDATE targets SET pr = ? WHERE id = ?`, pr, task)
	prState(g.t, g.d, g.wb, "pr:"+pr, "merged", g.at(minute))
	return pr
}

// pass runs one claim pass; the slot it claimed is due at the minute of the
// pass, none when claimed is false.
func (g *sessionsGoal) pass(minute int, claimed bool) (c db.WatchmanCheckinClaim) {
	g.t.Helper()
	got, err := g.d.ClaimWatchmanCheckins(context.Background(), g.at(minute))
	require.NoError(g.t, err)
	if !claimed {
		require.Empty(g.t, got)
		return c
	}
	require.Len(g.t, got, 1)
	require.Equal(g.t, g.at(minute), got[0].Slot)
	return got[0]
}

func (g *sessionsGoal) finish(c db.WatchmanCheckinClaim) {
	g.t.Helper()
	require.NoError(g.t, g.d.FinishWatchmanCheckin(context.Background(), c, c.Slot, c.Slot, 1))
}

// named is every merge the turn of c's slot can name, on either list.
func (g *sessionsGoal) named(c db.WatchmanCheckinClaim) (prs []string) {
	g.t.Helper()
	ctx := context.Background()
	since, err := db.WatchmanCheckinSince(ctx, g.d, g.goal, c.Slot)
	require.NoError(g.t, err)
	digest, err := ReadCheckinDigest(ctx, g.d, g.goal, since, 10)
	require.NoError(g.t, err)
	for _, p := range append(digest.PRs, digest.EarlierPRs...) {
		prs = append(prs, p.PR)
	}
	return prs
}

// An owner's rerun of a report names the merges the report could name, though
// the session armed first has closed in between: the hand-over does not move
// with the armings that are left.
func TestReadCheckinDigest_RerunKeepsTheMergesOfAClosedSession(t *testing.T) {
	g := newSessionsGoal(t)
	first := g.arm(0)
	g.pass(0, false)
	early := g.merge(2)
	g.finish(g.pass(5, true))
	late := g.merge(15)
	g.arm(25)
	slot := g.pass(35, true)
	ran := g.named(slot)
	assert.Equal(t, []string{late, early}, ran)
	g.finish(slot)

	g.disarm(first)
	g.pass(40, false)
	assert.Equal(t, ran, g.named(slot), "the owner's rerun of the slot")
}

// A goal reported on, taken back and handed over again through a session
// alone: a merge from the gap is not Watchman's, though it is newer than the
// last report.
func TestReadCheckinDigest_SessionsHandedOverAgainStartAnew(t *testing.T) {
	g := newSessionsGoal(t)
	first := g.arm(0)
	g.pass(0, false)
	g.finish(g.pass(5, true))
	g.disarm(first)
	g.pass(10, false)
	g.merge(15)

	g.arm(25)
	g.pass(26, false)
	ours := g.merge(28)
	slot := g.pass(31, true)
	assert.Equal(t, []string{ours}, g.named(slot))
	g.finish(slot)
	assert.Equal(t, []string{ours}, g.named(slot), "the owner's rerun of the slot")
}

// Earlier merges have a limit of their own, newest first; the rest are counted.
func TestReadCheckinDigest_EarlierMergesAreCapped(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	handOver(t, d, goal, digestSince.Add(-24*time.Hour))
	for i := range earlierMergesLimit + 2 {
		task := newTarget(t, d, wb, goal)
		exec(t, d, `UPDATE targets SET pr = ? WHERE id = ?`, fmt.Sprint(100+i), task)
		prState(t, d, wb, fmt.Sprintf("pr:%d", 100+i), "merged", digestSince.Add(time.Duration(i-1000)*time.Minute))
	}
	forgetCreation(t, d)
	c := readDigest(t, d, goal, 1)
	require.Len(t, c.EarlierPRs, earlierMergesLimit)
	assert.Equal(t, fmt.Sprint(100+earlierMergesLimit+1), c.EarlierPRs[0].PR)
	assert.Equal(t, 2, c.MoreEarlierPRs)
	assert.Contains(t, c.Render(), "… and 2 more")
}

func TestReadCheckinDigest_BoundarySecondCounts(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	forgetCreation(t, d)
	addHistory(t, d, goal, "todo", "done", digestSince)
	addHistory(t, d, goal, "done", "todo", digestSince.Add(-time.Second))
	c := readDigest(t, d, goal, 10)
	require.Len(t, c.Targets, 1)
	assert.Equal(t, "done", c.Targets[0].To)
}

func TestReadCheckinDigest_SessionFinishedInTheWindow(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	forgetCreation(t, d)
	old := at8601(digestSince.Add(-time.Hour))
	finished := newSession(t, d, wb, "claude", goal)
	waiting := newSession(t, d, wb, "claude", goal)
	quiet := newSession(t, d, wb, "claude", goal)
	deleting := newSession(t, d, wb, "claude", goal)
	exec(t, d, `UPDATE terminal_sessions SET last_active_at = ?`, old)
	exec(t, d, `UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, digestSince.Add(time.Minute).Format("2006-01-02T15:04:05.000Z"), finished)
	exec(t, d, `UPDATE terminal_sessions SET agent_state = 'approval', agent_state_at = ? WHERE id = ?`, digestSince.Add(2*time.Minute).Format("2006-01-02T15:04:05.000Z"), waiting)
	exec(t, d, `UPDATE terminal_sessions SET last_active_at = ?, delete_requested_at = ? WHERE id = ?`, at8601(digestSince.Add(time.Hour)), old, deleting)

	c := readDigest(t, d, goal, 10)
	var ids []int64
	for _, s := range c.Sessions {
		ids = append(ids, s.ID)
	}
	assert.Equal(t, []int64{waiting, finished}, ids, "newest activity first; a quiet or a deleting session is absent")
	assert.NotContains(t, ids, quiet)
}

// A row naming a target of its own belongs to that target's goal, whichever
// session wrote it; a row without one belongs to its session's goal.
func TestReadCheckinDigest_DecisionsAndAsksFollowTheirTarget(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	nested := newTarget(t, d, wb, goal)
	exec(t, d, `INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by) VALUES (?, 'nested', '2026-12-10T08:00:00Z', 'owner_ui')`, nested)
	forgetCreation(t, d)
	s := newSession(t, d, wb, "claude", goal)
	at := at8601(digestSince.Add(time.Hour))
	exec(t, d, `INSERT INTO session_decisions (workbench_id, session_id, target_id, decided_by, decision, created_at) VALUES (?, ?, ?, 'agent', 'nested one', ?)`, wb, s, nested, at)
	exec(t, d, `INSERT INTO session_decisions (workbench_id, session_id, decided_by, decision, created_at) VALUES (?, ?, 'agent', 'session one', ?)`, wb, s, at)
	exec(t, d, `INSERT INTO owner_asks (project_id, session_id, target_id, kind, title, payload) VALUES (?, ?, ?, 'question', 'nested ask', '{}')`, wb, s, nested)
	exec(t, d, `INSERT INTO owner_asks (project_id, session_id, kind, title, payload) VALUES (?, ?, 'question', 'session ask', '{}')`, wb, s)

	c := readDigest(t, d, goal, 10)
	assert.Equal(t, []string{"agent: session one"}, c.Decisions)
	require.Len(t, c.Asks, 1)
	assert.Equal(t, "session ask", c.Asks[0].Title)
}

func TestReadCheckinDigest_OnlyTwinDecisionsFromItems(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	forgetCreation(t, d)
	s := newSession(t, d, wb, "claude", goal)
	for _, it := range []struct{ kind, outcome string }{{"ask", "answered"}, {"merge", "merged"}, {"ask", "parked"}} {
		exec(t, d, `INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, outcome, question, choice, created_at, decided_at)
			VALUES (?, ?, ?, ?, 'session', (SELECT COALESCE(MAX(id), 0) + 1 FROM watchman_items), 'done', ?, ?, 'X', ?, ?)`,
			wb, s, goal, it.kind, it.outcome, it.kind+" "+it.outcome, at8601(digestSince.Add(time.Hour)), at8601(digestSince.Add(time.Hour)))
	}
	c := readDigest(t, d, goal, 10)
	require.Len(t, c.Decisions, 1)
	assert.Contains(t, c.Decisions[0], "ask answered")
}

// Two folders of one workbench may both have a PR #42: the merge of the one
// is not the other's.
func TestReadCheckinDigest_PRsOfTheTargetsOwnFolder(t *testing.T) {
	d, wb := board(t)
	db.SeedTestHomeFolders(t, d)
	exec(t, d, `INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name) VALUES (?, '/tmp/other', 1, 'owner', 'other')`, wb)
	var home, other int64
	require.NoError(t, d.QueryRow(`SELECT MIN(id), MAX(id) FROM workbench_folders WHERE workbench_id = ?`, wb).Scan(&home, &other))
	goal := newTarget(t, d, wb, 0)
	inHome, inOther := newTarget(t, d, wb, goal), newTarget(t, d, wb, goal)
	forgetCreation(t, d)
	exec(t, d, `UPDATE targets SET pr = '42' WHERE id = ?`, inHome)
	exec(t, d, `UPDATE targets SET pr = '42', workbench_folder_id = ? WHERE id = ?`, other, inOther)
	// Only the other folder's #42 merged.
	exec(t, d, `INSERT INTO workbench_pr_states (project_id, workbench_folder_id, ref, state, merged_at, checked_at) VALUES (?, ?, 'pr:42', 'merged', ?, ?)`,
		wb, other, at8601(digestSince.Add(time.Hour)), at8601(digestSince.Add(time.Hour)))
	exec(t, d, `INSERT INTO workbench_pr_states (project_id, workbench_folder_id, ref, state, checked_at) VALUES (?, ?, 'pr:42', 'open', ?)`,
		wb, home, at8601(digestSince.Add(time.Hour)))

	c := readDigest(t, d, goal, 10)
	require.Len(t, c.PRs, 1)
	assert.Equal(t, inOther, c.PRs[0].TargetID)
}

func TestReadCheckinDigest_SessionOnlyAskNamesItsSession(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	forgetCreation(t, d)
	s := newSession(t, d, wb, "claude", goal)
	exec(t, d, `INSERT INTO owner_asks (project_id, session_id, kind, title, payload) VALUES (?, ?, 'question', 'session ask', '{}')`, wb, s)
	out := readDigest(t, d, goal, 10).Render()
	assert.Contains(t, out, fmt.Sprintf("session #%d", s))
	assert.NotContains(t, out, "target #0")
}

func TestReadCheckinDigest_SessionsOrderBelowTheSecond(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	forgetCreation(t, d)
	newer, older := newSession(t, d, wb, "claude", goal), newSession(t, d, wb, "claude", goal)
	base := digestSince.Add(time.Minute).Format("2006-01-02T15:04:05")
	// The older session has the higher id and a whole-second stamp, which
	// sorts above a fractional one of the same second as raw text.
	exec(t, d, `UPDATE terminal_sessions SET last_active_at = ? WHERE id = ?`, base+".900Z", newer)
	exec(t, d, `UPDATE terminal_sessions SET last_active_at = ? WHERE id = ?`, base+"Z", older)
	c := readDigest(t, d, goal, 10)
	require.Len(t, c.Sessions, 2)
	assert.Equal(t, newer, c.Sessions[0].ID)
	assert.Equal(t, newer, readDigest(t, d, goal, 1).Sessions[0].ID, "the cap keeps the newer one")
}

// An answer that brought a check-in forward is in its digest even when newer
// open asks fill the cap (#3048 codex 5): asks answered since come first.
func TestReadCheckinDigest_AnswerSinceOutranksNewerOpenAsks(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	forgetCreation(t, d)
	exec(t, d, `INSERT INTO owner_asks (project_id, target_id, kind, title, payload, status, answer, answered_at, created_at)
		VALUES (?, ?, 'question', 'Which?', ?, 'answered', ?, ?, ?)`, wb, goal,
		`{"questions":[{"id":"q1","question":"Which one?","options":[{"label":"Red"},{"label":"Blue"}]}]}`,
		`{"answers":[{"id":"q1","labels":["Blue"],"other":""}],"note":"go on"}`,
		at8601(digestSince.Add(time.Hour)), at8601(digestSince.Add(-time.Hour)))
	for i := range 3 {
		exec(t, d, `INSERT INTO owner_asks (project_id, target_id, kind, title, payload, status, created_at)
			VALUES (?, ?, 'question', ?, '{}', 'open', ?)`, wb, goal, fmt.Sprintf("later %d", i),
			at8601(digestSince.Add(2*time.Hour+time.Duration(i)*time.Minute)))
	}
	c := readDigest(t, d, goal, 2)
	require.Len(t, c.Asks, 2)
	assert.Equal(t, "Which?", c.Asks[0].Title)
	assert.Contains(t, c.Asks[0].Answer, "Blue")
	assert.Equal(t, 2, c.MoreAsks)
}
