package cmd

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"watchtower/internal/db"
)

// TestWatchmanTwinSettlesDeliveriesAtStart (P29): the twin's Answerer, once
// built, settles the journal before the first pass. A held answer and a held
// round that the agent read while the daemon was down become submitted; an
// answer still in the twin's ledger stays held.
func TestWatchmanTwinSettlesDeliveriesAtStart(t *testing.T) {
	database := db.OpenTestDB(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) int64 {
		t.Helper()
		res, err := database.Exec(q, args...)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	session := exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id)
		VALUES (?, 'claude', 'Ship it', '/tmp/acme', '00000000-0000-4000-8000-000000000001')`, wb)
	ask := func(status string) int64 {
		return exec(`INSERT INTO owner_asks (project_id, session_id, kind, title, payload, status, answer, answered_at)
			VALUES (?, ?, 'question', 'Which way?', '{}', ?, '{"note":"ok"}', '2026-11-01T10:00:00Z')`, wb, session, status)
	}
	item := func(kind, refKind string, refID int64, outcome string, round any) int64 {
		return exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, delivery, round_id, created_at)
			VALUES (?, ?, ?, ?, ?, 'done', ?, 'held', ?, '2026-11-01T10:00:00.000Z')`, wb, session, kind, refKind, refID, outcome, round)
	}
	pending, read := ask("answered"), ask("delivered")
	round := exec(`INSERT INTO review_rounds (project_id, session_id, folder_root, base_sha, tree_sha, status)
		VALUES (?, ?, '/tmp/acme', 'b', 't', 'delivered')`, wb, session)
	pendingItem := item("ask", "ask", pending, "answered", nil)
	readItem := item("ask", "ask", read, "answered", nil)
	roundItem := item("review_code", "session", session, "approved", round)

	dir := t.TempDir()
	ledger := `[{"ask":` + strconv.FormatInt(pending, 10) + `,"session":` + strconv.FormatInt(session, 10) + `,"run":1,"pinned":false}]`
	if err := os.WriteFile(filepath.Join(dir, watchmanHeldKey+".json"), []byte(ledger), 0o600); err != nil {
		t.Fatal(err)
	}

	a := watchmanAnswerer(database, nil, dir)

	for id, want := range map[int64]string{pendingItem: "held", readItem: "submitted", roundItem: "submitted"} {
		var got string
		if err := database.QueryRow(`SELECT delivery FROM watchman_items WHERE id = ?`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("item %d: delivery = %q, want %q", id, got, want)
		}
	}
	if got := a.HeldAsks(); !slices.Equal(got, []int64{pending}) {
		t.Fatalf("HeldAsks = %v, want [%d]", got, pending)
	}
}
