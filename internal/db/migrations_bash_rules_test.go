package db

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// staleBashRulesPrevVersion is the goose version before
// 00230_drop_stale_bash_rules.
const staleBashRulesPrevVersion = 229

// rawRules renders every chat_tool_rules row as "<tool> <pattern>",
// ordered by id.
func rawRules(t *testing.T, raw *sql.DB) []string {
	t.Helper()
	rows, err := raw.Query(`SELECT tool || ' ' || pattern FROM chat_tool_rules ORDER BY id`)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		out = append(out, s)
	}
	require.NoError(t, rows.Err())
	return out
}

// #2874 T3 (D7): the whole-program Bash rules the narrowing makes dead are
// deleted; per-host and subcommand rules, rules of other tools and a
// pattern that only starts with a removed name stay. The Down step restores
// nothing and a second Up deletes nothing more.
func TestMigration_DropsStaleBashRules(t *testing.T) {
	t.Parallel()
	raw := openRawDBAtVersion(t, staleBashRulesPrevVersion)
	for _, r := range [][2]string{
		{"Bash", "rm"}, {"Bash", "curl"}, {"Bash", "wget"}, {"Bash", "tar"}, {"Bash", "git log"},
		{"Bash", "curl example.com"}, {"Read", "/x"}, {"Bash", "rmdir"}, {"Bash", "mv"}, {"Bash", "cp"},
		{"Bash", "chmod"}, {"Bash", "ln"}, {"Bash", "zip"}, {"Bash", "unzip"}, {"Bash", "gzip"},
		{"Bash", "wget example.com"}, {"WebFetch", "curl"}, {"Bash", "Curl"},
	} {
		tcExec(t, raw, `INSERT INTO chat_tool_rules (tool, pattern, created_at) VALUES (?, ?, '2026-12-01T00:00:00Z')`, r[0], r[1])
	}

	applyNextMigration(t, raw)

	want := []string{"Bash git log", "Bash curl example.com", "Read /x", "Bash gzip", "Bash wget example.com",
		"WebFetch curl", "Bash Curl"}
	assert.Equal(t, want, rawRules(t, raw))

	require.NoError(t, gooseDown(raw, "migrations"))
	assert.Equal(t, want, rawRules(t, raw), "Down restores nothing")
	applyNextMigration(t, raw)
	assert.Equal(t, want, rawRules(t, raw), "a second Up deletes nothing more")
}
