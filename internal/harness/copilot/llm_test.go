package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness/acpkit/acpkittest"
	"watchtower/internal/llmusage"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// fakeCopilot is an installed `copilot` that is no Copilot: a script that
// logs how it was started, then runs a fake agent.
type fakeCopilot struct {
	cfg  *config.Config
	home string // the owner's Copilot home
	log  string
	sid  string // a file; the session id in it is the folder each launch writes, as Copilot does
}

// installFake puts a copilot that execs argv where the config finds it.
func installFake(t *testing.T, argv []string) *fakeCopilot {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("COPILOT_HOME", "")
	for _, name := range append(slices.Clone(tokenVars), terminalSessionEnv) {
		t.Setenv(name, "")
	}
	f := &fakeCopilot{home: filepath.Join(root, "home", ".copilot"), log: filepath.Join(root, "launches"), sid: filepath.Join(root, "sid")}
	if err := os.MkdirAll(f.home, 0o700); err != nil {
		t.Fatal(err)
	}
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	script := "#!/bin/sh\n" +
		`echo "args=$* home=${COPILOT_HOME} session=${` + terminalSessionEnv + `} origin=${` + aiconsent.EnvOrigin + `} files=$(ls -A | wc -l | tr -d ' ')" >> '` + f.log + "'\n" +
		"if [ -s '" + f.sid + "' ]; then d=\"${COPILOT_HOME:-$HOME/.copilot}/" + sessionStateDir + "/$(cat '" + f.sid + "')\"; mkdir -p \"$d\"; echo prompt > \"$d/events.jsonl\"; fi\n" +
		"exec " + strings.Join(quoted, " ") + "\n"
	bin := filepath.Join(root, "copilot")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	f.cfg = &config.Config{ActiveWorkspace: "acme", Agents: map[string]config.AgentConfig{string(ID): {Path: bin}}}
	return f
}

func (f *fakeCopilot) launches(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(f.log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

func (f *fakeCopilot) privateHome() string {
	return filepath.Join(f.cfg.WorkspaceDir(), "harness", "copilot-home")
}

// kitFake is a fakeCopilot that plays a scenario of the kit's fake agent,
// which offers no Copilot options.
func kitFake(t *testing.T, scenario string) *fakeCopilot {
	t.Helper()
	was := sessionOptions
	sessionOptions = nil
	t.Cleanup(func() { sessionOptions = was })
	return installFake(t, acpkittest.Command(t, scenario))
}

const (
	helloAnswer = `{"jsonrpc":"2.0","id":%ID%,"result":{"protocolVersion":1,"agentCapabilities":{"promptCapabilities":{"image":true,"embeddedContext":true},"mcpCapabilities":{"http":true}},"agentInfo":{"name":"Copilot","version":"1.0.125"}}}`
	allowOff    = `{"type":"select","id":"allow_all","name":"Permissions","category":"permissions","currentValue":"off","options":[{"value":"off","name":"Manual"},{"value":"on","name":"Allow All"}]}`
	newAnswer   = `{"jsonrpc":"2.0","id":%ID%,"result":{"sessionId":"s","configOptions":[` + allowOff + `]}}`
	turnAnswer  = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","messageId":"m1","content":{"type":"text","text":"Hello"}}}}
{"jsonrpc":"2.0","id":%ID%,"result":{"stopReason":"end_turn"}}`
)

func rpcError(text string) string {
	return `{"jsonrpc":"2.0","id":%ID%,"error":{"code":-32603,"message":"` + text + `"}}`
}

// scripted is a fakeCopilot that answers each request, by method, with the
// given lines and appends every line it reads to the returned file. It ends
// with its stdin.
func scripted(t *testing.T, answers map[string]string) (f *fakeCopilot, got string) {
	t.Helper()
	all := map[string]string{"initialize": helloAnswer, "session/new": newAnswer, "session/prompt": turnAnswer}
	for method, text := range answers {
		all[method] = text
	}
	dir := t.TempDir()
	got = filepath.Join(dir, "got")
	script := `while IFS= read -r line; do printf '%s\n' "$line" >> '` + got + `'
id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
case "$line" in
`
	n := 0
	for method, text := range all {
		n++
		file := filepath.Join(dir, "answer-"+string(rune('a'+n)))
		if err := os.WriteFile(file, []byte(text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		script += `*'"method":"` + method + `"'*) sed "s/%ID%/$id/" '` + file + "' ;;\n"
	}
	return installFake(t, []string{"/bin/sh", "-c", script + "esac; done"}), got
}

func failureOf(t *testing.T, err error) *providers.Failure {
	t.Helper()
	var f *providers.Failure
	if !errors.As(err, &f) {
		t.Fatalf("error %v is no providers.Failure", err)
	}
	if f.Provider != string(ID) {
		t.Errorf("provider %q, want %q", f.Provider, ID)
	}
	return f
}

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

// ledger collects the calls recorded from here on.
func ledger(t *testing.T) func() []llmusage.Call {
	t.Helper()
	sink := &ledgerSink{}
	llmusage.SetSink(sink)
	t.Cleanup(func() { llmusage.SetSink(&ledgerSink{}) })
	return func() []llmusage.Call {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		return slices.Clone(sink.calls)
	}
}

func ctxFor(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func generateOn(t *testing.T, f *fakeCopilot) (string, error) {
	t.Helper()
	text, _, _, err := NewGenerator("light", "strong", f.cfg).Generate(ctxFor(t), "system", "user", "")
	return text, err
}

func TestCopilotBackgroundUsesPrivateHome(t *testing.T) {
	f, _ := scripted(t, nil)
	t.Setenv(terminalSessionEnv, "42")
	ctx := digest.WithSource(aiconsent.WithAdmitted(ctxFor(t), "phase:digests"), "digest.channel")
	if text, _, _, err := NewGenerator("light", "strong", f.cfg).Generate(ctx, "system", "user", ""); err != nil || text != "Hello" {
		t.Fatalf("Generate = %q, %v", text, logredact.Full(err))
	}
	got := f.launches(t)
	if len(got) != 1 || !strings.Contains(got[0], " home="+f.privateHome()+" session= origin=background files=0") ||
		!strings.HasPrefix(got[0], "args=--acp --disable-builtin-mcps --model ") {
		t.Errorf("launches %q", got)
	}
	info, err := os.Stat(f.privateHome())
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("private home %v, %v, want 0700", info, err)
	}
	for _, home := range []string{f.home, f.privateHome()} {
		if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
			t.Errorf("%s has %d entries (%v): Watchtower writes into no Copilot home", home, len(entries), err)
		}
	}
}

func TestCopilotInteractiveRoleUsesOwnerHome(t *testing.T) {
	f, _ := scripted(t, nil)
	c := NewClient("auto", "", f.cfg)
	if _, _, err := c.QuerySync(ctxFor(t), "", "hi", ""); err != nil {
		t.Fatal(logredact.Full(err))
	}
	if got := f.launches(t); len(got) != 1 || !strings.Contains(got[0], " home= ") {
		t.Errorf("launches %q, want COPILOT_HOME left alone", got)
	}
	// The same client is a background role for a background caller, for a run
	// that must see no MCP server, and when the wiring says so.
	noMCP, background := NewClient("auto", "x.db", f.cfg), NewClient("auto", "", f.cfg)
	noMCP.SetNoMCPServers()
	background.SetBackground()
	for name, run := range map[string]struct {
		c   *Client
		ctx context.Context
	}{
		"origin": {c, aiconsent.WithAdmitted(ctxFor(t), "phase:digests")}, "no mcp": {noMCP, ctxFor(t)}, "set": {background, ctxFor(t)},
	} {
		if _, _, err := run.c.QuerySync(run.ctx, "", "hi", ""); err != nil {
			t.Fatal(name, logredact.Full(err))
		}
		got := f.launches(t)
		if !strings.Contains(got[len(got)-1], " home="+f.privateHome()+" ") {
			t.Errorf("%s: launch %q, want the private home", name, got[len(got)-1])
		}
	}
}

func TestCopilotIsolatedHomeRequired(t *testing.T) {
	isolation := func(t *testing.T, f *fakeCopilot, launches int) {
		t.Helper()
		_, err := generateOn(t, f)
		if got := failureOf(t, err); got.Category != providers.Capability || !errors.Is(err, ErrIsolationUnavailable) {
			t.Errorf("failure %q %v, want isolation_unavailable", got.Category, err)
		}
		got := f.launches(t)
		if len(got) != launches {
			t.Fatalf("launches %q, want %d", got, launches)
		}
		for _, l := range got {
			if !strings.Contains(l, " home="+f.privateHome()+" ") {
				t.Errorf("launch %q outside the private home", l)
			}
		}
	}
	t.Run("rejected in session/new", func(t *testing.T) {
		f, _ := scripted(t, map[string]string{"session/new": rpcError("COPILOT_HOME is not supported by this version")})
		isolation(t, f, 1)
	})
	t.Run("rejected at start", func(t *testing.T) {
		f := installFake(t, []string{"/bin/sh", "-c", `echo "Error: cannot use $COPILOT_HOME" >&2; exit 1`})
		isolation(t, f, 1)
	})
	t.Run("cannot be created", func(t *testing.T) {
		f, _ := scripted(t, nil)
		if err := os.MkdirAll(f.cfg.WorkspaceDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.cfg.WorkspaceDir(), "harness"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		isolation(t, f, 0)
	})
	t.Run("no workspace", func(t *testing.T) {
		f, _ := scripted(t, nil)
		f.cfg.ActiveWorkspace = ""
		isolation(t, f, 0)
	})
}

// What Copilot says of the sign-in or the model wins over a file of the
// private home that its text cites.
func TestCopilotHomeInTheTextIsNotIsolation(t *testing.T) {
	for text, want := range map[string]providers.ErrorCategory{
		"Not logged in: no token in $COPILOT_HOME/config.json": providers.Auth,
		"Model x is not available, see $COPILOT_HOME/logs":     providers.Model,
	} {
		t.Run(string(want), func(t *testing.T) {
			f := installFake(t, []string{"/bin/sh", "-c", `echo "Error: ` + text + `" >&2; exit 1`})
			_, err := generateOn(t, f)
			if got := failureOf(t, err); got.Category != want || errors.Is(err, ErrIsolationUnavailable) {
				t.Errorf("%q: %s", text, got.Category)
			}
		})
	}
}

func TestCopilotBackgroundClassicTokenNamesVar(t *testing.T) {
	f, _ := scripted(t, map[string]string{"session/new": rpcError("Classic personal access tokens are not supported")})
	t.Setenv("GH_TOKEN", "fake-value")
	_, err := generateOn(t, f)
	if got := failureOf(t, err); got.Category != providers.Auth {
		t.Errorf("category %q, want auth", got.Category)
	}
	if text := logredact.Full(err); !strings.Contains(text, "GH_TOKEN") || strings.Contains(text, "fake-value") {
		t.Errorf("text %q must name the variable and not its value", text)
	}
	if got := f.launches(t); len(got) != 1 {
		t.Errorf("launches %q, want one", got)
	}
}

func TestCopilotSessionTurnsAllowAllOff(t *testing.T) {
	on := strings.Replace(allowOff, `"currentValue":"off"`, `"currentValue":"on"`, 1)
	f, got := scripted(t, map[string]string{
		"session/new":               strings.Replace(newAnswer, allowOff, on, 1),
		"session/set_config_option": `{"jsonrpc":"2.0","id":%ID%,"result":{"configOptions":[` + allowOff + `]}}`,
	})
	if _, err := generateOn(t, f); err != nil {
		t.Fatal(logredact.Full(err))
	}
	if raw, _ := os.ReadFile(got); !strings.Contains(string(raw), `"configId":"allow_all"`) {
		t.Error("the owner's allow-all was left on")
	}

	gone, got := scripted(t, map[string]string{"session/new": `{"jsonrpc":"2.0","id":%ID%,"result":{"sessionId":"s"}}`})
	_, err := generateOn(t, gone)
	if f := failureOf(t, err); f.Category != providers.Capability {
		t.Errorf("without the option: %q, want a capability failure", f.Category)
	}
	if raw, _ := os.ReadFile(got); strings.Contains(string(raw), "session/prompt") {
		t.Error("a prompt went to an agent whose permissions are unknown")
	}
}

// A permission request is refused: the kit's scenario goes on only then with
// the turn that it ends as cancelled.
func TestCopilotRefusesPermission(t *testing.T) {
	f := kitFake(t, "permission")
	c := NewClient("auto", "", f.cfg)
	c.EmitToolEvents()
	chunks, errs, _ := c.Query(ctxFor(t), "", "hi", "")
	failed := false
	for chunk := range chunks {
		if chunk.Tool != nil && chunk.Tool.Done {
			failed = !chunk.Tool.OK
		}
	}
	if got := failureOf(t, <-errs); !failed || got.Category != providers.Cancelled {
		t.Errorf("tool failed=%v, category %q", failed, got.Category)
	}
}

func TestCopilotCrashIsTypedAndNextCallStartsAnew(t *testing.T) {
	calls := ledger(t)
	f := kitFake(t, "crash")
	for range 2 {
		_, err := generateOn(t, f)
		if got := failureOf(t, err); got.Category != providers.Transport || !errors.Is(err, ErrTransportCrashed) {
			t.Fatalf("failure %q %v, want transport_crashed", got.Category, err)
		}
	}
	if got := f.launches(t); len(got) != 2 {
		t.Errorf("%d launches, want one per call", len(got))
	}
	if got := calls(); len(got) != 2 || got[0].OK || !got[0].Estimated {
		t.Errorf("ledger %+v, want two failed, estimated rows", got)
	}
}

// The agent is deaf to everything but a SIGKILL. Its process group must be
// gone when the call returns, and nobody waits for a consumer that is gone.
func TestCopilotCancelKillsTheGroup(t *testing.T) {
	was := sessionOptions
	sessionOptions = nil
	t.Cleanup(func() { sessionOptions = was })
	fake := acpkittest.New(t)
	f := installFake(t, fake.Argv("hang"))
	ctx, cancel := context.WithCancel(ctxFor(t))
	chunks, errs, _ := NewClient("auto", "", f.cfg).Query(ctx, "", "hi", "")
	if c := <-chunks; c.Text != "Hello" {
		t.Fatalf("first chunk %+v", c)
	}
	cancel()
	if got := failureOf(t, <-errs); got.Category != providers.Cancelled || !errors.Is(got, context.Canceled) {
		t.Errorf("failure %q %v", got.Category, got)
	}
	for {
		select {
		case _, open := <-fake.Lines: // ends when no process of the fake is left
			if open {
				continue
			}
		case <-time.After(20 * time.Second):
			t.Error("a process of the call outlived it")
		}
		break
	}
	if got := f.launches(t); len(got) != 1 {
		t.Errorf("launches %q", got)
	}
}

func TestCopilotUsageGoesToTheLedger(t *testing.T) {
	calls := ledger(t)
	f := kitFake(t, "usage")
	_, usage, _, err := NewGenerator("light", "strong", f.cfg).Generate(ctxFor(t), "", "hi", "")
	if err != nil {
		t.Fatal(logredact.Full(err))
	}
	want := llmusage.Tokens{Input: 355, CacheRead: 5492, Output: 36}
	if usage.Tokens != want {
		t.Errorf("usage %+v, want %+v", usage.Tokens, want)
	}
	got := calls()
	if len(got) != 1 || got[0].Tokens != want || !got[0].OK || got[0].Provider != "copilot" || got[0].Model != usage.Model {
		t.Fatalf("ledger %+v", got)
	}
	if got[0].EstCostUSD != nil {
		t.Errorf("cost %v, want none: ACP carries no price", *got[0].EstCostUSD)
	}
}

func TestCopilotReadUsage(t *testing.T) {
	for _, raw := range []string{"", "null", "[]", `"x"`} {
		if got := readUsage(json.RawMessage(raw)); got != nil {
			t.Errorf("readUsage(%q) = %+v, want nil", raw, got)
		}
	}
	got := readUsage(json.RawMessage(`{"inputTokens":7,"outputTokens":20,"cachedReadTokens":1000,"cachedWriteTokens":5}`))
	if want := (llmusage.Tokens{Input: 7, CacheRead: 1000, CacheWrite5m: 5, Output: 20}); got == nil || *got != want {
		t.Errorf("readUsage = %+v, want %+v", got, want)
	}
}

func TestCopilotToolsServer(t *testing.T) {
	f, got := scripted(t, nil)
	t.Setenv("WT_TEST_SOCKET", "sock")
	c := NewClient("auto", "x.db", f.cfg)
	c.SetMCPArgs([]string{"--chat"})
	c.SetMCPEnvVars([]string{"WT_TEST_SOCKET", "WT_TEST_UNSET"})
	if _, _, err := c.QuerySync(ctxFor(t), "", "hi", ""); err != nil {
		t.Fatal(logredact.Full(err))
	}
	raw, _ := os.ReadFile(got)
	if s := string(raw); !strings.Contains(s, `"args":["mcp","--db-path","x.db","--chat"]`) || !strings.Contains(s, `"env":[{"name":"WT_TEST_SOCKET","value":"sock"}]`) {
		t.Errorf("session/new %s", s)
	}
}

func TestCopilotPrompt(t *testing.T) {
	blocks, err := promptBlocks("", "/allow-all", nil)
	if err != nil || len(blocks) != 1 || strings.HasPrefix(blocks[0].Text, "/") {
		t.Errorf("blocks %+v, %v: a leading slash is a Copilot command", blocks, err)
	}
	blocks, _ = promptBlocks("be brief", "hi", nil)
	if !strings.Contains(blocks[0].Text, "be brief\n\nRequest:\n\nhi") {
		t.Errorf("text %q", blocks[0].Text)
	}
	png := filepath.Join(t.TempDir(), "a")
	if err := os.WriteFile(png, []byte("\x89PNG\r\n\x1a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if blocks, err = promptBlocks("", "hi", []string{png}); err != nil || len(blocks) != 2 || blocks[1].MIMEType != "image/png" {
		t.Errorf("blocks %+v, %v", blocks, err)
	}
	if err := os.WriteFile(png, []byte("text"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = promptBlocks("", "hi", []string{png}); err == nil {
		t.Error("a text file passed for an image")
	}
}

func TestCopilotNoBinary(t *testing.T) {
	f, _ := scripted(t, nil)
	f.cfg.Agents = nil
	wasLogin, wasDirs := loginPATH, systemBinDirs
	loginPATH, systemBinDirs = func() string { return "" }, nil
	t.Cleanup(func() { loginPATH, systemBinDirs = wasLogin, wasDirs })
	t.Setenv("PATH", t.TempDir())
	calls := ledger(t)
	_, err := generateOn(t, f)
	if got := failureOf(t, err); got.Category != providers.Transport {
		t.Errorf("category %q", got.Category)
	}
	if got := calls(); len(got) != 1 || got[0].OK || got[0].Input != 0 {
		t.Errorf("ledger %+v, want one failed row without tokens", got)
	}
}

func TestCopilotEmptyAnswerIsNoSuccess(t *testing.T) {
	f, _ := scripted(t, map[string]string{"session/prompt": `{"jsonrpc":"2.0","id":%ID%,"result":{"stopReason":"end_turn"}}`})
	_, err := generateOn(t, f)
	if got := failureOf(t, err); got.Category != providers.InvalidOutput {
		t.Errorf("category %q", got.Category)
	}
	for reason, want := range map[string]providers.ErrorCategory{
		"max_tokens": providers.InvalidOutput, "refusal": providers.Policy, "cancelled": providers.Cancelled,
		"max_turn_requests": providers.Budget, "new_reason": providers.InvalidOutput,
	} {
		if got := failureOf(t, stopError(reason)); got.Category != want {
			t.Errorf("%s: %q, want %q", reason, got.Category, want)
		}
	}
}
