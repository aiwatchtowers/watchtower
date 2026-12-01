package chat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// embeddedReplayCase is one case of testdata/embedded_replay_cases.json,
// generated once from the Swift EmbeddedChatReplay.block; Swift's
// EmbeddedChatReplayFixtureTests reads the same file.
type embeddedReplayCase struct {
	Name         string `json:"name"`
	TurnID       string `json:"turn_id"`
	Prompt       string `json:"prompt"`
	Cap          int    `json:"cap"`
	HistoryTools bool   `json:"history_tools"`
	Rows         []struct {
		Role   string `json:"role"`
		Status string `json:"status"`
		Text   string `json:"text"`
		TurnID string `json:"turn_id"`
	} `json:"rows"`
	Want *string `json:"want"`
}

// TestEmbeddedReplay_MatchesTheSwiftCases: the Go port of the embedded
// chats' replay gives the Swift block byte for byte (chat.md:468: the
// history reads are named only on a chat that mounts them). The rows passed
// leave out the current turn's, as Compose passes them.
func TestEmbeddedReplay_MatchesTheSwiftCases(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "embedded_replay_cases.json"))
	require.NoError(t, err)
	var file struct {
		Cases []embeddedReplayCase `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(raw, &file))
	require.NotEmpty(t, file.Cases)
	for _, c := range file.Cases {
		t.Run(c.Name, func(t *testing.T) {
			var rows []EmbeddedReplayRow
			for _, r := range c.Rows {
				if r.TurnID == c.TurnID {
					continue
				}
				rows = append(rows, EmbeddedReplayRow{Role: r.Role, Status: r.Status, Text: r.Text})
			}
			want := ""
			if c.Want != nil {
				want = *c.Want
			}
			assert.Equal(t, want, buildEmbeddedReplay(rows, c.Prompt, c.HistoryTools, c.Cap))
		})
	}
}

// The exported builder uses the main chat's cap.
func TestEmbeddedReplay_UsesTheMainChatCap(t *testing.T) {
	long := make([]rune, ReplayCapChars+10)
	for i := range long {
		long[i] = 'x'
	}
	got := BuildEmbeddedReplay([]EmbeddedReplayRow{{Role: "assistant", Status: "complete", Text: string(long)}}, "q", false)
	assert.Equal(t, buildEmbeddedReplay([]EmbeddedReplayRow{{Role: "assistant", Status: "complete", Text: string(long)}}, "q", false, ReplayCapChars), got)
	assert.NotContains(t, got, string(long), "a message over the cap is cut")
}
