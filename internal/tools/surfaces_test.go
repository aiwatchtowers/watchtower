package tools_test

import (
	"os"
	"slices"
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
	for _, s := range []string{"main", "target", "automation_editor", "inbox_tuning", "watchman", "orchestrator"} {
		assert.True(t, tools.KnownChatSurface(s), s)
	}
	for _, s := range []string{"automation", "inbox", "project", "tuning", "nope", ""} {
		assert.False(t, tools.KnownChatSurface(s), s)
	}
}

// The chat surfaces and their order are pinned: the inbox Tune chat
// (spec 2026-11-28-inbox-redesign-design §4), then the Watchman chat (ask
// #2332), then the project console chat (#2731); the retired Analytics tuning
// chat (#1135) is gone from the list.
func TestChatSurfaces_PinnedOrder(t *testing.T) {
	assert.Equal(t, []string{"main", "target", "automation_editor", "inbox_tuning", "watchman", "orchestrator"}, tools.ChatSurfaces())
	assert.Equal(t, "inbox_tuning", tools.SurfaceInboxTuning)
	assert.True(t, tools.KnownChatSurface(tools.SurfaceInboxTuning))
}

// Every full chat surface carries one tool set (spec
// 2026-12-03-chat-workbench-parity-design §1, D1). Since ask #2332 the two
// lists differ by exactly the narrow surfaces: both are pinned whole.
func TestAllChatSurfaces_FullSetChats(t *testing.T) {
	assert.Equal(t, []string{"main", "target", "automation_editor", "inbox_tuning"}, tools.AllChatSurfaces())
	assert.Equal(t, append(tools.AllChatSurfaces(), "watchman", "orchestrator"), tools.ChatSurfaces())
	for _, s := range tools.ChatSurfaces() {
		assert.Equal(t, !slices.Contains(tools.AllChatSurfaces(), s), tools.NarrowSurface(s), s)
	}
}
