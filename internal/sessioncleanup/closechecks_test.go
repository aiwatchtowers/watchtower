package sessioncleanup

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"watchtower/internal/db"
	"watchtower/internal/watchmanact"
)

// TestCloseChecks: the leaf's merge is asked first, and only what the close
// would lose is a CloseRefusal: a merge not made yet is no kept session to
// tell the owner about.
func TestCloseChecks(t *testing.T) {
	f := newFixture(t)
	root := f.pushedWork("wt", "feat/x")
	f.record(root, "feat/x")
	head := gitIn(t, root, "rev-parse", "HEAD")

	d := db.OpenTestDB(t)
	exec := func(q string, args ...any) int64 {
		t.Helper()
		res, err := d.Exec(q, args...)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	wb := exec(`INSERT INTO projects (name, folder_path) VALUES ('acme', ?)`, f.repo)
	leaf := db.SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "leaf")
	session := exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, target_id) VALUES (?, 'claude', 's', ?, ?)`, wb, f.repo, leaf)
	exec(`UPDATE terminal_sessions SET id = ? WHERE id = ?`, testSession, session)
	f.store.activity = []SessionActivity{{ID: testSession, WorkbenchID: testWorkbench, Title: "own", AgentCwd: root}}

	deps, ctx := f.deps(), context.Background()
	check := func() (string, bool) {
		err := CloseChecks(ctx, d, deps,
			Request{SessionID: testSession, WorkbenchID: testWorkbench, LiveSessions: []int64{testSession}})
		if err == nil {
			return "", false
		}
		var kept *watchmanact.CloseRefusal
		return err.Error(), errors.As(err, &kept)
	}
	if why, kept := check(); kept || !strings.Contains(why, "not done") {
		t.Fatalf("open leaf: %q, kept %v", why, kept)
	}
	exec(`UPDATE targets SET status = 'done' WHERE id = ?`, leaf)
	if why, kept := check(); kept || !strings.Contains(why, "not merged") {
		t.Fatalf("no merge: %q, kept %v", why, kept)
	}
	exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, question,
		state, outcome, approved_head, created_at, decided_at)
		VALUES (?, ?, ?, 'merge', 'round', 1, 'feat/x', 'done', 'merged', ?, '2026-12-01T10:00:00Z', '2026-12-01T11:00:00Z')`,
		wb, testSession, leaf, head)
	if why, _ := check(); why != "" {
		t.Fatalf("merged and clean: %q", why)
	}
	writeFile(t, filepath.Join(root, "draft.txt"), "wip")
	if why, kept := check(); !kept || !strings.Contains(why, "uncommitted changes") {
		t.Fatalf("unsaved work: %q, kept %v", why, kept)
	}
	// The daemon stops while git reads: what could not be checked is a read
	// cut short, not work the close would lose.
	if err := os.Remove(filepath.Join(root, "draft.txt")); err != nil {
		t.Fatal(err)
	}
	stopping, stop := context.WithCancel(ctx)
	defer stop()
	ctx, deps.Git = stopping, &hookGit{after: func(args []string) {
		if slices.Contains(args, "status") {
			stop()
		}
	}}
	if why, kept := check(); kept || why == "" {
		t.Fatalf("cut by the shutdown: %q, kept %v", why, kept)
	}
}
