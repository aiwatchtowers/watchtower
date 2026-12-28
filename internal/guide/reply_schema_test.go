package guide

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/replyschema/schematest"
)

func TestReplySchemas_Reduce(t *testing.T) {
	s := ReplySchemas()["people.reduce"]
	sample := `{"summary":"Works on the rollout","communication_style":"driver","decision_role":"approver",` +
		`"highlights":["Unblocked the release"],"accomplishments":["Shipped it"],"communication_guide":"Write in the channel",` +
		`"decision_style":"Asks for data","tactics":["If late, then ask for a date"]}`
	schematest.Full(t, s, sample)

	got, err := parsePeopleCardResult(sample)
	require.NoError(t, err)
	schematest.Filled(t, got)

	schematest.Accepts(t, s, `{"summary":"Too few situations","communication_style":"observer","decision_role":"observer",`+
		`"highlights":[],"accomplishments":[],"communication_guide":"","decision_style":"","tactics":[]}`)
	schematest.Refuses(t, s, strings.Replace(sample, `"driver"`, `"leader"`, 1))
	schematest.Refuses(t, s, strings.Replace(sample, `"approver"`, `"boss"`, 1))
}
