package reactioncmd

import (
	"slices"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/prompts"
	"watchtower/internal/replyschema"
	"watchtower/internal/tools"
)

// commandArgs is the arguments argGuide describes for each tool. A tool's own
// input schema holds more: fields only another surface may set (parent_id) and
// ones filled in when the proposal is recorded (effect_key).
var commandArgs = map[string][]string{
	"create_target": {"text", "intent", "priority", "reason"},
	toolJiraIssue:   {"project_key", "issue_type", "summary", "description", "reason"},
	toolLinearIssue: {"team", "account_id", "title", "description", "priority", "reason"},
	"create_track":  {"text", "context", "reason"},
	"create_idea":   {"title", "essence", "reason"},
	"remind_me":     {"remind_at", "note", "reason"},
	"brief_context": {"summary", "reason"},
}

// commandPriorities is the priority values argGuide lists for each tool.
var commandPriorities = map[string][]string{
	"create_target": {"high", "medium", "low"},
	toolLinearIssue: {"urgent", "high", "medium", "low"},
}

// CommandSchema is the reply schema of one compose call: the arguments of the
// tool the prompt names. A tool argGuide does not describe gets its whole
// input schema.
func CommandSchema(tool *tools.Tool) *jsonschema.Schema {
	s := tool.InputSchema.CloneSchemas()
	args, listed := commandArgs[tool.Name]
	if !listed {
		return s
	}
	var others []string
	for name := range s.Properties {
		if !slices.Contains(args, name) {
			others = append(others, name)
		}
	}
	replyschema.Drop(s, others...)
	// Every compose call builds this schema, so a tool without the property
	// must not make Enum panic.
	if values := commandPriorities[tool.Name]; values != nil && s.Properties["priority"] != nil {
		replyschema.Enum(s, "priority", values...)
	}
	return s
}

// commandTools builds the tools a reaction may propose, for their schemas
// only: the issue tools get no client.
func commandTools() []*tools.Tool {
	return []*tools.Tool{
		tools.NewCreateTarget(), tools.NewCreateJiraIssue(nil), tools.NewCreateLinearIssue(nil),
		tools.NewCreateTrack(), tools.NewCreateIdea(), tools.NewRemindMe(), tools.NewBriefContext(),
	}
}

// ReplySchemas returns the reply schema of each of the package's calls a local
// model may run, by call tag. The command call's reply depends on the tool it
// builds, so its schema here takes any reaction tool's arguments; a caller
// that knows the tool must use CommandSchema, or the model may answer with
// another tool's arguments.
func ReplySchemas() map[string]*jsonschema.Schema {
	anyTool := &jsonschema.Schema{Type: "object"}
	for _, tool := range commandTools() {
		anyTool.AnyOf = append(anyTool.AnyOf, CommandSchema(tool))
	}
	return map[string]*jsonschema.Schema{prompts.ReactionCommand: anyTool}
}
