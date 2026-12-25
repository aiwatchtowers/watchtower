package db

import "testing"

// Track digests the local model failed at are counted under
// "<channel id>@<digest>:<time>" and go with the channel's account.
func TestPurge_LocalTracksStateGoesWithItsAccount(t *testing.T) {
	d := OpenTestDB(t)
	mustExecAll(t, d, `INSERT INTO ai_local_state (kind, tag, item, attempts, at) VALUES
		('failing', 'tracks.extract_batch', '1:C1@5:2026-01-01T00:00:00Z', 1, '2026-01-01T00:00:00Z'),
		('skipped', 'tracks.extract_batch', '1:C2@6:2026-01-01T00:00:00Z', 3, '2026-01-01T00:00:00Z'),
		('skipped', 'tracks.extract_batch', '10:C1@7:2026-01-01T00:00:00Z', 3, '2026-01-01T00:00:00Z'),
		('waiting', 'tracks.extract_batch', '', 0, '2026-01-01T00:00:00Z')`)
	drainPurge(t, d, "slack", 1, 1)
	if got := count(t, d, `SELECT COUNT(*) FROM ai_local_state WHERE item LIKE '1:%'`); got != 0 {
		t.Errorf("%d rows outlive account 1", got)
	}
	if got := count(t, d, `SELECT COUNT(*) FROM ai_local_state`); got != 2 {
		t.Errorf("%d rows left, want the 2 that are not account 1's", got)
	}
}
