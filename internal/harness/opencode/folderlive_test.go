package opencode

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/harness/acpkit"
	"watchtower/internal/harness/acpkit/acpkittest"
)

// folderStub is an OpenAI-compatible model that calls folder_read, then streams
// about a page for ten seconds, beginning with what the tool said. It stands in
// for OpenCode's free model, whose limit is soon reached: how long an MCP
// server lives is OpenCode's doing, not the model's.
func folderStub(w http.ResponseWriter, r *http.Request) {
	var ask struct {
		Messages []struct {
			Role    string
			Content json.RawMessage
		}
	}
	if err := json.NewDecoder(r.Body).Decode(&ask); err != nil || len(ask.Messages) == 0 {
		http.Error(w, "no messages", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(delta map[string]any, finish any) {
		chunk, _ := json.Marshal(map[string]any{
			"id": "stub", "object": "chat.completion.chunk", "model": "m",
			"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\n", chunk)
		w.(http.Flusher).Flush()
	}
	last := ask.Messages[len(ask.Messages)-1]
	if last.Role != "tool" {
		send(map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
			"index": 0, "id": "call_1", "type": "function",
			"function": map[string]any{"name": ownPrefix + "folder_read", "arguments": `{"path":"notes.md"}`},
		}}}, nil)
		send(map[string]any{}, "tool_calls")
	} else {
		send(map[string]any{"role": "assistant", "content": string(last.Content) + "\n"}, nil)
		tick := time.NewTicker(200 * time.Millisecond)
		defer tick.Stop()
		for range 50 {
			select {
			case <-tick.C:
				send(map[string]any{"content": strings.Repeat("word ", 10)}, nil)
			case <-r.Context().Done():
				return
			}
		}
		send(map[string]any{}, "stop")
	}
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
}

// TestFolderLive_ServerLifetime: does the real OpenCode keep an MCP server until
// its turn is over? Signed out, in a home of its own, on folderStub.
func TestFolderLive_ServerLifetime(t *testing.T) {
	live := acpkittest.NewFolderLive(t, string(ID))
	bin, err := exec.LookPath("opencode")
	require.NoError(t, err)
	model := httptest.NewServer(http.HandlerFunc(folderStub))
	defer model.Close()
	home, work := t.TempDir(), t.TempDir()
	config, err := writeCallConfigIn(home, ownTools, ownerProviders{})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(config, "opencode.jsonc"), []byte(`{"provider":{"stub":{
		"npm":"@ai-sdk/openai-compatible","name":"stub","options":{"baseURL":"`+model.URL+`/v1","apiKey":"none"},
		"models":{"m":{"name":"m","tool_call":true}}}}}`), 0o600))
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()

	base := []string{"HOME=" + home, "TMPDIR=" + home, "XDG_DATA_HOME=" + home + "/data", "XDG_CONFIG_HOME=" + home + "/config",
		"XDG_STATE_HOME=" + home + "/state", "XDG_CACHE_HOME=" + home + "/cache"}
	env := callEnv(ctx, base, bin, config)
	live.Version(env, bin, "--version")
	conn, err := acpkit.Start(ctx, acpkit.Spec{
		Argv: []string{bin, "acp"}, Env: env, Dir: work, Tools: allowedTools(ownTools),
		MCPServers: []acpkit.MCPServer{{Name: serverName, Command: live.Command, Args: live.Args}},
	})
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	session, err := conn.NewSession(ctx, work, nil, map[string]string{"model": "stub/m"})
	require.NoError(t, err)

	chunks, text := make(chan ai.StreamChunk), make(chan string, 1)
	go func() {
		var b strings.Builder
		for c := range chunks {
			b.WriteString(c.Text)
		}
		text <- b.String()
	}()
	blocks, err := promptBlocks("", live.Prompt, nil)
	require.NoError(t, err)
	res, err := session.Prompt(ctx, blocks, chunks)
	close(chunks)
	answer := <-text
	require.NoError(t, err)
	t.Logf("model=%s, stop=%s", session.Model, res.StopReason)
	require.NoError(t, stopError(res.StopReason))
	live.Report(answer)
	_ = conn.Close()
	live.Closed()
}
