package catchup

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/replyschema/schematest"
)

func TestReplySchemas_Compose(t *testing.T) {
	s := ReplySchemas()["catchup.compose"]
	sample := `{"tldr":"The rollout started",` +
		`"topics":[{"title":"Rollout","narrative":"It started","priority":"high","refs":["digests#1"]}],` +
		`"decisions":[{"text":"Use the queue","refs":["decisions#2"]}],` +
		`"meetings":[{"title":"Sync","summary":"Planned it","refs":["recaps#3"]}],` +
		`"needs_you":[{"text":"Answer Anna","kind":"dm","refs":["inbox#4"]}]}`
	schematest.Full(t, s, sample)

	got, err := parseCompose(sample)
	require.NoError(t, err)
	schematest.Filled(t, got)

	schematest.Accepts(t, s, `{"tldr":"Quiet","topics":[],"decisions":[],"meetings":[],"needs_you":[]}`)
	for _, bad := range [][2]string{
		{`"priority":"high"`, `"priority":"urgent"`},
		{`"kind":"dm"`, `"kind":"call"`},
		// An entry with no refs is dropped.
		{`["digests#1"]`, `[]`},
		{`["decisions#2"]`, `[]`},
		{`["recaps#3"]`, `[]`},
		{`["inbox#4"]`, `[]`},
	} {
		schematest.Refuses(t, s, strings.Replace(sample, bad[0], bad[1], 1))
	}
}
