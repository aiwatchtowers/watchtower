package connectmcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentbrowser"
	"watchtower/internal/browserwire"
	"watchtower/internal/connectplay"
	"watchtower/internal/connectwire"
)

var fiveBrowserTools = []string{"browser_open", "browser_read", "browser_act", "browser_login", "browser_give_up"}

type browserCall struct {
	verb string
	args agentbrowser.VerbArgs
}

// fakeBrowser records the runner's calls and answers with res and err.
type fakeBrowser struct {
	mu    sync.Mutex
	calls []browserCall
	res   agentbrowser.Result
	err   error
}

func (f *fakeBrowser) run(_ context.Context, verb string, args agentbrowser.VerbArgs) (agentbrowser.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, browserCall{verb, args})
	return f.res, f.err
}

func (f *fakeBrowser) got() []browserCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// connectTo is a client of srv.
func connectTo(t *testing.T, srv *Server) *mcpsdk.ClientSession {
	t.Helper()
	ctx := context.Background()
	st, ct := mcpsdk.NewInMemoryTransports()
	ss, err := srv.s.Connect(ctx, st, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, ct, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func browserSession(t *testing.T, c Caller, run BrowserRunner) *mcpsdk.ClientSession {
	t.Helper()
	srv := NewServer(c, []connectplay.Playbook{slack(t)})
	srv.MountBrowser(run)
	return connectTo(t, srv)
}

func listed(t *testing.T, cs *mcpsdk.ClientSession) []*mcpsdk.Tool {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	require.NoError(t, err)
	return res.Tools
}

func TestConnectMCP_BrowserToolList(t *testing.T) {
	all := connectplay.Playbook{Service: "company", Vendor: "google", Tools: connectplay.KnownTools, Secrets: []string{"google_client_secret"}}

	without := listed(t, connectTo(t, NewServer(&fakeCaller{}, []connectplay.Playbook{all})))
	assert.ElementsMatch(t, connectplay.KnownTools, toolNames(without))

	srv := NewServer(&fakeCaller{}, []connectplay.Playbook{all})
	srv.MountBrowser((&fakeBrowser{}).run)
	with := listed(t, connectTo(t, srv))
	assert.ElementsMatch(t, append(slices.Clone(connectplay.KnownTools), fiveBrowserTools...), toolNames(with))

	// The connect tools themselves are the same, definition included.
	with = slices.DeleteFunc(with, func(tl *mcpsdk.Tool) bool { return slices.Contains(fiveBrowserTools, tl.Name) })
	a, err := json.Marshal(without)
	require.NoError(t, err)
	b, err := json.Marshal(with)
	require.NoError(t, err)
	assert.Equal(t, string(a), string(b))
	for _, name := range fiveBrowserTools {
		assert.NotContains(t, connectplay.KnownTools, name, "no playbook can ask for a browser tool")
	}
}

// The instructions line is there only when a browser was asked for and is
// not available; the server of a words run says nothing new.
func TestConnectMCP_WithoutBrowserInstructions(t *testing.T) {
	pbs := []connectplay.Playbook{slack(t)}
	assert.Empty(t, connectTo(t, NewServer(&fakeCaller{}, pbs)).InitializeResult().Instructions)
	cs := connectTo(t, NewServer(&fakeCaller{}, pbs, WithoutBrowser()))
	assert.Contains(t, cs.InitializeResult().Instructions, "the browser is not available in this run; guide in words")
	assert.ElementsMatch(t, slack(t).Tools, toolNames(listed(t, cs)))
}

func TestConnectMCP_ReadMaxChars(t *testing.T) {
	b := &fakeBrowser{}
	cs := browserSession(t, &fakeCaller{}, b.run)
	for _, c := range []struct {
		args map[string]any
		want int
	}{
		{map[string]any{}, 8000},
		{map[string]any{"max_chars": 0}, 8000},
		{map[string]any{"max_chars": -5}, 8000},
		{map[string]any{"max_chars": 1}, 1},
		{map[string]any{"max_chars": 20000}, 20000},
		{map[string]any{"max_chars": 25000}, 20000},
	} {
		text, isErr := call(t, cs, "browser_read", c.args)
		require.False(t, isErr, text)
		calls := b.got()
		assert.Equal(t, c.want, calls[len(calls)-1].args.MaxChars, "%v", c.args)
	}
}

func TestConnectMCP_ToolsMapToVerbs(t *testing.T) {
	text := "acme"
	empty := ""
	for _, c := range []struct {
		tool string
		args map[string]any
		want browserCall
	}{
		{"browser_open", map[string]any{"url": "https://example.com/a"}, browserCall{agentbrowser.VerbOpen, agentbrowser.VerbArgs{URL: "https://example.com/a"}}},
		{"browser_read", map[string]any{}, browserCall{agentbrowser.VerbRead, agentbrowser.VerbArgs{MaxChars: 8000}}},
		{"browser_read", map[string]any{"mode": "text", "find": "Create", "offset": 40, "max_chars": 100},
			browserCall{agentbrowser.VerbRead, agentbrowser.VerbArgs{Mode: "text", Find: "Create", Offset: 40, MaxChars: 100}}},
		{"browser_act", map[string]any{"ref": "o7", "action": "click"}, browserCall{agentbrowser.VerbAct, agentbrowser.VerbArgs{Ref: "o7", Action: "click"}}},
		{"browser_act", map[string]any{"ref": "o7", "action": "type", "text": text}, browserCall{agentbrowser.VerbAct, agentbrowser.VerbArgs{Ref: "o7", Action: "type", Text: &text}}},
		{"browser_act", map[string]any{"ref": "o7", "action": "type", "text": ""}, browserCall{agentbrowser.VerbAct, agentbrowser.VerbArgs{Ref: "o7", Action: "type", Text: &empty}}},
		{"browser_login", map[string]any{"host": "example.com"}, browserCall{agentbrowser.VerbLogin, agentbrowser.VerbArgs{Host: "example.com"}}},
	} {
		b := &fakeBrowser{res: agentbrowser.Result{Text: "the answer"}}
		fc := &fakeCaller{result: `{}`}
		got, isErr := call(t, browserSession(t, fc, b.run), c.tool, c.args)
		require.False(t, isErr, got)
		assert.Equal(t, "the answer", got)
		assert.Equal(t, []browserCall{c.want}, b.got(), c.tool)
		assert.Empty(t, fc.forwarded(), "%s stays off the run's socket", c.tool)
	}
}

// Arguments no tool takes are refused before the browser: a script, a host
// to add.
func TestConnectMCP_BrowserBadArgs(t *testing.T) {
	b := &fakeBrowser{}
	fc := &fakeCaller{result: `{}`}
	cs := browserSession(t, fc, b.run)
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"browser_open", nil},
		{"browser_open", map[string]any{"url": "https://example.com", "allow_host": "example.org"}},
		{"browser_read", map[string]any{"mode": "html"}},
		{"browser_read", map[string]any{"offset": -1}},
		{"browser_read", map[string]any{"max_chars": "many"}},
		{"browser_read", map[string]any{"max_chars": 1.5}},
		{"browser_read", map[string]any{"max_chars": 1e300}},
		{"browser_act", map[string]any{"ref": "o7"}},
		{"browser_act", map[string]any{"ref": "o7", "action": "eval", "text": "1"}},
		{"browser_login", nil},
		{"browser_give_up", map[string]any{"host": "example.com"}},
		{"browser_give_up", map[string]any{"host": "example.com", "reason": strings.Repeat("a", 301)}},
	} {
		text, isErr := call(t, cs, c.tool, c.args)
		assert.True(t, isErr, "%s %v", c.tool, c.args)
		assert.True(t, strings.HasPrefix(text, "bad_args: "), text)
	}
	assert.Empty(t, b.got())
	assert.Empty(t, fc.forwarded())
}

func TestConnectMCP_LoginWaitingIsAState(t *testing.T) {
	b := &fakeBrowser{res: agentbrowser.Result{State: agentbrowser.LoginWaiting, Text: "the owner is signing in"}}
	text, isErr := call(t, browserSession(t, &fakeCaller{}, b.run), "browser_login", map[string]any{"host": "example.com"})
	assert.False(t, isErr)
	assert.Equal(t, `{"state":"waiting"}`, text)
}

func TestConnectMCP_GiveUpGoesToTheController(t *testing.T) {
	b := &fakeBrowser{}
	fc := &fakeCaller{result: `{}`}
	cs := browserSession(t, fc, b.run)
	args := map[string]any{"host": "accounts.example.com", "reason": "this browser is not supported"}
	text, isErr := call(t, cs, "browser_give_up", args)
	require.False(t, isErr, text)
	assert.Equal(t, `{}`, text)
	assert.Equal(t, []string{connectwire.ToolBrowserGiveUp}, fc.forwarded())
	assert.JSONEq(t, `{"host":"accounts.example.com","reason":"this browser is not supported"}`, fc.args[0])
	assert.Empty(t, b.got(), "the browser itself is the Desktop's to retire")

	fc.err = &connectwire.Error{Code: connectwire.CodeClosed, Message: "the connect run has ended"}
	text, isErr = call(t, cs, "browser_give_up", args)
	assert.True(t, isErr)
	assert.Equal(t, "closed: the connect run has ended", text)
}

func TestConnectMCP_ErrorCodesReachTheModel(t *testing.T) {
	tools := map[string]map[string]any{
		"browser_open":  {"url": "https://example.com"},
		"browser_read":  {},
		"browser_act":   {"ref": "o7", "action": "click"},
		"browser_login": {"host": "example.com"},
	}
	for _, code := range []string{browserwire.CodeClosed, browserwire.CodeCrashed, browserwire.CodeNoGrant, browserwire.CodeUnknownKey,
		browserwire.CodeNoDesktop, browserwire.CodeOutsideGrant, browserwire.CodeOwnerWheel} {
		b := &fakeBrowser{err: &browserwire.Error{Code: code, Message: "what happened"}}
		cs := browserSession(t, &fakeCaller{}, b.run)
		for tool, args := range tools {
			text, isErr := call(t, cs, tool, args)
			assert.True(t, isErr, "%s %s", tool, code)
			assert.Equal(t, code+": what happened", text, tool)
		}
	}
	// Anything else is failed, as from the connect tools.
	b := &fakeBrowser{err: errors.New("database is locked")}
	text, isErr := call(t, browserSession(t, &fakeCaller{}, b.run), "browser_read", map[string]any{})
	assert.True(t, isErr)
	assert.Equal(t, "failed: database is locked", text)
}

// No browser tool holds the model's turn past CallTimeout, which is under
// Codex's own 60 s: the model learns that the outcome is unknown, or, where
// a repeat is harmless, that it may call again.
func TestConnectMCP_BrowserCallHasADeadline(t *testing.T) {
	for tool, c := range map[string]struct {
		args  map[string]any
		again bool
	}{
		"browser_open":  {map[string]any{"url": "https://example.com"}, false},
		"browser_read":  {map[string]any{}, true},
		"browser_act":   {map[string]any{"ref": "o7", "action": "click"}, false},
		"browser_login": {map[string]any{"host": "example.com"}, true},
	} {
		t.Run(tool, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cs := browserSession(t, &fakeCaller{}, func(ctx context.Context, _ string, _ agentbrowser.VerbArgs) (agentbrowser.Result, error) {
					<-ctx.Done()
					return agentbrowser.Result{}, ctx.Err()
				})
				start := time.Now()
				text, isErr := call(t, cs, tool, c.args)
				assert.Equal(t, connectwire.CallTimeout, time.Since(start))
				assert.True(t, isErr)
				assert.True(t, strings.HasPrefix(text, "timeout: "), text)
				if c.again {
					assert.Contains(t, text, "call it again")
				} else {
					assert.Contains(t, text, "unknown")
					assert.NotContains(t, text, "call it again")
				}
			})
		})
	}
}

// A Desktop that holds a command for the wheel answers owner_wheel before the
// tool call runs out: the model hears that nothing was done, not a timeout
// with an unknown outcome.
func TestConnectMCP_OwnerWheelReachesTheModel(t *testing.T) {
	for tool, args := range map[string]map[string]any{
		"browser_open": {"url": "https://example.com"},
		"browser_act":  {"ref": "o7", "action": "click"},
	} {
		t.Run(tool, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cs := browserSession(t, &fakeCaller{}, func(ctx context.Context, verb string, _ agentbrowser.VerbArgs) (agentbrowser.Result, error) {
					near, far := net.Pipe()
					go func() {
						defer func() { _ = far.Close() }()
						r := bufio.NewReader(far)
						_, _ = r.ReadBytes('\n')
						_, _ = far.Write([]byte(`{"ok":true}` + "\n"))
						_, _ = r.ReadBytes('\n')
						time.Sleep(browserwire.ConnectWheelWait) // fake clock: the owner has the wheel
						_, _ = far.Write([]byte(`{"error":{"code":"owner_wheel","message":"the owner is using the browser"},"id":1}` + "\n"))
					}()
					c, err := browserwire.Handshake(ctx, near, browserwire.Hello{V: browserwire.Version, Key: agentbrowser.ConnectKey(7)})
					if err != nil {
						return agentbrowser.Result{}, err
					}
					defer func() { _ = c.Close() }()
					return agentbrowser.Result{}, c.Call(ctx, verb, nil, nil) // the verb's own command
				})
				start := time.Now()
				text, isErr := call(t, cs, tool, args)
				assert.True(t, isErr)
				assert.Equal(t, "owner_wheel: the owner is using the browser", text)
				assert.Equal(t, browserwire.ConnectWheelWait, time.Since(start))
			})
		})
	}
}

// A call the client dropped did not run out of its time.
func TestConnectMCP_CancelledBrowserCallIsNoTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	bt := browserTools[0]
	h := bt.handler(func(ctx context.Context, _ string, _ agentbrowser.VerbArgs) (agentbrowser.Result, error) {
		cancel()
		<-ctx.Done()
		return agentbrowser.Result{}, ctx.Err()
	}, resolved(&mcpsdk.Tool{Name: bt.name, InputSchema: bt.schema}))
	// Not through a client: one that cancelled gets no result to look at.
	res, err := h(ctx, &mcpsdk.CallToolRequest{Params: &mcpsdk.CallToolParamsRaw{
		Name: bt.name, Arguments: json.RawMessage(`{"url":"https://example.com"}`)}})
	require.NoError(t, err)
	assert.True(t, res.IsError)
	assert.Equal(t, "failed: context canceled", res.Content[0].(*mcpsdk.TextContent).Text)
}

// A whole number is one however the model writes it.
func TestConnectMCP_WholeNumbersInAnySpelling(t *testing.T) {
	bt := browserTools[1]
	schema := resolved(&mcpsdk.Tool{Name: bt.name, InputSchema: bt.schema})
	for raw, want := range map[string]agentbrowser.VerbArgs{
		`{"offset":100.0,"max_chars":200.0}`: {Offset: 100, MaxChars: 200},
		`{"offset":1e2,"max_chars":2E+2}`:    {Offset: 100, MaxChars: 200},
		`{"offset":0.0,"max_chars":-5.0}`:    {MaxChars: 8000},
		`{"max_chars":2.5e4}`:                {MaxChars: 20000},
		`{"offset":9007199254740993}`:        {Offset: 9007199254740993, MaxChars: 8000},
	} {
		got, err := bt.args(schema, json.RawMessage(raw))
		require.NoError(t, err, raw)
		assert.Equal(t, want, got, raw)
	}
	for _, raw := range []string{`{"offset":1.5}`, `{"max_chars":0.5}`, `{"offset":1e30}`, `{"max_chars":1e30}`,
		`{"max_chars":-1e30}`, `{"offset":9223372036854775808}`, `{"offset":1e999}`} {
		_, err := bt.args(schema, json.RawMessage(raw))
		var we *connectwire.Error
		require.ErrorAs(t, err, &we, raw)
		assert.Equal(t, connectwire.CodeBadArgs, we.Code, raw)
	}
}
