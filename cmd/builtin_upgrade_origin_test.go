package cmd

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/db"
)

// `tracks create` and `tracks scan` make and run watch recipes also before the
// daemon's first start, and so before the move. Deleting one pauses its track:
// the move takes the instruction of a paused track as of unknown origin.
func TestCustomTracksUpgrade_InstructionOfADeletedRecipe(t *testing.T) {
	c := newC3CLI(t)
	legacy := c.customTrack(t, db.Track{Text: "Hiring", Instruction: "watch the hiring"})
	watched, a := c.watchedTrack(t, "watch the refund")
	require.NoError(t, c.d.DeleteIdleAutomation(a.ID, db.NoPushBase, time.Now()))

	require.True(t, c.upgradeAll(t)[customTracksID])
	assert.True(t, automations.InstructionOriginUnknown(c.d, c.recipeOf(t, watched)))
	assert.False(t, automations.InstructionOriginUnknown(c.d, c.recipeOf(t, legacy)))
}
