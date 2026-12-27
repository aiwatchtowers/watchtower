package customtracks

import (
	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/replyschema"
)

// eventDecision is the shape of aiEvent.Decision, stored as raw JSON.
type eventDecision struct {
	Text       string `json:"text"`
	By         string `json:"by"`
	Importance string `json:"importance"`
}

// eventAction holds the fields of every aiEvent.ProposedAction, stored as raw
// JSON; actionSchema gives each type only its own.
type eventAction struct {
	Type     string `json:"type"`
	Reason   string `json:"reason"`
	Status   string `json:"status"`
	Progress int    `json:"progress"`
	Note     string `json:"note"`
	Text     string `json:"text"`
}

// ReplySchemas returns the reply schema of each of the package's calls a local
// model may run, by call tag.
func ReplySchemas() map[string]*jsonschema.Schema {
	return map[string]*jsonschema.Schema{
		"customtrack.run":       scanSchema(),
		"customtrack.shortlist": shortlistSchema(),
	}
}

func scanSchema() *jsonschema.Schema {
	s := replyschema.For[aiOutput]()
	// The prompt's list, then the other types a watch recipe's extra items
	// carry (automations.TrackScanSourceTypes).
	replyschema.Enum(s, "events.source_type",
		"digest", "track", "inbox", "slack", "jira", "calendar", "decision", "email", "linear")

	decision := replyschema.For[eventDecision]()
	replyschema.Enum(decision, "importance", "high", "medium", "low")
	replyschema.Set(s, "events.decision", decision)

	status := actionSchema("update_status", "progress", "note", "text")
	replyschema.Enum(status, "status", "todo", "in_progress", "blocked", "done", "dismissed", "snoozed")
	progress := actionSchema("update_progress", "status", "note", "text")
	percent := replyschema.At(progress, "progress")
	percent.Minimum, percent.Maximum = jsonschema.Ptr(0.0), jsonschema.Ptr(100.0)
	replyschema.Set(s, "events.proposed_action", &jsonschema.Schema{AnyOf: []*jsonschema.Schema{
		status,
		progress,
		actionSchema("update_notes", "status", "progress", "text"),
		actionSchema("add_sub_item", "status", "progress", "note"),
	}})

	replyschema.Optional(s, "events.detail", "events.decision", "events.proposed_action")
	return s
}

func actionSchema(kind string, others ...string) *jsonschema.Schema {
	s := replyschema.For[eventAction]()
	replyschema.Enum(s, "type", kind)
	replyschema.Drop(s, others...)
	return s
}

func shortlistSchema() *jsonschema.Schema {
	s := replyschema.For[shortlistOutput]()
	replyschema.Enum(s, "refs.kind", "digest", "track", "inbox")
	return s
}
