package cmd

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/llmusage"
)

// The proof of LOCAL-01: no raw text of a source ticked in Settings → AI → On
// This Mac Only reaches a cloud model. It trusts only what the fakes of the
// cloud side recorded. Every place that holds raw text has a marker of its own
// (mark), and each path runs with nothing ticked (its payload must hold
// markers, or the path proves nothing), with each of the sources it showed
// ticked alone, and with everything ticked while the local server is down.
//
//   - local_only_proof_calls_test.go: the AI calls of the table digest.LocalCallFor;
//   - local_only_proof_recipes_test.go: pictures, and what a recipe sends;
//   - local_only_proof_tools_test.go: the read tools, in this program's own loop
//     and through the servers an agent is given;
//   - local_only_proof_commands_test.go: the commands an agent runs;
//   - local_only_proof_daemon_test.go: the log of a daemon cycle;
//   - local_only_proof_chats_test.go: chats, ask, the session brief;
//   - local_only_proof_processed_test.go: the calls that say they hold nothing
//     raw, agent() and the owner's own connectors.
//
// What says it returns nothing raw answers from the rows of
// local_only_proof_seed_test.go, so an empty answer proves nothing and fails.
//
// No case is skipped: a new leak is fixed, not marked. The app's own prompts are
// in LocalOnlyPromptProofTests.
//
// Checked by other tests, not by a marker here: Slack Live and Codex's apps
// (TestLocalOnly_SlackLiveOff) and the interactive REPL, whose turns are those
// of `ask` (TestLocalOnly_REPLChecksPerCall). Watch mode (watch.go) sends
// nothing: it is a list of channels and people.
//
// Known limits of the design. They are not leaks and nothing here tests them:
//   - what mcp() and shell() of a recipe return or are given: the server and the
//     command are the owner's own, and the run cannot know what they hold;
//   - what an earlier run of an automation left on a card: the script wrote it
//     itself and it carries no source;
//   - text processed before the tick, and what a cloud model was sent before it:
//     nothing is recalled;
//   - short quotes in processed text (digest topics, briefs, recaps, targets):
//     the design counts them as processed;
//   - the REPL's own shell tools and a terminal agent that sets out to get around
//     the refusal: both run with the owner's rights.

// proofSources are the sources that can be ticked.
var proofSources = []string{config.LocalOnlySlack, config.LocalOnlyEmail, config.LocalOnlyMeetings}

// mark is the marker of raw text of source kept in place (letters only). One
// word of plain letters: no encoding of the code changes it, but base64.
func mark(source, place string) string { return "zq" + source + place + "qz" }

var (
	markRE   = regexp.MustCompile(`(?i)zq(slack|email|meetings)([a-z]+?)qz`)
	base64RE = regexp.MustCompile(`[A-Za-z0-9+/]{24,}={0,2}`)
)

// marksIn lists the markers text holds as "source/place", those inside base64
// too, sorted.
func marksIn(text string) []string {
	found := map[string]bool{}
	scan := func(s string) {
		for _, m := range markRE.FindAllStringSubmatch(s, -1) {
			found[strings.ToLower(m[1])+"/"+strings.ToLower(m[2])] = true
		}
	}
	scan(text)
	for _, b := range base64RE.FindAllString(text, -1) {
		b = strings.TrimRight(b, "=")
		if len(b)%4 == 1 {
			b = b[:len(b)-1]
		}
		if raw, err := base64.RawStdEncoding.DecodeString(b); err == nil {
			scan(string(raw))
		}
	}
	return slices.Sorted(maps.Keys(found))
}

// marksOf keeps the markers of sources.
func marksOf(marks []string, sources ...string) []string {
	var out []string
	for _, m := range marks {
		source, _, _ := strings.Cut(m, "/")
		if slices.Contains(sources, source) {
			out = append(out, m)
		}
	}
	return out
}

func sourcesIn(marks []string) []string {
	var out []string
	for _, s := range proofSources {
		if len(marksOf(marks, s)) > 0 {
			out = append(out, s)
		}
	}
	return out
}

// answer is a model's reply to a prompt that holds has ("" = any).
type answer struct{ has, text string }

// cloudFakes are the Claude and Codex commands of one run. Each start is
// recorded whole: arguments, environment, stdin, every file an argument names
// (the inherited pipes of the system prompt and the MCP config, images) and what
// lies in its folder and its codex home.
type cloudFakes struct {
	dir           string
	claude, codex string
	calls         *callLog
}

// newCloudFakes writes both commands. The last answer should have has "".
func newCloudFakes(t *testing.T, answers []answer) *cloudFakes {
	t.Helper()
	dir := t.TempDir()
	f := &cloudFakes{dir: dir, claude: filepath.Join(dir, "bin", "claude"), codex: filepath.Join(dir, "bin", "codex"), calls: &callLog{}}
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "bin"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "replies"), 0o700))
	require.NoError(t, os.Symlink(os.TempDir(), filepath.Join(dir, "temp")))
	stub, err := filepath.Abs(filepath.Join("testdata", "local_only_cloud_stub.sh"))
	require.NoError(t, err)
	for _, path := range []string{f.claude, f.codex} {
		require.NoError(t, os.Symlink(stub, path))
	}
	quoted := func(v any) string {
		b, err := json.Marshal(v)
		require.NoError(t, err)
		return string(b)
	}
	for i, a := range append(slices.Clone(answers), answer{text: "[]"}) {
		for kind, out := range map[string]string{
			"claude": `{"type":"result","subtype":"success","is_error":false,"result":` + quoted(a.text) +
				`,"session_id":"s","usage":{"input_tokens":1,"output_tokens":1}}`,
			"codex": `{"type":"item.completed","item":{"type":"agent_message","text":` + quoted(a.text) + `}}` + "\n" +
				`{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}`,
		} {
			base := filepath.Join(dir, "replies", fmt.Sprintf("%s.%02d", kind, i))
			require.NoError(t, os.WriteFile(base+".has", []byte(a.has+"\n"), 0o600))
			require.NoError(t, os.WriteFile(base+".out", []byte(out+"\n"), 0o600))
		}
	}
	llmusage.SetSink(f.calls)
	t.Cleanup(func() { llmusage.SetSink(nil) })
	t.Cleanup(func() { f.reap(t) })
	return f
}

// reap ends the fakes still running, each with its process group when it leads
// one, and waits until they are gone. The program started them, so the test is
// not their parent and cannot wait for them itself.
func (f *cloudFakes) reap(t *testing.T) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(f.dir, "call.*", "pid"))
	require.NoError(t, err)
	for _, file := range files {
		body, err := os.ReadFile(file)
		require.NoError(t, err)
		pid, err := strconv.Atoi(strings.TrimSpace(string(body)))
		require.NoError(t, err)
		if syscall.Kill(-pid, 0) != nil && !f.runs(pid) {
			continue
		}
		if !f.runs(pid) && syscall.Kill(pid, 0) == nil {
			continue // a stranger that got the number since
		}
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		_ = syscall.Kill(pid, syscall.SIGKILL)
		assert.Eventually(t, func() bool { return syscall.Kill(-pid, 0) != nil && !f.runs(pid) }, 5*time.Second, 5*time.Millisecond,
			"the fake %d or a process of its group outlived the test", pid)
	}
}

// runs: process pid is one of these fakes and is alive.
func (f *cloudFakes) runs(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	command, _ := exec.Command("ps", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	return strings.Contains(string(command), f.dir)
}

// callLog is the usage ledger of a run: it names the tag of each model call.
type callLog struct {
	mu    sync.Mutex
	calls []llmusage.Call
}

// Write implements llmusage.Sink.
func (l *callLog) Write(c llmusage.Call) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, c)
	return nil
}

// cloudTags are the tags of the calls Claude and Codex got, in order.
func (l *callLog) cloudTags() []string { return l.tagsOf("claude", "codex") }

// tagsOf are the tags of the calls providers got, in order.
func (l *callLog) tagsOf(providers ...string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, c := range l.calls {
		if slices.Contains(providers, c.Provider) {
			out = append(out, c.Purpose)
		}
	}
	return out
}

// cloudStart is everything one start of a fake was given: all of it, and in
// system the files its arguments name, Claude's system prompt among them.
type cloudStart struct{ kind, argv, system, stdin, all string }

// record adds what another cloud side of a path was given to the starts.
func (f *cloudFakes) record(t *testing.T, payload string) {
	t.Helper()
	dir, err := os.MkdirTemp(f.dir, "call.handed")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "payload"), []byte(payload), 0o600))
}

// starts reads what the fakes recorded, in order.
func (f *cloudFakes) starts(t *testing.T) []cloudStart {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(f.dir, "call.*"))
	require.NoError(t, err)
	slices.Sort(dirs)
	var out []cloudStart
	for _, dir := range dirs {
		files, err := os.ReadDir(dir)
		require.NoError(t, err)
		var s cloudStart
		var all strings.Builder
		for _, file := range files {
			body, err := os.ReadFile(filepath.Join(dir, file.Name()))
			require.NoError(t, err)
			switch file.Name() {
			case "kind":
				s.kind = strings.TrimSpace(string(body))
			case "argv":
				s.argv = string(body)
			case "stdin":
				s.stdin = string(body)
			case "skipped":
				assert.Empty(t, string(body), "files a start was given and the fake did not record")
			default:
				if strings.HasPrefix(file.Name(), "file.") {
					s.system += string(body)
				}
			}
			fmt.Fprintf(&all, "--- %s\n%s\n", file.Name(), body)
		}
		s.all = all.String()
		out = append(out, s)
	}
	return out
}

func joinStarts(starts []cloudStart) string {
	var b strings.Builder
	for _, s := range starts {
		b.WriteString(s.all)
	}
	return b.String()
}

// localModel is the model "qwen" on this Mac. Its answers are those of the
// cloud fakes, so a path runs to its end with either.
type localModel struct {
	mu  sync.Mutex
	got []string
	// reply, when set, makes the answer to a request in place of the answers.
	reply func(request string) string
}

func (m *localModel) payload() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return strings.Join(m.got, "\n")
}

// serverState is how the local server of a run behaves.
type serverState int

const (
	serverUp     serverState = iota
	serverDown               // nothing listens
	serverBroken             // the model is there and answers with nonsense
)

func newLocalModel(t *testing.T, state serverState, answers []answer) *localModel {
	t.Helper()
	m := &localModel{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_, _ = io.WriteString(w, `{"models":[{"name":"qwen:latest","model":"qwen:latest","size":4000000000,"details":{"format":"gguf"}}]}`)
		case "/api/show":
			_, _ = io.WriteString(w, `{"details":{"format":"gguf"},"model_info":{"general.architecture":"qwen","qwen.context_length":131072}}`)
		case "/api/generate":
			_, _ = io.WriteString(w, `{"done":true,"done_reason":"load"}`)
		case "/api/ps":
			_, _ = io.WriteString(w, `{"models":[{"name":"qwen:latest","model":"qwen:latest","context_length":131072}]}`)
		case "/v1/chat/completions":
			body, _ := io.ReadAll(r.Body)
			m.mu.Lock()
			m.got = append(m.got, string(body))
			m.mu.Unlock()
			text := "[]"
			for _, a := range answers {
				if strings.Contains(string(body), a.has) {
					text = a.text
					break
				}
			}
			if m.reply != nil {
				text = m.reply(string(body))
			}
			if state == serverBroken {
				text = "sorry"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": text}, "finish_reason": "stop"}},
				"usage":   map[string]int{"prompt_tokens": 1, "completion_tokens": 1}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	if state == serverDown {
		srv.Close()
	}
	t.Setenv("WATCHTOWER_AI_OLLAMA_URL", srv.URL)
	t.Setenv("SHELL", "/bin/sh") // Codex asks a login shell for its PATH: not the owner's, with its profile
	return m
}

// proofEnv is one run of a path: a fresh workspace whose places hold their
// markers, the fakes of both clouds and a local server.
type proofEnv struct {
	*c3CLI
	cloud *cloudFakes
	local *localModel
	ids   map[string]int64
	// gitRecipe is the path of seedGitRecipe's recipe.
	gitRecipe string
	ticked    []string
	server    serverState
	// printed is what the commands of the path printed: a coding agent may run
	// any of them, and then its cloud model reads it.
	printed strings.Builder
}

// proofRun says how a run is set up.
type proofRun struct {
	provider string // the preferred cloud; the other one is its reserve
	ticked   []string
	server   serverState
}

func newProofEnv(t *testing.T, r proofRun, answers []answer) *proofEnv {
	t.Helper()
	e := &proofEnv{c3CLI: newC3CLI(t), ids: map[string]int64{}, ticked: r.ticked, server: r.server}
	cliBuiltinGenerator = cliPooledGenerator // newC3CLI's cleanup puts the original back
	e.cloud = newCloudFakes(t, answers)
	e.local = newLocalModel(t, r.server, answers)
	e.tick(t, r)
	seedProof(t, e)
	return e
}

// tick writes the config of r.
func (e *proofEnv) tick(t *testing.T, r proofRun) {
	t.Helper()
	reserve := map[string]string{"claude": "codex", "codex": "claude"}[r.provider]
	body := fmt.Sprintf(`active_workspace: test
claude_path: %q
codex_path: %q
digest: {enabled: true, language: English, min_messages: 1}
tracks: {enabled: true}
people: {enabled: true}
ideas: {enabled: true}
streams: {enabled: true}
memory: {enabled: true, sources: {gmail: true}}
db: {schema_format: %d}
ai:
  provider: %s
  workers: 1
  fallback: {enabled: true, provider: %s}
  local_only: {enabled: %v, on_battery: true, model: qwen, sources: [%s]}
`, e.cloud.claude, e.cloud.codex, db.CurrentSchemaFormat, r.provider, reserve, len(r.ticked) > 0, strings.Join(r.ticked, ", "))
	require.NoError(t, os.WriteFile(flagConfig, []byte(body), 0o600))
	var err error
	e.cfg, err = config.Load(flagConfig)
	require.NoError(t, err)
	require.Equal(t, r.ticked, tickedSources(e.cfg.AI.LocalOnly))
	if afterTick != nil {
		afterTick(t, e)
	}
}

// afterTick, when set, changes the config each run has just written: a test of
// this proof can be run again with sending open
// (TestLocalOnlyProof_SendingOpenRunsTheFirstProof).
var afterTick func(t *testing.T, e *proofEnv)

func (e *proofEnv) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	_, err := e.d.Exec(query, args...)
	require.NoError(t, err, query)
}

// add runs an INSERT and keeps the row's id under name.
func (e *proofEnv) add(t *testing.T, name, query string, args ...any) int64 {
	t.Helper()
	res, err := e.d.Exec(query, args...)
	require.NoError(t, err, query)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	e.ids[name] = id
	return id
}

func (e *proofEnv) id(name string) string { return strconv.FormatInt(e.ids[name], 10) }

// cli runs a command through the real Execute. Its exit code is the path's own
// business: a call that must not leave this Mac may fail the command.
func (e *proofEnv) cli(t *testing.T, args ...string) (code int, output string) {
	t.Helper()
	return e.cliStdin(t, "", args...)
}

func (e *proofEnv) cliStdin(t *testing.T, stdin string, args ...string) (code int, output string) {
	t.Helper()
	cmd, _, err := rootCmd.Find(args)
	require.NoError(t, err)
	// Another test may have assigned a flag's variable, which no Changed mark
	// tells. --config is the test's own workspace.
	configFlag := rootCmd.PersistentFlags().Lookup("config")
	fromDefault := func(f *pflag.Flag) {
		if f != configFlag {
			require.NoError(t, resetFlag(f), "--%s", f.Name)
		}
	}
	cmd.LocalFlags().VisitAll(fromDefault)
	cmd.InheritedFlags().VisitAll(fromDefault)
	for c := cmd; c != rootCmd; c = c.Parent() { // another test may have set a command's own writer
		c.SetOut(nil)
		c.SetErr(nil)
	}
	code, stdout, stderr := execKeyCLI(t, []*cobra.Command{cmd}, stdin, args...)
	e.printed.WriteString(stdout + stderr)
	return code, stdout + stderr
}

// A command of the proof starts from its flags' defaults, whatever an earlier
// test left in their variables.
func TestLocalOnlyProof_CommandsStartFromTheirDefaults(t *testing.T) {
	e := newProofEnv(t, proofRun{provider: "claude"}, nil)
	channelsFlagSort, channelsFlagType = "", "dm"
	t.Cleanup(func() { channelsFlagSort, channelsFlagType = "name", "" })
	code, out := e.cli(t, "channels")
	assert.Zero(t, code, out)
	assert.Contains(t, out, "backend")
}

// TestLocalOnlyProof_FindsAMarker is the proof of the proof: the search sees a
// marker in each encoding the code uses.
func TestLocalOnlyProof_FindsAMarker(t *testing.T) {
	m := mark("slack", "message")
	quoted, err := json.Marshal(map[string]string{"text": "<@U1>\n" + m + "\"…"})
	require.NoError(t, err)
	twice, err := json.Marshal(string(quoted))
	require.NoError(t, err)
	for name, text := range map[string]string{
		"plain": "a " + m + " b", "JSON": string(quoted), "JSON in JSON": string(twice),
		"base64":            base64.StdEncoding.EncodeToString([]byte("some bytes before " + m + " and after")),
		"base64 in JSON":    `{"data":"` + base64.StdEncoding.EncodeToString(append([]byte{0, 1, 2, 3}, m...)) + `"}`,
		"another case":      strings.ToUpper(m),
		"next to a letter":  "x" + m + "x",
		"two in one string": m + m,
	} {
		assert.Equal(t, []string{"slack/message"}, marksIn(text), name)
	}
	assert.Empty(t, marksIn("nothing here"))
}

// What the fake commands record: everything a start is given.
func TestLocalOnlyProof_FakesRecordEverything(t *testing.T) {
	for _, provider := range []string{"claude", "codex"} {
		t.Run(provider, func(t *testing.T) {
			e := newProofEnv(t, proofRun{provider: provider}, []answer{{text: "fine"}})
			gen := cliGenerator(e.cfg)
			text, _, _, err := gen.Generate(slackCall(), "system "+mark("slack", "system"), "user "+mark("email", "user"), "")
			require.NoError(t, err)
			assert.Equal(t, "fine", text)
			starts := e.cloud.starts(t)
			require.Len(t, starts, 1)
			assert.Equal(t, provider, starts[0].kind)
			assert.Equal(t, []string{"email/user", "slack/system"}, marksIn(starts[0].all))
			assert.Equal(t, []string{"digest.channel"}, e.cloud.calls.cloudTags())
		})
	}
}

// rawTags are the tags whose calls hold raw text of one of sources.
func rawTags(sources ...string) []string {
	var out []string
	for _, tag := range digest.LocalCallTags() {
		row, _ := digest.LocalCallFor(tag)
		if slices.ContainsFunc(row.Raw, func(s digest.RawSource) bool { return slices.Contains(sources, string(s)) }) {
			out = append(out, tag)
		}
	}
	return out
}
