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

// TestTuneFeed_MacTurnAndDecisionRepublish: a Mac turn's rows and a
// decision on the Mac, written by another connection, move data_version;
// the watch marks tune_feed dirty (it rides on agent_actions, with no
// chat_* table watched) and the watched sheet's record is rebuilt with them.
func TestTuneFeed_MacTurnAndDecisionRepublish(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watchtower.db")
	d, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', 'inbox_tuning', '7', 1, 1)`)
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
	watch := hubslices.NewChangeWatch(conn, sources.ChangeTables, func() time.Time { return now }, func() time.Time { return now })
	w := sources.NewChatWatches()
	w.Watch(conv, sources.ChatPurposeOpen, now.Add(sources.ChatOpenWatch))
	locks := t.TempDir()
	src := sources.TuneFeed(d, sources.TuneFeedOptions{
		Watches: w, Grant: func() (bool, error) { return true, nil }, Available: func() bool { return true },
		LockPath: func(c int64) (string, error) { return filepath.Join(locks, strconv.FormatInt(c, 10)+".lock"), nil },
		Now:      func() time.Time { return now },
	})
	record := func() sources.TuneFeedPayload {
		t.Helper()
		items, err := src.Items(context.Background())
		if err != nil || len(items) != 1 {
			t.Fatalf("%d items, %v", len(items), err)
		}
		var p sources.TuneFeedPayload
		if err := json.Unmarshal(items[0].Payload, &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ctx := context.Background()
	if _, err := watch.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(watch.Kinds(), hubslices.KindTuneFeed) {
		t.Fatalf("database kinds %v", watch.Kinds())
	}
	// A Mac turn: its child's rows and a proposal.
	if _, err := d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, 'user', 'Route it', 2, 'mac-1')`, conv); err != nil {
		t.Fatal(err)
	}
	res, err = d.Exec(`INSERT INTO agent_actions (tool, args_json, surface, conversation_id, turn_id, status)
		VALUES ('propose_inbox_route', '{}', 'inbox_tuning', ?, 'mac-1', 'pending')`, conv)
	if err != nil {
		t.Fatal(err)
	}
	action, _ := res.LastInsertId()
	if changed, err := watch.PollOnce(ctx); err != nil || !changed {
		t.Fatalf("the Mac turn: changed %v, %v", changed, err)
	}
	if p := record(); len(p.Feed.Messages) != 1 || len(p.Proposals) != 1 || p.Proposals[0].Status != "pending" {
		t.Fatalf("after the Mac turn: %+v", p)
	}
	// A decision on the Mac.
	if _, err := d.Exec(`UPDATE agent_actions SET status = 'rejected' WHERE id = ?`, action); err != nil {
		t.Fatal(err)
	}
	if changed, err := watch.PollOnce(ctx); err != nil || !changed {
		t.Fatalf("the decision: changed %v, %v", changed, err)
	}
	if p := record(); p.Proposals[0].Status != "rejected" {
		t.Fatalf("after the decision: %+v", p.Proposals)
	}
}
