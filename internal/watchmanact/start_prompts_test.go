package watchmanact

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/ownerlines"
	"watchtower/internal/sessionfeed"
)

// heSaid is what the reader takes as the owner's of a session's first prompt.
func heSaid(t *testing.T, prompt string) []db.OwnerLine {
	t.Helper()
	e, ok := sessionfeed.ClassifyUserText("e1", prompt)
	require.True(t, ok)
	e.At = time.Now()
	return ownerlines.Filter([]sessionfeed.Entry{e}, time.Time{})
}

// The first prompts Watchman writes are not the owner's lines.
func TestStartPrompts_WatchmansAreNotHis(t *testing.T) {
	t.Run("bringing an umbrella to the default branch", func(t *testing.T) {
		prompt := umbrellaBrief(12, "feature/x", "main")
		assert.Empty(t, heSaid(t, prompt))
		own := heSaid(t, prompt+"\nbut wait for me")
		require.Len(t, own, 1)
		assert.Equal(t, "but wait for me", own[0].Text)
		assert.Len(t, heSaid(t, "Bring the umbrella of #12 to main. Wait for me first."), 1, "his own words that begin like it")
	})
	t.Run("a stall restart", func(t *testing.T) {
		e := newRestartEnv(t)
		e.feedLines = []string{"owner: do not merge"}
		e.decide(e.stalledAfterThreePings())
		require.Len(t, e.placed(), 1)
		assert.Empty(t, heSaid(t, e.placed()[0].Brief))
	})
	t.Run("a fix", func(t *testing.T) {
		assert.Empty(t, heSaid(t, fixLine(conflictLine("main"), "task/export")))
	})
	t.Run("the next session after a hand-over", func(t *testing.T) {
		assert.Empty(t, heSaid(t, handoverBriefHead+"Left: the CSV import"))
	})
}
