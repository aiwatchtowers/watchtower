package ai

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// blocksMockScript records its argv and its one stream-json input line,
// answers, and waits for the end of its input.
const blocksMockScript = `printf '%s\n' "$@" > "$DIR/argv"
read -r msg
printf '%s\n' "$msg" > "$DIR/message"
printf '%s\n' '{"type":"assistant","message":{"content":[{"type":"text","text":"seen"}]}}'
printf '%s\n' '{"type":"result","subtype":"success","result":"seen","session_id":"s1"}'
cat > /dev/null
`

// TestQuery_UserBlocksGoAsOneStreamJSONLine: a non-gated query handed file
// blocks sends them, then the text, as one stream-json input line; the
// argv names the input format but carries neither the prompt nor the file,
// keeps --strict-mcp-config and asks for no permission prompts. The blocks
// are the next query's only: the one after goes as plain stdin text.
func TestQuery_UserBlocksGoAsOneStreamJSONLine(t *testing.T) {
	dir := t.TempDir()
	cl := NewClient("sonnet", "/tmp/w.db", "")
	cl.SetChildEnv(append(os.Environ(), "DIR="+dir))
	cl.claudeCmd = writeReapedMockClaude(t, blocksMockScript)
	img := json.RawMessage(`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}`)
	cl.SetUserBlocks([]json.RawMessage{img})

	text, err := runGatedQuery(t, cl, "what is on it")
	require.NoError(t, err)
	assert.Contains(t, text, "seen")

	argv, err := os.ReadFile(filepath.Join(dir, "argv"))
	require.NoError(t, err)
	assert.Contains(t, string(argv), "--input-format\nstream-json")
	assert.Contains(t, string(argv), "--strict-mcp-config")
	assert.NotContains(t, string(argv), "--permission-prompt-tool")
	assert.NotContains(t, string(argv), "what is on it", "CHAT-04: the prompt never goes on argv")
	assert.NotContains(t, string(argv), "iVBORw0KGgo", "CHAT-04: the file never goes on argv")

	raw, err := os.ReadFile(filepath.Join(dir, "message"))
	require.NoError(t, err)
	var msg struct {
		Type    string `json:"type"`
		Message struct {
			Content []map[string]any `json:"content"`
		} `json:"message"`
	}
	require.NoError(t, json.Unmarshal(raw, &msg))
	assert.Equal(t, "user", msg.Type)
	require.Len(t, msg.Message.Content, 2)
	assert.Equal(t, "image", msg.Message.Content[0]["type"])
	assert.Equal(t, "text", msg.Message.Content[1]["type"])
	assert.Equal(t, "what is on it", msg.Message.Content[1]["text"])

	assert.Nil(t, cl.userBlocks, "the blocks are the one query's only")
}

// TestQuery_UserBlocksGatedRunKeepsOneInputFormat: a gated chat run (stream
// JSON input already on, the tool-permission gate wired) handed file blocks
// sends them on its user input line, ahead of the text, and its argv names
// --input-format once; neither the prompt nor the file rides argv.
func TestQuery_UserBlocksGatedRunKeepsOneInputFormat(t *testing.T) {
	dir := t.TempDir()
	cl := gatedChatClient(t, "")
	cl.SetChildEnv(append(os.Environ(), "DIR="+dir))
	cl.claudeCmd = writeReapedMockClaude(t, gatedBlocksMockScript)
	img := json.RawMessage(`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}`)
	cl.SetUserBlocks([]json.RawMessage{img})

	text, err := runGatedQuery(t, cl, "what is on it")
	require.NoError(t, err)
	assert.Contains(t, text, "seen")

	raw, err := os.ReadFile(filepath.Join(dir, "argv"))
	require.NoError(t, err)
	argv := string(raw)
	assert.Equal(t, 1, strings.Count(argv, "--input-format\n"), argv)
	assert.Contains(t, argv, "--input-format\nstream-json")
	assert.NotContains(t, argv, "what is on it", "CHAT-04: the prompt never goes on argv")
	assert.NotContains(t, argv, "iVBORw0KGgo", "CHAT-04: the file never goes on argv")

	raw, err = os.ReadFile(filepath.Join(dir, "message"))
	require.NoError(t, err)
	var msg struct {
		Message struct {
			Content []map[string]any `json:"content"`
		} `json:"message"`
	}
	require.NoError(t, json.Unmarshal(raw, &msg))
	require.Len(t, msg.Message.Content, 2)
	assert.Equal(t, "image", msg.Message.Content[0]["type"])
	assert.Equal(t, "what is on it", msg.Message.Content[1]["text"])
}

// gatedBlocksMockScript is blocksMockScript for a gated run: it skips any
// line before the user one (a control answer), then answers.
const gatedBlocksMockScript = `printf '%s\n' "$@" > "$DIR/argv"
while IFS= read -r msg; do
  case "$msg" in *'"type":"user"'*) printf '%s\n' "$msg" > "$DIR/message"; break ;; esac
done
printf '%s\n' '{"type":"assistant","message":{"content":[{"type":"text","text":"seen"}]}}'
printf '%s\n' '{"type":"result","subtype":"success","result":"seen","session_id":"s1"}'
cat > /dev/null
`
