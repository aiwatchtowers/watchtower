package tracks

import (
	"maps"
	"slices"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/replyschema"
)

// itemJSON is the shape of the aiItem fields stored as raw JSON: the prompt
// and the Desktop's Track model agree on it.
type itemJSON struct {
	Tags            []string `json:"tags"`
	DecisionOptions []struct {
		Option     string   `json:"option"`
		Supporters []string `json:"supporters"`
		Pros       string   `json:"pros"`
		Cons       string   `json:"cons"`
	} `json:"decision_options"`
	Participants []struct {
		Name   string `json:"name"`
		UserID string `json:"user_id"`
		Stance string `json:"stance"`
	} `json:"participants"`
	SourceRefs []struct {
		TS        string `json:"ts"`
		ChannelID string `json:"channel_id"`
		// Absent for a message outside a thread.
		ThreadTS string `json:"thread_ts,omitempty"`
		Author   string `json:"author"`
		Text     string `json:"text"`
	} `json:"source_refs"`
	SubItems []struct {
		Text   string `json:"text"`
		Status string `json:"status"`
	} `json:"sub_items"`
}

// ReplySchemas returns the reply schema of each of the package's calls a local
// model may run, by call tag.
func ReplySchemas() map[string]*jsonschema.Schema {
	raw := replyschema.For[itemJSON]()
	replyschema.Enum(raw, "sub_items.status", "open", "done")

	s := replyschema.For[batchChannelResult]()
	for name, shape := range raw.Properties {
		replyschema.Set(s, "items."+name, shape)
	}
	replyschema.Enum(s, "items.status_hint", "", "done")
	replyschema.Enum(s, "items.priority", "high", "medium", "low")
	replyschema.Enum(s, "items.category", slices.Sorted(maps.Keys(validCategories))...)
	replyschema.Enum(s, "items.ownership", "mine", "delegated", "watching")
	return map[string]*jsonschema.Schema{"tracks.extract_batch": replyschema.List(s)}
}
