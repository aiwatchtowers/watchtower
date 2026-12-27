package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness"
	"watchtower/internal/harness/acpkit"
	"watchtower/internal/harness/acpkit/acpkittest"
	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/llmusage"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

const paidModel = "anthropic/claude-sonnet-5-5"

var signedIn = opencodetest.Step{Stdout: `[{"id":"anthropic"}]`}

// fakeLLM is a signed-in OpenCode 2 whose `acp` is a fake agent.
type fakeLLM struct {
	bin string
	env harness.Env
	got string // the scripted agent's input, one JSON-RPC message a line
}

// installLLM makes a stand-in whose `opencode acp` becomes argv. HOME, the
// workspace and OpenCode's own config folder are the test's: no call of a
// test can reach the owner's.
func installLLM(t *testing.T, argv []string, answers opencodetest.Script) *fakeLLM {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(configDirEnv, "")
	t.Setenv("XDG_CONFIG_HOME", "")
	script := opencodetest.Script{versionCall: v2, authCall: signedIn, "acp": {Exec: argv}}
	for call, step := range answers {
		script[call] = step
	}
	bin := opencodetest.FakeBinary(t, script)
	e := envFor(bin)
	e.Config = &config.Config{ActiveWorkspace: "acme"}
	require.True(t, strings.HasPrefix(e.Config.WorkspaceDir(), home))
	return &fakeLLM{bin: bin, env: e}
}

func (f *fakeLLM) generator(light, strong string) *Generator {
	g := NewGenerator(light, strong, f.env.Config)
	g.env = f.env
	return g
}

func (f *fakeLLM) client(t *testing.T, model, dbPath string) *Client {
	t.Helper()
	c := NewClient(model, dbPath, f.env.Config)
	c.env = f.env
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// launches is how many agents were started.
func (f *fakeLLM) launches(t *testing.T) int {
	t.Helper()
	n := 0
	for _, call := range opencodetest.Calls(t, f.bin) {
		if call == "acp" {
			n++
		}
	}
	return n
}

// requests is every message with method that the scripted agents read.
func (f *fakeLLM) requests(t *testing.T, method string) []string {
	t.Helper()
	raw, err := os.ReadFile(f.got)
	if !errors.Is(err, os.ErrNotExist) {
		require.NoError(t, err)
	}
	var out []string
	for line := range strings.Lines(string(raw)) {
		if strings.Contains(line, `"method":"`+method+`"`) {
			out = append(out, line)
		}
	}
	return out
}

func modelOption(current string) string {
	return `{"type":"select","id":"model","name":"Model","category":"model","currentValue":"` + current + `","options":[` +
		`{"value":"` + paidModel + `","name":"A"},{"value":"openai/gpt-5.6-luna","name":"B"},{"value":"opencode/free-one","name":"C"}]}`
}

const effortOption = `{"type":"select","id":"effort","name":"Effort","category":"thought_level","currentValue":"default","options":[{"value":"default","name":"Default"},{"value":"high","name":"High"}]}`

func newSession(current string) string {
	return `{"jsonrpc":"2.0","id":%ID%,"result":{"sessionId":"ses_1","configOptions":[` + modelOption(current) + `]}}`
}

func options(all ...string) string {
	return `{"jsonrpc":"2.0","id":%ID%,"result":{"configOptions":[` + strings.Join(all, ",") + `]}}`
}

const (
	// The capabilities of capture L0-1.
	helloAnswer = `{"jsonrpc":"2.0","id":%ID%,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true,"mcpCapabilities":{"http":true,"sse":false},` +
		`"promptCapabilities":{"embeddedContext":true,"image":true},"sessionCapabilities":{"close":{},"delete":{}}},"agentInfo":{"name":"OpenCode","version":"2.5.1"}}}`
	saysHello = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"sessionUpdate":"agent_message_chunk","messageId":"m1","content":{"type":"text","text":"Hello"}}}}`
	deleted   = `{"jsonrpc":"2.0","id":%ID%,"result":{}}`
)

func stops(reason string) string {
	return saysHello + "\n" + `{"jsonrpc":"2.0","id":%ID%,"result":{"stopReason":"` + reason + `"}}`
}

func rpcFails(code, message, data string) string {
	return `{"jsonrpc":"2.0","id":%ID%,"error":{"code":` + code + `,"message":"` + message + `","data":` + data + `}}`
}

// scripted is a fakeLLM that answers each request with the given lines, and
// ends with its stdin. A key is a method, or "method needle" for the requests
// that have the needle too; one that begins with a quote is itself looked for in any line. The answer
// "exit" ends the agent. It has OpenCode's own model names, which the kit's
// fake agent has not.
func scripted(t *testing.T, answers map[string]string) *fakeLLM {
	t.Helper()
	return scriptedWith(t, answers, "")
}

// scriptedWith is scripted whose agent runs the shell lines first for each
// request ($line), before it answers.
func scriptedWith(t *testing.T, answers map[string]string, first string) *fakeLLM {
	t.Helper()
	all := map[string]string{
		"initialize": helloAnswer, "session/new": newSession(paidModel), "session/prompt": stops("end_turn"), "session/delete": deleted,
	}
	for method, text := range answers {
		all[method] = text
	}
	dir := t.TempDir()
	got := filepath.Join(dir, "got")
	script := `echo $$ > '` + got + `.pid'
while IFS= read -r line; do printf '%s\n' "$line" >> '` + got + `'
` + first + `
id=$(printf '%s' "$line" | /usr/bin/sed -n 's/.*"id":\([0-9]*\).*/\1/p')
case "$line" in
`
	keys := slices.Sorted(maps.Keys(all))
	slices.Reverse(keys) // "method needle" before "method"
	for _, key := range keys {
		method, needle, _ := strings.Cut(key, " ")
		pattern := `*'"method":"` + method + `"'*'` + needle + `'*) `
		if strings.HasPrefix(key, `"`) {
			pattern = "*'" + key + "'*) "
		}
		if all[key] == "exit" {
			script += pattern + "exit 3 ;;\n"
			continue
		}
		file := filepath.Join(dir, strings.ReplaceAll(key, "/", "-"))
		require.NoError(t, os.WriteFile(file, []byte(all[key]+"\n"), 0o600))
		script += pattern + `/usr/bin/sed "s/%ID%/$id/" '` + file + "' ;;\n"
	}
	f := installLLM(t, []string{"/bin/sh", "-c", script + "esac; done"}, nil)
	f.got = got
	return f
}

// kitFake is a fakeLLM that plays a scenario of the kit's fake agent.
func kitFake(t *testing.T, scenario string) *fakeLLM {
	t.Helper()
	return installLLM(t, acpkittest.Command(t, scenario), nil)
}

func failureOf(t *testing.T, err error) *providers.Failure {
	t.Helper()
	var f *providers.Failure
	require.ErrorAs(t, err, &f)
	assert.Equal(t, "opencode", f.Provider)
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

// quickGrace makes the kit give up on a deaf agent at once.
func quickGrace(t *testing.T) {
	was := agentGrace
	agentGrace = time.Millisecond
	t.Cleanup(func() { agentGrace = was })
}

func generateWith(t *testing.T, f *fakeLLM, model string) (string, *digest.Usage, error) {
	t.Helper()
	text, usage, _, err := f.generator(model, model).Generate(t.Context(), "system", "user", "")
	return text, usage, err
}

func TestOpenCodeLLMSignedOutRefusesAuth(t *testing.T) {
	calls := ledger(t)
	f := installLLM(t, []string{"/usr/bin/false"}, opencodetest.Script{
		authCall: {Stdout: "[]"}, modelsCall: {Stdout: "opencode/free-one\n"}})
	g := f.generator(paidModel, paidModel)
	_, _, _, err := g.Generate(t.Context(), "", "user", "")
	assert.Equal(t, providers.Auth, failureOf(t, err).Category)
	assert.Contains(t, logredact.Full(err), "Sign in to OpenCode")
	assert.Contains(t, logredact.Full(err), "opencode auth login")
	assert.Zero(t, f.launches(t), "no process, so no prompt")
	assert.Equal(t, []string{versionCall, authCall, modelsCall}, opencodetest.Calls(t, f.bin), "asked once: no retry")
	assert.Empty(t, calls(), "no model was called")

	_, _, err = f.client(t, "", "").QuerySync(t.Context(), "", "hi", "")
	assert.Equal(t, providers.Auth, failureOf(t, err).Category)
	assert.Zero(t, f.launches(t))
}

// Signing in is enough: the transport that refused goes on.
func TestOpenCodeLLMSignInAfterARefusal(t *testing.T) {
	f := kitFake(t, "text")
	g := f.generator("", "")
	signedInBin := f.bin
	out := opencodetest.FakeBinary(t, opencodetest.Script{versionCall: v2, authCall: {Stdout: "[]"}, modelsCall: {Stdout: "opencode/free-one\n"}})
	bin := out
	g.env.Overrides = map[harness.ID]harness.Override{ID: {Binary: func() (string, error) { return bin, nil }}}
	_, _, _, err := g.Generate(t.Context(), "", "user", "")
	require.Equal(t, providers.Auth, failureOf(t, err).Category)
	bin = signedInBin
	for range 2 {
		_, _, _, err = g.Generate(t.Context(), "", "user", "")
		require.NoError(t, err)
	}
	assert.Equal(t, 1, countOf(opencodetest.Calls(t, signedInBin), authCall), "a yes is remembered")
}

func countOf(all []string, one string) (n int) {
	for _, s := range all {
		if s == one {
			n++
		}
	}
	return n
}

func TestOpenCodeLLMBinaryMissing(t *testing.T) {
	calls := ledger(t)
	t.Setenv("HOME", t.TempDir())
	v1 := opencodetest.FakeBinary(t, opencodetest.Script{versionCall: {Stdout: "1.19.6\n"}})
	for name, bin := range map[string]string{"none": "", "OpenCode 1": v1} {
		f := &fakeLLM{env: envFor(bin)}
		if bin == v1 {
			f.env = lookupEnv("", filepath.Dir(v1))
		}
		f.env.Config = &config.Config{ActiveWorkspace: "acme"}
		_, _, err := generateWith(t, f, "")
		assert.Equal(t, providers.Transport, failureOf(t, err).Category, name)
		assert.Contains(t, logredact.Full(err), "OpenCode 2 was not found", name)
		_, err = Models(t.Context(), f.env)
		assert.Equal(t, providers.Transport, failureOf(t, err).Category, name)
	}
	assert.Equal(t, []string{versionCall}, slices.Compact(opencodetest.Calls(t, v1)))
	assert.Empty(t, calls())
}

// The model rules of the private config: only what the owner chose, or a
// provider's own default, gets a prompt.
func TestOpenCodeLLMModelRefusals(t *testing.T) {
	free := newSession("opencode/free-one")
	for name, tc := range map[string]struct {
		model, session string
		want           providers.ErrorCategory // "" = it runs
		text           string
	}{
		"not offered":              {"mycorp/model", newSession(paidModel), providers.Model, "your global opencode.json with the key as {env:NAME}"},
		"no choice, free default":  {"", free, providers.Auth, "opencode auth login"},
		"no choice, paid default":  {"", newSession(paidModel), "", ""},
		"the owner chose the free": {"opencode/free-one", free, "", ""},
		"no model option":          {"", `{"jsonrpc":"2.0","id":%ID%,"result":{"sessionId":"ses_1"}}`, providers.Model, "nothing was sent"},
	} {
		t.Run(name, func(t *testing.T) {
			calls := ledger(t)
			f := scripted(t, map[string]string{"session/new": tc.session, "session/set_config_option": options(modelOption(tc.model))})
			text, usage, err := generateWith(t, f, tc.model)
			if tc.want == "" {
				require.NoError(t, err)
				assert.Equal(t, "Hello", text)
				assert.Equal(t, calls()[0].Model, usage.Model)
				assert.True(t, strings.Contains(usage.Model, "/"))
				return
			}
			assert.Equal(t, tc.want, failureOf(t, err).Category)
			assert.Contains(t, logredact.Full(err), tc.text)
			assert.Equal(t, 1, f.launches(t))
			assert.Empty(t, f.requests(t, "session/prompt"), "no prompt was sent")
			assert.Empty(t, calls())
		})
	}
}

func TestOpenCodeLLMTierAndVariant(t *testing.T) {
	luna := modelOption("openai/gpt-5.6-luna")
	f := scripted(t, map[string]string{"session/set_config_option": options(luna, effortOption),
		"session/set_config_option high": options(luna, strings.Replace(effortOption, `"currentValue":"default"`, `"currentValue":"high"`, 1))})
	g := f.generator("openai/gpt-5.6-luna#high", paidModel)
	_, usage, _, err := g.Generate(digest.WithModelTier(t.Context(), digest.TierLight), "", "hi", "")
	require.NoError(t, err)
	assert.Equal(t, "openai/gpt-5.6-luna", usage.Model)
	set := strings.Join(f.requests(t, "session/set_config_option"), "")
	assert.Contains(t, set, `"value":"openai/gpt-5.6-luna"`)
	assert.Contains(t, set, `"value":"high"`)
}

// A text-only call. Its private config refuses every tool, has no title agent
// and nothing of the owner's; an empty working folder, no MCP server, no
// workbench session. That OpenCode heeds the config is its own word, so an
// agent that uses a tool all the same is killed, and the call fails for good.
func TestOpenCodeIsolatedBatchRefusesTools(t *testing.T) {
	f := scripted(t, nil)
	owner := filepath.Join(os.Getenv("HOME"), ".config", "opencode")
	put(t, filepath.Join(owner, "opencode.json"), `{"provider":{"mycorp":{}},"mcp":{"x":{}}}`)
	before := snapshot(t, owner)
	for _, name := range []string{"OPENCODE_CONFIG", "OPENCODE_CONFIG_CONTENT", "OPENCODE_PERMISSION", sessionIDEnv, aiconsent.TerminalSessionEnv} {
		t.Setenv(name, "leak")
	}
	t.Setenv(configDirEnv, owner)
	t.Setenv("ANTHROPIC_API_KEY", "stays")
	text, _, _, err := f.generator("", "").Generate(aiconsent.WithAdmitted(t.Context(), "phase:digests"), "system", "user", "")
	require.NoError(t, err)
	assert.Equal(t, "Hello", text)

	dirs, err := filepath.Glob(filepath.Join(f.env.Config.WorkspaceDir(), "harness", "*"))
	require.NoError(t, err)
	require.Len(t, dirs, 1)
	dir := dirs[0]
	assert.Regexp(t, `^opencode-llm-[0-9a-f]{16}$`, filepath.Base(dir))
	raw, err := os.ReadFile(filepath.Join(dir, configName))
	require.NoError(t, err)
	assert.JSONEq(t, `{"permissions":[{"action":"*","resource":"*","effect":"deny"}],"agents":{"title":{"disabled":true}},"provider":{"mycorp":{}}}`,
		string(raw), "the owner's provider, and not his MCP server")
	info, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no plugin")

	env := opencodetest.Environ(t, f.bin) // of the last call, the agent
	assert.Contains(t, env, configDirEnv+"="+dir)
	assert.Contains(t, env, aiconsent.EnvOrigin+"=background")
	assert.Contains(t, env, "ANTHROPIC_API_KEY=stays")
	assert.NotContains(t, strings.Join(env, "\n"), "=leak")
	assert.Contains(t, f.requests(t, "session/new")[0], `"mcpServers":[]`)
	assert.Equal(t, before, snapshot(t, owner))

	for name, use := range toolUses("read") {
		t.Run(name, func(t *testing.T) {
			calls := ledger(t)
			f := scripted(t, map[string]string{"session/prompt": use + "\n" + stops("end_turn")})
			text, _, err := generateWith(t, f, "")
			assertToolRefused(t, err)
			assert.Empty(t, text)
			assert.Equal(t, 1, f.launches(t), "not tried again")
			assert.Empty(t, f.requests(t, "session/delete"), "its process is gone")
			require.Len(t, calls(), 1, "the prompt was sent")
			assert.False(t, calls()[0].OK)
		})
	}
	t.Run("not even one of ours", func(t *testing.T) {
		_, _, err := generateWith(t, scripted(t, map[string]string{"session/prompt": toolUses("watchtower_today")["a call"] + "\n" + stops("end_turn")}), "")
		assertToolRefused(t, err)
	})
}

// toolUses is an agent that uses the tool, in each way it can say so.
func toolUses(tool string) map[string]string {
	update := `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"sessionUpdate":"%s","toolCallId":"t1","name":"` + tool + `","title":"x","status":"pending"}}}`
	return map[string]string{
		"a call":    strings.Replace(update, "%s", "tool_call", 1),
		"an update": strings.Replace(update, "%s", "tool_call_update", 1),
		"a request": `{"jsonrpc":"2.0","id":0,"method":"session/request_permission","params":{"sessionId":"ses_1","toolCall":{"toolCallId":"t1","name":"` + tool +
			`","rawInput":{"path":"/x"}},"options":[{"optionId":"once","kind":"allow_once"},{"optionId":"reject","kind":"reject_once"}]}}`,
	}
}

// Capability: neither replayed nor given to another provider.
func assertToolRefused(t *testing.T, err error) {
	t.Helper()
	assert.Equal(t, providers.Capability, failureOf(t, err).Category)
	require.ErrorIs(t, err, acpkit.ErrToolRefused)
	assert.NotErrorIs(t, err, ErrTransportCrashed)
}

// A permission request about one of our own tools, without a gate, is refused:
// the agent lives to say how its turn ended. One about any other tool kills it.
func TestOpenCodeLLMRefusesPermission(t *testing.T) {
	f := scripted(t, map[string]string{
		"session/prompt":      toolUses("watchtower_today")["a request"],
		`"optionId":"reject"`: `{"jsonrpc":"2.0","id":3,"result":{"stopReason":"cancelled"}}`, // to the prompt
	})
	_, _, err := f.client(t, "", "x.db").QuerySync(t.Context(), "", "hi", "")
	assert.Equal(t, providers.Cancelled, failureOf(t, err).Category)
	assert.Len(t, f.requests(t, "session/delete"), 1)

	for name, use := range toolUses("shell") {
		t.Run(name, func(t *testing.T) {
			f := scripted(t, map[string]string{"session/prompt": use + "\n" + stops("end_turn")})
			c := f.client(t, "", "x.db")
			c.KeepSession()
			_, _, err := c.QuerySync(t.Context(), "", "hi", "")
			assertToolRefused(t, err)
			assert.Nil(t, c.live)
			assert.Equal(t, 1, f.launches(t))
		})
	}
}

func TestOpenCodeLLMConfigFolder(t *testing.T) {
	refused := func(t *testing.T, f *fakeLLM) {
		t.Helper()
		_, _, err := generateWith(t, f, "")
		assert.Equal(t, providers.Capability, failureOf(t, err).Category)
		require.ErrorIs(t, err, ErrIsolationUnavailable)
		assert.Zero(t, f.launches(t), "never run without the private config")
	}
	t.Run("no workspace", func(t *testing.T) {
		f := scripted(t, nil)
		f.env.Config = &config.Config{}
		refused(t, f)
	})
	t.Run("a file is in the way", func(t *testing.T) {
		f := scripted(t, nil)
		put(t, filepath.Join(f.env.Config.WorkspaceDir(), "harness"), "")
		refused(t, f)
	})
	t.Run("cannot be written", func(t *testing.T) {
		f := scripted(t, nil)
		was := writeFile
		writeFile = func(string, []byte, os.FileMode) error { return errors.New("disk full") }
		t.Cleanup(func() { writeFile = was })
		refused(t, f)
	})
	// What a process that died half-way, or another writer, left is repaired;
	// a link is replaced, never written through.
	t.Run("repaired", func(t *testing.T) {
		f := scripted(t, nil)
		dir, err := writeCallConfig(f.env, noTools, ownerProviders{})
		require.NoError(t, err)
		target := filepath.Join(t.TempDir(), "target")
		put(t, target, "theirs")
		path := filepath.Join(dir, configName)
		want, err := os.ReadFile(path)
		require.NoError(t, err)
		require.NoError(t, os.Remove(path))
		require.NoError(t, os.Symlink(target, path))
		_, err = writeCallConfig(f.env, noTools, ownerProviders{})
		require.NoError(t, err)
		put(t, path, `{"permissions":[`)
		_, err = writeCallConfig(f.env, noTools, ownerProviders{})
		require.NoError(t, err)
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, want, got)
		theirs, err := os.ReadFile(target)
		require.NoError(t, err)
		assert.Equal(t, "theirs", string(theirs))
	})
	t.Run("many at once", func(t *testing.T) {
		f := scripted(t, nil)
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				dir, err := writeCallConfig(f.env, noTools, ownerProviders{})
				if assert.NoError(t, err) {
					raw, err := os.ReadFile(filepath.Join(dir, configName))
					assert.NoError(t, err)
					assert.True(t, json.Valid(raw))
				}
			})
		}
		wg.Wait()
	})
}

// LLMUSAGE-01: one row for each turn whose prompt was sent, however it ended,
// and none for a call that ended before.
func TestOpenCodeLLMUSAGE01_EachTurnRecordsOnce(t *testing.T) {
	usage := `"usage":{"inputTokens":10,"outputTokens":5,"thoughtTokens":2,"totalTokens":17}`
	for name, tc := range map[string]struct {
		prompt string
		ok     bool
		tokens *llmusage.Tokens
	}{
		"done":            {saysHello + "\n" + `{"jsonrpc":"2.0","id":%ID%,"result":{"stopReason":"end_turn",` + usage + `}}`, true, &llmusage.Tokens{Input: 10, Output: 7}},
		"refused":         {`{"jsonrpc":"2.0","id":%ID%,"result":{"stopReason":"refusal",` + usage + `}}`, false, &llmusage.Tokens{Input: 10, Output: 7}},
		"failed":          {rpcFails("-32603", "Internal error", "{}"), false, nil},
		"no usage":        {stops("end_turn"), true, nil},
		"max tokens":      {stops("max_tokens"), false, nil},
		"an empty answer": {`{"jsonrpc":"2.0","id":%ID%,"result":{"stopReason":"end_turn"}}`, false, nil},
	} {
		t.Run(name, func(t *testing.T) {
			calls := ledger(t)
			f := scripted(t, map[string]string{"session/prompt": tc.prompt})
			_, _, err := generateWith(t, f, "")
			assert.Equal(t, tc.ok, err == nil)
			got := calls()
			require.Len(t, got, 1)
			assert.Equal(t, "opencode", got[0].Provider)
			assert.Equal(t, paidModel, got[0].Model)
			assert.Equal(t, tc.ok, got[0].OK)
			assert.Equal(t, tc.tokens == nil, got[0].Estimated)
			if tc.tokens != nil {
				assert.Equal(t, *tc.tokens, got[0].Tokens)
			} else {
				assert.Positive(t, got[0].Input)
			}
		})
	}
	t.Run("crashed", func(t *testing.T) {
		calls := ledger(t)
		_, _, err := generateWith(t, kitFake(t, "crash"), "")
		require.Error(t, err)
		got := calls()
		require.Len(t, got, 1)
		assert.False(t, got[0].OK)
		assert.True(t, got[0].Estimated)
	})
	t.Run("cancelled", func(t *testing.T) {
		quickGrace(t)
		calls := ledger(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		chunks, errs, _ := kitFake(t, "hang").client(t, "", "").Query(ctx, "", "hi", "")
		assert.Equal(t, "Hello", (<-chunks).Text)
		cancel()
		require.Error(t, <-errs)
		got := calls()
		require.Len(t, got, 1)
		assert.False(t, got[0].OK)
	})
	t.Run("the chat, each turn", func(t *testing.T) {
		calls := ledger(t)
		c := kitFake(t, "usage").client(t, "", "")
		c.KeepSession()
		_, sid := ask(t, c, "")
		ask(t, c, sid)
		got := calls()
		require.Len(t, got, 2)
		want := llmusage.Tokens{Input: 355, CacheRead: 5492, Output: 36}
		for _, call := range got {
			require.NotNil(t, call.ReportedCostUSD)
			assert.Zero(t, *call.ReportedCostUSD)
			call.ReportedCostUSD = nil
			assert.Equal(t, want, call.Tokens)
			assert.True(t, call.OK)
		}
	})
}

// The cost is documented as the session's: each row gets its own part. Not
// captured with a price (the captures are free models).
func TestOpenCodeCostIsPerTurn_NotCaptured(t *testing.T) {
	calls := ledger(t)
	cost := func(amount string) string {
		return `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"sessionUpdate":"usage_update","used":1,"size":2,"cost":{"amount":` + amount + `,"currency":"USD"}}}}`
	}
	f := scripted(t, map[string]string{"session/prompt": cost("0.25") + "\n" + stops("end_turn")})
	c := f.client(t, "", "")
	c.KeepSession()
	_, sid := ask(t, c, "")
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(f.got), "session-prompt"), []byte(cost("0.75")+"\n"+stops("end_turn")+"\n"), 0o600))
	ask(t, c, sid)
	got := calls()
	require.Len(t, got, 2)
	assert.InDelta(t, 0.25, *got[0].ReportedCostUSD, 1e-9)
	assert.InDelta(t, 0.50, *got[1].ReportedCostUSD, 1e-9)
}

func TestOpenCodeReadUsage(t *testing.T) {
	for _, raw := range []string{"", "null", "[]", `"x"`} {
		assert.Nil(t, readUsage(json.RawMessage(raw)), raw)
		assert.Nil(t, readCost(json.RawMessage(raw)), raw)
	}
	assert.Equal(t, &llmusage.Tokens{Input: 7, CacheRead: 1000, CacheWrite5m: 5, Output: 23}, readUsage(json.RawMessage(
		`{"inputTokens":7,"outputTokens":20,"thoughtTokens":3,"cachedReadTokens":1000,"cachedWriteTokens":5}`)))
	for _, raw := range []string{`{"cost":null}`, `{"cost":{"currency":"USD"}}`, `{"cost":{"amount":1,"currency":"EUR"}}`, `{"cost":{"amount":-1,"currency":"USD"}}`} {
		assert.Nil(t, readCost(json.RawMessage(raw)), raw)
	}
}

func TestOpenCodeStopReasons(t *testing.T) {
	require.NoError(t, stopError("end_turn"))
	for reason, want := range map[string]providers.ErrorCategory{
		"cancelled": providers.Cancelled, "refusal": providers.Policy, "max_tokens": providers.InvalidOutput,
		"max_turn_requests": providers.InvalidOutput, "a_new_one": providers.InvalidOutput,
	} {
		assert.Equal(t, want, failureOf(t, stopError(reason)).Category, reason)
		f := scripted(t, map[string]string{"session/prompt": stops(reason)})
		_, _, err := generateWith(t, f, "")
		assert.Equal(t, want, failureOf(t, err).Category, "through a call: %s", reason)
	}
}

func TestOpenCodeLLMCrashIsTypedAndNextCallStartsAnew(t *testing.T) {
	f := kitFake(t, "crash")
	g := f.generator("", "")
	for range 2 {
		_, _, _, err := g.Generate(t.Context(), "", "hi", "")
		assert.Equal(t, providers.Transport, failureOf(t, err).Category)
		require.ErrorIs(t, err, ErrTransportCrashed)
	}
	assert.Equal(t, 2, f.launches(t))
}

// An agent deaf to all but SIGKILL, and a consumer that is gone: the caller's
// end is the call's, and no process of the group is left.
func TestOpenCodeLLMHangEndsWithTheCaller(t *testing.T) {
	quickGrace(t)
	for name, tc := range map[string]struct {
		cause error
		want  providers.ErrorCategory
	}{
		"cancel":   {context.Canceled, providers.Cancelled},
		"deadline": {context.DeadlineExceeded, providers.Timeout},
	} {
		t.Run(name, func(t *testing.T) {
			fake := acpkittest.New(t)
			f := installLLM(t, fake.Argv("hang"), nil)
			ctx := &endableCtx{Context: t.Context(), done: make(chan struct{})}
			chunks, errs, _ := f.client(t, "", "").Query(ctx, "", "hi", "")
			assert.Equal(t, "Hello", (<-chunks).Text)
			ctx.finish(tc.cause)
			assert.Equal(t, tc.want, failureOf(t, <-errs).Category)
			for range fake.Lines { // closed when no process of the fake is left
			}
			assert.Equal(t, 1, f.launches(t))
		})
	}
}

// endableCtx ends when the test says so, also as a deadline does.
type endableCtx struct {
	context.Context
	done chan struct{}
	mu   sync.Mutex
	err  error
}

func (c *endableCtx) finish(err error) {
	c.mu.Lock()
	c.err = err
	c.mu.Unlock()
	close(c.done)
}
func (c *endableCtx) Done() <-chan struct{} { return c.done }
func (c *endableCtx) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func TestOpenCodeLLMCancelledBeforeTheStart(t *testing.T) {
	calls := ledger(t)
	f := kitFake(t, "text")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, _, err := f.generator("", "").Generate(ctx, "", "hi", "")
	assert.Equal(t, providers.Cancelled, failureOf(t, err).Category)
	assert.Empty(t, opencodetest.Calls(t, f.bin))
	assert.Empty(t, calls())
}

// A background session is deleted from OpenCode's database once its answer is
// in, and a delete that fails or never answers changes nothing for the call.
func TestOpenCodeLLMDeletesTheSession(t *testing.T) {
	for name, tc := range map[string]struct {
		answers map[string]string
		asked   int
	}{
		"deleted":     {nil, 1},
		"refused":     {map[string]string{"session/delete": rpcFails("-32603", "no", "{}")}, 1},
		"no answer":   {map[string]string{"session/delete": ""}, 1},
		"not offered": {map[string]string{"initialize": strings.Replace(helloAnswer, `,"delete":{}`, "", 1)}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			quickGrace(t)
			was := forgetContext
			t.Cleanup(func() { forgetContext = was })
			calls := ledger(t)
			f := scripted(t, tc.answers)
			forgetContext = func(ctx context.Context) (context.Context, context.CancelFunc) {
				assert.Len(t, calls(), 1, "the row comes first")
				ctx, cancel := context.WithCancel(ctx)
				if name == "no answer" {
					cancel() // the end of the wait
					return ctx, cancel
				}
				return ctx, cancel
			}
			text, _, err := generateWith(t, f, "")
			require.NoError(t, err)
			assert.Equal(t, "Hello", text)
			require.Len(t, calls(), 1)
			assert.True(t, calls()[0].OK)
			if name != "no answer" { // whose request may not have got out
				assert.Len(t, f.requests(t, "session/delete"), tc.asked)
			}
		})
	}
	t.Run("after a failed turn", func(t *testing.T) {
		f := scripted(t, map[string]string{"session/prompt": rpcFails("-32603", "no", "{}")})
		_, _, err := generateWith(t, f, "")
		require.Error(t, err)
		assert.Len(t, f.requests(t, "session/delete"), 1)
	})
	t.Run("the agent dies of it", func(t *testing.T) {
		text, _, err := generateWith(t, scripted(t, map[string]string{"session/delete": "exit"}), "")
		require.NoError(t, err)
		assert.NotEmpty(t, text)
	})
}

func TestOpenCodeGenerateWithImage(t *testing.T) {
	f := scripted(t, nil)
	g := f.generator("", "")
	png := filepath.Join(t.TempDir(), "a.png")
	put(t, png, "\x89PNG\r\n\x1a\n")
	_, _, err := g.GenerateWithImage(t.Context(), "", "what is it", png, "")
	require.Error(t, err, "no work folder")
	root := filepath.Join(t.TempDir(), "work")
	text, _, err := g.GenerateWithImage(digest.WithWorkDir(t.Context(), root), "", "what is it", png, "")
	require.NoError(t, err)
	assert.Equal(t, "Hello", text)
	assert.Contains(t, f.requests(t, "session/prompt")[0], `"mimeType":"image/png"`)
	assert.Contains(t, f.requests(t, "session/new")[0], filepath.Join(root, "opencode-call-"))
	left, err := os.ReadDir(root)
	require.NoError(t, err)
	assert.Empty(t, left)
	put(t, png, "text")
	_, err = promptBlocks("", "hi", []string{png})
	assert.Equal(t, providers.Capability, failureOf(t, err).Category)
}

func TestOpenCodePrompt(t *testing.T) {
	blocks, err := promptBlocks("", "/help", nil)
	require.NoError(t, err)
	assert.Equal(t, []acpkit.ContentBlock{{Text: "Request:\n\n/help"}}, blocks, "no command of OpenCode's")
	blocks, err = promptBlocks("be brief", "hi", nil)
	require.NoError(t, err)
	assert.Equal(t, "Instructions:\n\nbe brief\n\nRequest:\n\nhi", blocks[0].Text)
}

func TestOpenCodeModels(t *testing.T) {
	list := golden(t, "L0-10-models.txt")
	var lines []string
	for line := range strings.Lines(list) {
		if strings.Contains(line, "/") && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "$") {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	f := installLLM(t, []string{"/usr/bin/false"}, opencodetest.Script{modelsCall: {Stdout: strings.Join(lines, "\n") + "\n"}})
	got, err := Models(t.Context(), f.env)
	require.NoError(t, err)
	assert.Equal(t, slices.Compact(lines), got)
	assert.Contains(t, opencodetest.Environ(t, f.bin), configDirEnv+"="+filepath.Join(f.env.Config.WorkspaceDir(), "harness", "opencode-llm"),
		"the calls' config, not the owner's")

	for name, step := range map[string]opencodetest.Step{"new form": {Stdout: "Available models:\n"}, "fails": {Stderr: "no", Exit: 1}} {
		f := installLLM(t, []string{"/usr/bin/false"}, opencodetest.Script{modelsCall: step})
		_, err := Models(t.Context(), f.env)
		require.Error(t, err, name)
		assert.NotEmpty(t, failureOf(t, err).Category, name)
	}
}

// ask is one Query to its end; it fails the test on an error.
func ask(t *testing.T, c *Client, sessionID string) (string, string) {
	t.Helper()
	chunks, errs, sids := c.Query(t.Context(), "system", "hi", sessionID)
	var text strings.Builder
	for chunk := range chunks {
		text.WriteString(chunk.Text)
	}
	require.NoError(t, <-errs)
	return text.String(), <-sids
}

var _ ai.Provider = (*Client)(nil)

// A prompt that never left has no row, whatever kept it.
func TestOpenCodeLLMUSAGE01_NoRowForAPromptNotSent(t *testing.T) {
	picture := filepath.Join(t.TempDir(), "a.png")
	require.NoError(t, os.WriteFile(picture, []byte("\x89PNG\r\n\x1a\nrest"), 0o600))
	for name, answers := range map[string]map[string]string{
		"no images": {"initialize": strings.Replace(helloAnswer, `"image":true`, `"image":false`, 1)},
		"sent":      nil,
	} {
		t.Run(name, func(t *testing.T) {
			calls := ledger(t)
			f := scripted(t, answers)
			c := f.client(t, "", "")
			c.SetImages([]string{picture})
			_, _, err := c.QuerySync(t.Context(), "", "hi", "")
			if name == "sent" {
				require.NoError(t, err)
				assert.Len(t, calls(), 1)
				return
			}
			assert.Equal(t, providers.Capability, failureOf(t, err).Category)
			assert.Empty(t, f.requests(t, "session/prompt"))
			assert.Empty(t, calls())
		})
	}
	t.Run("the agent is gone", func(t *testing.T) {
		calls := ledger(t)
		f := scripted(t, nil)
		a, err := open(t.Context(), turnRequest{env: f.env, signIn: &signIn{}})
		require.NoError(t, err)
		require.NoError(t, a.conn.Close())
		_, _, _, err = a.turn(t.Context(), turnRequest{}, time.Now(), []acpkit.ContentBlock{{Text: "x"}}, false, func(ai.StreamChunk) {})
		a.end(t.Context())
		require.Error(t, err)
		assert.Empty(t, calls())
	})
}

// Only a "signed in" is remembered: after an unknown state the CLI is asked
// again, and its "no" counts.
func TestOpenCodeUnknownSignInIsNotRemembered(t *testing.T) {
	state := func(step opencodetest.Step) harness.Env {
		return installLLM(t, nil, opencodetest.Script{authCall: step, modelsCall: {Stdout: "opencode/free-one\n"}}).env
	}
	unknown, out, in := state(opencodetest.Step{Stderr: "port in use", Exit: 1}), state(opencodetest.Step{Stdout: "[]"}), state(signedIn)
	var s signIn
	require.NoError(t, s.check(t.Context(), unknown), "OpenCode answers for itself")
	assert.Equal(t, providers.Auth, failureOf(t, s.check(t.Context(), out)).Category)
	require.NoError(t, s.check(t.Context(), in))
	require.NoError(t, s.check(t.Context(), out), "remembered")
}

// The session of a call whose option failed is deleted as any other.
func TestOpenCodeFailedOptionDeletesTheSession(t *testing.T) {
	calls := ledger(t)
	f := scripted(t, map[string]string{"session/set_config_option": rpcFails("-32603", "no", "{}")})
	_, _, err := generateWith(t, f, "openai/gpt-5.6-luna")
	require.Error(t, err)
	assert.Len(t, f.requests(t, "session/delete"), 1)
	assert.Empty(t, calls())
}
