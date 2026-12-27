package cmd

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/aiconsent/aiconsenttest"
	"watchtower/internal/automations"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness/acpkit/acpkittest"
	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/providers/transport"
)

// openCodeStub is a signed-in OpenCode 2 whose `acp` answers every prompt with
// turn. It touches the ready file of the server it is given, as a started
// `watchtower mcp` would.
type openCodeStub struct {
	acpStub
	bin string
}

// acpStub is what a scripted ACP agent leaves in dir: the lines it read and its
// pid. name is the agent's, for the messages.
type acpStub struct{ name, dir string }

func newOpenCodeStub(t *testing.T, turn string) (*openCodeStub, *config.Config) {
	t.Helper()
	return newOpenCodeFolderStub(t, turn, folderServerNever)
}

// What becomes of the tool server of a folder call in the stub: shell lines it
// runs for each request ($line), before it answers. The server is another
// process, a stand-in for `watchtower mcp` that locks the ready file.
const (
	folderServerNever = ""
	folderServerLives = `
case "$line" in *'"method":"session/new"'*)
	/usr/bin/mkfifo in up
	folder_ready=$(printf '%s' "$line" | /usr/bin/sed -n 's/.*"--ready-file","\([^"]*\)".*/\1/p')
	%SERVER% "$folder_ready" 0<>in >up &
	server=$!
	echo "$$ $server" >> servers
	read x < up ;;
esac`
	folderServerDies = folderServerLives + `
case "$line" in *'"method":"session/prompt"'*) kill -9 $server; wait $server 2>/dev/null ;; esac`
	// The prompt is never answered; the FIFO "prompted" tells the test that it came.
	folderServerSilent = folderServerLives + `
case "$line" in *'"method":"session/prompt"'*) echo up > prompted; while read -r x; do :; done; exit ;; esac`
)

// newOpenCodeFolderStub is newOpenCodeStub that does with the tool server of a
// folder call what server says.
func newOpenCodeFolderStub(t *testing.T, turn, server string) (*openCodeStub, *config.Config) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OPENCODE_CONFIG_DIR", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	dir := t.TempDir()
	script := acpStubScript(t, dir, server, map[string]string{
		"initialize": `{"jsonrpc":"2.0","id":%ID%,"result":{"protocolVersion":1,"agentCapabilities":{"promptCapabilities":{"image":true},"sessionCapabilities":{"delete":{}}}}}`,
		"new": `{"jsonrpc":"2.0","id":%ID%,"result":{"sessionId":"ses_1","configOptions":[{"type":"select","id":"model","name":"Model","category":"model",` +
			`"currentValue":"acme/large","options":[{"value":"acme/large","name":"L"}]}]}}`,
		"prompt": turn + `{"jsonrpc":"2.0","id":%ID%,"result":{"stopReason":"end_turn"}}`,
		"delete": `{"jsonrpc":"2.0","id":%ID%,"result":{}}`,
	})
	bin := opencodetest.FakeBinary(t, opencodetest.Script{
		"--version":                            {Stdout: "opencode v2.5.1\n"},
		"auth list --format json --standalone": {Stdout: `[{"id":"acme"}]`},
		"acp":                                  {Exec: []string{"/bin/sh", "-c", script}},
	})
	return &openCodeStub{acpStub: acpStub{name: "OpenCode", dir: dir}, bin: bin}, &config.Config{
		ActiveWorkspace: "acme", AI: config.AIConfig{Provider: "opencode"},
		Agents: map[string]config.AgentConfig{"opencode": {Path: bin}},
	}
}

// acpStubScript is the shell script of an ACP agent that works in dir and gives
// each request its answer (session/new is "new"). server is one of the lines
// above.
func acpStubScript(t *testing.T, dir, server string, answers map[string]string) string {
	t.Helper()
	if strings.Contains(server, "%SERVER%") {
		var argv []string
		for _, arg := range acpkittest.Command(t, acpkittest.ToolServer) {
			argv = append(argv, "'"+arg+"'")
		}
		server = strings.ReplaceAll(server, "%SERVER%", strings.Join(argv, " "))
	}
	acpkittest.ReapToolServers(t, filepath.Join(dir, "servers")) // of a turn that left them
	for name, text := range answers {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(text+"\n"), 0o600))
	}
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, "prompted"), 0o600))
	return `cd '` + dir + `'; echo $$ > pid
while IFS= read -r line; do printf '%s\n' "$line" >> got
` + server + `
id=$(printf '%s' "$line" | /usr/bin/sed -n 's/.*"id":\([0-9]*\).*/\1/p')
ready=$(printf '%s' "$line" | /usr/bin/sed -n 's/.*"--automation-ready-file","\([^"]*\)".*/\1/p')
if [ -n "$ready" ]; then : > "$ready"; fi
for m in initialize session/new session/prompt session/delete; do
case "$line" in *'"method":"'$m'"'*) /usr/bin/sed "s/%ID%/$id/" "${m#session/}" ;; esac
done; done`
}

func (s *openCodeStub) launches(t *testing.T) (n int) {
	t.Helper()
	for _, call := range opencodetest.Calls(t, s.bin) {
		if call == "acp" {
			n++
		}
	}
	return n
}

func (s *acpStub) prompts(t *testing.T) []string {
	t.Helper()
	return s.requests(t, "session/prompt")
}

func (s *acpStub) requests(t *testing.T, method string) (out []string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(s.dir, "got"))
	require.NoError(t, err)
	for line := range strings.Lines(string(raw)) {
		if strings.Contains(line, `"method":"`+method+`"`) {
			out = append(out, line)
		}
	}
	return out
}

func (s *acpStub) assertGone(t *testing.T) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(s.dir, "pid"))
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	require.NoError(t, err)
	err = syscall.Kill(-pid, 0)
	// A killed child of the reaped leader stays a zombie until init reaps it,
	// which takes a while on a loaded machine. macOS answers EPERM for a group of
	// zombies, so there a live process (nil) fails at once; Linux answers nil for
	// both, so there only a group that stays fails.
	zombies := func() bool {
		return errors.Is(err, syscall.EPERM) || err == nil && runtime.GOOS == "linux"
	}
	for range 1000 {
		if !zombies() {
			break
		}
		time.Sleep(10 * time.Millisecond)
		err = syscall.Kill(-pid, 0)
	}
	assert.ErrorIs(t, err, syscall.ESRCH, "%s's process group is gone", s.name)
}

// mcpArgs is the arguments of the one MCP server of the stub's one session.
func (s *acpStub) mcpArgs(t *testing.T) []string {
	t.Helper()
	sessions := s.requests(t, "session/new")
	require.Len(t, sessions, 1)
	var m struct {
		Params struct {
			MCPServers []struct {
				Args []string `json:"args"`
			} `json:"mcpServers"`
		} `json:"params"`
	}
	require.NoError(t, json.Unmarshal([]byte(sessions[0]), &m))
	require.Len(t, m.Params.MCPServers, 1)
	return m.Params.MCPServers[0].Args
}

// openCodeSays is an answer of one model turn with text.
func openCodeSays(text string) string {
	quoted, _ := json.Marshal(text)
	return `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"sessionUpdate":"agent_message_chunk","messageId":"m1","content":{"type":"text","text":` +
		string(quoted) + `}}}}` + "\n"
}

var openCodeDone = openCodeSays("done")

// openCodeTurns is an answer of n model turns, one tool call in each but the
// last.
func openCodeTurns(n int) string {
	var b strings.Builder
	for i := range n - 1 {
		head := `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"toolCallId":"t` + strconv.Itoa(i) + `","sessionUpdate":`
		b.WriteString(head + `"tool_call","name":"watchtower_list_targets","title":"x","status":"pending"}}}` + "\n")
		b.WriteString(head + `"tool_call_update","status":"completed","rawInput":{}}}}` + "\n")
	}
	return b.String() + openCodeDone
}

// AUTO-08's cap holds on OpenCode too, the run's process is gone on both
// ends, and no provider key of the host reaches it.
func TestOpenCodeAgent_StopsAtTheSameCap(t *testing.T) {
	for _, turns := range []int{12, 13} {
		t.Run(strconv.Itoa(turns), func(t *testing.T) {
			stub, cfg := newOpenCodeStub(t, openCodeTurns(turns))
			for _, key := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY"} {
				t.Setenv(key, "placeholder")
			}
			f := newAgentFixture(t, cfg, `return agent("triage").text`, "")
			run := f.run(t, db.TriggerManual)
			if turns == 12 {
				require.Equal(t, db.RunSucceeded, run.Status, run.Error)
			} else {
				require.Equal(t, db.RunFailed, run.Status)
				assert.Contains(t, run.Error, "stopped after 12 model turns")
				assert.Equal(t, automations.StepError, f.agentStep(t, run.ID).Status)
			}
			assert.Equal(t, 1, stub.launches(t))
			stub.assertGone(t)
			assert.False(t, slices.ContainsFunc(opencodetest.Environ(t, stub.bin), func(kv string) bool { // the environment stays out of the log
				return strings.HasPrefix(kv, "ANTHROPIC_API_KEY=") || strings.HasPrefix(kv, "OPENAI_API_KEY=")
			}), "a provider key reached the run")
		})
	}
}

// A chat's turns share one OpenCode, the second without the history; Close
// ends it.
func TestOpenCodeChatBackend_KeepsOneProcess(t *testing.T) {
	policytest.Set(t, nil)
	stub, cfg := newOpenCodeStub(t, openCodeDone)
	d := db.OpenTestDB(t)
	res, err := d.Exec(`INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('Main', 1, 1)`)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	conv := &db.ChatConversation{ID: id}
	backend, err := wiringFor("opencode").newChatBackend(sessionWiring{cfg: cfg, database: d, dbPath: "x.db", conv: conv, prompt: "SYS"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = backend.Close() })
	backend = policyCheckedBackend{Backend: backend, provider: "opencode"}
	_, err = backend.Start(t.Context())
	require.NoError(t, err)
	for range 2 {
		var last chat.Event
		require.NoError(t, backend.Turn(t.Context(), chat.Command{TurnID: "t1", Text: "hi"}, func(e chat.Event) { last = e }))
		require.Equal(t, chat.StatusComplete, last.Status)
	}
	assert.Equal(t, 1, stub.launches(t))
	prompts := stub.prompts(t)
	require.Len(t, prompts, 2)
	assert.Contains(t, prompts[0], "SYS")
	assert.NotContains(t, prompts[1], "SYS")

	// The organization forbids OpenCode while the process waits.
	policytest.Set(t, map[string]any{"AllowedAIProviders": []any{"claude"}})
	err = backend.Turn(t.Context(), chat.Command{TurnID: "t1", Text: "hi"}, func(chat.Event) {})
	require.Error(t, err)
	assert.Len(t, stub.prompts(t), 2, "nothing more is sent")
	require.NoError(t, backend.Close())
	stub.assertGone(t)
}

// BGAI-01 on this provider: without the owner's background consent no
// background call starts anything of OpenCode, not even its version check.
func TestOpenCodeBackground_NoConsentStartsNothing(t *testing.T) {
	policytest.Set(t, nil)
	aiconsenttest.Use(t, "daemon", nil, false)
	stub, cfg := newOpenCodeStub(t, openCodeDone)

	_, _, _, err := legacyCLIGenerator(cfg).Generate(t.Context(), "", "user", "")
	require.ErrorIs(t, err, aiconsent.ErrPaused)
	_, _, err = newAIClientWithModel(cfg, "", "").QuerySync(t.Context(), "", "hi", "")
	require.ErrorIs(t, err, aiconsent.ErrPaused)
	_, cleanup, err := newQueryClient(cfg, "", transport.Options{})
	require.ErrorIs(t, err, aiconsent.ErrPaused)
	cleanup()
	_, err = (&cliAgentRunner{cfg: cfg, provider: "opencode", prepared: true}).Run(t.Context(), automations.AgentRequest{
		Instruction: "triage", Tools: []string{}, Deadline: time.Now().Add(time.Minute),
		BeforeModelCall: func() error { return nil }, AfterModelCall: func(int, int) {},
	})
	require.ErrorIs(t, err, aiconsent.ErrPaused)
	_, _, _, err = checkedGenerator(cfg).Generate(t.Context(), "", "user", "")
	require.ErrorIs(t, err, aiconsent.ErrPaused)
	assert.Empty(t, opencodetest.Calls(t, stub.bin))

	text, _, _, err := checkedGenerator(cfg).Generate(aiconsent.WithOwnerStarted(t.Context()), "", "user", "")
	require.NoError(t, err, "the owner's own call runs")
	assert.Equal(t, "done", text)
	stub.assertGone(t)
}

// aiTest runs `ai test` in this process on a config with text, and returns its
// answer.
func aiTest(t *testing.T, text, path, model string) (answer struct {
	OK        bool   `json:"ok"`
	Provider  string `json:"provider"`
	Model     string `json:"model"`
	Error     string `json:"error"`
	ErrorCode string `json:"error_code"`
}) {
	t.Helper()
	policytest.Set(t, nil)
	file := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(file, []byte(text), 0o600))
	oldConfig, oldPath, oldModel, oldProvider := flagConfig, aiTestCLIPath, aiFlagModel, flagProvider
	t.Cleanup(func() {
		flagConfig, aiTestCLIPath, aiFlagModel, flagProvider = oldConfig, oldPath, oldModel, oldProvider
	})
	flagConfig, aiTestCLIPath, aiFlagModel, flagProvider = file, path, model, "opencode"
	out := captureStdout(t, func() { require.NoError(t, runAITest(aiTestCmd, nil)) })
	require.NoError(t, json.Unmarshal([]byte(out), &answer))
	return answer
}

// `ai test --cli-path` tests the binary it was given: not the saved one, and
// none that the finder knows when the given one cannot be used. With no model
// asked for it names the one that answered.
func TestOpenCodeAITest_RunsTheGivenPath(t *testing.T) {
	saved, _ := newOpenCodeStub(t, openCodeDone)
	given, _ := newOpenCodeStub(t, openCodeDone)
	t.Setenv("PATH", filepath.Dir(saved.bin)+":/usr/bin:/bin") // the finder's
	text := "active_workspace: acme\nai: {provider: opencode}\nagents: {opencode: {path: '" + saved.bin + "'}}\n"

	got := aiTest(t, text, given.bin, "")
	assert.True(t, got.OK, got.Error)
	assert.Equal(t, "opencode", got.Provider)
	assert.Equal(t, "acme/large", got.Model, "the model that answered")
	assert.Equal(t, 1, given.launches(t))
	assert.Empty(t, opencodetest.Calls(t, saved.bin))
	given.assertGone(t)

	old := opencodetest.FakeBinary(t, opencodetest.Script{"--version": {Stdout: "1.19.6\n"}})
	wd, err := os.Getwd()
	require.NoError(t, err)
	relative, err := filepath.Rel(wd, given.bin) // a usable file, which OpenCode passes over
	require.NoError(t, err)
	for name, path := range map[string]string{
		"missing": filepath.Join(t.TempDir(), "opencode"), "relative": "opencode", "relative to a CLI": relative, "a folder": t.TempDir(), "OpenCode 1": old,
	} {
		got := aiTest(t, text, path, "acme/large")
		assert.False(t, got.OK, name)
		assert.Equal(t, "transport", got.ErrorCode, name)
		assert.Contains(t, got.Error, "cannot be used", name)
		assert.Equal(t, "acme/large", got.Model, name)
	}
	assert.Empty(t, opencodetest.Calls(t, saved.bin), "no fallback to the CLI the finder knows, not even its --version")
}

// An agent() step is on the model of its own tier: with only the strong one
// set, a light step leaves the choice to OpenCode.
func TestOpenCodeAgent_LightTierIsNotTheStrongModel(t *testing.T) {
	for _, tc := range []struct{ tier, status string }{
		{"light", db.RunSucceeded},
		{"strong", db.RunFailed},
	} {
		stub, cfg := newOpenCodeStub(t, openCodeDone)
		cfg.AI.Models.Strong = "acme/not-offered" // a call that asks for it is refused
		f := newAgentFixture(t, cfg, `return "seeded"`, "")
		recipe := strings.Replace(agentRecipeText(`return agent("triage", {tier: "`+tc.tier+`"}).text`, ""), "llm:light", "llm:"+tc.tier, 1)
		f.a = automationstest.SeedAutomation(t, f.d, recipe, automationstest.SeedOptions{Slug: "agent-tier"})
		run := f.run(t, db.TriggerManual)
		require.Equal(t, tc.status, run.Status, run.Error)
		if tc.status == db.RunFailed {
			assert.Contains(t, run.Error, "does not offer this model")
		}
		stub.assertGone(t)
	}
}
