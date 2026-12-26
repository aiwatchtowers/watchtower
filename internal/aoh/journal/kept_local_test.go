package journal

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// AgentActionKeptLocal agrees with the capture triggers: a row it calls kept
// local logs no change when written, and every row it does not call kept
// local logs one (owner ask #2728: the Mac decides its own never-journalled
// proposals without the lease, so the two must never disagree).
func TestAOHAgentActionKeptLocalAgreesWithTheJournal(t *testing.T) {
	ctx := context.Background()
	d := journalDB(t)
	unlogged(t, d, `INSERT INTO automations (id, slug, scope, path, origin, name) VALUES (1, 'p', 'personal', 'p.md', 'user', 'P')`)
	unlogged(t, d, `INSERT INTO automations (id, slug, scope, path, origin, name, project_id) VALUES (2, 'w', 'workbench', 'w.md', 'user', 'W', 1)`)
	unlogged(t, d, `INSERT INTO automation_runs (id, automation_id, trigger) VALUES (11, 1, 'manual'), (12, 2, 'manual')`)
	unlogged(t, d, `INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body) VALUES (21, 1, 11, 'inbox', 't', 'b'), (22, 2, 12, 'inbox', 't', 'b')`)

	rows := []struct {
		name  string
		local bool
		cols  string
		vals  []any
	}{
		{"chat proposal", true, "conversation_id, surface", []any{7, "chat"}},
		{"workbench proposal", true, "surface, context_type, context_id", []any{"project", "project", "1"}},
		{"project context", true, "surface, context_type, context_id", []any{"inbox", "project", "1"}},
		{"workbench recipe run", true, "surface, context_type, context_id", []any{"automation", "automation_run", "12"}},
		{"workbench recipe output", true, "surface, context_type, context_id", []any{"inbox", "automation_output", "22:0:h"}},
		{"inbox item", false, "surface, context_type, context_id", []any{"inbox", "inbox_item", "5"}},
		{"personal recipe run", false, "surface, context_type, context_id", []any{"automation", "automation_run", "11"}},
		{"personal recipe output", false, "surface, context_type, context_id", []any{"inbox", "automation_output", "21:0:h"}},
	}
	for i, r := range rows {
		id := int64(100 + i)
		before := count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'agent_actions'`)
		mustExec(t, d, `INSERT INTO agent_actions (id, tool, args_json, `+r.cols+`) VALUES (?, 'fake', '{}', ?`+strings.Repeat(", ?", len(r.vals)-1)+`)`,
			append([]any{id}, r.vals...)...)
		logged := count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'agent_actions'`) > before
		local, err := AgentActionKeptLocal(ctx, d, id)
		require.NoError(t, err, r.name)
		assert.Equal(t, r.local, local, r.name)
		assert.Equal(t, !local, logged, "%s: the journal disagrees", r.name)
	}

	missing, err := AgentActionKeptLocal(ctx, d, 999)
	require.NoError(t, err)
	assert.False(t, missing, "a missing row is not kept local")
}

// A journalled action whose personal-recipe parent is gone (the run's
// output replaced by a later run, the run pruned, the recipe deleted) stays
// journalled: a peer may hold its copy, so it never reads as kept local and
// the lease fence stays on.
func TestAOHAgentActionKeptLocalDanglingParentStaysFenced(t *testing.T) {
	cases := []struct {
		name    string
		ctxType string
		ctxID   string
		drop    []string
	}{
		{"output replaced", "automation_output", "21:0:h", []string{`DELETE FROM automation_outputs WHERE id = 21`}},
		{"run removed", "automation_run", "11", []string{`DELETE FROM automation_runs WHERE id = 11`}},
		{"recipe deleted, output", "automation_output", "21:0:h", []string{`DELETE FROM automation_outputs WHERE automation_id = 1`, `DELETE FROM automation_runs WHERE automation_id = 1`, `DELETE FROM automations WHERE id = 1`}},
		{"recipe deleted, run", "automation_run", "11", []string{`DELETE FROM automation_outputs WHERE automation_id = 1`, `DELETE FROM automation_runs WHERE automation_id = 1`, `DELETE FROM automations WHERE id = 1`}},
		{"recipe row only", "automation_run", "11", []string{`DELETE FROM automations WHERE id = 1`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			d := journalDB(t)
			unlogged(t, d, `INSERT INTO automations (id, slug, scope, path, origin, name) VALUES (1, 'p', 'personal', 'p.md', 'user', 'P')`)
			unlogged(t, d, `INSERT INTO automation_runs (id, automation_id, trigger) VALUES (11, 1, 'manual')`)
			unlogged(t, d, `INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body) VALUES (21, 1, 11, 'inbox', 't', 'b')`)
			mustExec(t, d, `INSERT INTO agent_actions (id, tool, args_json, surface, context_type, context_id) VALUES (100, 'fake', '{}', 'inbox', ?, ?)`, tc.ctxType, tc.ctxID)
			require.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'agent_actions'`), "journalled while its parent exists")
			for _, q := range tc.drop {
				unlogged(t, d, q)
			}
			local, err := AgentActionKeptLocal(ctx, d, 100)
			require.NoError(t, err)
			assert.False(t, local, "a dangling parent must keep the fence on")
		})
	}
}

// A row a peer wrote (host set) is journalled by definition: never kept
// local, whatever its columns say.
func TestAOHAgentActionKeptLocalPeerRowStaysFenced(t *testing.T) {
	ctx := context.Background()
	d := journalDB(t)
	unlogged(t, d, `INSERT INTO agent_actions (id, tool, args_json, surface, conversation_id, host, origin_id) VALUES (100, 'fake', '{}', 'chat', 7, 'peer', 5)`)
	local, err := AgentActionKeptLocal(ctx, d, 100)
	require.NoError(t, err)
	assert.False(t, local)
}

// The scrub of stranded artifact edits runs without the writer lease, so it
// writes only rows the journal keeps on their host: it logs no change, and
// leaves alone a row that would ship.
func TestAOHStrandedArtifactEditScrubStaysLocal(t *testing.T) {
	ctx := context.Background()
	d := journalDB(t)
	const args = `{"key":"plan","base_version":1,"edits":[{"old_text":"a","new_text":"b"}]}`
	for id, conv := range map[int]int{100: 7, 101: 0} {
		mustExec(t, d, `INSERT INTO agent_actions (id, tool, args_json, surface, status, created_at, conversation_id)
			VALUES (?, 'artifact_edit', ?, 'main', 'executing', '2026-01-01T00:00:00Z', ?)`, id, args, conv)
	}
	local, err := AgentActionKeptLocal(ctx, d, 100)
	require.NoError(t, err)
	assert.True(t, local)
	logged := count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'agent_actions'`)

	n, err := (&db.DB{DB: d}).ScrubStrandedArtifactEdits(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	assert.EqualValues(t, 1, n)
	assert.Equal(t, logged, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'agent_actions'`), "nothing to ship")
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM agent_actions WHERE id = 101 AND args_json = ?`, args))
}
