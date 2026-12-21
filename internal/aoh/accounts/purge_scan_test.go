package accounts_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/journal"
	"watchtower/internal/db"
)

// The PURGE-02 directory step scans every stored directory (no index can
// reach inside the JSON): with a peer-away backlog of 10,000 stored seqs
// of five accounts each, one purge chunk (purge.ChunkRows, 500) and the
// count PurgeLeft runs each stay well inside the lock-metrics bound
// (200 ms), measured in this process's CPU time so a loaded machine does
// not fail it.
func TestAOHPurgeDirectoryStepScanBound(t *testing.T) {
	d := openDB(t, journal.RolePrimary)
	const seqs = 10000
	tx, err := d.Begin()
	require.NoError(t, err)
	hits, id7s, vias := 0, 0, 0 // directories naming slack 7 (as id or via), as id, as via
	for seq := 1; seq <= seqs; seq++ {
		var es []string
		hit := false
		for i := range 5 {
			id := (seq+i)%40 + 1
			hit = hit || id == 7
			es = append(es, fmt.Sprintf(`{"source":"slack","id":%d,"key":"slack:T%d:U%d"}`, id, id, id))
		}
		if hit {
			id7s++
		}
		if seq%10 == 0 { // a removed account 99 whose identity slack 7 holds now
			es = append(es, `{"source":"slack","id":99,"key":"slack:T7:U7","via":7}`)
			hit = true
			vias++
		}
		if hit {
			hits++
		}
		_, err := tx.Exec(`INSERT INTO handback_batch_directory (baseline_id, seq, accounts) VALUES ('b1', ?, ?)`, seq, "["+strings.Join(es, ",")+"]")
		require.NoError(t, err)
	}
	require.NoError(t, tx.Commit())

	wd := &db.DB{DB: d}
	steps, err := wd.PurgeSteps("slack", 7)
	require.NoError(t, err)
	var step db.PurgeStep
	for _, s := range steps {
		if s.Name == "aoh account directories" {
			step = s
		}
	}
	require.NotEmpty(t, step.SQL)
	ctx := context.Background()
	var worst time.Duration
	chunks := 0
	stripped := int64(0)
	for {
		c0 := processCPU(t)
		n, err := wd.RunPurgeStep(ctx, step, 500)
		require.NoError(t, err)
		worst = max(worst, processCPU(t)-c0)
		if chunks == 0 {
			assert.EqualValues(t, 500, n, "the first chunk rewrites a full chunk of directories")
		}
		chunks++
		stripped += n
		if n == 0 {
			break
		}
	}
	require.Greater(t, hits, 500)
	assert.EqualValues(t, hits, stripped, "every directory naming slack 7 is rewritten once")
	c0 := processCPU(t)
	left, err := wd.PurgeLeft(ctx, []db.PurgeStep{step})
	require.NoError(t, err)
	count := processCPU(t) - c0
	t.Logf("%d stored directories: %d chunks, worst chunk %v CPU, count %v CPU", seqs, chunks, worst, count)
	assert.Empty(t, left, "nothing left to strip")
	// Read back without the step's predicate: no entry keeps slack 7's
	// identity, the via-matched ones included, and each is gone with no key.
	var live, gone, goneVia int
	require.NoError(t, d.QueryRow(`SELECT
			COUNT(*) FILTER (WHERE COALESCE(json_extract(e.value, '$.gone'), 0) = 0),
			COUNT(*) FILTER (WHERE json_extract(e.value, '$.gone') = 1 AND json_extract(e.value, '$.key') = '' AND json_extract(e.value, '$.via') IS NULL AND json_extract(e.value, '$.id') = 7),
			COUNT(*) FILTER (WHERE json_extract(e.value, '$.gone') = 1 AND json_extract(e.value, '$.key') = '' AND json_extract(e.value, '$.via') IS NULL AND json_extract(e.value, '$.id') = 99)
		FROM handback_batch_directory, json_each(accounts) e
		WHERE json_extract(e.value, '$.source') = 'slack'
			AND (json_extract(e.value, '$.id') IN (7, 99) OR json_extract(e.value, '$.via') = 7)`).Scan(&live, &gone, &goneVia))
	assert.Zero(t, live, "no live entry of slack 7 or via it")
	assert.Equal(t, id7s, gone)
	assert.Equal(t, vias, goneVia)
	assert.Less(t, worst, 100*time.Millisecond*raceSlowdown)
	assert.Less(t, count, 100*time.Millisecond*raceSlowdown)
}
