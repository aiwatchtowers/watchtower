package meeting

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/replyschema/schematest"
)

func TestReplySchemas_Recap(t *testing.T) {
	s := ReplySchemas()["meeting.recap"]
	sample := `{"summary":"Planned the rollout","key_decisions":["Use the queue"],"action_items":["Write the test"],` +
		`"open_questions":["Who tests it?"],"ideas":["Try a canary"]}`
	schematest.Full(t, s, sample)

	var got RecapResult
	require.NoError(t, json.Unmarshal([]byte(cleanJSON(sample)), &got))
	schematest.Filled(t, got)

	schematest.Accepts(t, s, `{"summary":"Short call","key_decisions":[],"action_items":[],"open_questions":[],"ideas":[]}`)
}

func TestReplySchemas_Chapters(t *testing.T) {
	s := ReplySchemas()["meeting.chapters"]
	sample := `{"overall_summary":"Planned the rollout","chapters":[{"title":"Start","start_sec":1,"end_sec":90.5,` +
		`"participants":["Speaker 1"],"summary":"Opening","decisions":["Use the queue"],"action_items":["Write the test"],` +
		`"open_questions":["Who tests it?"]}]}`
	schematest.Full(t, s, sample)

	got, err := ParseChapters([]byte(cleanJSON(sample)))
	require.NoError(t, err)
	// The Desktop app writes converted_target_id, never the model.
	schematest.Filled(t, got, "chapters.action_items.converted_target_id")
	assert.Equal(t, "Write the test", got.Chapters[0].ActionItems[0].Text)

	schematest.Accepts(t, s, `{"overall_summary":"Short","chapters":[{"title":"All","start_sec":0,"end_sec":5,"participants":[],`+
		`"summary":"","decisions":[],"action_items":[],"open_questions":[]}]}`)
	// ParseChapters rejects a reply with no chapter.
	schematest.Refuses(t, s, `{"overall_summary":"Short","chapters":[]}`)
	schematest.Refuses(t, s, strings.Replace(sample, `["Write the test"]`, `[{"text":"Write the test","converted_target_id":1}]`, 1))
}

func TestReplySchemas_Prep(t *testing.T) {
	s := ReplySchemas()["meeting.prep"]
	sample := `{"event_id":"e1","title":"Sync","start_time":"2026-01-01T10:00:00Z",` +
		`"talking_points":[{"text":"The rollout","source_type":"track","source_id":"1","priority":"high"}],` +
		`"open_items":[{"text":"The test","type":"task","id":"2","person_name":"@anna","person_id":"U1"}],` +
		`"people_notes":[{"user_id":"U1","name":"@anna","communication_tip":"Bring data","recent_context":"Leads the rollout"}],` +
		`"suggested_prep":["Read the plan"],` +
		`"recommendations":[{"text":"Add an agenda","category":"agenda","priority":"medium"}],` +
		`"context_gaps":["No agenda"]}`
	schematest.Full(t, s, sample)

	var got MeetingPrepResult
	require.NoError(t, json.Unmarshal([]byte(cleanJSON(sample)), &got))
	schematest.Filled(t, got)

	empty := `{"event_id":"e1","title":"Sync","start_time":"","talking_points":[],"open_items":[],"people_notes":[],` +
		`"suggested_prep":[],"recommendations":[],"context_gaps":[]}`
	schematest.Accepts(t, s, empty)
	assert.True(t, hasPrepSection(cleanJSON(empty)))
	for _, bad := range [][2]string{
		{`"source_type":"track"`, `"source_type":"mail"`},
		{`"type":"task"`, `"type":"digest"`},
		{`"category":"agenda"`, `"category":"other"`},
		{`"priority":"high"`, `"priority":"urgent"`},
		{`"priority":"medium"`, `"priority":"urgent"`},
	} {
		schematest.Refuses(t, s, strings.Replace(sample, bad[0], bad[1], 1))
	}
}
