package host_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/simtest"
	"watchtower/internal/db"
)

// emojiRow is the barrier's name for emoji name's row on n.
func emojiRow(t *testing.T, n *simtest.Node, name string) db.JournalRow {
	t.Helper()
	var id int64
	require.NoError(t, n.DB.QueryRow(`SELECT rowid FROM custom_emojis WHERE name = ?`, name).Scan(&id))
	return db.JournalRow{Table: "custom_emojis", ID: id}
}

// barrier runs ShipThrough on n in the background.
func barrier(ctx context.Context, n *simtest.Node, rows ...db.JournalRow) <-chan error {
	done := make(chan error, 1)
	go func() { done <- n.Host.ShipThrough(ctx, rows, 0) }()
	return done
}

func notYet(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("the barrier returned early: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
}

func ended(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("the barrier did not return")
		return nil
	}
}

// TestAOHShipThroughWaitsForTheShip: the barrier before an external effect
// (Task 20) returns only once its rows' changes are on the relay; it kicks
// a tick and waits for it, and holds nothing meanwhile.
func TestAOHShipThroughWaitsForTheShip(t *testing.T) {
	w, _, b := pair(t, nil)
	b.Tick()
	write(t, b, "e1")
	before := len(journalNames(t, w, aohID))

	done := barrier(t.Context(), b, emojiRow(t, b, "e1"))
	notYet(t, done)
	b.Tick()
	require.NoError(t, ended(t, done))
	assert.Greater(t, len(journalNames(t, w, aohID)), before, "the change is on the relay")

	// Nothing new: returns at once.
	require.NoError(t, b.Host.ShipThrough(t.Context(), []db.JournalRow{emojiRow(t, b, "e1")}, 0))
}

// TestAOHShipThroughRelayDownNeverReturnsNil: with the relay down the
// change cannot ship; the barrier waits until ctx ends and says so, and
// the caller makes no effect (failure case "ship fails before the effect").
func TestAOHShipThroughRelayDownNeverReturnsNil(t *testing.T) {
	_, a, b := pair(t, nil)
	b.Tick()
	write(t, b, "e1")
	a.View.SetDown(true)
	b.View.SetDown(true)

	ctx, cancel := context.WithCancel(t.Context())
	done := barrier(ctx, b, emojiRow(t, b, "e1"))
	b.Tick()
	b.Tick()
	notYet(t, done)
	cancel()
	require.ErrorIs(t, ended(t, done), context.Canceled)
}

// TestAOHShipThroughOnlyItsRows: another row's unshipped change (here:
// written and never ticked) does not hold the barrier.
func TestAOHShipThroughOnlyItsRows(t *testing.T) {
	_, _, b := pair(t, nil)
	b.Tick()
	write(t, b, "e1")
	b.Tick()
	write(t, b, "e0")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	require.NoError(t, b.Host.ShipThrough(ctx, []db.JournalRow{emojiRow(t, b, "e1")}, 0))
}

// TestAOHShipThroughFailsClosed: a row the pack sets aside (too large, an
// unresolved account), or one no journal entry ships, is refused rather
// than read as shipped.
func TestAOHShipThroughFailsClosed(t *testing.T) {
	_, a, b := pair(t, nil)
	b.Tick()
	write(t, b, "e1")
	row := emojiRow(t, b, "e1")
	a.View.SetDown(true)
	b.View.SetDown(true)
	done := barrier(t.Context(), b, row)
	notYet(t, done)
	_, err := b.DB.Exec(`INSERT INTO handback_skipped (tbl, nkey, reason) VALUES ('custom_emojis', json_array('e1'), 'oversize')`)
	require.NoError(t, err)
	b.Tick()
	require.ErrorContains(t, ended(t, done), "cannot ship (oversize)")

	write(t, b, "e2")
	_, err = b.DB.Exec(`INSERT INTO handback_skipped (tbl, nkey, reason) VALUES ('custom_emojis', json_array('e2'), 'unresolved_account')`)
	require.NoError(t, err)
	require.ErrorContains(t, b.Host.ShipThrough(t.Context(), []db.JournalRow{emojiRow(t, b, "e2")}, 0), "unresolved_account")

	// A tick packed between the claim and the barrier's marks: the record
	// was set aside, its log rows dropped — refused, never read as shipped.
	write(t, b, "e3")
	mustRun(t, b.DB, `INSERT INTO handback_skipped (tbl, nkey, reason) VALUES ('custom_emojis', json_array('e3'), 'oversize')`)
	mustRun(t, b.DB, `DELETE FROM handback_log WHERE tbl = 'custom_emojis' AND nkey = json_array('e3')`)
	require.ErrorContains(t, b.Host.ShipThrough(t.Context(), []db.JournalRow{emojiRow(t, b, "e3")}, 0), "cannot ship (oversize)")
	// A fenced void at or below the run's mark (db.HandbackSkipMark, read
	// before its claim)
	// does not refuse: an earlier attempt's void of a run resumed now
	// (never cleared).
	write(t, b, "e4")
	mustRun(t, b.DB, `INSERT INTO handback_skipped (tbl, nkey, reason) VALUES ('custom_emojis', json_array('e4'), 'fenced_void')`)
	mustRun(t, b.DB, `DELETE FROM handback_log WHERE tbl = 'custom_emojis' AND nkey = json_array('e4')`)
	var mark int64
	require.NoError(t, b.DB.QueryRow(`SELECT MAX(id) FROM handback_skipped`).Scan(&mark))
	require.NoError(t, b.Host.ShipThrough(t.Context(), []db.JournalRow{emojiRow(t, b, "e4")}, mark))
	// A fenced void above the mark refuses, though the call came after it:
	// a lease that lapsed after the claim and came back under the same
	// epoch voided this attempt's change (no lease check sees that), and
	// its log rows are gone — never read as shipped.
	write(t, b, "e5")
	mustRun(t, b.DB, `INSERT INTO handback_skipped (tbl, nkey, reason) VALUES ('custom_emojis', json_array('e5'), 'fenced_void')`)
	mustRun(t, b.DB, `DELETE FROM handback_log WHERE tbl = 'custom_emojis' AND nkey = json_array('e5')`)
	require.ErrorContains(t, b.Host.ShipThrough(t.Context(), []db.JournalRow{emojiRow(t, b, "e5")}, mark), "cannot ship (fenced_void)")

	require.ErrorContains(t, b.Host.ShipThrough(t.Context(), []db.JournalRow{{Table: "chat_messages", ID: 1}}, 0), "not journalled")
	require.ErrorContains(t, b.Host.ShipThrough(t.Context(), []db.JournalRow{{Table: "pipeline_runs", ID: 1}}, 0), "not journalled", "HostScoped: no begun record lives there")
	mustRun(t, b.DB, `INSERT INTO agent_actions (id, tool, args_json, reason, surface, context_type, context_id, status) VALUES (5, 'send_slack_message', '{}', 'r', 'project', 'project', '1', 'executing')`)
	require.ErrorContains(t, b.Host.ShipThrough(t.Context(), []db.JournalRow{{Table: "agent_actions", ID: 5}}, 0), "kept back")
}

// TestAOHShipThroughShipsTheBegunRecord: the begun record of a personal
// recipe's run — its run row and its agent_actions row claimed executing —
// is journalled and shipped before the barrier returns.
func TestAOHShipThroughShipsTheBegunRecord(t *testing.T) {
	w, _, b := pair(t, nil)
	b.Tick()
	require.True(t, b.Phase(func(d *sql.DB) {
		mustRun(t, d, `INSERT INTO automations (id, slug, scope, path, origin, name) VALUES (7, 'digest', 'personal', 'digest.md', 'owner', 'Digest')`)
		mustRun(t, d, `INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (3, 7, 'manual', 'running')`)
		mustRun(t, d, `INSERT INTO agent_actions (id, tool, external, args_json, reason, surface, context_type, context_id, status, trust_at_create)
			VALUES (11, 'send_slack_message', 1, '{}', 'r', 'automation', 'automation_run', '3', 'executing', 'execute')`)
	}))
	before := len(journalNames(t, w, aohID))
	done := barrier(t.Context(), b, db.JournalRow{Table: "automation_runs", ID: 3}, db.JournalRow{Table: "agent_actions", ID: 11})
	notYet(t, done)
	b.Tick()
	require.NoError(t, ended(t, done))
	assert.Greater(t, len(journalNames(t, w, aohID)), before)
	var unshipped int
	require.NoError(t, b.DB.QueryRow(`SELECT COUNT(*) FROM handback_log WHERE tbl IN ('automation_runs','agent_actions') AND shipped_seq IS NULL`).Scan(&unshipped))
	assert.Zero(t, unshipped)
}

func mustRun(t *testing.T, d *sql.DB, q string) {
	t.Helper()
	_, err := d.Exec(q)
	require.NoError(t, err)
}
