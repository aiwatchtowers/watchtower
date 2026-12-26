package catchup

import (
	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/replyschema"
)

// ReplySchemas returns the reply schema of each of the package's calls a local
// model may run, by call tag.
func ReplySchemas() map[string]*jsonschema.Schema {
	s := replyschema.For[composeResult]()
	replyschema.Enum(s, "topics.priority", "high", "medium", "low")
	replyschema.Enum(s, "needs_you.kind", "mention", "dm", "email", "track", "target_due")
	// An entry that cites nothing is dropped.
	for _, refs := range []string{"topics.refs", "decisions.refs", "meetings.refs", "needs_you.refs"} {
		replyschema.NonEmpty(s, refs)
	}
	return map[string]*jsonschema.Schema{"catchup.compose": s}
}
