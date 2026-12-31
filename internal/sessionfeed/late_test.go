package sessionfeed

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A warm feed asks for its late data on every read: a sidecar transcript
// that did not change is not read again, one that did is.
func TestLateFillerReadsAnUnchangedSidecarOnce(t *testing.T) {
	dir := t.TempDir()
	conv := Conversation{AgentSessionID: "conv-a", Path: filepath.Join(dir, "conv-a.jsonl")}
	agents := filepath.Join(dir, "conv-a", "subagents")
	require.NoError(t, os.MkdirAll(agents, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(agents, "agent-x1.meta.json"), []byte(`{"toolUseId":"call1"}`), 0o600))
	sidecar := filepath.Join(agents, "agent-x1.jsonl")

	opens := 0
	prev := openSidecar
	openSidecar = func(name string) (*os.File, error) { opens++; return prev(name) }
	t.Cleanup(func() { openSidecar = prev })

	fill := LateFiller()
	result := func() string {
		es := []Entry{{ID: "n1", Kind: KindEvent, EventType: EventTask, Conversation: "conv-a",
			At: time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC), Task: &TaskRef{ToolUseID: "call1"}}}
		fill([]Conversation{conv}, es, nil)
		return es[0].Task.Result
	}
	write := func(text string) {
		f, err := os.OpenFile(sidecar, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		require.NoError(t, err)
		_, err = f.WriteString(`{"type":"assistant","timestamp":"2026-10-01T09:00:00Z","message":{"content":[` +
			`{"type":"tool_use","name":"SubagentHandback","input":{"message":"` + text + `"}}]}}` + "\n")
		require.NoError(t, err)
		require.NoError(t, f.Close())
	}

	assert.Empty(t, result(), "no sidecar yet")
	write("Found one.")
	assert.Equal(t, "Found one.", result())
	assert.Equal(t, "Found one.", result())
	assert.Equal(t, 1, opens)
	write("Found two.")
	assert.Equal(t, "Found two.", result())
	assert.Equal(t, 2, opens)
	require.NoError(t, os.Remove(sidecar))
	assert.Empty(t, result(), "a sidecar that is gone has no result, as on a whole read")
}
