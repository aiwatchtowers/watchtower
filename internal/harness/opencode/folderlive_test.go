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
	"watchtower/internal/config"
	"watchtower/internal/harness"
	"watchtower/internal/harness/acpkit"
	"watchtower/internal/harness/acpkit/acpkittest"
	"watchtower/internal/harness/llmclient"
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

// TestFolderLive_Turn: turns over a folder through the module's client and the
// real OpenCode, on the owner's sign-in. Each subtest is one request.
func TestFolderLive_Turn(t *testing.T) {
	live := acpkittest.NewFolderLive(t, string(ID))
	bin, err := exec.LookPath("opencode")
	require.NoError(t, err)
	home := t.TempDir()
	live.Version(append(os.Environ(), "HOME="+home, "XDG_DATA_HOME="+home+"/data", "XDG_CONFIG_HOME="+home+"/config",
		"XDG_STATE_HOME="+home+"/state", "XDG_CACHE_HOME="+home+"/cache"), bin, "--version")
	acpkittest.FolderTurns{
		Server: []string{live.Command},
		Client: func(t *testing.T, _, folder string) ai.Provider {
			return folderClient(t, acpkittest.LiveConfig(t, string(ID), bin), os.Getenv(acpkittest.EnvLiveModel), folder)
		},
		Calls: ledger, NoTools: folderNoTools, Tool: folderToolName, Long: 20 * time.Second, Words: 800,
	}.Run(t)
}

// The turns of TestFolderLive_Turn hold with a stand-in for OpenCode.
func TestFolderTurn_StandIn(t *testing.T) {
	acpkittest.FolderTurns{
		Server: acpkittest.Command(t, acpkittest.FolderServer),
		Client: func(t *testing.T, turn, folder string) ai.Provider {
			scenario := acpkittest.FolderAgent
			if turn == "cancelled" {
				scenario = acpkittest.FolderAgentStalls
			}
			f := installLLM(t, append(acpkittest.Command(t, scenario), "%s_%s"), nil)
			f.env.Config = acpkittest.LiveConfig(t, string(ID), f.bin)
			client := folderClient(t, f.env.Config, "", folder)
			client.(*Client).env = f.env
			return client
		},
		Calls: ledger, NoTools: folderNoTools, Tool: folderToolName,
	}.Run(t)
}

// folderClient is the client of the registered module for a folder turn, in a
// workspace of its own.
func folderClient(t *testing.T, cfg *config.Config, model, folder string) ai.Provider {
	t.Helper()
	h, err := harness.Lookup(ID)
	require.NoError(t, err)
	build, ok := harness.As[llmclient.Builder](h)
	require.True(t, ok)
	client := build.NewQuerier(llmclient.Options{Config: cfg, Model: model, NoMCP: true, ReadFolder: folder, ToolEvents: true})
	return client
}

var folderNoTools = []error{acpkit.ErrToolsNotStarted, acpkit.ErrToolsStopped}

// folderToolName is how the client tells of a folder tool.
const folderToolName = "watchtower_%s"
