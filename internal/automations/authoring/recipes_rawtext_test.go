package authoring

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/tools"
)

// A watch recipe with an instruction of unknown origin is not read out while a
// source is kept; any other recipe is the owner's own text.
func TestGetAutomation_HidesARecipeOfUnknownOrigin(t *testing.T) {
	d := openRunsTestDB(t)
	id := seedRunsAutomation(t, d, "personal", 0, "digest")
	b := tools.Binding{Surface: "main", ConversationID: 1}
	read := func(text string, b tools.Binding, sources ...string) string {
		_, err := d.Exec(`UPDATE automations SET recipe_text = ? WHERE id = ?`, text, id)
		require.NoError(t, err)
		return rawRead(t, d, NewGetAutomation(Deps{DB: d}), `{"automation":"`+strconv.FormatInt(id, 10)+`"}`, b, sources...)
	}
	marked := automations.InstructionOriginLine + "\n" + rawMarker
	assert.Contains(t, read(marked, b), rawMarker)
	assert.Contains(t, read(rawMarker, b, "meetings"), rawMarker)
	hidden := read(marked, b, "meetings")
	assert.NotContains(t, hidden, rawMarker)
	assert.Contains(t, hidden, tools.KeptOnThisMac("meetings"))
	b.LocalModel = true
	assert.Contains(t, read(marked, b, "meetings"), rawMarker)
}
