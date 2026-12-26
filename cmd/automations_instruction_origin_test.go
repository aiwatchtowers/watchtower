package cmd

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/automations/builtin"
	"watchtower/internal/automations/watch"
	"watchtower/internal/db"
)

// The owner sees that an edit added or dropped the mark, which only a marked
// recipe lists among its fields.
func TestDiffApprovalFields_InstructionOrigin(t *testing.T) {
	parse := func(text []byte, err error) *automations.Recipe {
		require.NoError(t, err)
		r, err := automations.ParseRecipe("watch-1", text, automations.Scope{Kind: automations.ScopePersonal})
		require.NoError(t, err)
		return r
	}
	plain := parse(watch.Render("Refund", "watch the refund"))
	marked := parse(watch.StartRecipe(db.Track{Text: "Refund", Instruction: "watch the refund"}))
	assert.Equal(t, []automationChangeJSON{{Field: "instruction_origin", New: "unknown"}}, diffApprovalFields(plain, marked))
	assert.Equal(t, []automationChangeJSON{{Field: "instruction_origin", Old: "unknown"}}, diffApprovalFields(marked, plain))
	assert.Empty(t, diffApprovalFields(marked, marked))
}

// The recipe of a watch made from the owner's own words has no mark.
func TestTracksCreate_InstructionOfKnownOrigin(t *testing.T) {
	c := newC3CLI(t, `{"title":"Refund decision","instruction":"watch the refund decision"}`)
	code, _, stderr := runCLI(t, "tracks", "create", "--text", "the refund for acme")
	require.Equal(t, 0, code, stderr)
	watches, err := c.d.ListSlotRecipes(string(builtin.SlotCustomTracks))
	require.NoError(t, err)
	require.Len(t, watches, 1)
	assert.False(t, automations.InstructionOriginUnknown(c.d, &watches[0]))
}
