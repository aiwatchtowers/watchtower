package customtracks

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/replyschema/schematest"
)

func TestReplySchemas_Run(t *testing.T) {
	s := ReplySchemas()["customtrack.run"]
	const decision = `{"text":"Use the queue","by":"@anna","importance":"high"}`
	event := func(action string) string {
		return `{"summary":"It started","detail":"On time","source_type":"digest","source_id":"3","source_refs":["https://example.com/1"],` +
			`"decision":` + decision + `,"proposed_action":` + action + `}`
	}
	actions := []string{
		`{"type":"update_status","reason":"Why","status":"blocked"}`,
		`{"type":"update_progress","reason":"Why","progress":40}`,
		`{"type":"update_notes","reason":"Why","note":"Started"}`,
		`{"type":"add_sub_item","reason":"Why","text":"Write the test"}`,
	}
	events := make([]string, len(actions))
	for i, a := range actions {
		events[i] = event(a)
	}
	sample := `{"events":[` + strings.Join(events, ",") + `]}`
	schematest.Full(t, s, sample, "events.detail", "events.decision", "events.proposed_action")

	got, err := parseScanOutput(sample)
	require.NoError(t, err)
	require.Len(t, got, len(actions))
	schematest.Filled(t, got)
	for i, ev := range got {
		assert.JSONEq(t, actions[i], rawJSONOrEmpty(ev.ProposedAction))
		assert.JSONEq(t, decision, rawJSONOrEmpty(ev.Decision))
	}

	schematest.Accepts(t, s, `{"events":[]}`)
	// A watch recipe's extra items reach the prompt under these types.
	for _, source := range automations.TrackScanSourceTypes {
		schematest.Accepts(t, s, strings.Replace(sample, `"source_type":"digest"`, `"source_type":"`+source+`"`, 1))
	}
	for _, bad := range []string{
		`{}`,
		`{"type":"delete","reason":"Why"}`,
		`{"type":"update_status","reason":"Why","status":"paused"}`,
		`{"type":"update_status","reason":"Why","progress":40}`,
		`{"type":"update_progress","reason":"Why","progress":140}`,
		`{"type":"update_progress","reason":"Why","progress":-1}`,
	} {
		schematest.Refuses(t, s, `{"events":[`+event(bad)+`]}`)
	}
	schematest.Refuses(t, s, strings.Replace(sample, `"source_type":"digest"`, `"source_type":"mail"`, 1))
	schematest.Refuses(t, s, strings.Replace(sample, `"importance":"high"`, `"importance":"huge"`, 1))
}

func TestReplySchemas_Shortlist(t *testing.T) {
	s := ReplySchemas()["customtrack.shortlist"]
	sample := `{"refs":[{"kind":"digest","id":1},{"kind":"track","id":2},{"kind":"inbox","id":3}]}`
	schematest.Full(t, s, sample)

	got, err := parseShortlistOutput(sample)
	require.NoError(t, err)
	assert.Equal(t, []titleRef{{"digest", 1}, {"track", 2}, {"inbox", 3}}, got)

	schematest.Accepts(t, s, `{"refs":[]}`)
	schematest.Refuses(t, s, `{"refs":[{"kind":"mail","id":1}]}`)
	schematest.Refuses(t, s, `{"refs":[{"kind":"digest","id":"1"}]}`)
}
