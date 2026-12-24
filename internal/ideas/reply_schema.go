package ideas

import (
	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/prompts"
	"watchtower/internal/replyschema"
)

// ReplySchemas returns the reply schema of each of the package's calls a local
// model may run, by call tag.
func ReplySchemas() map[string]*jsonschema.Schema {
	return map[string]*jsonschema.Schema{
		prompts.IdeasDigestEmail: replyschema.For[streamTopics](),
		prompts.IdeasConsolidate: consolidateSchema(),
	}
}

// consolidateSchema gives each kind of op only its own fields: an op with the
// other kind's is skipped or creates nothing.
func consolidateSchema() *jsonschema.Schema {
	s := replyschema.For[consolidateResult]()
	ops := replyschema.At(s, "ops")

	create := ops.Items.CloneSchemas()
	replyschema.Drop(create, "idea_id", "mention")
	replyschema.Enum(create, "op", "new_idea", "new_decision", "new_note")
	replyschema.Optional(create, "similar_to", "mentions.source")
	replyschema.NonEmpty(create, "mentions")

	attach := ops.Items
	replyschema.Drop(attach, "title", "essence", "similar_to", "mentions")
	replyschema.Enum(attach, "op", "attach_mention")
	mention := replyschema.For[mentionInput]() // never null here
	replyschema.Optional(mention, "source")
	replyschema.Set(attach, "mention", mention)

	ops.Items = &jsonschema.Schema{AnyOf: []*jsonschema.Schema{create, attach}}
	return s
}
