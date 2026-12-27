package tracks

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/replyschema/schematest"
)

func TestReplySchemas_ExtractBatch(t *testing.T) {
	s := ReplySchemas()["tracks.extract_batch"]
	const (
		tags         = `["release"]`
		options      = `[{"option":"Queue","supporters":["@anna"],"pros":"Simple","cons":"Slow"}]`
		participants = `[{"name":"@anna","user_id":"U1","stance":"For it"}]`
		refs         = `[{"ts":"1700000000.000100","channel_id":"C1","thread_ts":"1700000000.000000","author":"@anna","text":"Please check"}]`
		subItems     = `[{"text":"Write the test","status":"open"}]`
	)
	sample := `{"items":[{"channel_id":"C1","items":[{"existing_id":7,"status_hint":"done","text":"Check the rollout",` +
		`"context":"Asked twice","source_message_ts":"1700000000.000100","priority":"high","due_date":"2026-01-15",` +
		`"requester":{"name":"@anna","user_id":"U1"},"category":"task","blocking":"The release","tags":` + tags +
		`,"decision_summary":"Pick one","decision_options":` + options + `,"participants":` + participants +
		`,"source_refs":` + refs + `,"sub_items":` + subItems + `,"ownership":"mine","ball_on":"U1","owner_user_id":"U2"}]}]}`
	schematest.Full(t, s, sample, "items.items.source_refs.thread_ts")

	got, err := parseBatchTracksResult(sample)
	require.NoError(t, err)
	require.Len(t, got, 1)
	schematest.Filled(t, got)
	item := got[0].Items[0]
	assert.JSONEq(t, tags, jsonOrEmpty(item.Tags))
	assert.JSONEq(t, options, jsonOrEmpty(item.DecisionOptions))
	assert.JSONEq(t, participants, jsonOrEmpty(item.Participants))
	assert.JSONEq(t, refs, filterValidSourceRefs(jsonOrEmpty(item.SourceRefs)))
	assert.JSONEq(t, subItems, jsonOrEmpty(item.SubItems))

	// A new track of an unknown requester.
	schematest.Accepts(t, s, strings.NewReplacer(`"existing_id":7`, `"existing_id":null`,
		`"status_hint":"done"`, `"status_hint":""`,
		`{"name":"@anna","user_id":"U1"},"category"`, `null,"category"`).Replace(sample))
	schematest.Accepts(t, s, `{"items":[]}`)
	empty, err := parseBatchTracksResult(`{"items":[]}`)
	require.NoError(t, err)
	assert.Empty(t, empty)
	schematest.Refuses(t, s, `[]`)
	for _, bad := range [][2]string{
		{`"priority":"high"`, `"priority":"urgent"`},
		{`"category":"task"`, `"category":"chore"`},
		{`"ownership":"mine"`, `"ownership":"theirs"`},
		{`"status_hint":"done"`, `"status_hint":"active"`},
		{`"status":"open"`, `"status":"todo"`},
		{tags, `[1]`},
	} {
		schematest.Refuses(t, s, strings.Replace(sample, bad[0], bad[1], 1))
	}
}
