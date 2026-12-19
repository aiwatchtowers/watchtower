package cmd

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/db"
)

// A chat with a context type (idea, track, meeting, ...) is refused by
// artifact_edit, so its prompt must not offer the tool; a plain main chat gets it.
func TestSessionPrompt_ArtifactEditOnlyWithoutAContextType(t *testing.T) {
	cfg := &config.Config{ActiveWorkspace: "ws", AI: config.AIConfig{Provider: "claude"}}
	for name, tc := range map[string]struct {
		contextType string
		want        bool
	}{"no context type": {"", true}, "a context type": {"track", false}} {
		t.Run(name, func(t *testing.T) {
			opts := sessionPromptOptions(cfg, "main", 0, time.Now(), chat.ClaudeAIPrompt{})
			opts = withConversationContext(opts, &db.ChatConversation{ContextType: tc.contextType})
			got, err := chat.BuildSystemPrompt(context.Background(), db.OpenTestDB(t), cfg, opts)
			require.NoError(t, err)
			if tc.want {
				assert.Contains(t, got, "artifact_edit")
			} else {
				assert.NotContains(t, got, "artifact_edit")
			}
		})
	}
}
