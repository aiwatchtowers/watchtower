package cmd

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chatstore"
	"watchtower/internal/hub"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/inboxtune"
	"watchtower/internal/tools"
)

// resetAIQueryFlags puts every `ai query` flag (and the persistent ones it
// inherits) back to its default after the test parsed an argv into them.
func resetAIQueryFlags(t *testing.T) {
	t.Helper()
	oldConfig, oldWorkspace := flagConfig, flagWorkspace
	t.Cleanup(func() {
		aiQueryCmd.Flags().VisitAll(func(f *pflag.Flag) {
			if sv, ok := f.Value.(pflag.SliceValue); ok {
				_ = sv.Replace(nil) // Set(DefValue) cannot parse a slice's "[]"
			} else {
				_ = f.Value.Set(f.DefValue)
			}
			f.Changed = false
		})
		flagConfig, flagWorkspace = oldConfig, oldWorkspace
		aiQueryOwnerText, aiQueryRetryWithoutText = nil, false
	})
}

// TestTuneRunner_ToolTurnPassesTheRealBindingCheck: the hub's Tune child's
// argv, parsed by `ai query`'s own flags, passes the real binding check a
// tool-mode inbox_tuning turn must pass before stdin is read
// (checkComposedBinding), and names the conversation's folder and the compose
// mode the child checks against the conversation row.
func TestTuneRunner_ToolTurnPassesTheRealBindingCheck(t *testing.T) {
	resetAIQueryFlags(t)
	turn := handlers.TuneTurn{ConversationID: 12, ContextType: "inbox_tuning", ContextID: "7", TurnID: "hub-K1"}
	argv := hub.TuneArgv("zenith", "/hub/config.yaml", "/hub/watchtower.db", turn, true)
	require.Equal(t, []string{"ai", "query"}, argv[:2])
	require.NoError(t, aiQueryCmd.ParseFlags(argv[2:]))
	require.NoError(t, checkComposedBinding(aiFlagSurface, aiFlagConversation, aiFlagContextType))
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
	require.Equal(t, "zenith", flagWorkspace)
}

// TestTuneRunner_WatchmanTurnMountsItsSurface: the hub's Watchman child's
// argv, parsed by `ai query`'s own flags, is a tool turn of the watchman
// surface that passes the binding checks on its own target's chat and on no
// other; the surface has its spec set (TestAgent04_WatchmanChatMountsExactlyTheSpecSet).
func TestTuneRunner_WatchmanTurnMountsItsSurface(t *testing.T) {
	resetAIQueryFlags(t)
	database := openMCPTestDB(t)
	_, err := database.Exec(`INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at)
		VALUES (12, 'c', 'watchman_goal', '7', 1, 1), (13, 'c', 'watchman_goal', '8', 1, 1)`)
	require.NoError(t, err)
	turn := handlers.TuneTurn{ConversationID: 12, ContextType: "watchman_goal", ContextID: "7", TurnID: "hub-K1"}
	argv := hub.TuneArgv("zenith", "/hub/config.yaml", "/hub/watchtower.db", turn, true)
	require.NoError(t, aiQueryCmd.ParseFlags(argv[2:]))
	require.NoError(t, checkComposedBinding(aiFlagSurface, aiFlagConversation, aiFlagContextType))
	require.Equal(t, []string{"chat", tools.SurfaceWatchman, "watchman_goal", ""},
		[]string{aiFlagTools, aiFlagSurface, aiFlagCompose, aiFlagPurpose})
	require.NoError(t, checkNarrowContext(database, aiFlagSurface, aiFlagConversation, aiFlagContextID))
	require.Error(t, checkNarrowContext(database, aiFlagSurface, 13, aiFlagContextID))
}

// TestTuneRunner_ChildRunsInTheHubsWorkspace: with several workspaces
// holding a database and no active_workspace, the Tune child's argv run by
// the real CLI (a subprocess of the test binary: root.go's flags and
// pre-run, then `ai query`'s own workspace step; in-process it would leave
// SIGPIPE ignored for later tests) passes the workspace check only because
// it names the hub's workspace; without it the run is refused before any
// work.
func TestTuneRunner_ChildRunsInTheHubsWorkspace(t *testing.T) {
	home, configPath := workspaceInitHome(t)
	seedWorkspaceDB(t, home, "alpha")
	seedWorkspaceDB(t, home, "zenith")
	require.NoError(t, os.WriteFile(configPath, []byte("db:\n  schema_format: 2\nai:\n  provider: claude\n"), 0o600))
	dbPath := filepath.Join(t.TempDir(), "watchtower.db")
	turn := handlers.TuneTurn{ConversationID: 12, ContextType: "inbox_tuning", ContextID: "7", TurnID: "hub-K1"}
	run := func(workspace string) map[string]any {
		t.Helper()
		p := startRawCLI(t, []byte(`{"prompt":"hi","owner_text":"hi"}`), hub.TuneArgv(workspace, configPath, dbPath, turn, false)...)
		require.True(t, p.lines.Scan(), "no event (exit %v)", p.wait())
		var ev map[string]any
		require.NoError(t, json.Unmarshal(p.lines.Bytes(), &ev))
		require.NoError(t, p.wait())
		return ev
	}
	refused := run("")
	require.Equal(t, "error", refused["type"])
	require.Contains(t, fmt.Sprint(refused["message"], refused["error"]), "active_workspace is required")

	ran := run("zenith")
	// It got past the workspace check to the conversation itself (no chat
	// 12 in that database): a refusal of its own, never the config's.
	require.NotContains(t, fmt.Sprint(ran["message"], ran["error"]), "active_workspace")
	require.Equal(t, "not_found", ran["reason"], "%v", ran)
}

// The draft-only argv (a provider that is no CLI child) mounts no tools and
// so needs no binding.
func TestTuneRunner_DraftOnlyArgvHasNoTools(t *testing.T) {
	resetAIQueryFlags(t)
	argv := hub.TuneArgv("zenith", "/hub/config.yaml", "/hub/watchtower.db", handlers.TuneTurn{ConversationID: 12, ContextType: "inbox_tuning", ContextID: "7", TurnID: "hub-K1"}, false)
	require.NoError(t, aiQueryCmd.ParseFlags(argv[2:]))
	require.Empty(t, aiFlagTools)
	require.Equal(t, inboxtune.ContextType, aiFlagCompose)
}

// The chats the hub and the chat store treat as composed are the ones
// `ai query --compose` composes.
func TestTuneRunner_ComposedChatsAreComposeKinds(t *testing.T) {
	require.ElementsMatch(t, slices.Collect(maps.Keys(composeKinds)), chatstore.ComposedContextTypes)
}

// TestChat04_TuneArgvCarriesAttachmentIdsOnly: the hub's Watchman child
// gets its files as --attachment ids, parsed by `ai query`'s own flags,
// that pass the persist check; never a path, a name or the owner's text
// (CHAT-04).
//
// The project console's child (#3014 A1) gets them the same way.
func TestChat04_TuneArgvCarriesAttachmentIdsOnly(t *testing.T) {
	for _, contextType := range []string{"watchman_goal", "orchestrator"} {
		t.Run(contextType, func(t *testing.T) {
			resetAIQueryFlags(t)
			turn := handlers.TuneTurn{ConversationID: 12, ContextType: contextType, ContextID: "7", TurnID: "hub-K1",
				Text: "look at shot.png", AttachmentIDs: []int64{4, 5}}
			argv := hub.TuneArgv("zenith", "/hub/config.yaml", "/hub/watchtower.db", turn, true)
			require.NoError(t, aiQueryCmd.ParseFlags(argv[2:]))
			require.Equal(t, []int64{4, 5}, aiFlagAttachments)
			require.Equal(t, contextType, aiFlagCompose)
			require.NoError(t, checkQueryPersist())
			for _, a := range argv {
				require.NotContains(t, a, "shot.png")
				require.NotContains(t, a, "look at")
			}
		})
	}
}
