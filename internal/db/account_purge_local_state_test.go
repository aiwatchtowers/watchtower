package db

import "testing"

// The local model's counts name a channel or a reaction by its namespaced id:
// they go with their account, whatever their kind, and nothing else does.
func TestPurge02_LocalModelStateGoesWithItsAccount(t *testing.T) {
	d := OpenTestDB(t)
	mustExecAll(t, d, `INSERT INTO ai_local_state (kind, tag, item, attempts, at) VALUES
		('failing', 'digest.channel', '1:C1@0', 1, '2026-01-01T00:00:00Z'),
		('skipped', 'digest.channel', '1:C2@1700000000', 3, '2026-01-01T00:00:00Z'),
		('skipped', 'digest.channel', '1:C2@backfill:1700000000', 3, '2026-01-01T00:00:00Z'),
		('skipped', 'digest.channel', '10:C1@backfill:1700000000', 3, '2026-01-01T00:00:00Z'),
		('failing', 'reactioncmd.command', '1:C1@1700000000.000100:ticket', 2, '2026-01-01T00:00:00Z'),
		('skipped', 'reactioncmd.command', '1:C1@1700000001.000100:ticket', 3, '2026-01-01T00:00:00Z'),
		('failing', 'digest.channel', '2:C1@0', 1, '2026-01-01T00:00:00Z'),
		('skipped', 'digest.channel', '10:C1@0', 3, '2026-01-01T00:00:00Z'),
		('skipped', 'reactioncmd.command', '10:C1@1700000000.000100:ticket', 3, '2026-01-01T00:00:00Z'),
		('waiting', 'digest.channel', '', 0, '2026-01-01T00:00:00Z'),
		('skipped', 'ideas.digest_email', '1:thread', 3, '2026-01-01T00:00:00Z')`)
	drainPurge(t, d, "google", 1, 1)
	if got := count(t, d, `SELECT COUNT(*) FROM ai_local_state`); got != 11 {
		t.Errorf("a Google purge left %d rows, want 11", got)
	}
	drainPurge(t, d, "slack", 1, 1)
	if got := count(t, d, `SELECT COUNT(*) FROM ai_local_state WHERE item LIKE '1:C%'`); got != 0 {
		t.Errorf("%d rows outlive account 1", got)
	}
	if got := count(t, d, `SELECT COUNT(*) FROM ai_local_state`); got != 6 {
		t.Errorf("%d rows left, want the 6 that are not account 1's", got)
	}
}
