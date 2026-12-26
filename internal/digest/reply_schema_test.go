package digest

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/replyschema/schematest"
)

const sampleRunningSummary = `{"active_topics":[{"topic":"Rollout","status":"in_progress","started":"2026-03-18",` +
	`"last_update":"2026-03-21","key_participants":["U1"],"summary":"Going on"}],` +
	`"recent_decisions":[{"decision":"Use the queue","date":"2026-03-20","by":"U1","status":"active"}],` +
	`"channel_dynamics":"Short messages","open_questions":["Who tests it?"]}`

const sampleTopics = `[{"title":"Rollout","summary":"It started",` +
	`"decisions":[{"text":"Use the queue","by":"@anna","message_ts":"1700000000.000100","importance":"high"}],` +
	`"action_items":[{"text":"Write the test","assignee":"@boris","status":"open"}],` +
	`"situations":[{"topic":"Ownership","type":"handoff","participants":[{"user_id":"U1","role":"initiator"}],` +
	`"dynamic":"One handed it over","outcome":"Agreed","red_flags":["No date"],"observations":["Quick"],` +
	`"message_refs":["1700000000.000100"]}],` +
	`"key_messages":["1700000000.000100"],` +
	`"ideas":[{"text":"Try a canary","by":"@anna","message_ts":"1700000000.000200"}]}]`

func TestReplySchemas_Channel(t *testing.T) {
	s := ReplySchemas()["digest.channel"]
	sample := `{"summary":"Busy day","topics":` + sampleTopics + `,"running_summary":` + sampleRunningSummary + `}`
	schematest.Full(t, s, sample)

	got, err := parseDigestResult(sample)
	require.NoError(t, err)
	// A channel digest's decisions carry no channel: the prompt does not ask.
	schematest.Filled(t, got, "topics.decisions.channel_id")
	assert.JSONEq(t, sampleRunningSummary, string(got.RunningSummary))

	schematest.Accepts(t, s, `{"summary":"Quiet","topics":[],"running_summary":{"active_topics":[],"recent_decisions":[],"channel_dynamics":"","open_questions":[]}}`)
	schematest.Refuses(t, s, `{"summary":"Busy","topics":["Rollout"],"running_summary":`+sampleRunningSummary+`}`)
	schematest.Refuses(t, s, `{"summary":"Busy","topics":null,"running_summary":`+sampleRunningSummary+`}`)
	for _, bad := range [][2]string{
		{`"importance":"high"`, `"importance":"huge"`},
		{`"type":"handoff"`, `"type":"chat"`},
		{`"role":"initiator"`, `"role":"boss"`},
		{`"status":"in_progress"`, `"status":"open"`},
		{`"status":"open"`, `"status":"done"`},
	} {
		schematest.Refuses(t, s, strings.Replace(sample, bad[0], bad[1], 1))
	}
}

func TestReplySchemas_ChannelBatch(t *testing.T) {
	s := ReplySchemas()["digest.channel_batch"]
	sample := `{"items":[{"channel_id":"C1","summary":"Busy day","topics":` + sampleTopics +
		`,"running_summary":` + sampleRunningSummary + `}]}`
	schematest.Full(t, s, sample)

	got, err := parseBatchDigestResult(sample)
	require.NoError(t, err)
	require.Len(t, got, 1)
	schematest.Filled(t, got, "topics.decisions.channel_id")
	assert.JSONEq(t, sampleRunningSummary, string(got[0].RunningSummary))

	schematest.Accepts(t, s, `{"items":[]}`)
	empty, err := parseBatchDigestResult(`{"items":[]}`)
	require.NoError(t, err)
	assert.Empty(t, empty)
	schematest.Refuses(t, s, `[]`)
	schematest.Refuses(t, s, `{"items":[{"channel_id":"C1","summary":"Busy","topics":["Rollout"],"running_summary":`+sampleRunningSummary+`}]}`)
}
