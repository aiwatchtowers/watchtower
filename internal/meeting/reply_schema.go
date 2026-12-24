package meeting

import (
	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/replyschema"
)

// ReplySchemas returns the reply schema of each of the package's calls a local
// model may run, by call tag.
func ReplySchemas() map[string]*jsonschema.Schema {
	return map[string]*jsonschema.Schema{
		"meeting.recap":    replyschema.For[RecapResult](),
		"meeting.chapters": chaptersSchema(),
		"meeting.prep":     prepSchema(),
	}
}

func chaptersSchema() *jsonschema.Schema {
	s := replyschema.For[ChaptersResult]()
	// ParseChapters rejects a reply with no chapter.
	replyschema.NonEmpty(s, "chapters")
	// ChapterActionItem also takes an object, the stored form: its
	// converted_target_id belongs to the Desktop app. The prompt asks for text.
	replyschema.At(s, "chapters.action_items").Items = &jsonschema.Schema{Type: "string"}
	return s
}

func prepSchema() *jsonschema.Schema {
	s := replyschema.For[MeetingPrepResult]()
	replyschema.Require(s, "context_gaps")
	replyschema.Enum(s, "talking_points.source_type", "track", "digest", "inbox", "task", "situation")
	replyschema.Enum(s, "talking_points.priority", "high", "medium", "low")
	replyschema.Enum(s, "open_items.type", "track", "inbox", "task")
	replyschema.Enum(s, "recommendations.category", "agenda", "format", "participants", "followup", "preparation")
	replyschema.Enum(s, "recommendations.priority", "high", "medium", "low")
	return s
}
