package memory

import (
	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/prompts"
	"watchtower/internal/replyschema"
)

// ReplySchemas returns the reply schema of each of the package's calls a local
// model may run, by call tag.
func ReplySchemas() map[string]*jsonschema.Schema {
	return map[string]*jsonschema.Schema{
		extractSource:                      episodesSchema(),
		extractBatchSource:                 episodesSchema(),
		prompts.MemoryExtractEmailEpisodes: episodesSchema(),
		renderChannelDigestSource:          renderedDigestSchema(),
	}
}

func episodesSchema() *jsonschema.Schema {
	s := replyschema.For[extractedEpisode]()
	// An episode without refs fails its whole batch (splitMalformed).
	replyschema.NonEmpty(s, "refs")
	replyschema.Optional(s, "entity_hints")
	return replyschema.List(s)
}

func renderedDigestSchema() *jsonschema.Schema {
	s := replyschema.For[renderedDigest]()
	// Only a cross-channel digest names a decision's channel.
	replyschema.Drop(s, "topics.decisions.channel_id")
	replyschema.Enum(s, "topics.decisions.importance", "high", "medium", "low")
	replyschema.Enum(s, "topics.action_items.status", "open", "done")
	// The prompt wants situations empty. An enum of [] says that in a form
	// every grammar compiler takes; a zero maxItems is not safe in all.
	replyschema.Set(s, "topics.situations", &jsonschema.Schema{Type: "array", Enum: []any{[]any{}}})
	return s
}
