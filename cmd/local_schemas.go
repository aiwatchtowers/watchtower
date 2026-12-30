package cmd

import (
	"maps"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/briefing"
	"watchtower/internal/catchup"
	"watchtower/internal/customtracks"
	"watchtower/internal/digest"
	"watchtower/internal/guide"
	"watchtower/internal/ideas"
	"watchtower/internal/inboxsetup"
	"watchtower/internal/meeting"
	"watchtower/internal/memory"
	"watchtower/internal/reactioncmd"
	"watchtower/internal/targets"
	"watchtower/internal/tracks"
)

// localReplySchemas is the reply schema of every call a local model may run
// that answers with JSON of a fixed shape, by call tag.
func localReplySchemas() map[string]*jsonschema.Schema {
	all := map[string]*jsonschema.Schema{}
	for _, of := range []func() map[string]*jsonschema.Schema{
		digest.ReplySchemas, tracks.ReplySchemas, guide.ReplySchemas, memory.ReplySchemas,
		reactioncmd.ReplySchemas, ideas.ReplySchemas, meeting.ReplySchemas, briefing.ReplySchemas,
		customtracks.ReplySchemas, targets.ReplySchemas, catchup.ReplySchemas,
		inboxsetup.ReplySchemas,
	} {
		maps.Copy(all, of())
	}
	return all
}
