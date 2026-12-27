package ideas

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/prompts"
	"watchtower/internal/replyschema/schematest"
)

// decodeReply reads a reply the way both passes do.
func decodeReply(t *testing.T, reply string, into any) {
	t.Helper()
	raw, err := prompts.ExtractJSONObject(reply)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(raw), into))
}

func TestReplySchemas_DigestEmail(t *testing.T) {
	s := ReplySchemas()["ideas.digest_email"]
	sample := `{"topics":[{"title":"Rollout","summary":"It started",` +
		`"ideas":[{"text":"Try a canary","author":"Anna","ref":"gmail:1:t1"}],` +
		`"decisions":[{"text":"Use the queue","author":"Boris","ref":"gmail:1:t2"}]}]}`
	schematest.Full(t, s, sample)

	var got streamTopics
	decodeReply(t, sample, &got)
	schematest.Filled(t, got)

	schematest.Accepts(t, s, `{"topics":[]}`)
	schematest.Accepts(t, s, `{"topics":[{"title":"Rollout","summary":"It started","ideas":[],"decisions":[]}]}`)
	schematest.Refuses(t, s, `{"topics":null}`)
}

func TestReplySchemas_Consolidate(t *testing.T) {
	s := ReplySchemas()["ideas.consolidate"]
	const mention = `{"source":"slack","ref":"C1|1700000000.000100","quote":"Try it","author":"Anna","said_at":"2026-01-01"}`
	const optional = "ops.similar_to"
	newOp := func(op string) string {
		return `{"op":"` + op + `","title":"Canary","essence":"Roll out slowly","similar_to":42,"mentions":[` + mention + `]}`
	}
	attach := `{"op":"attach_mention","idea_id":17,"mention":` + mention + `}`
	sample := `{"ops":[` + newOp("new_idea") + `,` + newOp("new_decision") + `,` + newOp("new_note") + `,` + attach + `]}`
	schematest.Full(t, s, sample, optional, "ops.mentions.source", "ops.mention.source")

	var got consolidateResult
	decodeReply(t, sample, &got)
	require.Len(t, *got.Ops, 4)
	schematest.Filled(t, got)

	schematest.Accepts(t, s, `{"ops":[]}`)
	schematest.Refuses(t, s, `{"ops":null}`)
	schematest.Refuses(t, s, `{"ops":[`+strings.Replace(newOp("new_idea"), "new_idea", "attach_mention", 1)+`]}`)
	schematest.Refuses(t, s, `{"ops":[`+strings.Replace(attach, "attach_mention", "new_idea", 1)+`]}`)
	schematest.Refuses(t, s, `{"ops":[`+strings.Replace(newOp("new_idea"), "["+mention+"]", "[]", 1)+`]}`)
}
