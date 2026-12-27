package memory

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/replyschema/schematest"
)

func TestReplySchemas_Episodes(t *testing.T) {
	sample := `{"items":[{"title":"Rollout","story":"It started","outcome":"Done","participants":["U1"],` +
		`"refs":[{"channel_id":"C1","ts":"1700000000.000100"}],"entity_hints":["ENG-1"]}]}`
	for _, tag := range []string{"memory.extract_episodes", "memory.extract_episodes_batch", "memory.extract_email_episodes"} {
		t.Run(tag, func(t *testing.T) {
			s := ReplySchemas()[tag]
			schematest.Full(t, s, sample, "items.entity_hints")

			got, err := parseExtract(sample)
			require.NoError(t, err)
			require.Len(t, got, 1)
			schematest.Filled(t, got)

			open := strings.Replace(sample, `"outcome":"Done"`, `"outcome":null`, 1)
			schematest.Accepts(t, s, open)
			got, err = parseExtract(open)
			require.NoError(t, err)
			assert.Nil(t, got[0].Outcome)

			schematest.Accepts(t, s, `{"items":[]}`)
			empty, err := parseExtract(`{"items":[]}`)
			require.NoError(t, err)
			assert.Empty(t, empty)
			schematest.Refuses(t, s, `[]`)
			// One episode without refs fails its whole batch (splitMalformed).
			schematest.Refuses(t, s, strings.Replace(sample, `[{"channel_id":"C1","ts":"1700000000.000100"}]`, `[]`, 1))
		})
	}
}

func TestReplySchemas_RenderChannelDigest(t *testing.T) {
	s := ReplySchemas()["memory.render_channel_digest"]
	sample := `{"summary":"Busy day","topics":[{"title":"Rollout","summary":"It started",` +
		`"decisions":[{"text":"Use the queue","by":"@anna","message_ts":"1700000000.000100","importance":"high"}],` +
		`"action_items":[{"text":"Write the test","assignee":"@boris","status":"done"}],` +
		`"situations":[],"key_messages":["1700000000.000100"]}]}`
	schematest.Full(t, s, sample)

	got, err := parseRenderedDigest(sample)
	require.NoError(t, err)
	// Situations stay empty by the prompt; a channel digest names no channel.
	schematest.Filled(t, got, "topics.situations", "topics.decisions.channel_id")

	schematest.Accepts(t, s, `{"summary":"Quiet","topics":[]}`)
	schematest.Refuses(t, s, strings.Replace(sample, `"situations":[]`, `"situations":[{"topic":"Ownership"}]`, 1))
	schematest.Refuses(t, s, strings.Replace(sample, `"high"`, `"huge"`, 1))
	schematest.Refuses(t, s, strings.Replace(sample, `"status":"done"`, `"status":"todo"`, 1))
}
