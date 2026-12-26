package db

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMigration00261_MarksIdeasThatReceivedAMerge replays goose to 00260 on a
// database with merges made before MergeIdeaTx marked them, and checks that
// 00261 marks each receiving idea once and no other.
func TestMigration00261_MarksIdeasThatReceivedAMerge(t *testing.T) {
	t.Parallel()
	raw, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	require.NoError(t, gooseUpTo(raw, "migrations", 260))
	// 2 and 3 were merged into 1, 5 into 4 (marked already); 6 has nothing to
	// do with a merge.
	_, err = raw.Exec(`INSERT INTO ideas (id, kind, title, status, merged_into_id, updated_at) VALUES
		(1, 'idea', 'A', 'active', NULL, '2026-01-01T00:00:00Z'),
		(2, 'idea', 'B', 'merged', 1, '2026-02-01T00:00:00Z'),
		(3, 'idea', 'C', 'merged', 1, '2026-02-01T00:00:00Z'),
		(4, 'idea', 'D', 'active', NULL, '2026-01-01T00:00:00Z'),
		(5, 'idea', 'E', 'merged', 4, '2026-02-01T00:00:00Z'),
		(6, 'idea', 'F', 'active', NULL, '2026-01-01T00:00:00Z')`)
	require.NoError(t, err)
	_, err = raw.Exec(`INSERT INTO kb_dirty (source, key, gen) VALUES ('idea', 'idea:4', 3)`)
	require.NoError(t, err)

	require.NoError(t, gooseUpTo(raw, "migrations", 261))

	rows, err := raw.Query(`SELECT source || ' ' || key, gen FROM kb_dirty`)
	require.NoError(t, err)
	defer rows.Close()
	got := map[string]int{}
	for rows.Next() {
		var key string
		var gen int
		require.NoError(t, rows.Scan(&key, &gen))
		got[key] = gen
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, map[string]int{"idea idea:1": 0, "idea idea:4": 4}, got)

	var updated string
	require.NoError(t, raw.QueryRow(`SELECT updated_at FROM ideas WHERE id = 1`).Scan(&updated))
	assert.Equal(t, "2026-01-01T00:00:00Z", updated, "the lists order by it")
}
