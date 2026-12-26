package cmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/automations"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/externalmcp"
	"watchtower/internal/llmusage"
	"watchtower/internal/tools"
)

// fakeMCPServerEnv makes the cmd test binary act as a stdio MCP server
// (TestMain), so a connection's command can be a real process the caller
// starts. fakeMCPStartFileEnv names a file the server appends its pid to on
// startup: the test counts starts and reaps every group it saw.
const (
	fakeMCPServerEnv    = "WT_CMD_FAKE_MCP_SERVER"
	fakeMCPStartFileEnv = "WT_CMD_FAKE_MCP_START_FILE"
)

// serveFakeMCP is the fake stdio server: get_thing echoes its arguments.
func serveFakeMCP() {
	if path := os.Getenv(fakeMCPStartFileEnv); path != "" {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = f.WriteString(strconv.Itoa(os.Getpid()) + "\n")
			_ = f.Close()
		}
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "fake-stdio", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "get_thing", InputSchema: map[string]any{"type": "object"}},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{StructuredContent: map[string]any{"input": string(req.Params.Arguments)}}, nil
		})
	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

// fakeStarts returns the pids the fake server recorded in path.
func fakeStarts(t *testing.T, path string) []int {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	var pids []int
	for line := range strings.FieldsSeq(string(data)) {
		pid, err := strconv.Atoi(line)
		require.NoError(t, err)
		pids = append(pids, pid)
	}
	return pids
}

// insertFakeStdioConnection adds a stdio connection whose command is the
// fake server, with tools cached (nil = never listed) and its own start file.
func insertFakeStdioConnection(t *testing.T, database *db.DB, workspace, name string, enabled bool, tools []db.ExternalTool) (int64, string) {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	id, err := database.InsertExternalConnection(db.ExternalConnection{
		Name: name, Kind: "stdio", Command: exe, Enabled: enabled,
	})
	require.NoError(t, err)
	startFile := filepath.Join(t.TempDir(), "starts")
	require.NoError(t, externalmcp.NewSecretStore(workspace, id).Save(&externalmcp.Secret{
		Env: map[string]string{fakeMCPServerEnv: "1", fakeMCPStartFileEnv: startFile},
	}))
	if tools != nil {
		require.NoError(t, database.SetExternalConnectionTools(id, tools, time.Now().UTC().Format(time.RFC3339)))
	}
	t.Cleanup(func() {
		// CallTool stops the group itself; this reaps one a failure left.
		for _, pid := range fakeStarts(t, startFile) {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	})
	return id, startFile
}

func TestMCP_OnlyQC02AllowedTools(t *testing.T) {
	cfg := writeConnectionsConfig(t)
	database, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	ws := cfg.WorkspaceDir()

	listed := []db.ExternalTool{
		{Name: "get_thing", Annotated: true, ReadOnlyHint: true},
		{Name: "write_thing", Annotated: true, ReadOnlyHint: false},
		{Name: "create_thing"},
	}
	_, github := insertFakeStdioConnection(t, database, ws, "github", true, listed)
	ownerID, owner := insertFakeStdioConnection(t, database, ws, "github-owner", true, listed)
	require.NoError(t, database.SetExternalConnectionAllowTools(ownerID, []string{"get_thing", "write_thing"}))
	_, neverListed := insertFakeStdioConnection(t, database, ws, "never-listed", true, nil)
	_, disabled := insertFakeStdioConnection(t, database, ws, "disabled", false, listed)

	caller := newAutomationMCPCaller(cfg, database)
	cases := []struct {
		name, server, tool string
		startFile          string
		want               error // nil = called
	}{
		{"read-only-annotated tool is called", "github", "get_thing", github, nil},
		{"owner-allowed tool the server marks a write", "github-owner", "write_thing", owner, automations.ErrMCPToolNotAllowed},
		{"unannotated create_thing", "github", "create_thing", github, automations.ErrMCPToolNotAllowed},
		{"never-listed connection", "never-listed", "get_thing", neverListed, automations.ErrMCPNotAvailable},
		{"disabled connection", "disabled", "get_thing", disabled, automations.ErrMCPNotAvailable},
		{"unknown name", "gitlab", "get_thing", "", automations.ErrMCPNotAvailable},
		{"case-different name", "GitHub", "get_thing", github, automations.ErrMCPNotAvailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := 0
			if tc.startFile != "" {
				before = len(fakeStarts(t, tc.startFile))
			}
			out, err := caller.Call(context.Background(), tc.server, tc.tool, json.RawMessage(`{"id":"PAY-1"}`))
			after := 0
			if tc.startFile != "" {
				after = len(fakeStarts(t, tc.startFile))
			}
			if tc.want == nil {
				require.NoError(t, err)
				var got struct {
					Input string `json:"input"`
				}
				require.NoError(t, json.Unmarshal(out, &got))
				assert.JSONEq(t, `{"id":"PAY-1"}`, got.Input)
				assert.Equal(t, 1, after-before, "one server start per call")
				return
			}
			require.ErrorIs(t, err, tc.want)
			assert.Nil(t, out)
			assert.Equal(t, 0, after-before, "a refused call never starts the server")
		})
	}
}

// TestMCPCaller_OAuthBearerUsed: an OAuth connection's grant is refreshed
// (QC-04) and the new bearer reaches the HTTP server on the call.
func TestMCPCaller_OAuthBearerUsed(t *testing.T) {
	cfg := writeConnectionsConfig(t)
	database, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	tokenServer, tokenHits := newFakeTokenServer(t, false)

	var mu sync.Mutex
	var auth []string
	server := mcp.NewServer(&mcp.Implementation{Name: "fake-http", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "get_item", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{StructuredContent: map[string]any{"ok": true}}, nil
		})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	mcpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auth = append(auth, r.Header.Get("Authorization"))
		mu.Unlock()
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(mcpServer.Close)

	id, err := database.InsertExternalConnection(db.ExternalConnection{
		Name: "github", Kind: "http", URL: mcpServer.URL, Enabled: true,
	})
	require.NoError(t, err)
	cacheReadOnlyTool(t, database, id)
	require.NoError(t, externalmcp.NewSecretStore(cfg.WorkspaceDir(), id).Save(&externalmcp.Secret{
		OAuth: &externalmcp.OAuthGrant{
			AccessToken:   "access-token-1",
			RefreshToken:  "refresh-token-1",
			ExpiresAt:     time.Now().Add(-time.Minute),
			TokenEndpoint: tokenServer.URL,
			ClientID:      "test-client-id",
		},
	}))

	out, err := newAutomationMCPCaller(cfg, database).Call(context.Background(), "github", "get_item", nil)
	require.NoError(t, err)
	assert.JSONEq(t, `{"ok":true}`, string(out))
	assert.Equal(t, int64(1), tokenHits.Load(), "the expired grant is refreshed once")
	mu.Lock()
	defer mu.Unlock()
	require.NotEmpty(t, auth)
	for _, h := range auth {
		assert.Equal(t, "Bearer access-token-2", h)
	}
}

// TestMCPCaller_ThirtySecondBound: the call runs under a 30 s deadline.
func TestMCPCaller_ThirtySecondBound(t *testing.T) {
	cfg := writeConnectionsConfig(t)
	database, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	id := insertStaticConnection(t, database, cfg)
	cacheReadOnlyTool(t, database, id)

	var deadline time.Time
	var hasDeadline bool
	var gotSpec externalmcp.ServerSpec
	original := callServerTool
	callServerTool = func(ctx context.Context, spec externalmcp.ServerSpec, _ string, _ json.RawMessage) (json.RawMessage, error) {
		deadline, hasDeadline = ctx.Deadline()
		gotSpec = spec
		return json.RawMessage(`{}`), nil
	}
	t.Cleanup(func() { callServerTool = original })

	start := time.Now()
	_, err = newAutomationMCPCaller(cfg, database).Call(context.Background(), "acme", "get_item", nil)
	require.NoError(t, err)
	require.True(t, hasDeadline)
	assert.WithinDuration(t, start.Add(30*time.Second), deadline, 2*time.Second)
	assert.Equal(t, "https://example.com/mcp", gotSpec.URL)
	assert.Equal(t, "k", gotSpec.Headers["X-Api-Key"], "the static secret reaches the call")
}

// A failure keeps its cause: a database read is not "not available", and a
// call that runs out of time names the mcp() limit.
func TestMCPCaller_ErrorsKeepTheirCause(t *testing.T) {
	cfg := writeConnectionsConfig(t)
	database, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	id := insertStaticConnection(t, database, cfg)
	cacheReadOnlyTool(t, database, id)

	original, originalTimeout := callServerTool, automationMCPTimeout
	callServerTool = func(ctx context.Context, _ externalmcp.ServerSpec, _ string, _ json.RawMessage) (json.RawMessage, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	automationMCPTimeout = 50 * time.Millisecond
	t.Cleanup(func() { callServerTool, automationMCPTimeout = original, originalTimeout })
	_, err = newAutomationMCPCaller(cfg, database).Call(context.Background(), "acme", "get_item", nil)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.ErrorContains(t, err, "hit the 50ms mcp() time limit")
	assert.NotErrorIs(t, err, automations.ErrMCPNotAvailable)

	require.NoError(t, database.Close())
	_, err = newAutomationMCPCaller(cfg, database).Call(context.Background(), "acme", "get_item", nil)
	require.ErrorContains(t, err, "listing Quick Connections")
	assert.NotErrorIs(t, err, automations.ErrMCPNotAvailable, "a read failure is not an absent connection")
}

// mcp() never calls a connection under a reserved name: not available, and
// its row says why, as a chat launch would (board #556).
func TestMCPCaller_ReservedNameNotCalled(t *testing.T) {
	cfg := writeConnectionsConfig(t)
	database, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	id, err := database.InsertExternalConnection(db.ExternalConnection{
		Name: "watchtower__x", Kind: "http", URL: "https://example.com/mcp", Enabled: true,
	})
	require.NoError(t, err)
	cacheReadOnlyTool(t, database, id)
	original := callServerTool
	callServerTool = func(context.Context, externalmcp.ServerSpec, string, json.RawMessage) (json.RawMessage, error) {
		t.Error("a reserved connection must not be called")
		return nil, nil
	}
	t.Cleanup(func() { callServerTool = original })

	_, err = newAutomationMCPCaller(cfg, database).Call(context.Background(), "watchtower__x", "get_item", nil)
	require.ErrorIs(t, err, automations.ErrMCPNotAvailable)
	assert.ErrorContains(t, err, "reserved")
	conn, err := database.GetExternalConnection(id)
	require.NoError(t, err)
	assert.Equal(t, "error", conn.Status)
	assert.Equal(t, reservedReasonPrefix+reservedNameReason(conn), conn.Error)
}

// ledgerSink collects the LLM ledger rows a test records.
type ledgerSink struct {
	mu    sync.Mutex
	calls []llmusage.Call
}

func (s *ledgerSink) Write(c llmusage.Call) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, c)
	return nil
}

// An agent() child's model calls are recorded under automation.agent.
func TestAutomationAgent_LedgerPurpose(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"done"}}],` +
			`"usage":{"prompt_tokens":12,"completion_tokens":3,"total_tokens":15}}`))
	}))
	t.Cleanup(srv.Close)
	sink := &ledgerSink{}
	llmusage.SetSink(sink)
	t.Cleanup(func() { llmusage.SetSink(nil) })

	cfg := &config.Config{}
	cfg.AI.Provider, cfg.AI.OllamaURL = "ollama", srv.URL
	runner := &runtimeBAgentRunner{cfg: cfg, reg: tools.NewReadRegistry(db.OpenTestDB(t))}
	req := automations.AgentRequest{Instruction: "triage", Tools: []string{}, Deadline: time.Now().Add(time.Minute),
		BeforeModelCall: func() error { return nil }, AfterModelCall: func(int, int) {}}
	res, err := runner.Run(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, "done", res.Text)
	require.Len(t, sink.calls, 1)
	assert.Equal(t, automationAgentSource, sink.calls[0].Purpose)
}

// BGAI-01 (#1886): an agent() child of a background run carries the run's
// origin, so the watchtower server it starts is the run's too; an owner
// run's child carries none (its run marker names the trigger).
func TestAutomationAgentEnv_CarriesOrigin(t *testing.T) {
	env := automationAgentEnv(aiconsent.WithAdmitted(context.Background(), "run:7"), 7)
	assert.Contains(t, env, "WATCHTOWER_AUTOMATION_RUN_ID=7")
	assert.Contains(t, env, aiconsent.EnvOrigin+"=background")
	assert.Contains(t, env, aiconsent.EnvAdmitted+"=run:7")

	owner := automationAgentEnv(aiconsent.WithOwnerStarted(context.Background()), 7)
	for _, kv := range owner {
		assert.False(t, strings.HasPrefix(kv, aiconsent.EnvOrigin+"=") || strings.HasPrefix(kv, aiconsent.EnvAdmitted+"="), kv)
	}
}

// Codex starts its MCP servers with a filtered environment: the agent's
// watchtower server gets the origin only when codex is told to pass it.
func TestCodexAgentServerEnv_NamesOrigin(t *testing.T) {
	assert.Equal(t, []string{automations.RunEnvMarker, aiconsent.EnvOrigin, aiconsent.EnvAdmitted}, automationAgentServerEnv)
}
