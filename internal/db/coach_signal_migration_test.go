package db

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// coachSignalPrevVersion is the goose version before 00218_coach_signal.
const coachSignalPrevVersion = 217

// coachV217Columns is every coach_proposals column before 00218, in table order.
const coachV217Columns = coachV1Columns + `, origin, skill, conversation_id, written_branch, measure_from, pr_url, revert_pr_url`

// dumpCoachRows renders cols of every coach_proposals row, ordered by id.
func dumpCoachRows(t *testing.T, raw *sql.DB, cols string) []string {
	t.Helper()
	rows, err := raw.Query(`SELECT ` + cols + ` FROM coach_proposals ORDER BY id`) //nolint:gosec // cols is one of the test's column-list constants
	require.NoError(t, err)
	defer rows.Close()
	names, err := rows.Columns()
	require.NoError(t, err)
	var out []string
	for rows.Next() {
		vals := make([]any, len(names))
		ptrs := make([]any, len(names))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		require.NoError(t, rows.Scan(ptrs...))
		out = append(out, fmt.Sprint(vals...))
	}
	require.NoError(t, rows.Err())
	return out
}

func TestMigration_CoachSignal(t *testing.T) {
	t.Parallel()
	raw := openRawDBAtVersion(t, coachSignalPrevVersion)
	seedCoachV1(t, raw)
	tcExec(t, raw, `UPDATE coach_proposals SET written_branch = 'main', pr_url = 'https://example.com/o/r/pull/1' WHERE id = 4`)
	before := dumpCoachRows(t, raw, coachV217Columns)

	applyNextMigration(t, raw)

	assert.Equal(t, before, dumpCoachRows(t, raw, coachV217Columns), "rows survive unchanged")
	var n int
	require.NoError(t, raw.QueryRow(`SELECT count(*) FROM coach_proposals
		WHERE signal = '' AND signal_arg = '' AND context_baseline IS NULL AND context_value IS NULL`).Scan(&n))
	assert.Equal(t, 3, n, "new columns read ''/NULL")
	var links string
	require.NoError(t, raw.QueryRow(`SELECT group_concat(proposal_id, ',') FROM (SELECT proposal_id FROM prompt_additions ORDER BY id)`).Scan(&links))
	assert.Equal(t, "4,7", links)
	assertNoFKViolations(t, raw)
	assert.True(t, tcObjectExists(t, raw, "index", "coach_proposals_conversation"))
	assert.False(t, tcObjectExists(t, raw, "table", "coach_proposals_new"))

	// The CHECK takes not_measured and still refuses anything else.
	tcExec(t, raw, `UPDATE coach_proposals SET verdict = 'not_measured' WHERE id = 4`)
	_, err := raw.Exec(`UPDATE coach_proposals SET verdict = 'maybe' WHERE id = 4`)
	assert.Error(t, err)
}

func TestMigration_CoachSignalDownUp(t *testing.T) {
	t.Parallel()
	raw := openRawDBAtVersion(t, coachSignalPrevVersion)
	seedCoachV1(t, raw)
	applyNextMigration(t, raw)
	for _, id := range []int{11, 12, 13, 14} {
		if err := insertCoachDest(raw, id, "session", "weekly"); err != nil {
			t.Fatal(err)
		}
	}
	v2 := `UPDATE coach_proposals SET status = 'accepted', signal = 'repeat_runs', baseline = 2, baseline_n = 7,
		verdict_at = '2026-12-01T00:00:00Z', verdict = ?, verdict_value = ?, context_baseline = ?, context_value = ? WHERE id = ?`
	// 4: the signal improved, the metric did not (9.0 → 8.5): no_effect.
	tcExec(t, raw, v2, "works", 1.0, 9.0, 8.5, 4)
	tcExec(t, raw, `UPDATE coach_proposals SET signal = 'denied', signal_arg = 'git' WHERE id = 4`)
	// 11: the signal did not improve, the metric did (9.0 → 5.0): works.
	tcExec(t, raw, v2, "no_effect", 2.0, 9.0, 5.0, 11)
	// 12: no context value; 13: a zero context baseline: too_little_data.
	tcExec(t, raw, v2, "works", 1.0, 9.0, nil, 12)
	tcExec(t, raw, v2, "works", 1.0, 0.0, 0.0, 13)
	// 14: a retryable too_little_data stays.
	tcExec(t, raw, v2, "too_little_data", nil, 9.0, nil, 14)
	// 9: a v2 row the coach could not measure, with a stamp and a context value.
	tcExec(t, raw, v2, "not_measured", nil, 3.0, 2.0, 9)
	// 7 stays a pre-v2 row.
	before := dumpCoachRows(t, raw, coachV217Columns)

	require.NoError(t, gooseDownTo(raw, "migrations", coachSignalPrevVersion))
	assert.False(t, tcHasColumn(t, raw, "coach_proposals", "signal"))
	assert.False(t, tcHasColumn(t, raw, "coach_proposals", "context_value"))
	after := dumpCoachRows(t, raw, coachV217Columns)
	require.Len(t, after, 7)
	assert.Equal(t, before[1], after[1], "the pre-v2 row is copied unchanged")

	// The old table reads baseline and verdict_value as the workbench metric:
	// v2 rows take the context values, no count, and a verdict re-derived
	// from them.
	nf := func(v float64) sql.NullFloat64 { return sql.NullFloat64{Float64: v, Valid: true} }
	want := []struct {
		id        int
		baseline  sql.NullFloat64
		verdict   string
		value     sql.NullFloat64
		verdictAt string
	}{
		{4, nf(9.0), "no_effect", nf(8.5), "2026-12-01T00:00:00Z"},
		{11, nf(9.0), "works", nf(5.0), "2026-12-01T00:00:00Z"},
		{12, nf(9.0), "too_little_data", sql.NullFloat64{}, "2026-12-01T00:00:00Z"},
		{13, nf(0.0), "too_little_data", sql.NullFloat64{}, "2026-12-01T00:00:00Z"},
		{14, nf(9.0), "too_little_data", sql.NullFloat64{}, "2026-12-01T00:00:00Z"},
		// not_measured has no place in the old CHECK: no verdict, no value, no stamp.
		{9, nf(3.0), "", sql.NullFloat64{}, ""},
	}
	for _, w := range want {
		var baseline, value sql.NullFloat64
		var n int
		var verdict, verdictAt string
		require.NoError(t, raw.QueryRow(`SELECT baseline, baseline_n, verdict, verdict_value, verdict_at
			FROM coach_proposals WHERE id = ?`, w.id).Scan(&baseline, &n, &verdict, &value, &verdictAt))
		assert.Equal(t, w.baseline, baseline, "baseline of %d", w.id)
		assert.Equal(t, 0, n, "baseline_n of %d", w.id)
		assert.Equal(t, w.verdict, verdict, "verdict of %d", w.id)
		assert.Equal(t, w.value, value, "verdict_value of %d", w.id)
		assert.Equal(t, w.verdictAt, verdictAt, "verdict_at of %d", w.id)
	}
	assertNoFKViolations(t, raw)
	assert.True(t, tcObjectExists(t, raw, "index", "coach_proposals_conversation"))

	applyNextMigration(t, raw)
	assert.True(t, tcHasColumn(t, raw, "coach_proposals", "signal"))
	again := dumpCoachRows(t, raw, coachV217Columns)
	require.Len(t, again, 7)
	assert.Equal(t, before[1], again[1], "the pre-v2 row survives Down and Up unchanged")
	assertNoFKViolations(t, raw)
}

// TestMigration_CoachSignalFailsWhole: the rebuild's last statement fails
// after the copy, drop and rename ran. Open returns the error and no handle
// (the connection that turned foreign keys off is never handed out), and the
// file is left exactly as it was, unlocked.
func TestMigration_CoachSignalFailsWhole(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "w.db")
	raw, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	raw.SetMaxOpenConns(1)
	tcExec(t, raw, "PRAGMA foreign_keys=ON")
	require.NoError(t, gooseUpTo(raw, "migrations", coachSignalPrevVersion))
	seedCoachV1(t, raw)
	before := dumpCoachRows(t, raw, coachV217Columns)
	// The final CREATE INDEX of the rebuild collides with this planted one.
	tcExec(t, raw, `DROP INDEX coach_proposals_conversation`)
	tcExec(t, raw, `CREATE TABLE planted(a)`)
	tcExec(t, raw, `CREATE INDEX coach_proposals_conversation ON planted(a)`)
	require.NoError(t, raw.Close())

	d, err := Open(path)
	require.Error(t, err)
	require.Nil(t, d)
	assert.True(t, strings.Contains(err.Error(), "coach_proposals_conversation"), err.Error())

	raw, err = sql.Open("sqlite3", path)
	require.NoError(t, err)
	t.Cleanup(func() { raw.Close() })
	raw.SetMaxOpenConns(1)
	assert.False(t, tcHasColumn(t, raw, "coach_proposals", "signal"), "old columns kept")
	assert.Equal(t, before, dumpCoachRows(t, raw, coachV217Columns), "every row kept")
	assert.False(t, tcObjectExists(t, raw, "table", "coach_proposals_new"))
	assertNoFKViolations(t, raw)
	tcExec(t, raw, `UPDATE coach_proposals SET title = title`)
}
