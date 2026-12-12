package slices_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"watchtower/internal/db"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/slices/sources"
)

// TestOrchestratorSlices_ChangeWatchRepublishes: the three orchestrator
// kinds are database kinds of the change watch, and a Mac write by another
// connection (a turn's message in the orchestrator chat) moves
// data_version, so the next poll sees it and the rebuilt chat record
// carries it.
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
	res, err = d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at) VALUES ('', ?, ?, 1, 1)`,
		db.OrchestratorContextType, strconv.FormatInt(wb, 10))
	if err != nil {
		t.Fatal(err)
	}
	conv, _ := res.LastInsertId()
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
	for _, k := range []hubslices.Kind{hubslices.KindOrchestratorFeed, hubslices.KindOrchestratorChat, hubslices.KindOrchestratorSetup} {
		if !slices.Contains(watch.Kinds(), k) {
			t.Fatalf("%s is not a database kind: %v", k, watch.Kinds())
		}
	}
	src := sources.OrchestratorChat(d, sources.OrchestratorOptions{Grant: func() (bool, error) { return true, nil }, Now: clock})
	ctx := context.Background()
	if _, err := watch.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, 'user', 'Move billing', ?, 'mac-1')`,
		conv, float64(now.Add(-time.Minute).Unix())); err != nil {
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
			Message *struct{ Text string } `json:"message"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(items[0].Payload, &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Entries) != 1 || p.Entries[0].Message == nil || p.Entries[0].Message.Text != "Move billing" {
		t.Fatalf("the rebuilt record: %s", items[0].Payload)
	}
}
