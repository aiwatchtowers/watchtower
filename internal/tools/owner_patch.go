package tools

import (
	"encoding/json"
	"fmt"
)

// OwnerPatch is patch as the owner's approve of row id sends it: the answer
// to an OwnerCard (a browser grant or sign-in) is marked as the owner's,
// since such a card refuses an answer that does not say who gave it
// (BROWSER-04). Only the entry points behind the owner's own click or
// confirmation call it: `watchtower actions approve` and the app's socket. A
// mark already there stays, and every other patch comes back as it is.
func (r *Registry) OwnerPatch(id int64, patch json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(patch, &fields) != nil || fields == nil {
		return patch, nil //nolint:nilerr // none, or one the approve itself refuses
	}
	row, err := r.db.GetAgentAction(id)
	if err != nil {
		return nil, fmt.Errorf("reading action #%d: %w", id, err)
	}
	if row == nil {
		return patch, nil
	}
	if t, ok := r.Get(row.Tool); !ok || !t.OwnerCard {
		return patch, nil
	}
	if _, marked := fields["answered_by"]; marked {
		return patch, nil
	}
	fields["answered_by"] = json.RawMessage(`"owner"`)
	return json.Marshal(fields)
}
