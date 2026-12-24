package targets

import (
	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/digest"
	"watchtower/internal/replyschema"
)

// ReplySchemas returns the reply schema of each of the package's calls a local
// model may run, by call tag. Extraction runs under the shared light tag and
// is its only user.
func ReplySchemas() map[string]*jsonschema.Schema {
	s := replyschema.For[aiExtractResponse]()
	replyschema.Optional(s, "notes", "extracted.intent")
	replyschema.Enum(s, "extracted.level", "quarter", "month", "week", "day", "custom")
	replyschema.Enum(s, "extracted.priority", "high", "medium", "low")

	// A link names a target or an external ref, never both.
	links := replyschema.At(s, "extracted.secondary_links")
	replyschema.Enum(links.Items, "relation", "contributes_to", "blocks", "related", "duplicates")
	replyschema.Optional(links.Items, "confidence")
	external := links.Items.CloneSchemas()
	replyschema.Drop(external, "target_id")
	target := links.Items
	replyschema.Drop(target, "external_ref")
	replyschema.Set(target, "target_id", &jsonschema.Schema{Type: "integer"})
	links.Items = &jsonschema.Schema{AnyOf: []*jsonschema.Schema{target, external}}

	return map[string]*jsonschema.Schema{digest.SourceLight: s}
}
