package cmd

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness"
	"watchtower/internal/sessionfeed"
)

const pulledTestID = harness.ID("fake-pulled-cmd")

// pulledTestModule is a harness that reads its conversations itself
// (sessionfeed.PulledFeed).
type pulledTestModule struct{}

func (pulledTestModule) ID() harness.ID { return pulledTestID }
func (pulledTestModule) Info() harness.Info {
	return harness.Info{Label: "Fake", DisplayName: "Fake"}
}
func (pulledTestModule) Caps() harness.Caps   { return harness.Caps{} }
func (pulledTestModule) Setup() harness.Setup { return nil }

func (pulledTestModule) ReadConversation(ctx context.Context, c sessionfeed.Conversation, _ *sessionfeed.Cursor) (*sessionfeed.Result, error) {
	return &sessionfeed.Result{Entries: []sessionfeed.Entry{{ID: "e", Kind: sessionfeed.KindAgent, Text: "hi"}}, Offset: 3, Mark: "1.2", Replaced: true}, ctx.Err()
}

func (pulledTestModule) ReadSubagent(context.Context, sessionfeed.Conversation, string) (*sessionfeed.Result, error) {
	return &sessionfeed.Result{Entries: []sessionfeed.Entry{{ID: "s", Kind: sessionfeed.KindAgent, Text: "child"}}}, nil
}

func (pulledTestModule) LiveLines(sessionfeed.Conversation) func([]byte) (sessionfeed.LiveEvent, error) {
	return func([]byte) (sessionfeed.LiveEvent, error) {
		return sessionfeed.LiveEvent{Known: true, Start: &sessionfeed.LiveAction{ID: "1", Tool: "Bash", Summary: "go test", StartedAt: time.Unix(9, 0)}}, nil
	}
}

func TestSessionFeedOutputOfAPulledFeed(t *testing.T) {
	t.Cleanup(harness.RegisterTemporary(pulledTestModule{}))
	path := filepath.Join(t.TempDir(), "events.jsonl")
	require.NoError(t, os.WriteFile(path, []byte("{}\n"), 0o600))
	convs := []sessionfeed.Conversation{{AgentSessionID: "A", Path: path, Harness: pulledTestID}}

	out, err := buildSessionFeedOutput(context.Background(), 1, convs, nil, nil, "", 5, "")
	require.NoError(t, err)
	assert.Equal(t, "A:3@1.2", out.Cursor)
	require.NotNil(t, out.Activity)
	assert.Equal(t, "go test", out.Activity.Summary, "the activity line is the live card's open call")
	assert.True(t, out.LiveOK)
	assert.Empty(t, out.TranscriptDirs)

	raw, err := json.Marshal(out)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "replaced", "a first read replaces nothing")
	out, err = buildSessionFeedOutput(context.Background(), 1, convs, &sessionfeed.Cursor{Conv: "A", Offset: 1, Mark: "1"}, nil, "", 0, "")
	require.NoError(t, err)
	raw, err = json.Marshal(out)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"replaced":["A"]`)

	out, err = buildSessionFeedOutput(context.Background(), 1, convs, nil, nil, "m:c", 0, "")
	require.NoError(t, err)
	assert.Len(t, out.Entries, 1)
	assert.False(t, out.LiveOK)
	assert.NotEmpty(t, out.LiveError)
	_, err = json.Marshal(out)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = buildSessionFeedOutput(ctx, 1, convs, nil, nil, "", 5, "")
	assert.ErrorIs(t, err, context.Canceled)
}
