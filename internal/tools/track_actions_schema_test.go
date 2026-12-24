package tools

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/customtracks"
	"watchtower/internal/replyschema"
)

// A local model writes a scan's proposed change by a schema that customtracks
// describes by hand: every change it allows must be one this package reads and
// admits. The changes are built from the schema, so a new kind, field or value
// there is checked too.
func TestTrackChange_AdmitsWhatTheScanSchemaAllows(t *testing.T) {
	action := replyschema.At(customtracks.ReplySchemas()["customtrack.run"], "events.proposed_action")
	var kinds, statuses []string
	for _, variant := range action.AnyOf {
		kind := variant.Properties["type"].Enum[0].(string)
		kinds = append(kinds, kind)
		for _, change := range schemaChanges(variant) {
			raw, err := json.Marshal(change)
			require.NoError(t, err)

			var c struct {
				trackChange
				Reason string `json:"reason"` // shown to the owner, not read
			}
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			require.NoError(t, dec.Decode(&c), "%s", raw)
			assert.NoError(t, checkTrackChange(c.trackChange), "%s", raw)
			if kind == "update_status" {
				statuses = append(statuses, c.Status)
			}
		}
	}
	assert.ElementsMatch(t, []string{"update_status", "update_progress", "update_notes", "add_sub_item"}, kinds)
	assert.ElementsMatch(t, trackStatuses, statuses)
}

// schemaChanges returns objects that together hold every enum value and both
// number bounds the object schema s allows.
func schemaChanges(s *jsonschema.Schema) []map[string]any {
	changes := []map[string]any{{}}
	for name, p := range s.Properties {
		values := p.Enum
		switch {
		case values != nil:
		case p.Type == "integer":
			values = []any{int(*p.Minimum), int(*p.Maximum)}
		default:
			values = []any{"Some text"}
		}
		var next []map[string]any
		for _, change := range changes {
			for _, v := range values {
				with := map[string]any{name: v}
				for k, old := range change {
					with[k] = old
				}
				next = append(next, with)
			}
		}
		changes = next
	}
	return changes
}
