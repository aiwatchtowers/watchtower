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
	fill string // a file; when it exists each launch writes a prompt into its home and an image into its TMPDIR, as Copilot does
	temp string // the pid and the TMPDIR of each launch that did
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
	f := &fakeCopilot{home: filepath.Join(root, "home", ".copilot"), log: filepath.Join(root, "launches"), fill: filepath.Join(root, "fill"), temp: filepath.Join(root, "temp")}
	if err := os.MkdirAll(f.home, 0o700); err != nil {
		t.Fatal(err)
	}
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	script := "#!/bin/sh\n" +
		`echo "args=$* home=${COPILOT_HOME} session=${` + terminalSessionEnv + `} origin=${` + aiconsent.EnvOrigin + `} files=$(ls -A | wc -l | tr -d ' ') toolcache=${COPILOT_MCP_TOOL_CACHE-unset}" >> '` + f.log + "'\n" +
		"if [ -e '" + f.fill + "' ]; then d=\"${COPILOT_HOME:-$HOME/.copilot}\"; mkdir -p \"$d/session-state/s\"; " +
		`for n in session-state/s/events.jsonl session-store.db session-store.db-wal; do echo prompt > "$d/$n"; done; echo image > "$TMPDIR/acp-resource-1.png"; echo "$$ $TMPDIR" >> '` + f.temp + `'; fi` + "\n" +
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

// writesHome makes each launch of f leave a prompt in its home.
func (f *fakeCopilot) writesHome(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(f.fill, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// homeOf is the COPILOT_HOME of a launch.
func homeOf(launch string) string {
	_, rest, _ := strings.Cut(launch, " home=")
	home, _, _ := strings.Cut(rest, " session=")
	return home
}

// kitFake is a fakeCopilot that plays a scenario of the kit's fake agent,
// which offers no Copilot options. args are the fake agent's own.
func kitFake(t *testing.T, scenario string, args ...string) *fakeCopilot {
	t.Helper()
	was := sessionOptions
	sessionOptions = nil
	t.Cleanup(func() { sessionOptions = was })
	return installFake(t, append(acpkittest.Command(t, scenario), args...))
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
// given lines and appends every line it reads to the returned file; "refused"
// answers our refusal of a permission. %ID% is the request's id, %SERVER% the
// name our MCP server got. That server comes up at once; with the answer
// "server" set to "slow" it is ready only at the prompt, with "exits" never. It
// ends with its stdin. %ASK% is the id of the last request, for the answer to
// "session/cancel", which has none.
func scripted(t *testing.T, answers map[string]string) (f *fakeCopilot, got string) {
	t.Helper()
	return scriptedWith(t, answers, "")
}

// scriptedWith is scripted with a shell script to run on each $line before its
// answer. $ready is the ready file our MCP server was given.
func scriptedWith(t *testing.T, answers map[string]string, first string) (f *fakeCopilot, got string) {
	t.Helper()
	all := map[string]string{"initialize": helloAnswer, "session/new": newAnswer, "session/prompt": turnAnswer}
	for method, text := range answers {
		all[method] = text
	}
	server := all["server"]
	delete(all, "server")
	dir := t.TempDir()
	got = filepath.Join(dir, "got")
	script := `while IFS= read -r line; do printf '%s\n' "$line" >> '` + got + `'
id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
ask=${id:-$ask}
name=$(printf '%s' "$line" | sed -n 's/.*"name":"\(watchtower_[0-9a-f]*\)".*/\1/p')
server=${name:-$server}
file=$(printf '%s' "$line" | sed -n 's/.*"--ready-file","\([^"]*\)".*/\1/p')
ready=${file:-$ready}
case "` + server + `:$line" in slow:*'"method":"session/prompt"'*|:*) if [ -n "$ready" ]; then : > "$ready"; fi ;; esac
` + first + `
case "$line" in
`
	n := 0
	for method, text := range all {
		n++
		file := filepath.Join(dir, "answer-"+string(rune('a'+n)))
		if err := os.WriteFile(file, []byte(text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		match := `"method":"` + method + `"`
		if method == "refused" {
			match = `"optionId":"reject_once"`
		}
		script += `*'` + match + `'*) sed "s/%ID%/$id/;s/%ASK%/$ask/;s/%SERVER%/$server/" '` + file + "' ;;\n"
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
	if len(got) != 1 || !strings.Contains(got[0], " session= origin=background files=0") || filepath.Dir(homeOf(got[0])) != f.privateHome() ||
		!strings.HasPrefix(got[0], "args=--acp --disable-builtin-mcps --no-auto-update --model ") {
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
			if filepath.Dir(homeOf(l)) != f.privateHome() {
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

// Of COPILOT_ variables a call gets its own home and those of keptVars.
func TestCopilotChildEnv(t *testing.T) {
	kept := []string{"COPILOT_GITHUB_TOKEN=t", "COPILOT_GH_HOST=h", "GH_HOST=h", "GH_TOKEN=t", "HTTPS_PROXY=p", "NO_PROXY=p", "COPILOT_SYSTEM_PROXY=0"}
	dropped := []string{
		"COPILOT_HOME=x", "COPILOT_ALLOW_ALL=true", "COPILOT_PROVIDER_BASE_URL=x", "COPILOT_PROVIDERS_CONFIG=x", "COPILOT_MODEL=x", "COPILOT_OFFLINE=true",
		"COPILOT_CUSTOM_INSTRUCTIONS_DIRS=x", "COPILOT_SKILLS_DIRS=x", "COPILOT_OTEL_ENABLED=true", "COPILOT_HOOK_X=x", "COPILOT_NEW_ONE=x", "COPILOT_AUTO_UPDATE=true",
	}
	env := childEnv(ctxFor(t), slices.Concat(kept, dropped))
	for _, kv := range kept {
		if !slices.Contains(env, kv) {
			t.Errorf("%s is gone", kv)
		}
	}
	for _, kv := range dropped {
		if slices.Contains(env, kv) {
			t.Errorf("%s went to the call", kv)
		}
	}
}

// Copilot would keep a file for each new server name in the owner's cache.
func TestCopilotKeepsNoToolCache(t *testing.T) {
	for name, inherited := range map[string]string{"set": "", "over true": "true", "over 1": "1"} {
		t.Run(name, func(t *testing.T) {
			f, _ := scripted(t, nil)
			base := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "COPILOT_MCP_TOOL_CACHE=") })
			if inherited != "" {
				base = append(base, "COPILOT_MCP_TOOL_CACHE="+inherited)
			}
			chat := NewClient("auto", "x.db", f.cfg)
			chat.SetChildEnv(base)
			if _, _, err := chat.QuerySync(ctxFor(t), "", "hi", ""); err != nil {
				t.Fatal(logredact.Full(err))
			}
			t.Setenv("COPILOT_MCP_TOOL_CACHE", inherited)
			if _, err := generateOn(t, f); err != nil {
				t.Fatal(logredact.Full(err))
			}
			got := f.launches(t)
			if len(got) != 2 || !strings.HasSuffix(got[0], " toolcache=false") || !strings.HasSuffix(got[1], " toolcache=false") {
				t.Errorf("launches %q", got)
			}
		})
	}
}

// The owner's own model name can be one Copilot does not have (the recorded
// text in testdata/failures/messages.txt): the error names it.
func TestCopilotUnknownModelIsNamed(t *testing.T) {
	f, _ := scripted(t, map[string]string{"session/new": rpcError(`Request session.create failed with message: session construction failed: Model \"my-model\" is not available.`)})
	_, _, err := NewClient("my-model", "", f.cfg).QuerySync(ctxFor(t), "", "hi", "")
	if got := failureOf(t, err); got.Category != providers.Model {
		t.Errorf("category %q", got.Category)
	}
	if text := logredact.Full(err); !strings.Contains(text, `"my-model"`) {
		t.Errorf("text %q does not name the model", text)
	}
	if l := f.launches(t); len(l) != 1 || !strings.Contains(l[0], " --model my-model ") {
		t.Errorf("launches %q", l)
	}
}
