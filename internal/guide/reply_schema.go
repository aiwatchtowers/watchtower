package guide

import (
	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/replyschema"
)

// ReplySchemas returns the reply schema of each of the package's calls a local
// model may run, by call tag.
func ReplySchemas() map[string]*jsonschema.Schema {
	s := replyschema.For[PeopleCardResult]()
	replyschema.Enum(s, "communication_style", "driver", "collaborator", "executor", "observer", "facilitator")
	replyschema.Enum(s, "decision_role", "decision-maker", "approver", "contributor", "observer", "blocker")
	return map[string]*jsonschema.Schema{"people.reduce": s}
}
