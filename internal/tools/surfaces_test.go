package tools_test

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/tools"
)

// The chat surface list is a Go↔Swift dual path: Swift's
// AssistantToolSurface.chatSurfaces reads the same fixture.
func TestChatSurfaces_MatchSharedFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/chat_surfaces.txt")
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	assert.Equal(t, lines, tools.ChatSurfaces())
}

func TestKnownChatSurface(t *testing.T) {
	for _, s := range []string{"main", "target", "automation_editor", "tuning", "inbox_tuning"} {
		assert.True(t, tools.KnownChatSurface(s), s)
	}
	for _, s := range []string{"automation", "inbox", "project", "nope", ""} {
		assert.False(t, tools.KnownChatSurface(s), s)
	}
}

// The chat surfaces and their order are pinned: the inbox Tune chat
// (spec 2026-11-28-inbox-redesign-design §4) comes last, after tuning.
func TestChatSurfaces_PinnedOrder(t *testing.T) {
	assert.Equal(t, []string{"main", "target", "automation_editor", "tuning", "inbox_tuning"}, tools.ChatSurfaces())
	assert.Equal(t, "inbox_tuning", tools.SurfaceInboxTuning)
	assert.True(t, tools.KnownChatSurface(tools.SurfaceInboxTuning))
}
