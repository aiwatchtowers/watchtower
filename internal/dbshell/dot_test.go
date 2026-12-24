package dbshell

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDot_Commands(t *testing.T) {
	ok := []struct {
		line string
		want Dot
	}{
		{".tables", Dot{Kind: DotTables}},
		{"  .tables  \n", Dot{Kind: DotTables}},
		{".schema", Dot{Kind: DotSchema}},
		{".schema messages", Dot{Kind: DotSchema, Table: "messages"}},
		{".mode table", Dot{Kind: DotMode, Mode: ModeTable}},
		{".mode tsv", Dot{Kind: DotMode, Mode: ModeTSV}},
		{".mode json", Dot{Kind: DotMode, Mode: ModeJSON}},
		{".timer on", Dot{Kind: DotTimer, Timer: true}},
		{".timer off", Dot{Kind: DotTimer}},
		{".quit", Dot{Kind: DotQuit}},
		{".exit", Dot{Kind: DotQuit}},
	}
	for _, c := range ok {
		got, err := ParseDot(c.line)
		require.NoError(t, err, c.line)
		assert.Equal(t, c.want, got, c.line)
	}

	bad := map[string]string{
		".help":           `unknown command ".help"`,
		".":               `unknown command "."`,
		".mode":           ".mode needs one of table, tsv, json",
		".mode csv":       ".mode needs one of table, tsv, json",
		".timer":          ".timer needs on or off",
		".timer maybe":    ".timer needs on or off",
		".tables x":       ".tables takes no argument",
		".schema a b":     ".schema takes at most one table name",
		".quit now":       ".quit takes no argument",
		".mode json tsv":  ".mode needs one of table, tsv, json",
		".timer on off":   ".timer needs on or off",
		".TABLES":         `unknown command ".TABLES"`,
		".tablesx":        `unknown command ".tablesx"`,
		".exit 1":         ".exit takes no argument",
		".schema  a  b  ": ".schema takes at most one table name",
	}
	for line, want := range bad {
		_, err := ParseDot(line)
		require.Error(t, err, line)
		assert.Equal(t, want, err.Error(), line)
	}

	assert.True(t, IsDot(".tables"))
	assert.True(t, IsDot("  .schema t\n"))
	assert.False(t, IsDot("SELECT 1;"))
	assert.False(t, IsDot(""))
}

func TestDot_Queries(t *testing.T) {
	q, args := Dot{Kind: DotTables}.Query()
	assert.Contains(t, q, "sqlite_schema")
	assert.Empty(t, args)

	q, args = Dot{Kind: DotSchema}.Query()
	assert.Contains(t, q, "sql IS NOT NULL")
	assert.Empty(t, args)

	q, args = Dot{Kind: DotSchema, Table: "messages"}.Query()
	assert.Contains(t, q, "tbl_name = ?")
	assert.Equal(t, []any{"messages"}, args)
}
