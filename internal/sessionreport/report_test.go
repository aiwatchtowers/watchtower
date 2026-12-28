package sessionreport

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// loadFixture opens a fresh DB holding testdata/<name>.
func loadFixture(t *testing.T, name string) *db.DB {
	t.Helper()
	d := db.OpenTestDB(t)
	script, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	_, err = d.Exec(string(script))
	require.NoError(t, err)
	return d
}

func build(t *testing.T, d *db.DB, sessionID int64) Report {
	t.Helper()
	r, err := Build(context.Background(), d, 1, sessionID, Options{})
	require.NoError(t, err)
	return r
}

func ids[T any](items []T, id func(T) int64) []int64 {
	out := []int64{}
	for _, it := range items {
		out = append(out, id(it))
	}
	return out
}

func itemIDs(items []Item) []int64 { return ids(items, func(i Item) int64 { return i.ID }) }

func phaseByID(t *testing.T, phases []Phase, id int64) Phase {
	t.Helper()
	for _, p := range phases {
		if p.TargetID == id {
			return p
		}
	}
	require.Failf(t, "phase missing", "no phase %d in %+v", id, phases)
	return Phase{}
}

func TestBuild_FinishedSessionWithOneBlockedLeaf(t *testing.T) {
	d := loadFixture(t, "board_314.sql")
	r := build(t, d, 1)

	assert.Equal(t, Progress{Done: 14, Total: 15}, r.Progress)
	require.NotNil(t, r.Session.TargetID)
	assert.EqualValues(t, 314, *r.Session.TargetID)
	assert.Equal(t, "Session report", r.Session.Title)
	assert.Equal(t, "waiting", r.Session.AgentState)
	assert.Empty(t, r.Session.FinishedAt)

	assert.Equal(t, []int64{320, 330, 340}, ids(r.Phases, func(p Phase) int64 { return p.TargetID }),
		"one phase per parent of a leaf, in board order; the session target with sub-parents is none")
	a := phaseByID(t, r.Phases, 320)
	assert.Equal(t, Phase{TargetID: 320, Text: "Phase A: data layer", Done: 7, Total: 7,
		StartedAt: "2026-09-29T09:01:00Z", FinishedAt: "2026-09-29T11:07:00Z", Items: a.Items}, a)
	assert.Len(t, a.Items, 7)
	b := phaseByID(t, r.Phases, 330)
	assert.Equal(t, 5, b.Done)
	assert.Equal(t, 5, b.Total)
	assert.Equal(t, "2026-09-30T09:01:00Z", b.StartedAt)
	assert.Equal(t, "2026-09-30T12:05:00Z", b.FinishedAt)
	c := phaseByID(t, r.Phases, 340)
	assert.Equal(t, 1, c.Done)
	assert.Equal(t, 2, c.Total)
	assert.Equal(t, "2026-10-01T09:00:00Z", c.StartedAt)
	assert.Empty(t, c.FinishedAt)

	require.Len(t, r.Now, 1)
	assert.Equal(t, NowItem{Item: Item{ID: 342, Text: "Task C2", Status: "blocked"},
		Branch: "feature/session-report-ui", Since: "2026-10-02T15:00:00Z"}, r.Now[0])
	assert.Empty(t, r.Next)
	assert.Empty(t, r.OnYou)
}

// The report reads the full board: work the session closed stays in it once
// the board archives it (PROJ-15).
func TestBuild_KeepsArchivedTargetsTheSessionClosed(t *testing.T) {
	d := loadFixture(t, "board_314.sql")
	require.NoError(t, d.SetWorkbenchArchiveDays(1, 3))
	archived, err := d.IsWorkbenchTargetArchived(321)
	require.NoError(t, err)
	require.True(t, archived, "precondition: phase A's tasks closed more than 3 days ago are archived")

	r := build(t, d, 1)
	assert.Equal(t, Progress{Done: 14, Total: 15}, r.Progress)
	a := phaseByID(t, r.Phases, 320)
	assert.Equal(t, 7, a.Done)
	assert.Equal(t, 7, a.Total)
	assert.Contains(t, itemIDs(a.Items), int64(321))
}

func TestBuild_SessionTargetIsAPhaseOnlyWhenFlat(t *testing.T) {
	d := loadFixture(t, "board_314.sql")
	r := build(t, d, 1)
	assert.NotContains(t, ids(r.Phases, func(p Phase) int64 { return p.TargetID }), int64(314),
		"with sub-parents the session target's phase would repeat the progress")
	assert.Equal(t, Progress{Done: 14, Total: 15}, r.Progress, "its own review leaf still counts")

	// Without its sub-parents the same ticket is flat: one phase, itself.
	_, err := d.Exec(`DELETE FROM targets WHERE parent_id IN (320, 330, 340); DELETE FROM targets WHERE id IN (320, 330, 340)`)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO targets (id, text, period_start, period_end, parent_id, status, project_id)
		VALUES (316, 'Write the report', '2026-09-28', '2026-10-05', 314, 'todo', 1)`)
	require.NoError(t, err)
	r = build(t, d, 1)
	require.Len(t, r.Phases, 1)
	assert.EqualValues(t, 314, r.Phases[0].TargetID)
	assert.Equal(t, 1, r.Phases[0].Done)
	assert.Equal(t, 2, r.Phases[0].Total)
	assert.ElementsMatch(t, []int64{315, 316}, itemIDs(r.Phases[0].Items))
	assert.Equal(t, []int64{316}, itemIDs(r.Next), "its leaves are in next")
}

func TestBuild_NowNextAndNestedParent(t *testing.T) {
	d := loadFixture(t, "board_257.sql")
	r := build(t, d, 2)

	assert.Equal(t, Progress{Done: 1, Total: 7}, r.Progress)
	assert.Equal(t, []int64{269, 273}, ids(r.Now, func(n NowItem) int64 { return n.ID }))
	assert.Equal(t, "feat/inbox-list", r.Now[0].Branch)
	assert.Equal(t, "2026-10-01T10:00:00Z", r.Now[0].Since)
	assert.Equal(t, []int64{263, 264, 270}, itemIDs(r.Next), "the first three todo leaves in board order")

	assert.Equal(t, []int64{261}, ids(r.Phases, func(p Phase) int64 { return p.TargetID }),
		"the session target 257 has a sub-parent, so it is no phase")
	nested := phaseByID(t, r.Phases, 261)
	assert.Equal(t, 1, nested.Done)
	assert.Equal(t, 3, nested.Total)
	assert.Equal(t, []int64{263, 264, 262}, itemIDs(nested.Items))
}

func TestBuild_ScopeTakesLinkedTargetsAndSkipsDismissed(t *testing.T) {
	d := loadFixture(t, "scope.sql")
	r := build(t, d, 3)

	assert.Equal(t, Progress{Done: 0, Total: 1}, r.Progress,
		"session 3 is bound to 400: progress counts its subtree only (401; the dismissed 402 counts in no number); 411 and 420's leaves stay in the lists")
	assert.Equal(t, []int64{422}, ids(r.Now, func(n NowItem) int64 { return n.ID }))
	assert.Equal(t, []int64{401}, itemIDs(r.Next), "412 is not in scope")

	assert.Equal(t, []int64{410, 420}, ids(r.Phases, func(p Phase) int64 { return p.TargetID }),
		"the session target 400 is no phase while its only leaf 401 waits in todo")
	other := phaseByID(t, r.Phases, 410)
	assert.Equal(t, 1, other.Done)
	assert.Equal(t, 2, other.Total, "a phase counts all its leaves, not only the touched one")
	linked := phaseByID(t, r.Phases, 420)
	assert.Equal(t, 1, linked.Done)
	assert.Equal(t, 2, linked.Total)

	// Once its leaf starts, the flat session target is a phase.
	_, err := d.Exec(`UPDATE targets SET status = 'in_progress' WHERE id = 401`)
	require.NoError(t, err)
	r = build(t, d, 3)
	root := phaseByID(t, r.Phases, 400)
	assert.Equal(t, 0, root.Done)
	assert.Equal(t, 1, root.Total)
	assert.Equal(t, []int64{401}, itemIDs(root.Items))
	assert.Len(t, r.Phases, 3)
}

// A session that only created a group, or moved one under another, did no
// work in it: the group is no phase under "Done" (board #393), and its todo
// leaves show in next instead.
func TestBuild_GroupWithOnlyTodoLeavesIsNoPhase(t *testing.T) {
	d := loadFixture(t, "scope.sql")
	_, err := d.Exec(`INSERT INTO targets (id, text, period_start, period_end, parent_id, status, project_id) VALUES
		(440, 'New group', '2026-09-28', '2026-10-05', NULL, 'todo', 1),
		(441, 'Filed task one', '2026-09-28', '2026-10-05', 440, 'todo', 1),
		(442, 'Filed task two', '2026-09-28', '2026-10-05', 440, 'todo', 1);
		INSERT INTO terminal_session_targets (session_id, target_id, first_at, last_at) VALUES
		(6, 440, '2026-10-02T10:00:00Z', '2026-10-02T10:00:00Z'),
		(6, 441, '2026-10-02T10:00:00Z', '2026-10-02T10:00:00Z'),
		(6, 442, '2026-10-02T10:00:00Z', '2026-10-02T10:00:00Z')`)
	require.NoError(t, err)

	r := build(t, d, 6)
	assert.Empty(t, r.Phases, "a group whose leaves all wait in todo is no phase")
	assert.Equal(t, []int64{441, 442}, itemIDs(r.Next))
	assert.Equal(t, Progress{Done: 0, Total: 2}, r.Progress)

	// A filed leaf put off to later did no work either.
	_, err = d.Exec(`UPDATE targets SET status = 'snoozed' WHERE id = 442`)
	require.NoError(t, err)
	r = build(t, d, 6)
	assert.Empty(t, r.Phases, "a snoozed leaf counts as waiting, like todo")

	// A leaf that went to in_progress and was sent back to todo still makes
	// its group a phase: the session worked on it.
	_, err = d.Exec(`INSERT INTO target_status_history (target_id, to_status, changed_at, actor)
		VALUES (441, 'in_progress', '2026-10-02T11:00:00Z', 'agent')`)
	require.NoError(t, err)
	r = build(t, d, 6)
	require.Len(t, r.Phases, 1)
	g := r.Phases[0]
	assert.EqualValues(t, 440, g.TargetID)
	assert.Equal(t, 0, g.Done)
	assert.Equal(t, 2, g.Total)
	assert.Equal(t, "2026-10-02T11:00:00Z", g.StartedAt)
}

func TestBuild_TargetlessSessionLinkedToATopLevelLeaf(t *testing.T) {
	d := loadFixture(t, "scope.sql")
	// Session 4 was launched on 430, a binding at its created_at: S6's status
	// write comes after it, so S6 owns the leaf.
	_, err := d.Exec(`UPDATE terminal_sessions SET created_at = '2026-10-01T10:00:00Z' WHERE id = 4;
		INSERT INTO terminal_session_targets (session_id, target_id, first_at, last_at, status_at)
		VALUES (6, 430, '2026-10-02T10:00:00Z', '2026-10-02T10:00:00Z', '2026-10-02T10:00:00Z')`)
	require.NoError(t, err)

	r := build(t, d, 6)
	assert.Nil(t, r.Session.TargetID)
	assert.Equal(t, Progress{Done: 1, Total: 1}, r.Progress, "the linked top-level leaf counts")
	assert.Empty(t, r.Phases, "a top-level leaf has no parent, so no phase")
}

func TestBuild_OnYouHoldsOnlyThisSessionsOpenAsks(t *testing.T) {
	d := loadFixture(t, "scope.sql")
	r := build(t, d, 3)

	require.Len(t, r.OnYou, 1, "not the answered ask, not another session's, not a session-less one")
	ask := r.OnYou[0]
	assert.EqualValues(t, 1, ask.ID)
	assert.Equal(t, "question", ask.Kind)
	assert.Equal(t, "Which store?", ask.Title)
	require.NotNil(t, ask.TargetID)
	assert.EqualValues(t, 401, *ask.TargetID)
	assert.Equal(t, "2026-10-02T09:00:00Z", ask.CreatedAt)
}

func TestBuild_PRsMergeSharedRefsAndKnownBranches(t *testing.T) {
	d := loadFixture(t, "board_257.sql")
	r, err := Build(context.Background(), d, 1, 2, Options{PRNote: "gh CLI not found"})
	require.NoError(t, err)
	assert.Equal(t, "gh CLI not found", r.PRNote)

	byRef := map[string]PR{}
	for _, pr := range r.PRs {
		byRef[pr.Ref] = pr
	}
	require.Len(t, byRef, 3, "%+v", r.PRs)

	pr140 := byRef["pr:140"]
	assert.ElementsMatch(t, []int64{262, 269}, pr140.Targets, "two targets with the same PR share one entry")
	require.NotNil(t, pr140.PRNumber)
	assert.EqualValues(t, 140, *pr140.PRNumber)
	assert.Equal(t, "merged", pr140.State)
	assert.Equal(t, "Inbox list", pr140.Title)
	require.NotNil(t, pr140.Additions)
	assert.EqualValues(t, 300, *pr140.Additions)
	require.NotNil(t, pr140.Deletions)
	assert.EqualValues(t, 20, *pr140.Deletions)
	assert.Equal(t, "2026-10-01T18:00:00Z", pr140.MergedAt)
	assert.Equal(t, "2026-10-02T10:00:00Z", pr140.CheckedAt)

	pr146 := byRef["pr:146"]
	assert.ElementsMatch(t, []int64{263, 273}, pr146.Targets, "a branch whose PR is known joins that PR's entry")
	assert.Equal(t, "merged", pr146.State)

	unknown := byRef["branch:feat/detector-c"]
	assert.Equal(t, "unknown", unknown.State, "a ref never cached")
	assert.Nil(t, unknown.PRNumber)
	assert.Empty(t, unknown.CheckedAt)
	assert.Equal(t, []int64{264}, unknown.Targets)
}

func TestBuild_BranchNamingAnUncachedPRUsesTheBranchRow(t *testing.T) {
	d := loadFixture(t, "board_257.sql")
	_, err := d.Exec(`DELETE FROM workbench_pr_states WHERE ref = 'pr:146'`)
	require.NoError(t, err)

	r := build(t, d, 2)
	var pr146 *PR
	for i := range r.PRs {
		if r.PRs[i].Ref == "pr:146" {
			pr146 = &r.PRs[i]
		}
	}
	require.NotNil(t, pr146, "%+v", r.PRs)
	assert.Equal(t, "merged", pr146.State, "the branch row's state stands in for the PR's")
	assert.Equal(t, "2026-10-02T19:00:00Z", pr146.CheckedAt)
}

func TestBuild_UnknownOrForeignSessionIsNotFound(t *testing.T) {
	d := loadFixture(t, "scope.sql")
	for _, id := range []int64{7, 99} {
		_, err := Build(context.Background(), d, 1, id, Options{})
		assert.ErrorIs(t, err, db.ErrTerminalSessionNotFound, "session %d", id)
	}
}

func TestSessionRefs_InScopeTargetsPRsAndBranches(t *testing.T) {
	d := loadFixture(t, "board_257.sql")
	refs, err := SessionRefs(context.Background(), d, 1, 2)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"pr:140", "pr:146", "branch:feat/detector-b", "branch:feat/detector-c",
		"branch:feat/inbox-list", "branch:feat/inbox-detail"}, refs)

	d = loadFixture(t, "scope.sql")
	refs, err = SessionRefs(context.Background(), d, 1, 4)
	require.NoError(t, err)
	assert.Empty(t, refs)
}

func TestPRRef_ReadsNumbersAndURLs(t *testing.T) {
	for raw, want := range map[string]string{
		"147":                                  "pr:147",
		"#147":                                 "pr:147",
		"https://github.com/acme/app/pull/147": "pr:147",
		"https://github.com/acme/app/pull/147/files": "pr:147",
		"draft": "pr:draft",
	} {
		got, number := prRef(raw)
		assert.Equal(t, want, got, raw)
		assert.Equal(t, want != "pr:draft", number.Valid, raw)
	}
}

// TestProj14_ReportNeverWritesTheBoard: Build, Summaries and SessionRefs run on
// a DB whose triggers fail any write to the board, the asks, the sessions and
// the PR cache.
func TestProj14_ReportNeverWritesTheBoard(t *testing.T) {
	d := loadFixture(t, "board_257.sql")
	for _, table := range []string{"targets", "project_comments", "target_status_history", "owner_asks",
		"terminal_sessions", "terminal_session_targets", "workbench_pr_states"} {
		for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
			_, err := d.Exec(`CREATE TRIGGER proj14_` + table + `_` + op + ` BEFORE ` + op + ` ON ` + table +
				` BEGIN SELECT RAISE(ABORT, 'PROJ-14: the report wrote ` + table + `'); END`)
			require.NoError(t, err)
		}
	}
	_, err := d.Exec(`UPDATE targets SET text = 'x' WHERE id = 257`)
	require.ErrorContains(t, err, "PROJ-14", "the guard triggers fire")

	ctx := context.Background()
	r, err := Build(ctx, d, 1, 2, Options{})
	require.NoError(t, err)
	assert.Equal(t, 7, r.Progress.Total)
	summaries, err := Summaries(ctx, d, 1)
	require.NoError(t, err)
	assert.Len(t, summaries, 1)
	_, err = SessionRefs(ctx, d, 1, 2)
	require.NoError(t, err)
}

func TestSessionReport_HiddenLoopAskNotOnYou(t *testing.T) {
	d := loadFixture(t, "scope.sql")
	_, err := d.Exec(`INSERT INTO spec_reviews (ask_id, status, queued_at, loop) VALUES (1, 'queued', '2026-10-02T09:00:00Z', 'author')`)
	require.NoError(t, err)
	assert.Empty(t, build(t, d, 3).OnYou, "an ask in the author loop is not on the owner yet")

	_, err = d.Exec(`UPDATE spec_reviews SET loop = 'owner' WHERE ask_id = 1`)
	require.NoError(t, err)
	assert.Len(t, build(t, d, 3).OnYou, 1)
}

// progressFixture: S1 (session 1, bound to nothing) linked group A (leaves
// 11..13) and group B (leaves 21, 22); S2 is a second session.
func progressFixture(t *testing.T) *db.DB {
	t.Helper()
	d := db.OpenTestDB(t)
	_, err := d.Exec(`INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme', '/tmp/acme'), (2, 'other', '/tmp/other');
		INSERT INTO targets (id, text, period_start, period_end, parent_id, status, project_id) VALUES
		(10, 'A', '2026-09-28', '2026-10-05', NULL, 'todo', 1),
		(11, 'a1', '2026-09-28', '2026-10-05', 10, 'done', 1),
		(12, 'a2', '2026-09-28', '2026-10-05', 10, 'todo', 1),
		(13, 'a3', '2026-09-28', '2026-10-05', 10, 'dismissed', 1),
		(20, 'B', '2026-09-28', '2026-10-05', NULL, 'todo', 1),
		(21, 'b1', '2026-09-28', '2026-10-05', 20, 'done', 1),
		(22, 'b2', '2026-09-28', '2026-10-05', 20, 'todo', 1),
		(90, 'foreign', '2026-09-28', '2026-10-05', NULL, 'todo', 2);
		INSERT INTO terminal_sessions (id, project_id, kind, title, target_id, folder_path, agent_session_id) VALUES
		(1, 1, 'claude', 'S1', NULL, '/tmp/acme', 'u1'),
		(2, 1, 'claude', 'S2', NULL, '/tmp/acme', 'u2');
		INSERT INTO terminal_session_targets (session_id, target_id, first_at, last_at) VALUES
		(1, 10, '2026-10-01T10:00:00Z', '2026-10-01T10:00:00Z'),
		(1, 20, '2026-10-01T10:00:00Z', '2026-10-01T10:00:00Z')`)
	require.NoError(t, err)
	db.SeedTestHomeFolders(t, d)
	return d
}

func stamp(t *testing.T, d *db.DB, session int64, targets ...int64) {
	t.Helper()
	for _, id := range targets {
		require.NoError(t, d.LinkSessionTargetStatus(session, id))
	}
}

func TestProj14_ProgressDropsLeavesOwnedByAnotherSession(t *testing.T) {
	d := progressFixture(t)
	require.Equal(t, Progress{Done: 2, Total: 4}, build(t, d, 1).Progress)
	stamp(t, d, 2, 11, 12)

	r := build(t, d, 1)
	assert.Equal(t, Progress{Done: 1, Total: 2}, r.Progress, "only group B is left")
	var listed []int64
	for _, e := range func() []*boardEntry {
		_, sc, err := loadScope(context.Background(), d, 1, 1)
		require.NoError(t, err)
		return sc.targets()
	}() {
		listed = append(listed, e.id())
	}
	assert.Contains(t, listed, int64(11), "the lists keep the wide set")
	assert.Contains(t, listed, int64(12))
}

func TestProj14_GroupMoveTakesNoLeaves(t *testing.T) {
	d := progressFixture(t)
	stamp(t, d, 2, 10)
	assert.Equal(t, Progress{Done: 2, Total: 4}, build(t, d, 1).Progress)
}

func TestProj14_BoundSessionCountsOnlyItsSubtree(t *testing.T) {
	d := progressFixture(t)
	_, err := d.Exec(`UPDATE terminal_sessions SET target_id = 20 WHERE id = 1`)
	require.NoError(t, err)
	stamp(t, d, 2, 21)
	assert.Equal(t, Progress{Done: 1, Total: 2}, build(t, d, 1).Progress, "B only, no exclusion inside it")
}

func TestProj14_BoundTargetOffBoardFallsBackToRule2(t *testing.T) {
	d := progressFixture(t)
	_, err := d.Exec(`UPDATE terminal_sessions SET target_id = 90 WHERE id = 1`)
	require.NoError(t, err)
	stamp(t, d, 2, 11, 12)
	assert.Equal(t, Progress{Done: 1, Total: 2}, build(t, d, 1).Progress)

	// An archived bound target falls back to rule 2 too.
	_, err = d.Exec(`INSERT INTO targets (id, text, period_start, period_end, parent_id, status, project_id, updated_at) VALUES
		(30, 'Old group', '2026-09-28', '2026-10-05', NULL, 'done', 1, '2020-01-01T00:00:00Z'),
		(31, 'old leaf', '2026-09-28', '2026-10-05', 30, 'done', 1, '2020-01-01T00:00:00Z');
		DELETE FROM target_status_history WHERE target_id IN (30, 31);
		UPDATE terminal_sessions SET target_id = 30 WHERE id = 1`)
	require.NoError(t, err)
	require.NoError(t, d.SetWorkbenchArchiveDays(1, 3))
	archived, err := d.IsWorkbenchTargetArchived(30)
	require.NoError(t, err)
	require.True(t, archived, "precondition")
	assert.Equal(t, Progress{Done: 2, Total: 3}, build(t, d, 1).Progress, "rule 2: archived 30's leaf 31 plus B; A's leaves are S2's")
}

func TestProj14_OwnerBoardMoveKeepsOwnership(t *testing.T) {
	d := progressFixture(t)
	stamp(t, d, 1, 12)
	stamp(t, d, 2, 11)
	require.NoError(t, d.UpdateTargetStatus(12, "done"))
	owners, err := d.SessionLeafOwners(context.Background(), 1)
	require.NoError(t, err)
	assert.EqualValues(t, 1, owners[12].SessionID)
	assert.EqualValues(t, 2, owners[11].SessionID)
	assert.Equal(t, Progress{Done: 2, Total: 3}, build(t, d, 1).Progress, "12 (now done) and 21; 11 is S2's")
}

func TestProgress_NoLinksNoTargetIsZero(t *testing.T) {
	d := progressFixture(t)
	assert.Equal(t, Progress{}, build(t, d, 2).Progress)
}

func TestProgress_UnownedCommentLeafStillCounts(t *testing.T) {
	d := progressFixture(t)
	stamp(t, d, 2, 21) // a different leaf is owned; 22 was only commented on (link, no stamp)
	assert.Equal(t, Progress{Done: 1, Total: 3}, build(t, d, 1).Progress)
}

func TestProgress_OwnedDismissedLeafNeverCounts(t *testing.T) {
	d := progressFixture(t)
	stamp(t, d, 1, 13)
	assert.Equal(t, Progress{Done: 2, Total: 4}, build(t, d, 1).Progress)
}

func runSQL(t *testing.T, d *db.DB, q string, args ...any) {
	t.Helper()
	_, err := d.Exec(q, args...)
	require.NoError(t, err)
}

func summaryOf(t *testing.T, d *db.DB, sessionID int64) Summary {
	t.Helper()
	all, err := Summaries(context.Background(), d, 1)
	require.NoError(t, err)
	for _, s := range all {
		if s.SessionID == sessionID {
			return s
		}
	}
	t.Fatalf("no summary for session %d", sessionID)
	return Summary{}
}

// PROJ-14 (final review, F1): binding writes one link row, and its binding
// stamp takes the bound subtree's leaves from an unbound session.
func TestProj14_BindingStampTakesLeaves(t *testing.T) {
	d := progressFixture(t)
	require.NoError(t, d.SetSessionTarget(2, sql.NullInt64{Int64: 10, Valid: true}))
	var links int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM terminal_session_targets WHERE session_id = 2`).Scan(&links))
	assert.Equal(t, 1, links, "the bound group only, no row per leaf")
	assert.Equal(t, Progress{Done: 1, Total: 2}, build(t, d, 1).Progress, "A's leaves are S2's")
	s1 := summaryOf(t, d, 1)
	assert.Equal(t, []int{1, 2}, []int{s1.Done, s1.Total}, "the row line agrees")
}

// PROJ-14 (final review, F1): a tie between a link stamp and a binding stamp
// goes to the higher session id, whichever source it comes from.
func TestProj14_OwnerTieAcrossSourcesGoesToHigherID(t *testing.T) {
	d := progressFixture(t)
	runSQL(t, d, `INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path, agent_session_id)
		VALUES (3, 1, 'claude', 'S3', '/tmp/acme', 'u3')`)
	const at = "2026-10-05T10:00:00Z"
	runSQL(t, d, `UPDATE terminal_sessions SET target_id = 10, target_bound_at = ? WHERE id = 2`, at)
	runSQL(t, d, `INSERT INTO terminal_session_targets (session_id, target_id, first_at, last_at, status_at)
		VALUES (3, 12, ?, ?, ?), (1, 11, ?, ?, ?)`, at, at, at, at, at, at)
	b, err := loadBoard(context.Background(), d, 1)
	require.NoError(t, err)
	owners, err := loadOwners(context.Background(), d, b, 1)
	require.NoError(t, err)
	assert.EqualValues(t, 3, owners[12], "link stamp of S3 beats S2's binding at the same second")
	assert.EqualValues(t, 2, owners[11], "S2's binding beats S1's link at the same second")
}

// PROJ-14 (final review, F2, ask #880): the launch target is a binding at
// created_at, so it takes leaves stamped earlier and loses to later stamps.
func TestProj14_LaunchTargetIsABindingAtCreatedAt(t *testing.T) {
	for _, tc := range []struct {
		name      string
		createdAt string
		want      Progress
	}{
		{"launched after the stamps", "2026-10-02T10:00:00Z", Progress{Done: 1, Total: 2}},
		{"launched before the stamps", "2026-09-30T10:00:00Z", Progress{Done: 2, Total: 4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := progressFixture(t)
			runSQL(t, d, `UPDATE terminal_session_targets SET status_at = '2026-10-01T10:00:00Z' WHERE session_id = 1`)
			runSQL(t, d, `INSERT INTO terminal_session_targets (session_id, target_id, first_at, last_at, status_at)
				SELECT 1, id, '2026-10-01T10:00:00Z', '2026-10-01T10:00:00Z', '2026-10-01T10:00:00Z'
				FROM targets WHERE parent_id IN (10, 20)`)
			runSQL(t, d, `UPDATE terminal_sessions SET target_id = 10, created_at = ? WHERE id = 2`, tc.createdAt)
			assert.Equal(t, tc.want, build(t, d, 1).Progress)
		})
	}
}

// PROJ-14 (final review, F4): a dismissed bound target falls back to rule 2
// and gives its session no binding stamp.
func TestProj14_DismissedBoundTargetFallsBackToRule2(t *testing.T) {
	d := progressFixture(t)
	runSQL(t, d, `UPDATE terminal_sessions SET target_id = 10 WHERE id IN (1, 2)`)
	runSQL(t, d, `UPDATE targets SET status = 'dismissed' WHERE id = 10`)
	assert.Equal(t, Progress{Done: 2, Total: 4}, build(t, d, 1).Progress, "rule 2: A's and B's leaves, none taken by S2")
}

func TestProj14_BoundLeafCountsItself(t *testing.T) {
	d := progressFixture(t)
	runSQL(t, d, `UPDATE terminal_sessions SET target_id = 22 WHERE id = 1`)
	assert.Equal(t, Progress{Done: 0, Total: 1}, build(t, d, 1).Progress)
}

// TestProj14_ParentReportExcludesSubSessionWork (spec §8 PROJ-14, §6.10):
// the merged share is read in the session's own folder. A sub-session in
// the hub merged wt/b and wt/c there; the parent, in the home folder, does
// not count them — only the verdicts of its own folder's repository (wt/g).
func TestProj14_ParentReportExcludesSubSessionWork(t *testing.T) {
	d := mergedFixture(t)
	runSQL(t, d, `INSERT INTO workbench_folders (id, workbench_id, folder_path, position, added_by, name)
			VALUES (2, 1, '/tmp/hub', 1, 'owner', 'hub');
		INSERT INTO terminal_sessions (id, project_id, kind, title, target_id, folder_path, agent_session_id,
			workbench_folder_id, parent_session_id) VALUES (2, 1, 'claude', 'Hub', 110, '/tmp/hub', 'u2', 2, 1);
		UPDATE workbench_pr_states SET workbench_folder_id = 2
			WHERE ref IN ('into:feature/x:wt/b', 'into:feature/x:wt/c');
		UPDATE targets SET workbench_folder_id = 2 WHERE id BETWEEN 110 AND 116`)

	parent := build(t, d, 1)
	assert.Equal(t, Progress{Done: 1, Total: 8, Merged: 1}, parent.Progress, "121 only: the hub's verdicts are the sub-session's")
	s := summaryOf(t, d, 1)
	assert.Equal(t, []int{1, 8, 1}, []int{s.Done, s.Total, s.Merged}, "the row line agrees")

	child := build(t, d, 2)
	assert.Equal(t, Progress{Done: 1, Total: 6, Merged: 2}, child.Progress, "112 and 113, merged in the hub")
	s = summaryOf(t, d, 2)
	assert.Equal(t, []int{1, 6, 2}, []int{s.Done, s.Total, s.Merged})
}

// TestProj14_OtherFoldersTargetsAreNotLookedUpHere (spec §6.10): a target
// of another folder (a hub target with PR #12 on wt/c) is never looked up
// in this session's folder cache — not refreshed, not listed, and its
// same-named branch's verdict here does not count it merged.
func TestProj14_OtherFoldersTargetsAreNotLookedUpHere(t *testing.T) {
	d := mergedFixture(t)
	runSQL(t, d, `INSERT INTO workbench_folders (id, workbench_id, folder_path, position, added_by, name)
			VALUES (2, 1, '/tmp/hub', 1, 'owner', 'hub');
		UPDATE targets SET workbench_folder_id = 2, pr = '12' WHERE id = 113;
		INSERT INTO workbench_pr_states (project_id, workbench_folder_id, ref, state, checked_at)
			VALUES (1, 1, 'pr:12', 'merged', '2026-10-02T12:00:00Z')`)

	r := build(t, d, 1)
	assert.Equal(t, Progress{Done: 1, Total: 8, Merged: 2}, r.Progress, "112 and 121; 113's wt/c is the hub's")
	for _, pr := range r.PRs {
		assert.NotEqual(t, "pr:12", pr.Ref, "the hub's PR is not read from home's cache")
		assert.NotEqual(t, "branch:wt/c", pr.Ref)
	}
	refs, err := SessionRefs(context.Background(), d, 1, 1)
	require.NoError(t, err)
	assert.NotContains(t, refs, "pr:12")
	assert.NotContains(t, refs, "branch:wt/c")
	assert.NotContains(t, refs, "into:feature/x:wt/c", "home's refresh never checks the hub's branch")
	assert.Equal(t, 2, summaryOf(t, d, 1).Merged, "the row line agrees")
}
