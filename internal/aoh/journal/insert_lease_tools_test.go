package journal

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// idKeyedHolderTable reports whether a row inserted into table takes an id
// only the writer lease's holder may pick (owner ask #2739): the journal
// ships it (Journal or JournalOwner), keyed by its bare INTEGER PRIMARY KEY
// id, and the primary does not write it without the lease by design
// (primaryUnleased).
func idKeyedHolderTable(t *testing.T, d *db.DB, table string) bool {
	t.Helper()
	s, ok := Spec(table)
	if !ok || (s.Class != Journal && s.Class != JournalOwner) || primaryUnleased[table] {
		return false
	}
	if !slices.Equal(s.NaturalKey, []string{"id"}) {
		return false
	}
	var typ string
	var pk int
	err := d.QueryRow(`SELECT type, pk FROM pragma_table_info(?) WHERE name = 'id'`, table).Scan(&typ, &pk)
	require.NoError(t, err, table)
	return typ == "INTEGER" && pk == 1
}

// TestAOHInsertToolsNeedTheWriterLease checks tools.Tool.NeedsWriterLease
// against what the tools write: each tool here runs once on a fresh
// database, and it is flagged exactly when its Execute inserted a row into
// a table idKeyedHolderTable names. The flagged tools are all of them;
// the unflagged ones show a write the flag must not catch (a host-scoped
// insert, an update). cmd's TestActionsWriterLeaseToolsAreClassified makes
// every write tool of the full registry say which it is.
func TestAOHInsertToolsNeedTheWriterLease(t *testing.T) {
	cases := []struct {
		tool *tools.Tool
		args string
		seed []string
	}{
		{tools.NewCreateTrack(), `{"text":"Watch the acme launch","reason":"r"}`, nil},
		{tools.NewCreateIdea(), `{"title":"An idea","essence":"Do the thing","reason":"r"}`, nil},
		{tools.NewRemindMe(), `{"remind_at":"2026-11-20T09:00:00Z","note":"follow up","reason":"r"}`, nil},
		{tools.NewCreateTarget(), `{"text":"Ship it","reason":"r"}`, nil},
		{tools.NewDismissTracks(), `{"ids":[1],"reason":"r","resolved_ids":[1]}`,
			[]string{`INSERT INTO tracks (id, text) VALUES (1, 'old')`}},
	}
	var holderTables []string
	{
		d := db.OpenTestDB(t)
		for table := range Tables {
			if idKeyedHolderTable(t, d, table) {
				holderTables = append(holderTables, table)
			}
		}
		sort.Strings(holderTables)
		require.Contains(t, holderTables, "tracks")
		require.Contains(t, holderTables, "ideas")
		require.Contains(t, holderTables, "reminders")
	}
	flagged := 0
	for _, tc := range cases {
		t.Run(tc.tool.Name, func(t *testing.T) {
			ctx := context.Background()
			d := db.OpenTestDB(t)
			for _, q := range tc.seed {
				_, err := d.Exec(q)
				require.NoError(t, err)
			}
			before := map[string]int{}
			for _, table := range holderTables {
				var n int
				require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM `+table).Scan(&n))
				before[table] = n
			}
			_, err := tc.tool.Execute(ctx, d, tools.Call{ActionID: 1, Args: json.RawMessage(tc.args)})
			require.NoError(t, err)
			var inserted []string
			for _, table := range holderTables {
				var n int
				require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM `+table).Scan(&n))
				if n > before[table] {
					inserted = append(inserted, table)
				}
			}
			require.Equal(t, len(inserted) > 0, tc.tool.NeedsWriterLease,
				"%s inserted into %v; NeedsWriterLease must say so", tc.tool.Name, inserted)
		})
		if tc.tool.NeedsWriterLease {
			flagged++
		}
	}
	require.Equal(t, 3, flagged, "every flagged tool runs here")
}
