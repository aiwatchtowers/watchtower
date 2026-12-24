package briefing

import (
	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/replyschema"
)

// ReplySchemas returns the reply schema of each of the package's calls a local
// model may run, by call tag.
func ReplySchemas() map[string]*jsonschema.Schema {
	s := replyschema.For[BriefingResult]()
	replyschema.Enum(s, "attention.source_type",
		"track", "digest", "people", "inbox", "target", "project", "automation", "jira")
	replyschema.Enum(s, "attention.priority", "high", "medium")
	replyschema.Enum(s, "your_day.priority", "high", "medium", "low")
	replyschema.Optional(s, "your_day.ownership") // the prompt does not ask for it
	replyschema.Enum(s, "what_happened.item_type", "decision", "summary", "topic")
	replyschema.Enum(s, "what_happened.importance", "high", "medium", "low")
	replyschema.Require(s, "team_pulse.user_id")
	replyschema.Enum(s, "team_pulse.signal_type", "highlight", "conflict")
	replyschema.Enum(s, "coaching.category", "communication", "delegation", "conflict", "process")
	return map[string]*jsonschema.Schema{"briefing.daily": s}
}
