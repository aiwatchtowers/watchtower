package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/aiconsent/aiconsenttest"
	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/connectplay"
	"watchtower/internal/connectwire"
	"watchtower/internal/harness/codex"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/providers"
	"watchtower/internal/providers/transport"
)

// setConnectFlags sets the connect run's flags for an in-process
// newQueryClient, restored at cleanup.
func setConnectFlags(t *testing.T, service, mode string) {
	t.Helper()
	oldTools, oldModel, oldService, oldMode := aiFlagTools, aiFlagModel, aiFlagConnectService, aiFlagConnectMode
	t.Cleanup(func() {
		aiFlagTools, aiFlagModel, aiFlagConnectService, aiFlagConnectMode = oldTools, oldModel, oldService, oldMode
	})
	aiFlagTools, aiFlagModel, aiFlagConnectService, aiFlagConnectMode = toolsConnect, "", service, mode
}

// connectClaudeStub is a claude that records its argv, its system prompt
// and its mcp-config (both read from their /dev/fd pipes) under out, then
// answers one line.
func connectClaudeStub(t *testing.T, out string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "claude")
	script := fmt.Sprintf(`#!/bin/sh
out='%s'
cat > /dev/null
printf '%%s\n' "$@" > "$out/argv"
while [ $# -gt 0 ]; do
  case "$1" in
    --mcp-config) cat "$2" > "$out/mcp" ;;
    --system-prompt-file) cat "$2" > "$out/system" ;;
  esac
  shift
done
printf '{"type":"assistant","message":{"content":[{"type":"text","text":"ok"}]}}\n'
printf '{"type":"result","subtype":"success","result":"ok","session_id":"s1"}\n'
`, out)
	require.NoError(t, os.WriteFile(path, []byte(script), 0o755))
	return path
}

// connectFixture writes a config for provider (claude through stub when
// given) and returns its path and a database path.
func connectFixture(t *testing.T, provider, claudePath, ollamaURL string) (cfgPath, dbPath string) {
	t.Helper()
	dir := t.TempDir()
	cfgPath = filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, fmt.Appendf(nil, `active_workspace: test-ws
workspaces:
  test-ws:
    slack_token: "xoxp-test-token"
claude_path: %q
ai:
  provider: %s
  ollama_url: %q
  models:
    strong: some-model
digest:
  language: Russian
`, claudePath, provider, ollamaURL), 0o600))
	return cfgPath, filepath.Join(dir, "wt.db")
}

func runConnectCLI(t *testing.T, cfgPath, dbPath string, extra ...string) (code int, stdout []string, stderr string) {
	t.Helper()
	args := append([]string{"ai", "query", "--config", cfgPath, "--db-path", dbPath, "--events", "v2",
		"--tools", "connect", "--prompt-stdin"}, extra...)
	p := startCLI(t, args...)
	_, err := p.stdin.Write([]byte(`{"prompt":"connect slack","system_prompt":"STATE: no Slack account yet"}`))
	require.NoError(t, err)
	_ = p.stdin.Close()
	for line := range p.lines {
		stdout = append(stdout, line)
	}
	return exitCode(p.wait()), stdout, p.stderr.String()
}

func v2ErrorOf(t *testing.T, lines []string) *chat.Event {
	t.Helper()
	for _, line := range lines {
		var ev chat.Event
		require.NoError(t, json.Unmarshal([]byte(line), &ev), line)
		assert.NotEqual(t, chat.EventTextDelta, ev.Type, "no model answer")
		if ev.Type == chat.EventError {
			return &ev
		}
	}
	return nil
}

// The connect run end to end on claude in browser mode: --connect-browser
// and the run's number beside the socket and the token, all three in the
// mcp-config pipe only; the browser prompt, then the Desktop's state.
func TestAIQueryConnect_BrowserModePassesFlagAndEnv(t *testing.T) {
	out := t.TempDir()
	cfgPath, dbPath := connectFixture(t, "claude", connectClaudeStub(t, out), "")
	t.Setenv(connectwire.SocketEnv, "/tmp/connect.sock")
	t.Setenv(connectwire.TokenEnv, "tok-sample")
	t.Setenv(connectBrowserEnv, "7")

	code, stdout, stderr := runConnectCLI(t, cfgPath, dbPath, "--connect-service", "slack", "--connect-mode", "browser")
	require.Equal(t, 0, code, "stderr: %s\nstdout: %v", stderr, stdout)
	assert.NotContains(t, strings.Join(stdout, "\n"), `"type":"error"`)

	argv, err := os.ReadFile(filepath.Join(out, "argv"))
	require.NoError(t, err)
	mcp, err := os.ReadFile(filepath.Join(out, "mcp"))
	require.NoError(t, err)
	var cfg struct {
		MCPServers map[string]struct {
			Args []string          `json:"args"`
			Env  map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	require.NoError(t, json.Unmarshal(mcp, &cfg))
	require.Len(t, cfg.MCPServers, 1, "only the watchtower server: no Quick Connections")
	w := cfg.MCPServers["watchtower"]
	assert.Equal(t, []string{"mcp", "--db-path", dbPath, "--connect", "slack", "--connect-browser"}, w.Args)
	assert.Equal(t, map[string]string{
		connectwire.SocketEnv: "/tmp/connect.sock", connectwire.TokenEnv: "tok-sample", connectBrowserEnv: "7",
	}, w.Env)

	system, err := os.ReadFile(filepath.Join(out, "system"))
	require.NoError(t, err)
	pbs, err := connectplay.ForService("slack", "")
	require.NoError(t, err)
	assert.Equal(t, connectplay.SystemPrompt(pbs, connectplay.ModeBrowser, "Russian")+"\n\nSTATE: no Slack account yet", string(system))
	assert.Contains(t, string(system), "Write every message in Russian", "the owner's assistant language (digest.language)")

	for name, text := range map[string]string{
		"argv": string(argv), "prompt": string(system), "server args": strings.Join(w.Args, " "),
		"stdout": strings.Join(stdout, "\n"), "stderr": stderr,
	} {
		assert.NotContains(t, text, "tok-sample", name)
		assert.NotContains(t, text, "/tmp/connect.sock", name)
	}
}

// TestAIQueryConnect_NoChromeFlags: claude runs a connect turn with the
// watchtower server's tools only, in words and in browser mode alike.
func TestAIQueryConnect_NoChromeFlags(t *testing.T) {
	policytest.Set(t, nil)
	t.Setenv(connectwire.SocketEnv, "")
	t.Setenv(connectwire.TokenEnv, "")
	t.Setenv(connectBrowserEnv, "7")
	cfg := &config.Config{AI: config.AIConfig{Provider: "claude"}}
	for _, mode := range []string{"words", "browser"} {
		setConnectFlags(t, "slack", mode)
		client, _, err := newQueryClient(cfg, "/tmp/wt.db", transport.Options{})
		require.NoError(t, err)
		args := client.(*ai.Client).ArgsForTest("sys", "hi")
		joined := strings.Join(args, " ")
		assert.NotContains(t, args, "--chrome", mode)
		assert.Contains(t, args, "--no-chrome", "%s: off even where Chrome is on by default", mode)
		assert.NotContains(t, args, "--settings", mode)
		assert.NotContains(t, joined, "claude-in-chrome", mode)
		assert.Contains(t, args, "--strict-mcp-config", mode)
		assert.Empty(t, args[slices.Index(args, "--tools")+1], "%s: no built-in tool", mode)
		assert.Equal(t, "mcp__watchtower", args[slices.Index(args, "--allowedTools")+1], mode)
		if mode == "words" { // no named variable is set, so the config is inline
			assert.Contains(t, joined, `"--connect","slack"`)
			assert.NotContains(t, joined, "--connect-browser")
			assert.NotContains(t, joined, connectBrowserEnv)
		}
	}
}

// TestAIQueryConnect_ProbeModeIsGone: the old extension check is an unknown
// mode now.
func TestAIQueryConnect_ProbeModeIsGone(t *testing.T) {
	setConnectFlags(t, "slack", "probe")
	_, err := checkConnectQuery(aiQueryCmd)
	require.EqualError(t, err, `--connect-mode must be browser or words, got "probe"`)
	assert.NotContains(t, aiQueryCmd.Flags().Lookup("connect-mode").Usage, "probe")
}

// TestAIQueryConnect_BrowserModeNeedsTheRunEnv: a browser turn that names
// no run is refused before any model call, at the CLI's check and in the
// client factory; a words turn needs none.
func TestAIQueryConnect_BrowserModeNeedsTheRunEnv(t *testing.T) {
	policytest.Set(t, nil)
	cfg := &config.Config{AI: config.AIConfig{Provider: "claude"}}
	for _, run := range []string{"", "0", "-1", "07", "+7", "x", "9007199254740992"} { // the last is 2^53
		t.Setenv(connectBrowserEnv, run)
		setConnectFlags(t, "slack", "browser")
		_, err := connectRunMode("claude")
		assert.ErrorContains(t, err, "no browser for this run", "%q", run)
		client, _, err := newQueryClient(cfg, "/tmp/wt.db", transport.Options{})
		assert.ErrorContains(t, err, "no browser for this run", "%q", run)
		assert.Nil(t, client, "%q", run)

		setConnectFlags(t, "slack", "words")
		mode, err := connectRunMode("claude")
		require.NoError(t, err)
		assert.Equal(t, connectplay.ModeWords, mode)
	}

	out := t.TempDir()
	cfgPath, dbPath := connectFixture(t, "claude", connectClaudeStub(t, out), "")
	t.Setenv(connectBrowserEnv, "")
	code, stdout, _ := runConnectCLI(t, cfgPath, dbPath, "--connect-service", "slack", "--connect-mode", "browser")
	assert.NotEqual(t, 0, code)
	assert.NoFileExists(t, filepath.Join(out, "argv"), "the model never ran")
	ev := v2ErrorOf(t, stdout)
	require.NotNil(t, ev, "%v", stdout)
	assert.Contains(t, ev.Message, "no browser for this run")
}

// TestNoChromeExtensionLeft: nothing in the Go code names the browser
// extension or its navigate hook.
func TestNoChromeExtensionLeft(t *testing.T) {
	wd, err := os.Getwd()
	require.NoError(t, err)
	root := os.DirFS(filepath.Dir(wd))
	seen := 0
	for _, dir := range []string{"cmd", "internal"} {
		require.NoError(t, fs.WalkDir(root, dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
				return err
			}
			data, err := fs.ReadFile(root, path)
			if err != nil {
				return err
			}
			seen++
			for _, gone := range []string{"claude-in-chrome", "connect-guard"} {
				if bytes.Contains(data, []byte(gone)) {
					t.Errorf("%s names %s", path, gone)
				}
			}
			return nil
		}))
	}
	assert.Greater(t, seen, 500, "the walk saw the tree")
}

// TestAIQueryConnect_RefusesNoneCapability: ollama's agent cannot guide a
// connection; the run is refused before any model call.
func TestAIQueryConnect_RefusesNoneCapability(t *testing.T) {
	var hits atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.Error(w, "must not be called", http.StatusTeapot)
	}))
	t.Cleanup(model.Close)
	cfgPath, dbPath := connectFixture(t, "ollama", "", model.URL)

	code, stdout, _ := runConnectCLI(t, cfgPath, dbPath, "--connect-service", "slack", "--connect-mode", "words")
	assert.NotEqual(t, 0, code, "the refusal is a failed command")
	assert.Zero(t, hits.Load(), "no model call")
	ev := v2ErrorOf(t, stdout)
	require.NotNil(t, ev, "a v2 error: %v", stdout)
	assert.Equal(t, "required_capability_missing", ev.Reason)
	assert.False(t, ev.Retryable)
	_, err := connectRunMode("copilot")
	require.ErrorContains(t, err, "or pick Claude or Codex", "only the providers that can guide")
	assert.Contains(t, aiQueryCmd.Long, "(Claude, Codex, Ollama / Local, OpenCode, Antigravity or GitHub Copilot)")

	// The zero row (Connect "") cannot guide either; the leaf refuses too.
	assert.False(t, connectGuides(providers.Capabilities{}))
	setConnectFlags(t, "slack", "words")
	client, _, err := newQueryClient(&config.Config{AI: config.AIConfig{Provider: "ollama"}}, dbPath, transport.Options{})
	require.Error(t, err)
	assert.Nil(t, client, "never runtime B")
}

// Bad flags are refused before the config is read: the config path does
// not exist, so a later check would report a config error instead.
func TestAIQueryConnect_FlagRefusals(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.yaml")
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"no mode":            {[]string{"--tools", "connect", "--connect-service", "slack"}, "--connect-mode must be browser or words, got"},
		"bad mode":           {[]string{"--tools", "connect", "--connect-service", "slack", "--connect-mode", "auto"}, "--connect-mode must be browser or words, got"},
		"probe mode":         {[]string{"--tools", "connect", "--connect-service", "slack", "--connect-mode", "probe"}, "--connect-mode must be browser or words, got"},
		"unknown service":    {[]string{"--tools", "connect", "--connect-service", "acme", "--connect-mode", "words"}, `connect service "acme": unknown`},
		"persist":            {[]string{"--tools", "connect", "--connect-service", "slack", "--connect-mode", "words", "--persist"}, "without --persist"},
		"owner instructions": {[]string{"--tools", "connect", "--connect-service", "slack", "--connect-mode", "words", "--owner-instructions"}, "without --owner-instructions"},
		"read folder":        {[]string{"--tools", "connect", "--connect-service", "slack", "--connect-mode", "words", "--read-folder", "/tmp"}, "without --read-folder"},
		"no --tools connect": {[]string{"--connect-service", "slack"}, "need --tools connect"},
	} {
		t.Run(name, func(t *testing.T) {
			args := append([]string{"ai", "query", "--config", missing, "--events", "v2"}, tc.args...)
			p := startCLI(t, append(args, "--", "hi")...)
			_ = p.stdin.Close()
			var lines []string
			for line := range p.lines {
				lines = append(lines, line)
			}
			_ = p.wait()
			ev := v2ErrorOf(t, lines)
			require.NotNil(t, ev, "%v", lines)
			assert.Contains(t, ev.Message, tc.want)
		})
	}
}

// TestAIQueryConnect_RefusesPolicyBlockedProvider: a provider the
// organization blocks is refused as a policy failure, at the CLI's check
// and in the client factory.
func TestAIQueryConnect_RefusesPolicyBlockedProvider(t *testing.T) {
	policytest.Set(t, map[string]any{"AllowedAIProviders": []any{"codex"}})
	setConnectFlags(t, "slack", "browser")
	t.Setenv(connectBrowserEnv, "7")

	_, err := connectRunMode("claude")
	var failure *providers.Failure
	require.ErrorAs(t, err, &failure)
	assert.Equal(t, providers.Policy, failure.Category)

	client, _, err := newQueryClient(&config.Config{AI: config.AIConfig{Provider: "claude"}}, "/tmp/wt.db", transport.Options{})
	require.Error(t, err)
	assert.Nil(t, client)

	mode, err := connectRunMode("codex")
	require.NoError(t, err)
	assert.Equal(t, connectplay.ModeWords, mode, "the allowed codex runs in words")
}

// TestAIQueryConnect_NoQuickConnections: the owner's Quick Connections
// are never mounted on a connect run (they are on a chat run).
func TestAIQueryConnect_NoQuickConnections(t *testing.T) {
	policytest.Set(t, nil)
	t.Setenv(connectBrowserEnv, "7")
	oldSurface := aiFlagSurface
	t.Cleanup(func() { aiFlagSurface = oldSurface })
	for _, provider := range []string{"claude", "codex"} {
		t.Setenv("HOME", t.TempDir())
		cfg := &config.Config{ActiveWorkspace: "test-ws", AI: config.AIConfig{Provider: provider}}
		dbPath := seedQuickConnection(t, cfg)

		setConnectFlags(t, "slack", "browser")
		client, cleanup, err := newQueryClient(cfg, dbPath, transport.Options{})
		require.NoError(t, err)
		cleanup()
		switch c := client.(type) {
		case *ai.Client:
			assert.Nil(t, c.ExternalServersForTest(), provider)
		case *codex.Client:
			assert.NotContains(t, strings.Join(c.ArgsForTest("sys", "hi"), " "), "trello", provider)
		default:
			t.Fatalf("%s: got %T", provider, client)
		}

		// The seed is mountable: a chat run does mount it.
		aiFlagTools, aiFlagSurface = "chat", "main"
		client, cleanup, err = newQueryClient(cfg, dbPath, transport.Options{})
		require.NoError(t, err)
		cleanup()
		if c, ok := client.(*ai.Client); ok {
			assert.Len(t, c.ExternalServersForTest(), 1)
		}
	}
}

// TestAIQueryConnect_CodexArgvUnchanged: codex works in words whichever mode
// is asked for, with or without a run's browser: its argv is the plain tool
// run's plus the --connect server args and the env pass-through, with every
// browser feature of its own forced off.
func TestAIQueryConnect_CodexArgvUnchanged(t *testing.T) {
	policytest.Set(t, nil)
	cfg := &config.Config{AI: config.AIConfig{Provider: "codex"}}
	// The prompt file's name is random per call.
	argsOf := func(c ai.Provider) []string {
		args := c.(*codex.Client).ArgsForTest("sys", "hi")
		for i, a := range args {
			if strings.HasPrefix(a, "model_instructions_file=") {
				args[i] = "model_instructions_file=<file>"
			}
		}
		return args
	}
	plain := argsOf(buildQuerier(cfg, transport.Options{DBPath: "/tmp/wt.db", MCPArgs: []string{"--connect", "slack"},
		MCPEnvVars: []string{connectwire.SocketEnv, connectwire.TokenEnv}}))
	for _, mode := range []string{"words", "browser"} {
		for _, run := range []string{"", "7"} {
			t.Setenv(connectBrowserEnv, run)
			setConnectFlags(t, "slack", mode)
			client, _, err := newQueryClient(cfg, "/tmp/wt.db", transport.Options{})
			require.NoError(t, err)
			args := argsOf(client)
			assert.Equal(t, plain, args, mode)
			joined := strings.Join(args, " ")
			for _, f := range []string{"browser_use", "browser_use_external", "in_app_browser"} {
				assert.Contains(t, joined, "features."+f+"=false", mode)
				assert.NotContains(t, joined, "features."+f+"=true", mode)
			}
			assert.Contains(t, joined, connectwire.TokenEnv, "codex passes the token by name (env_vars)")
			got, err := connectRunMode("codex")
			require.NoError(t, err)
			assert.Equal(t, connectplay.ModeWords, got, "codex's prompt is words mode even when browser is asked")
		}
	}
}

// TestAIQueryConnect_NotGatedByPause (BGAI-02): the connect run is the
// owner's own gesture; paused background AI does not stop it.
func TestAIQueryConnect_NotGatedByPause(t *testing.T) {
	policytest.Set(t, nil)
	aiconsenttest.Use(t, "cli", nil, false)
	setConnectFlags(t, "slack", "words")
	client, _, err := newQueryClient(&config.Config{AI: config.AIConfig{Provider: "claude"}}, "/tmp/wt.db", transport.Options{})
	require.NoError(t, err)
	assert.NotNil(t, client)
}

// A connect run is never routed (spec §8: no automatic fallback mid-run):
// with fallback on it still runs the configured provider's own client.
func TestAIQueryConnect_NeverRouted(t *testing.T) {
	policytest.Set(t, nil)
	t.Setenv(connectBrowserEnv, "7")
	cfg := &config.Config{AI: config.AIConfig{Provider: "claude"}}
	cfg.AI.Fallback.Enabled, cfg.AI.Fallback.Provider = true, "codex"
	setConnectFlags(t, "slack", "browser")
	require.True(t, toolRoutingEnabled(cfg, aiFlagModel), "the fixture would route a chat turn")

	client, _, err := newQueryClient(cfg, "/tmp/wt.db", transport.Options{})
	require.NoError(t, err)
	assert.IsType(t, &ai.Client{}, client, "the pinned claude client")

	aiFlagTools = "chat"
	client, _, err = newQueryClient(cfg, "/tmp/wt.db", transport.Options{})
	require.NoError(t, err)
	assert.IsType(t, &toolRouteProvider{}, client, "a chat turn is routed")
}
