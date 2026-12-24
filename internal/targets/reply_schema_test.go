package targets

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/replyschema/schematest"
)

func TestReplySchemas_Extract(t *testing.T) {
	s := ReplySchemas()[digest.SourceLight]
	sample := `{"extracted":[{"text":"Ship it","intent":"The release waits","level":"custom","custom_label":"Sprint 1",` +
		`"level_confidence":0.85,"period_start":"2026-01-01","period_end":"2026-01-14","priority":"high",` +
		`"due_date":"2026-01-10T12:00","parent_id":5,"sub_items":[{"text":"Write the test"}],` +
		`"secondary_links":[{"target_id":7,"relation":"blocks","confidence":0.7},` +
		`{"external_ref":"jira:ENG-1","relation":"related","confidence":0.6}]}],"omitted_count":2,"notes":"Two more"}`
	schematest.Full(t, s, sample, "extracted.intent", "extracted.secondary_links.confidence", "notes")

	var raw aiExtractResponse
	require.NoError(t, json.Unmarshal([]byte(sample), &raw))
	schematest.Filled(t, raw)

	got, err := parseExtractResponse(sample, []db.Target{{ID: 5}, {ID: 7}}, nil)
	require.NoError(t, err)
	require.Len(t, got.Extracted, 1)
	assert.Equal(t, int64(5), got.Extracted[0].ParentID.Int64)
	assert.Len(t, got.Extracted[0].SubItems, 1)
	assert.Len(t, got.Extracted[0].SecondaryLinks, 2)

	schematest.Accepts(t, s, strings.Replace(sample, `"parent_id":5`, `"parent_id":null`, 1))
	schematest.Accepts(t, s, `{"extracted":[],"omitted_count":0}`)
	for _, bad := range [][2]string{
		{`"level":"custom"`, `"level":"year"`},
		{`"priority":"high"`, `"priority":"urgent"`},
		{`"relation":"blocks"`, `"relation":"needs"`},
		{`"target_id":7,`, `"target_id":7,"external_ref":"jira:ENG-1",`}, // never both
		{`"target_id":7,`, ``},
	} {
		schematest.Refuses(t, s, strings.Replace(sample, bad[0], bad[1], 1))
	}
}
