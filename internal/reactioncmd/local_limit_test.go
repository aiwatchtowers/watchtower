package reactioncmd

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/localonly"
)

var errBadItem = &localonly.ItemError{Kind: localonly.BadReply, Sent: true}

// ledgerOutcome is the one reaction_commands row's status and error, "" when
// there is none.
func ledgerOutcome(t *testing.T, d *db.DB) (status, detail string) {
	t.Helper()
	if countRows(t, d, "reaction_commands") == 0 {
		return "", ""
	}
	require.NoError(t, d.QueryRow(`SELECT status, error FROM reaction_commands`).Scan(&status, &detail))
	return status, detail
}

func TestReact03_ThirdLocalItemFailureIsFinal(t *testing.T) {
	d := seededPipelineDB(t, 1)
	gen := &mockGenerator{err: errBadItem}
	var logs bytes.Buffer
	p := newLoggingTestPipeline(t, d, gen, dictionaryReactions("C1", 1), &logs)
	for range 2 {
		_, err := p.Run(context.Background(), nil)
		require.NoError(t, err)
		status, _ := ledgerOutcome(t, d)
		assert.Empty(t, status, "released: tried again next poll")
	}
	assert.NotContains(t, logs.String(), "giving up")
	defer func() {
		assert.Equal(t, 1, strings.Count(logs.String(), "giving up"), "%s", logs.String())
		assert.NotContains(t, logs.String(), "handle this", "never the message")
	}()
	for range 2 {
		_, err := p.Run(context.Background(), nil)
		require.NoError(t, err)
	}
	assert.Equal(t, 3, gen.calls, "no fourth try")
	status, detail := ledgerOutcome(t, d)
	assert.Equal(t, "failed", status)
	assert.Contains(t, detail, errBadItem.Error())
	skipped, err := d.CountLocalSkipped(time.Now().Add(-time.Hour))
	require.NoError(t, err)
	assert.Equal(t, 1, skipped)
	assert.Zero(t, countAgentActions(t, d, "pending"))
}

func TestReact03_CloudFailureStillRetries(t *testing.T) {
	d := seededPipelineDB(t, 1)
	gen := &mockGenerator{err: errors.New("overloaded")}
	p := newTestPipeline(t, d, gen, dictionaryReactions("C1", 1))
	for range 5 {
		_, err := p.Run(context.Background(), nil)
		require.NoError(t, err)
	}
	assert.Equal(t, 5, gen.calls)
	assert.Zero(t, countRows(t, d, "ai_local_state"))
	gen.err, gen.out = nil, `{"text":"Handle the deploy","reason":"owner flagged it"}`
	n, err := p.Run(context.Background(), nil)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
}

func TestReact03_UnavailableNeverCounts(t *testing.T) {
	for name, tc := range deferrals {
		t.Run(name, func(t *testing.T) {
			d := seededPipelineDB(t, 1)
			gen := &mockGenerator{}
			p := newTestPipeline(t, d, gen, dictionaryReactions("C1", 1))
			for _, failure := range []error{errBadItem, errBadItem, tc.wait, tc.wait, tc.wait} {
				gen.err = failure
				_, err := p.Run(context.Background(), nil)
				require.NoError(t, err)
			}
			status, _ := ledgerOutcome(t, d)
			assert.Empty(t, status)

			gen.err, gen.out = nil, `{"text":"Handle the deploy","reason":"owner flagged it"}`
			n, err := p.Run(context.Background(), nil)
			require.NoError(t, err)
			assert.Equal(t, 1, n)
			assert.Zero(t, countRows(t, d, "ai_local_state"), "a success clears the count")
		})
	}
}

func TestReact03_EachReactionHasItsOwnCount(t *testing.T) {
	d := seededPipelineDB(t, 1)
	p := newTestPipeline(t, d, &mockGenerator{err: errBadItem}, dictionaryReactions("C1", 2))
	for range 2 {
		_, err := p.Run(context.Background(), nil)
		require.NoError(t, err)
	}
	assert.Zero(t, countRows(t, d, "reaction_commands"))
	assert.Equal(t, 2, countRows(t, d, "ai_local_state"))
}
