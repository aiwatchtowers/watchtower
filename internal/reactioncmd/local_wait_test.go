package reactioncmd

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/providerrouting"
)

// deferrals are the two waits a compose can end with; row says whether the
// command is noted as waiting for the local model.
var deferrals = map[string]struct {
	wait error
	row  bool
}{
	"local model":    {&localonly.Waiting{Reason: localonly.ServerDown}, true},
	"provider quota": {&providerrouting.Deferred{Provider: "claude"}, false},
}

// waitingGenerator has its first waits calls end with wait and fails (err) or
// composes a target on the others.
type waitingGenerator struct {
	waits, calls int
	wait, err    error
}

func (g *waitingGenerator) Generate(context.Context, string, string, string) (string, *digest.Usage, string, error) {
	g.calls++
	if g.calls <= g.waits {
		return "", nil, "", g.wait
	}
	return `{"text":"Handle the deploy","intent":"unblock release","reason":"owner flagged it"}`, nil, "", g.err
}

func TestReactionCmd_LocalWaitUsesNoSlot(t *testing.T) {
	for name, tc := range deferrals {
		t.Run(name, func(t *testing.T) {
			database := seededPipelineDB(t, 1)
			gen := &waitingGenerator{waits: 3, wait: tc.wait}
			p := newTestPipeline(t, database, gen, dictionaryReactions("C1", maxDispatchPerRun+3))
			ctx := localonly.WithBackgroundWait(context.Background())

			n, err := p.Run(ctx, nil)
			require.NoError(t, err)
			assert.Equal(t, maxDispatchPerRun, n, "the released rows took no slot")
			assert.Equal(t, maxDispatchPerRun, countRows(t, database, "reaction_commands"), "the waiting ones are unseen again")
			require.ErrorIs(t, p.LastWait(), tc.wait)

			n, err = p.Run(ctx, nil)
			require.NoError(t, err)
			assert.Equal(t, 3, n)
			require.NoError(t, p.LastWait())
			rows, err := database.LocalWaiting("reactioncmd.command")
			require.NoError(t, err)
			assert.Empty(t, rows)
		})
	}
}

// With the model away for the whole poll, a long backlog is not tried row by
// row: a poll tries no more commands than it could dispatch.
func TestReactionCmd_LocalWaitTriesNoMoreThanTheCap(t *testing.T) {
	for name, tc := range deferrals {
		t.Run(name, func(t *testing.T) {
			database := seededPipelineDB(t, 1)
			gen := &waitingGenerator{waits: 1000, wait: tc.wait}
			p := newTestPipeline(t, database, gen, dictionaryReactions("C1", maxDispatchPerRun*2))
			n, err := p.Run(localonly.WithBackgroundWait(context.Background()), nil)
			require.NoError(t, err)
			assert.Zero(t, n)
			assert.Equal(t, maxDispatchPerRun, gen.calls)
			assert.Zero(t, countRows(t, database, "reaction_commands"))
			rows, err := database.LocalWaiting("reactioncmd.command")
			require.NoError(t, err)
			assert.Equal(t, tc.row, len(rows) == 1)
		})
	}
}

func TestReactionCmd_OrdinaryComposeErrorStillTakesASlot(t *testing.T) {
	database := seededPipelineDB(t, 1)
	gen := &waitingGenerator{err: errors.New("overloaded")}
	p := newTestPipeline(t, database, gen, dictionaryReactions("C1", maxDispatchPerRun+3))
	n, err := p.Run(context.Background(), nil)
	require.NoError(t, err)
	assert.Zero(t, n)
	assert.Equal(t, maxDispatchPerRun, gen.calls)
	require.NoError(t, p.LastWait())
}
