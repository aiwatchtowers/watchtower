package cmd

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/automations/builtin"
	"watchtower/internal/config"
	"watchtower/internal/db"
)

// modelOnThisMac serves the model "qwen", which answers reply to every call, as
// the Ollama the commands of this test use. sent is what it got so far.
func modelOnThisMac(t *testing.T, reply string) (sent func() []string) {
	t.Helper()
	content, err := json.Marshal(reply)
	require.NoError(t, err)
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_, _ = io.WriteString(w, `{"models":[{"name":"qwen:latest","model":"qwen:latest"}]}`)
		case "/api/show":
			_, _ = io.WriteString(w, `{"details":{"format":"gguf"},"model_info":{"qwen.context_length":131072}}`)
		case "/api/generate":
			_, _ = io.WriteString(w, `{"done":true,"done_reason":"load"}`)
		case "/api/ps":
			_, _ = io.WriteString(w, `{"models":[{"name":"qwen:latest","model":"qwen:latest","context_length":131072}]}`)
		case "/v1/chat/completions":
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			got = append(got, string(body))
			mu.Unlock()
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":`+string(content)+`},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("WATCHTOWER_AI_OLLAMA_URL", srv.URL)
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}

// scriptRun runs recipe over d with the production backends: Claude as the
// provider, a stub that must not start, and a model on this Mac that answers
// "from this Mac". sent is what the model on this Mac got.
func scriptRun(t *testing.T, d *db.DB, sources, recipe, eventJSON string) (run *db.AutomationRun, sent []string) {
	t.Helper()
	got := modelOnThisMac(t, "from this Mac")
	stub := newClaudeStub(t, `{"type":"result","result":"from the cloud","usage":{"input_tokens":1,"output_tokens":1}}`)
	stub.config(t)
	rawSourcesConfig(t)("active_workspace: acme\nclaude_path: " + stub.path + "\nai:\n  provider: claude\n  local_only:\n    enabled: true\n" +
		"    on_battery: true\n    model: qwen\n    sources: [" + sources + "]\n")
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700))
	gen, closeGen := cliPooledGenerator(cfg)
	defer closeGen()

	a := automationstest.SeedAutomation(t, d, recipe, automationstest.SeedOptions{Slug: "script"})
	req := db.EnqueueRequest{AutomationID: a.ID, Trigger: db.TriggerManual, Now: time.Now()}
	if eventJSON != "" {
		req.Trigger, req.EventCycle, req.EventJSON = db.TriggerEvent, "c1", eventJSON
	}
	id, _, err := d.EnqueueAutomationRun(req)
	require.NoError(t, err)
	exec := automations.NewExecutor(d, automationBackends(cfg, d, gen), automations.ExecutorOptions{})
	_, err = exec.ExecuteInline(context.Background(), id)
	require.NoError(t, err)
	run, err = d.GetAutomationRun(id)
	require.NoError(t, err)
	assert.Zero(t, stub.pid(), "no call to the cloud")
	return run, got()
}

// tickedBuiltinCLI is newBuiltinCLI with source ticked: the real pipelines, the
// guard, c.gen as the cloud and a model on this Mac that writes a brief.
func tickedBuiltinCLI(t *testing.T, source string) (c *builtinCLI, sent func() []string) {
	t.Helper()
	c = newBuiltinCLI(t, true, builtinPlanReply)
	sent = modelOnThisMac(t, builtinBriefReply)
	body, err := os.ReadFile(flagConfig)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(flagConfig, append(body, []byte("ai:\n  local_only:\n    enabled: true\n    on_battery: true\n"+
		"    model: qwen\n    sources: ["+source+"]\n")...), 0o600))
	cfg, err := loadAutomationsConfig()
	require.NoError(t, err)
	useBuiltinGenerator(t, localGuard(cfg, c.gen))
	return c, sent
}

// The shipped Morning brief works with any source ticked: the brief, which holds
// raw text, on this Mac, and the day plan, which holds none, in the cloud.
func TestLocalOnly_ShippedMorningBriefRuns(t *testing.T) {
	for _, source := range []string{"slack", "email", "meetings"} {
		t.Run(source, func(t *testing.T) {
			c, sent := tickedBuiltinCLI(t, source)
			code, stderr := executeCLI(t, "briefing", "generate")
			require.Equal(t, 0, code, stderr)
			assert.Len(t, sent(), 1)
			assert.Zero(t, c.gen.CallCount())

			code, stderr = executeCLI(t, "day-plan", "generate")
			require.Equal(t, 0, code, stderr)
			assert.Len(t, sent(), 1)
			assert.Equal(t, 1, c.gen.CallCount())
		})
	}
}

// The owner's copy puts what it read into the day plan's prompt. That call has
// no local model, so it is refused before the cloud gets anything.
func TestLocalOnly_BuiltinPromptCarriesNoKeptText(t *testing.T) {
	c, sent := tickedBuiltinCLI(t, "slack")
	require.NoError(t, c.d.UpsertChannel(db.Channel{ID: "C001", Name: "general", Type: "public"}))
	require.NoError(t, c.d.UpsertMessage(db.Message{ChannelID: "C001", UserID: "U001", TS: "1760428800.000100", Text: rawWords}))
	path := builtin.OwnerCopyPath(c.ws, morningBriefID)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte("---\nname: Morning brief\ntrigger:\n  sync: morning_brief\npermissions:\n"+
		"  - builtin:brief.compose\n  - builtin:plan.compose\n  - tool:list_messages\n---\nPlans the day from messages.\n\n```js\n"+
		`const m = JSON.stringify(tool("list_messages", {channel: "general", limit: 50})).replace(/%/g, "%%");`+"\n"+
		`if (m.indexOf("`+rawWords+`") < 0) throw new Error("the script read nothing");`+"\n"+
		`plan.compose({prompt: builtin.defaultPrompt("plan") + "\nAlso consider:\n" + m});`+"\n```\n"), 0o600))
	a := c.row(t)
	require.True(t, a.Overridden)
	require.NoError(t, c.d.ConfirmAutomation(a.ID, db.AutomationSeen{ApprovalHash: a.ApprovalHash, ContentHash: a.ContentHash}, db.NoPushBase, time.Now()))

	code, stderr := executeCLI(t, "day-plan", "generate")

	assert.NotZero(t, code)
	assert.Zero(t, c.gen.CallCount(), "no call to the cloud")
	assert.Empty(t, sent())
	assert.Contains(t, stderr, "plan.compose(): Slack is kept on this Mac, and this run may have read it with list_messages")
	assert.NotContains(t, stderr, rawWords)
}

// A script reads a kept source with tool() and works it with llm() on this Mac;
// agent() on a cloud model after that is refused before it starts.
func TestLocalOnly_ScriptWorksKeptTextOnThisMac(t *testing.T) {
	const read = `const seen = JSON.stringify(tool("get_transcript", {id: 7}));` + "\n"

	t.Run("llm", func(t *testing.T) {
		d := db.OpenTestDB(t)
		seedRawTranscript(t, d)
		run, sent := scriptRun(t, d, "meetings", transcriptRecipe(read+`return llm("Sum up: " + seen);`), "")
		require.Equal(t, db.RunSucceeded, run.Status, run.Error)
		assert.Equal(t, "from this Mac", run.Summary)
		require.Len(t, sent, 1)
		assert.Contains(t, sent[0], rawWords)
	})
	t.Run("agent", func(t *testing.T) {
		d := db.OpenTestDB(t)
		seedRawTranscript(t, d)
		run, sent := scriptRun(t, d, "meetings", transcriptRecipe(read+`return agent("Handle: " + llm("Sum up: " + seen)).text;`), "")
		assert.Equal(t, db.RunFailed, run.Status)
		assert.Contains(t, run.Error, "agent(): Meetings is kept on this Mac")
		assert.NotContains(t, run.Error, rawWords)
		assert.Len(t, sent, 1, "llm() only")
	})
}

// The shipped templates that read through tool() work with their source ticked.
func TestLocalOnly_TemplatesRunWithTheirSourceTicked(t *testing.T) {
	seed, err := os.ReadFile(filepath.Join("..", "internal", "automations", "testdata", "template_fixtures", "seed.sql"))
	require.NoError(t, err)
	event := func(e string) string {
		raw, err := json.Marshal(db.AutomationEventPayload{Cycles: []string{"c1"}, Count: 1, Events: []json.RawMessage{json.RawMessage(e)}})
		require.NoError(t, err)
		return string(raw)
	}
	for _, tc := range []struct {
		name, source, event string
		params              map[string]string
		sent                string // raw text the model on this Mac must get; "" = no llm() call
		output              string
	}{
		{name: "on-reaction", source: "slack", params: map[string]string{"EMOJI": "eyes"},
			event:  event(`{"type":"slack.reaction_added","account":"1","channel_id":"1:C0REL","message_ts":"1760428800.000200","emoji":"eyes"}`),
			output: "Payout retries are blocked on the fraud check"},
		{name: "team-week-summary", source: "slack", sent: "Rolling 1.4 to production tomorrow", output: "from this Mac"},
		{name: "new-mail-summary", source: "email", event: event(`{"type":"gmail.new_messages","account":"work","count":3}`),
			sent: "contract", output: "from this Mac"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := db.OpenTestDB(t)
			_, err := d.Exec(string(seed))
			require.NoError(t, err)
			files, err := automations.RenderTemplate(tc.name, tc.params)
			require.NoError(t, err)

			run, sent := scriptRun(t, d, tc.source, string(files[tc.name]), tc.event)

			require.Equal(t, db.RunSucceeded, run.Status, run.Error)
			assert.Equal(t, tc.sent != "", len(sent) > 0)
			assert.Contains(t, strings.ToLower(strings.Join(sent, "\n")), strings.ToLower(tc.sent))
			var body string
			require.NoError(t, d.QueryRow(`SELECT body FROM automation_outputs WHERE run_id = ?`, run.ID).Scan(&body))
			assert.Contains(t, body, tc.output)
		})
	}
}
