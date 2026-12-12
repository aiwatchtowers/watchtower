package chat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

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
			assert.Equal(t, want, buildEmbeddedReplay(rows, c.Prompt, c.HistoryTools, c.Cap, graphemeCounting))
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
	assert.Equal(t, buildEmbeddedReplay([]EmbeddedReplayRow{{Role: "assistant", Status: "complete", Text: string(long)}}, "q", false, ReplayCapChars, graphemeCounting), got)
	assert.NotContains(t, got, string(long), "a message over the cap is cut")
}

// TestBuildEmbeddedReplayRunes_CapsRunes: the Go-only replay counts and cuts
// in runes, so a combining accent counts once of its own.
func TestBuildEmbeddedReplayRunes_CapsRunes(t *testing.T) {
	long := strings.Repeat("e\u0301", ReplayCapChars) // 2×cap runes, cap clusters
	got := BuildEmbeddedReplayRunes([]EmbeddedReplayRow{{Role: "assistant", Status: "complete", Text: long}}, "q", false)
	start := strings.Index(got, "Assistant: ")
	require.GreaterOrEqual(t, start, 0, got)
	line, _, _ := strings.Cut(got[start:], "\n")
	assert.Equal(t, ReplayCapChars-1, utf8.RuneCountInString(line), "cut to the cap in runes")
	assert.Equal(t, prefixRunes("añb", 2), "añ")
	assert.Equal(t, prefixRunes("ab", 5), "ab")
}
