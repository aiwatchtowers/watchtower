package journal

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A vault commit cause "run:<id>" (internal/memory writes the primary
// pipeline's run id) resolves on the always-on host to the shipped run,
// keyed (host = primary, origin_id = id), not to the AOH's own run that
// happens to hold the same local id; on the primary to its own row.
func TestAOHVaultRunCauseResolves(t *testing.T) {
	p := journalDB(t)
	mustExec(t, p, `INSERT INTO pipeline_runs (id, pipeline) VALUES (5, 'memory')`)
	bs := send(t, testWriter(p), &fakeSaver{})
	a := aohDB(t)
	unlogged(t, a, `INSERT INTO pipeline_runs (id, pipeline) VALUES (5, 'digests')`) // the AOH's own run 5
	applyAll(t, a, atAOH, bs)

	ctx := context.Background()
	id, ok, err := ResolveRunCause(ctx, a, atAOH, "run:5")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "memory", str(t, a, `SELECT pipeline FROM pipeline_runs WHERE id = ?`, id))
	assert.NotEqual(t, int64(5), id, "not the AOH's own run 5")
	assert.Equal(t, "digests", str(t, a, `SELECT pipeline FROM pipeline_runs WHERE id = 5`), "the AOH's own run stays")

	id, ok, err = ResolveRunCause(ctx, p, atPrimary, "run:5")
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, int64(5), id, "the primary's runs keep their ids")

	_, ok, err = ResolveRunCause(ctx, a, atAOH, "run:6")
	require.NoError(t, err)
	assert.False(t, ok, "a run that has not arrived")
	_, ok, err = ResolveRunCause(ctx, a, atAOH, "chat:3")
	require.NoError(t, err)
	assert.False(t, ok, "not a run cause")
	_, ok, err = ResolveRunCause(ctx, a, atAOH, "run:0")
	require.NoError(t, err)
	assert.False(t, ok, "not a run id")
}
