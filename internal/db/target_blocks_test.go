package db

import (
	"context"
	"database/sql"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The step that unblocks a board task (#1397): its writer, the circle of
// waits, and the one rule for "this task is held".

func setBlock(t *testing.T, d *DB, id int64, b *TargetBlock) {
	t.Helper()
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return d.SetTargetBlockTx(tx, id, b) }))
}

func ownerStep() *TargetBlock {
	at := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	return &TargetBlock{Who: "owner", Step: "Sign in to the test account", Why: "The page needs a login", At: &at}
}

func TestSetTargetBlock_WithoutAStatusChange(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	id := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "importer")
	setTargetStatusRaw(t, d, id, "in_progress")
	before := len(statusHistory(t, d, id))
	at := time.Date(2026, 12, 25, 10, 0, 0, 0, time.FixedZone("", 3600))
	until, asked, needs := at.Add(time.Hour), at.Add(2*time.Hour), at.Add(3*time.Hour)

	setBlock(t, d, id, &TargetBlock{Who: "task", On: 7, Step: "Merge the parser", Why: "The importer reads it",
		Until: &until, At: &at, AskedAt: &asked, NeedsOwnerAt: &needs})
	var got [8]string
	require.NoError(t, d.QueryRow(`SELECT blocked_who, blocked_on, blocked_step, blocked_why, blocked_until, blocked_at, blocked_asked_at, needs_owner_at
		FROM targets WHERE id = ?`, id).Scan(&got[0], &got[1], &got[2], &got[3], &got[4], &got[5], &got[6], &got[7]))
	assert.Equal(t, [8]string{"task", "7", "Merge the parser", "The importer reads it", "2026-12-25T10:00:00Z",
		"2026-12-25T09:00:00Z", "2026-12-25T11:00:00Z", "2026-12-25T12:00:00Z"}, got)

	// A new step replaces the old one whole.
	storeBlock(t, d, id)
	setBlock(t, d, id, ownerStep())
	assert.Equal(t, []string{"blocked_who", "blocked_step", "blocked_why", "blocked_at"}, setBlockColumns(t, d.DB, id))

	storeBlock(t, d, id)
	setBlock(t, d, id, nil)
	assert.Empty(t, setBlockColumns(t, d.DB, id))
	assert.Equal(t, "in_progress", targetStatus(t, d, id))
	assert.Len(t, statusHistory(t, d, id), before, "no status change is recorded")

	err := d.WithTx(func(tx *sql.Tx) error { return d.SetTargetBlockTx(tx, id+100, nil) })
	assert.Error(t, err, "a target that is gone")
}

func TestTargetBlockCircle(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	ids := make([]int64, 5)
	for i := range ids {
		ids[i] = SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "task")
		setTargetStatusRaw(t, d, ids[i], "in_progress")
	}
	waits := func(from, on int64) { setBlock(t, d, from, &TargetBlock{Who: "task", On: on, Step: "s", Why: "w"}) }
	circle := func(target, on int64) bool {
		var got bool
		require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
			got, err = d.TargetBlockCircleTx(tx, target, on)
			return err
		}))
		return got
	}
	a, b, c, x, y := ids[0], ids[1], ids[2], ids[3], ids[4]
	assert.True(t, circle(a, a), "a wait for itself")
	assert.False(t, circle(a, b))
	waits(b, c)
	assert.False(t, circle(a, b))
	waits(c, a)
	assert.True(t, circle(a, b), "b waits for c, c waits for a")

	setTargetStatusRaw(t, d, c, "done")
	assert.False(t, circle(a, b), "a finished task waits for nothing")
	_, err := d.Exec(`UPDATE targets SET blocked_who = 'task', blocked_on = ?, blocked_step = 's' WHERE id = ?`, a, c)
	require.NoError(t, err)
	assert.False(t, circle(a, b), "a step left on a finished task counts for nothing")

	setBlock(t, d, b, &TargetBlock{Who: "owner", On: a, Step: "s", Why: "w"})
	assert.False(t, circle(a, b), "only a wait for a task leads on")

	waits(x, y)
	waits(y, x)
	assert.False(t, circle(a, x), "a loop the task is not in ends the walk")
}

// A parent finishes only when its sub-targets do, so waiting for one's own
// ancestor is a circle too.
func TestTargetBlockCircle_Ancestors(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	top := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "top")
	group := SeedTestWorkbenchTarget(t, d, wb, nullID(top), "group")
	leaf := SeedTestWorkbenchTarget(t, d, wb, nullID(group), "leaf")
	sibling := SeedTestWorkbenchTarget(t, d, wb, nullID(group), "sibling")
	other := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "other")
	circle := func(on int64) (got bool) {
		require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
			got, err = d.TargetBlockCircleTx(tx, leaf, on)
			return err
		}))
		return got
	}
	assert.True(t, circle(group), "its parent")
	assert.True(t, circle(top), "the parent's parent")
	assert.False(t, circle(sibling))
	assert.False(t, circle(other))
	setBlock(t, d, other, &TargetBlock{Who: "task", On: top, Step: "s", Why: "w"})
	assert.True(t, circle(other), "through a task that waits for an ancestor")

	// The awaited task finishes only when its own sub-targets do.
	part := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "part")
	inner := SeedTestWorkbenchTarget(t, d, wb, nullID(part), "inner")
	deep := SeedTestWorkbenchTarget(t, d, wb, nullID(inner), "deep")
	assert.False(t, circle(part))
	setBlock(t, d, deep, &TargetBlock{Who: "task", On: leaf, Step: "s", Why: "w"})
	assert.True(t, circle(part), "a task under it waits for the leaf")
	for _, status := range []string{"done", "dismissed"} {
		setTargetStatusRaw(t, d, deep, status)
		assert.False(t, circle(part), "%s: it holds nothing any more", status)
	}
}

// A target with sub-targets takes its state from them: a step it still
// carries from before counts again only when they are gone.
func TestTargetHeld_AStepCountsOnLeavesOnly(t *testing.T) {
	// A held todo task keeps its step when the first sub-target comes: its
	// status, now derived from a todo sub-target, does not change.
	d, wb, root, held, _ := heldPair(t, "todo")
	_, err := d.Exec(`INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by) VALUES (?, 'Ship it', '2026-12-10T09:00:00Z', 'owner_ui')`, root)
	require.NoError(t, err)
	check := func(want bool, why string) {
		t.Helper()
		tg, err := d.GetTargetByID(int(held))
		require.NoError(t, err)
		assert.Equal(t, want, tg.Held, why)
		goals, err := d.WatchmanGoalBoard(context.Background(), wb)
		require.NoError(t, err)
		require.Len(t, goals, 1)
		assert.Equal(t, want, goals[0].Blocked, "the goal: "+why)
	}
	check(true, "a leaf")
	child := SeedTestWorkbenchTarget(t, d, wb, nullID(held), "first sub-target")
	require.NotEmpty(t, setBlockColumns(t, d.DB, held), "the step is still stored")
	check(false, "it got a sub-target")
	setBlock(t, d, child, ownerStep())
	goals, err := d.WatchmanGoalBoard(context.Background(), wb)
	require.NoError(t, err)
	assert.True(t, goals[0].Blocked, "the sub-target's own step counts")
	setTargetStatusRaw(t, d, child, "dismissed")
	setTargetStatusRaw(t, d, held, "todo") // the derived status was dismissed
	setBlock(t, d, held, ownerStep())
	check(true, "a dismissed sub-target does not make a parent")
	setTargetStatusRaw(t, d, child, "in_progress")
	setTargetStatusRaw(t, d, held, "blocked")
	check(true, "the status itself counts on a parent too")
}

func TestTargetBlockTx(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	id := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "importer")
	read := func() (b *TargetBlock) {
		require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
			b, err = TargetBlockTx(tx, id)
			return err
		}))
		return b
	}
	assert.Nil(t, read(), "no step")
	at := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	until, asked, needs := at.Add(time.Hour), at.Add(2*time.Hour), at.Add(3*time.Hour)
	want := &TargetBlock{Who: "task", On: 7, Step: "Merge the parser", Why: "The importer reads it", Until: &until, At: &at, AskedAt: &asked, NeedsOwnerAt: &needs}
	setBlock(t, d, id, want)
	assert.Equal(t, want, read())
	setBlock(t, d, id, ownerStep())
	assert.Equal(t, ownerStep(), read())
}

func TestTargetHeld(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	for _, c := range []struct {
		status string
		step   bool
		want   bool
	}{
		{"blocked", false, true}, {"blocked", true, true}, {"in_progress", true, true}, {"todo", true, true}, {"in_review", true, true},
		{"in_progress", false, false}, {"done", true, false}, {"dismissed", true, false}, {"done", false, false},
	} {
		id := SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "task")
		setTargetStatusRaw(t, d, id, c.status)
		if c.step {
			setBlock(t, d, id, ownerStep())
		}
		tg, err := d.GetTargetByID(int(id))
		require.NoError(t, err)
		assert.Equal(t, c.want, tg.Held, "%s, step %v", c.status, c.step)
		var aliased bool
		require.NoError(t, d.QueryRow(`SELECT `+TargetHeldSQL("t")+` FROM targets t WHERE t.id = ?`, id).Scan(&aliased))
		assert.Equal(t, c.want, aliased, "%s, step %v, aliased", c.status, c.step)
	}
	assert.False(t, Target{Status: "blocked"}.Held, "Held is only ever read")
}

// heldPair is a board with `blocked` turned off, a group and two tasks under
// it in status, the first held by a step.
func heldPair(t *testing.T, status string) (d *DB, wb, root, held, neighbour int64) {
	t.Helper()
	d = openTestDB(t)
	wb = newTestWorkbench(t, d)
	_, err := d.ReplaceBoardColumns(wb, BoardColumns{Hidden: []string{"blocked"}})
	require.NoError(t, err)
	root = SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "group")
	held = SeedTestWorkbenchTarget(t, d, wb, nullID(root), "held")
	neighbour = SeedTestWorkbenchTarget(t, d, wb, nullID(root), "neighbour")
	for _, id := range []int64{held, neighbour} {
		setTargetStatusRaw(t, d, id, status)
	}
	setBlock(t, d, held, ownerStep())
	return d, wb, root, held, neighbour
}

func targetIDs(ts []Target) []int64 {
	var ids []int64
	for _, tg := range ts {
		ids = append(ids, int64(tg.ID))
	}
	return ids
}

// TestHeldTask_EveryReader is the readers in this package; the ones that act
// on them are in internal/watchmanact (same name).
func TestHeldTask_EveryReader(t *testing.T) {
	ctx := context.Background()
	t.Run("the guarded close leaves it open", func(t *testing.T) {
		d, _, _, held, neighbour := heldPair(t, "in_progress")
		for id, want := range map[int64]bool{held: false, neighbour: true} {
			require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
				ok, err := CloseTargetIfTx(tx, id, "in_progress", 0, "done", "")
				assert.Equal(t, want, ok)
				return err
			}))
		}
		assert.Equal(t, "in_progress", targetStatus(t, d, held))
		assert.NotEmpty(t, setBlockColumns(t, d.DB, held), "its step stays")
		assert.Equal(t, "done", targetStatus(t, d, neighbour))
	})
	t.Run("the relevance close leaves it open", func(t *testing.T) {
		d, wb, root, held, neighbour := heldPair(t, "in_progress")
		require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: root, ArmedAt: time.Now(), ArmedBy: "cli"}))
		for id, want := range map[int64]bool{held: false, neighbour: true} {
			ok, err := d.CloseWatchmanLeafForRelevance(ctx, relevanceClose(wb, id, "in_progress", lastHistoryID(t, d, id)))
			require.NoError(t, err)
			assert.Equal(t, want, ok)
		}
		it, err := d.WatchmanItemByRef("target", held, "relevance")
		require.NoError(t, err)
		assert.Nil(t, it, "nothing is journalled")
	})
	t.Run("the session's leaves keep it", func(t *testing.T) {
		d, wb, root, held, neighbour := heldPair(t, "in_progress")
		_, err := d.Exec(`UPDATE targets SET branch = 'wt/x' WHERE id IN (?, ?)`, held, neighbour)
		require.NoError(t, err)
		sess := newTestSession(t, d, wb)
		_, err = d.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, root, sess)
		require.NoError(t, err)
		got, err := d.WatchmanSessionLeaves(ctx, sess, "wt/x")
		require.NoError(t, err)
		assert.Equal(t, []int64{held, neighbour}, targetIDs(got))
		_, gate, err := d.WatchmanSessionGate(ctx, sess, "wt/x", time.Now())
		require.NoError(t, err)
		assert.Len(t, gate, 2, "the merge gate judges both")
	})
	t.Run("it is not started", func(t *testing.T) {
		d, _, root, _, neighbour := heldPair(t, "todo")
		got, err := d.WatchmanOpenLeaves(root)
		require.NoError(t, err)
		assert.Equal(t, []int64{neighbour}, targetIDs(got))
	})
	t.Run("it makes the goal stuck", func(t *testing.T) {
		d, wb, root, held, _ := heldPair(t, "in_progress")
		_, err := d.Exec(`INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by) VALUES (?, 'Ship it', '2026-12-10T09:00:00Z', 'owner_ui')`, root)
		require.NoError(t, err)
		stuck := func() bool {
			goals, err := d.WatchmanGoalBoard(ctx, wb)
			require.NoError(t, err)
			require.Len(t, goals, 1)
			return goals[0].Blocked
		}
		assert.True(t, stuck())
		setBlock(t, d, held, nil)
		assert.False(t, stuck(), "tasks without a step do not")
	})
	t.Run("it delays the judge at idle", func(t *testing.T) {
		d, _, root, held, neighbour := heldPair(t, "in_review")
		plantGoal(t, d, root)
		_, err := d.Exec(`UPDATE watchman_goals SET judge_due_at = NULL`)
		require.NoError(t, err)
		require.NoError(t, d.MarkWatchmanGoalsDueAtIdle(ctx, neighbour, judgeT0, judgeT0))
		assert.False(t, goalDue(t, d, root), "a task in review that is held waits as a blocked one does")
		setBlock(t, d, held, nil)
		require.NoError(t, d.MarkWatchmanGoalsDueAtIdle(ctx, neighbour, judgeT0, judgeT0))
		assert.True(t, goalDue(t, d, root))
	})
	t.Run("it stays an open ticket", func(t *testing.T) {
		d, wb, root, held, neighbour := heldPair(t, "in_progress")
		got, err := d.OpenTicketLeaves(wb, root)
		require.NoError(t, err)
		require.Len(t, got, 2)
		assert.Equal(t, []int64{held, neighbour}, []int64{got[0].ID, got[1].ID})
	})
}

// workStatusReaders are the places in Watchman's code that compare a target's
// status with in_progress, in_review or blocked, each with what it does about
// a held task. A new one is a decision: does a held task count there?
var workStatusReaders = map[string]string{
	"internal/db/watchman_autofinish.go watchmanSessionLeavesTx":  "unfiltered: the merge gate needs the held ones too",
	"internal/db/watchman_judge.go judgeWorthy":                   "a move out of review, not a state",
	"internal/db/watchman_judge.go MarkWatchmanGoalsDueAtIdle":    "reads TargetHeldSQL",
	"internal/db/watchman_judge.go CatchUpWatchmanGoalsDue":       "a move out of review, not a state",
	"internal/db/watchman_autofinish.go WatchmanLeafStarts":       "a move to in_progress; checkStart reads Held",
	"internal/db/watchman_relevance.go watchmanCoveredStartWhere": "a move to in_progress; checkStart reads Held",
	"internal/db/watchman_lines.go SettleBlockTx":                 "reads TargetHeldSQL; the status only says whether it goes back",
	"internal/db/watchman_lines.go NoteStepGoneTx":                "a blocked target is told by its history",
	"internal/db/watchman_lines.go GuardStopOvertakenTx":          "moves of the past, not a state",
	"internal/watchmanact/merge.go mergeCloses":                   "reads Held",
	"internal/watchmanact/relevance.go checkStart":                "reads Held",
	"internal/watchmanact/goal_reached.go readPlan":               "reads Held",
	"internal/watchmanact/goal_reached.go reach":                  "reads Held",
	"internal/watchmangoal/progress.go history":                   "moves of the past, not a state",
	"internal/watchmanblock/read.go history":                      "since when the status holds it; tasks reads TargetHeldSQL",
}

var (
	workStatus = `(?:in_progress|in_review|blocked)`
	// An SQL literal compared with = or != / <> / IS, or inside an IN list.
	sqlWorkStatus = regexp.MustCompile(`(?i)(?:=|<>|\bIS(?:\s+NOT)?)\s*'` + workStatus + `'|\bIN\s*\([^()]*'` + workStatus + `'`)
	goWorkStatus  = regexp.MustCompile(`^"` + workStatus + `"$`)
)

// TestHeldTask_NoOtherReader finds every such comparison in the sources, in
// Go (==, !=, a switch case) and in SQL literals.
func TestHeldTask_NoOtherReader(t *testing.T) {
	found := map[string]bool{}
	for _, pattern := range []string{"watchman*.go", "../watchmanact/*.go", "../watchmangoal/*.go", "../watchmanblock/*.go"} {
		files, err := filepath.Glob(pattern)
		require.NoError(t, err)
		require.NotEmpty(t, files, pattern)
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			for _, name := range workStatusComparisons(t, f) {
				found["internal/"+strings.TrimPrefix(filepath.ToSlash(filepath.Join("db", f)), "/")+" "+name] = true
			}
		}
	}
	var known, got []string
	for k := range workStatusReaders {
		known = append(known, k)
	}
	for k := range found {
		got = append(got, k)
	}
	slices.Sort(known)
	slices.Sort(got)
	assert.Equal(t, known, got, "a place that compares a task's status was added or removed: decide what it does with a held task (TargetHeldSQL, Target.Held), then list it in workStatusReaders")
}

// workStatusComparisons names the top-level declarations of file that compare
// something with a work status.
func workStatusComparisons(t *testing.T, file string) []string {
	t.Helper()
	src, err := os.ReadFile(file)
	require.NoError(t, err)
	parsed, err := parser.ParseFile(token.NewFileSet(), file, src, 0)
	require.NoError(t, err)
	isStatus := func(e ast.Expr) bool {
		lit, ok := e.(*ast.BasicLit)
		return ok && lit.Kind == token.STRING && goWorkStatus.MatchString(lit.Value)
	}
	compares := func(n ast.Node) bool {
		hit := false
		ast.Inspect(n, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.BinaryExpr:
				hit = hit || (x.Op == token.EQL || x.Op == token.NEQ) && (isStatus(x.X) || isStatus(x.Y))
			case *ast.CaseClause:
				hit = hit || slices.ContainsFunc(x.List, isStatus)
			case *ast.BasicLit:
				hit = hit || x.Kind == token.STRING && sqlWorkStatus.MatchString(x.Value)
			}
			return !hit
		})
		return hit
	}
	var names []string
	for _, decl := range parsed.Decls {
		switch x := decl.(type) {
		case *ast.FuncDecl:
			if compares(x) {
				names = append(names, x.Name.Name)
			}
		case *ast.GenDecl:
			for _, spec := range x.Specs {
				if v, ok := spec.(*ast.ValueSpec); ok && compares(v) {
					names = append(names, v.Names[0].Name)
				}
			}
		}
	}
	return names
}
