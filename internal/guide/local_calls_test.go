package guide

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/digest"
)

// promptsByTag keeps every prompt under the call's tag. Its batch reply names
// nobody, so each full-data user falls back to a people.reduce call.
type promptsByTag map[string]string

func (g promptsByTag) Generate(ctx context.Context, sys, user, _ string) (string, *digest.Usage, string, error) {
	tag, _ := digest.SourceFromContext(ctx)
	g[tag] += sys + "\n" + user
	if tag == "people.batch" {
		return "[]", nil, "", nil
	}
	return `{"summary":"Active contributor"}`, nil, "", nil
}

// digest.RawSourcesFor says people.batch sends nothing raw, so it stays in the
// cloud while Slack is kept on this Mac: a message in its prompt is a leak.
func TestLocalCalls_PeopleBatchSeesNoMessages(t *testing.T) {
	const marker = "zebra-raw-message-marker"
	database := testDB(t)
	cfg := testConfig()
	cfg.AI.Workers = 1
	require.NoError(t, database.UpsertWorkspace(db.Workspace{ID: "W1", Name: "test"}))
	seedUser(t, database, "1:U1", "alice")
	seedChannel(t, database, "C1", "general")

	// The last day of the window: people.reduce reads only that day's messages.
	to := time.Date(2025, 1, 8, 0, 0, 0, 0, time.UTC)
	from := to.AddDate(0, 0, -7)
	for i := range MinSituationMessages + 2 {
		ts := float64(to.Add(-time.Hour).Unix() + int64(i*60))
		seedPartnerMessage(t, database, "C1", fmt.Sprintf("%.6f", ts), "1:U1", marker)
	}
	seedDigestWithSituations(t, database, "C1", float64(from.Unix()), float64(to.Unix()), `[]`,
		`[{"topic":"Topic A","type":"collaboration","participants":[{"user_id":"1:U1","role":"lead"}],"dynamic":"worked together","outcome":"done","red_flags":[],"observations":[],"message_refs":[]}]`)

	gen := promptsByTag{}
	pipe := New(database, cfg, gen, testLogger())
	pipe.ForceRegenerate = true
	_, err := pipe.RunForWindow(context.Background(), float64(from.Unix()), float64(to.Unix()))
	require.NoError(t, err)

	require.Contains(t, gen, "people.batch")
	assert.Contains(t, gen["people.batch"], "Topic A", "the batch prompt describes the person")
	assert.NotContains(t, gen["people.batch"], marker)
	assert.Contains(t, gen["people.reduce"], marker, "the marker would show in a prompt that carries messages")

	ctx := context.Background()
	assert.Empty(t, digest.RawSourcesFor(digest.WithSource(ctx, "people.batch")))
	assert.Equal(t, []digest.RawSource{digest.RawSlack}, digest.RawSourcesFor(digest.WithSource(ctx, "people.reduce")))
}
