package briefing

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/replyschema/schematest"
)

func TestReplySchemas_Daily(t *testing.T) {
	s := ReplySchemas()["briefing.daily"]
	sample := `{"attention":[{"text":"The rollout","source_type":"jira","source_id":"ENG-1","priority":"high","reason":"Due today","suggest_target":true}],` +
		`"your_day":[{"text":"Write the test","track_id":1,"target_id":2,"due_date":"2026-01-01","priority":"low","status":"active","ownership":"mine"}],` +
		`"what_happened":[{"text":"It started","digest_id":3,"channel_name":"#general","item_type":"decision","importance":"medium"}],` +
		`"team_pulse":[{"text":"Shipped it","user_id":"U1","signal_type":"highlight","detail":"On time"}],` +
		`"coaching":[{"text":"Ask early","related_user_id":"U1","category":"process"}]}`
	schematest.Full(t, s, sample, "attention.source_id", "attention.suggest_target",
		"your_day.track_id", "your_day.target_id", "your_day.due_date", "your_day.ownership",
		"what_happened.digest_id", "team_pulse.user_id", "coaching.related_user_id")

	got, err := parseBriefingResult(sample)
	require.NoError(t, err)
	schematest.Filled(t, got)

	schematest.Accepts(t, s, `{"attention":[],"your_day":[],"what_happened":[],"team_pulse":[],"coaching":[]}`)
	for _, source := range []string{"track", "digest", "people", "inbox", "target", "project", "automation"} {
		schematest.Accepts(t, s, strings.Replace(sample, `"jira"`, `"`+source+`"`, 1))
	}
	for _, bad := range [][2]string{
		{`"jira"`, `"mail"`},
		{`"priority":"high"`, `"priority":"low"`}, // attention is high or medium
		{`"priority":"low"`, `"priority":"none"`},
		{`"item_type":"decision"`, `"item_type":"event"`},
		{`"importance":"medium"`, `"importance":"none"`},
		{`"highlight"`, `"volume_drop"`},
		{`"process"`, `"mood"`},
	} {
		schematest.Refuses(t, s, strings.Replace(sample, bad[0], bad[1], 1))
	}
}
