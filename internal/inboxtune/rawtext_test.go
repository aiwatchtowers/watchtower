package inboxtune

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/tools"
)

// A card's title may quote a source kept on this Mac, whichever one it is.
func TestInboxOverview_HidesTitlesWhenASourceIsKept(t *testing.T) {
	f := newFixture(t)
	f.automation(t, 1, "standup", "Standup digest")
	f.output(t, 1, "inbox", time.Hour, press{})
	var hidden []string
	f.reg.SetHiddenSources(func() []string { return hidden })

	card := func() map[string]any {
		out, err := f.call(t, "inbox_overview", `{}`)
		require.NoError(t, err)
		cards := out["cards"].([]any)
		require.Len(t, cards, 1)
		return cards[0].(map[string]any)
	}
	assert.Equal(t, "Card of 1", card()["title"])

	hidden = []string{"email"}
	c := card()
	assert.Equal(t, tools.KeptOnThisMac("email"), c["title"])
	assert.Equal(t, "Standup digest", c["automation"], "the automation's name stays")
}
