package cmd

import (
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"

	"watchtower/internal/hub"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/inboxtune"
)

// resetAIQueryFlags puts every `ai query` flag (and the persistent ones it
// inherits) back to its default after the test parsed an argv into them.
func resetAIQueryFlags(t *testing.T) {
	t.Helper()
	oldConfig := flagConfig
	t.Cleanup(func() {
		aiQueryCmd.Flags().VisitAll(func(f *pflag.Flag) {
			_ = f.Value.Set(f.DefValue)
			f.Changed = false
		})
		flagConfig = oldConfig
	})
}

// TestTuneRunner_ToolTurnPassesTheRealBindingCheck: the hub's Tune child's
// argv, parsed by `ai query`'s own flags, passes the real binding check a
// tool-mode inbox_tuning turn must pass before stdin is read
// (checkTuningBinding), and names the conversation's folder and the compose
// mode the child checks against the conversation row.
func TestTuneRunner_ToolTurnPassesTheRealBindingCheck(t *testing.T) {
	resetAIQueryFlags(t)
	turn := handlers.TuneTurn{ConversationID: 12, Folder: "7", TurnID: "hub-K1"}
	argv := hub.TuneArgv("/hub/config.yaml", "/hub/watchtower.db", turn, true)
	require.Equal(t, []string{"ai", "query"}, argv[:2])
	require.NoError(t, aiQueryCmd.ParseFlags(argv[2:]))
	require.NoError(t, checkTuningBinding(aiFlagSurface, aiFlagConversation, aiFlagContextType))
	require.Equal(t, "chat", aiFlagTools)
	require.Equal(t, inboxtune.ContextType, aiFlagContextType)
	require.Equal(t, "7", aiFlagContextID)
	require.Equal(t, inboxtune.ContextType, aiFlagCompose)
	require.True(t, aiFlagPersist && aiFlagPromptStdin && aiFlagOwnerInstructions)
	require.Equal(t, "v2", aiFlagEvents)
	require.Equal(t, "hub-K1", aiFlagTurn)
	require.Equal(t, int64(12), aiFlagConversation)
	require.Equal(t, "/hub/watchtower.db", aiFlagDBPath)
	require.Equal(t, "/hub/config.yaml", flagConfig)
	require.Equal(t, "inbox_tune.chat", aiFlagPurpose)
}

// The draft-only argv (a provider that is no CLI child) mounts no tools and
// so needs no binding.
func TestTuneRunner_DraftOnlyArgvHasNoTools(t *testing.T) {
	resetAIQueryFlags(t)
	argv := hub.TuneArgv("/hub/config.yaml", "/hub/watchtower.db", handlers.TuneTurn{ConversationID: 12, Folder: "7", TurnID: "hub-K1"}, false)
	require.NoError(t, aiQueryCmd.ParseFlags(argv[2:]))
	require.Empty(t, aiFlagTools)
	require.Equal(t, inboxtune.ContextType, aiFlagCompose)
}
