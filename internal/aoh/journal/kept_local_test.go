package journal

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
