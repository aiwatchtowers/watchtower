package slices_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"watchtower/internal/db"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/slices/sources"
)

// TestOrchestratorSlices_ChangeWatchRepublishes: the orchestrator kinds are
// database kinds of the change watch, and a Mac write by another connection
// (a decision in the Watchman's log) moves data_version, so the next poll
// sees it and the rebuilt feed record carries it.
func TestOrchestratorSlices_ChangeWatchRepublishes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watchtower.db")
	d, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	res, err := d.Exec(`INSERT INTO projects (name, folder_path) VALUES ('acme-web', '/tmp/acme-web')`)
	if err != nil {
		t.Fatal(err)
	}
	wb, _ := res.LastInsertId()
	db.SeedTestHomeFolders(t, d)
	res, err = d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, last_active_at)
		VALUES (?, 'shell', 'Session', '/tmp/acme-web', '2026-12-10T12:00:00Z')`, wb)
	if err != nil {
		t.Fatal(err)
	}
	session, _ := res.LastInsertId()
	r, err := db.OpenExisting(path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	conn, err := r.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	now := time.Unix(1_800_000_000, 0)
	clock := func() time.Time { return now }
	watch := hubslices.NewChangeWatch(conn, sources.ChangeTables, clock, clock)
	for _, k := range []hubslices.Kind{hubslices.KindOrchestratorFeed, hubslices.KindOrchestratorSetup} {
		if !slices.Contains(watch.Kinds(), k) {
			t.Fatalf("%s is not a database kind: %v", k, watch.Kinds())
		}
	}
	src := sources.OrchestratorFeed(d, sources.OrchestratorOptions{Now: clock})
	ctx := context.Background()
	if _, err := watch.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	at := now.Add(-time.Minute).UTC().Format(time.RFC3339)
	res, err = d.Exec(`INSERT INTO owner_asks (project_id, session_id, kind, title, status, answer, answered_at)
		VALUES (?, ?, 'question', 'q', 'answered', '{}', '')`, wb, session)
	if err != nil {
		t.Fatal(err)
	}
	ask, _ := res.LastInsertId()
	if _, err := d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome,
		question, choice, created_at, decided_at) VALUES (?, ?, 'ask', 'ask', ?, 'done', 'answered', 'Use EUR?', 'yes', ?, ?)`,
		wb, session, ask, at, at); err != nil {
		t.Fatal(err)
	}
	if changed, err := watch.PollOnce(ctx); err != nil || !changed {
		t.Fatalf("the Mac write: changed %v, %v", changed, err)
	}
	items, err := src.Items(ctx)
	if err != nil || len(items) != 1 {
		t.Fatalf("%d items, %v", len(items), err)
	}
	var p struct {
		Entries []struct {
			Watchman *struct {
				Items []struct{ Question string } `json:"items"`
			} `json:"watchman"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(items[0].Payload, &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Entries) != 1 || p.Entries[0].Watchman == nil || len(p.Entries[0].Watchman.Items) != 1 ||
		p.Entries[0].Watchman.Items[0].Question != "Use EUR?" {
		t.Fatalf("the rebuilt record: %s", items[0].Payload)
	}
}
