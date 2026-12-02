package inboxtune

import (
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/tools"
)

var updateGoldens = flag.Bool("update", false, "rewrite the system prompt goldens")

// TestInboxTuneCompose_SystemPromptMatchesGolden: the Tune system prompt,
// with tools and draft-only, is the text Task 19's InboxTuningChatSurface
// sent (testdata/system_{tools,draft}.txt): the surface's rules, the
// inbox_tuning actions contract with tools only, then the questions
// contract.
func TestInboxTuneCompose_SystemPromptMatchesGolden(t *testing.T) {
	for _, c := range []struct {
		file  string
		tools bool
	}{{"system_tools.txt", true}, {"system_draft.txt", false}} {
		t.Run(c.file, func(t *testing.T) {
			got := SystemPrompt(c.tools)
			path := filepath.Join("testdata", c.file)
			if *updateGoldens {
				require.NoError(t, os.WriteFile(path, []byte(got), 0o600))
			}
			want, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, string(want), got)
			assert.Contains(t, got, chat.QuestionsContract())
			if c.tools {
				assert.Contains(t, got, chat.ActionsContract(tools.SurfaceInboxTuning))
			} else {
				assert.NotContains(t, got, "propose_inbox_route", "a draft-only turn is told of no tool")
			}
		})
	}
}

// TestInboxTuneCompose_TurnBlockNamesTheFolder: the per-turn block names the
// folder the conversation started in; with tools it says which argument
// reads it.
func TestInboxTuneCompose_TurnBlockNamesTheFolder(t *testing.T) {
	assert.Equal(t, "=== INBOX ===\nOpen folder: 3 (inbox_overview reads it as open_folder_id)", TurnBlock("3", true))
	assert.Equal(t, "=== INBOX ===\nOpen folder: 3", TurnBlock("3", false))
}
