package cmd

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/config"
	"watchtower/internal/db"
)

const rawWords = "secret meeting words"

func seedRawTranscript(t *testing.T, d *db.DB) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO meeting_transcripts (id, title, transcript_text, created_at, updated_at)
		VALUES (7, 'Release sync', ?, '2026-09-11T10:00:00Z', '2026-09-11T10:00:00Z')`, rawWords)
	require.NoError(t, err)
}

// transcriptAgentRecipe reads a transcript in the script and hands whatever it
// got to agent(), which may read it itself too.
func transcriptAgentRecipe() string {
	return transcriptRecipe(`const seen = JSON.stringify(tool("get_transcript", {id: 7}));
return agent("Handle this: " + seen).text;`)
}

// transcriptRecipe is script with leave to read transcripts and to call agent().
func transcriptRecipe(script string) string {
	return strings.Replace(agentRecipeText(script, ""), "  - tool:list_targets\n", "  - tool:get_transcript\n", 1)
}

// An agent() step on a cloud model gets a kept source's raw text neither from
// an earlier tool() step, after which it never starts, nor from its own tools.
// Unticked, both carry it.
func TestAutomationAgent_KeptSourceReachesNoCloudModel(t *testing.T) {
	const agentFirst = `const text = agent("Handle this").text;
if (!JSON.stringify(tool("get_transcript", {id: 7})).includes("` + rawWords + `")) throw new Error("the script reads it");
return text;`
	caught := transcriptRecipe(`let seen;
try { seen = JSON.stringify(tool("get_transcript", {id: 7})); } catch (e) { seen = e.message; }
return agent("Handle this: " + seen).text;`)
	keepsSlack := strings.Replace(keepsMeetings, "meetings", "slack", 1)
	for _, tc := range []struct {
		name, config, recipe string
		refused              bool
		raw, inInstruction   bool
	}{
		{"ticked, read first", keepsMeetings, transcriptAgentRecipe(), true, false, false},
		{"ticked, read first in a try", keepsMeetings, caught, true, false, false},
		{"ticked, agent first", keepsMeetings, transcriptRecipe(agentFirst), false, false, false},
		{"another source ticked", keepsSlack, transcriptAgentRecipe(), false, true, true},
		{"unticked", "active_workspace: acme\n", transcriptAgentRecipe(), false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rawSourcesConfig(t)(tc.config)
			var sent []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/chat/completions" {
					http.NotFound(w, r) // the check fails: a cloud model
					return
				}
				body, _ := io.ReadAll(r.Body)
				sent = append(sent, string(body))
				if len(sent) == 1 {
					_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"get_transcript","arguments":"{\"id\":7}"}}]}}]}`))
					return
				}
				_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"done"}}]}`))
			}))
			t.Cleanup(srv.Close)
			cfg := &config.Config{ActiveWorkspace: "acme"}
			cfg.AI.Provider, cfg.AI.OllamaURL = "ollama", srv.URL
			d := db.OpenTestDB(t)
			seedRawTranscript(t, d)
			a := automationstest.SeedAutomation(t, d, tc.recipe, automationstest.SeedOptions{Slug: "raw"})
			f := &agentFixture{d: d, a: a, exec: automations.NewExecutor(d,
				automationBackends(cfg, d, &automationstest.FakeGenerator{}), automations.ExecutorOptions{})}

			run := f.run(t, db.TriggerManual)

			if tc.refused {
				require.Equal(t, db.RunFailed, run.Status)
				assert.Contains(t, run.Error, "agent(): Meetings is kept on this Mac")
				assert.Empty(t, sent, "no call to the cloud")
				return
			}
			require.Equal(t, db.RunSucceeded, run.Status, run.Error)
			require.Len(t, sent, 2)
			assert.Equal(t, tc.inInstruction, strings.Contains(sent[0], rawWords), "the instruction, from the earlier step")
			var last struct {
				Messages []struct{ Role, Content string } `json:"messages"`
			}
			require.NoError(t, json.Unmarshal([]byte(sent[1]), &last))
			result := last.Messages[len(last.Messages)-1]
			require.Equal(t, "tool", result.Role)
			assert.Equal(t, tc.raw, strings.Contains(result.Content, rawWords), "the agent's own read")
		})
	}
}

const waitingAgentRecipe = "---\nname: Waiting\ntrigger:\n  sync: waiting_for_me\npermissions:\n" +
	"  - builtin:attention.waiting\n  - agent:run\n  - llm:light\noutputs: [inbox]\n---\nA built-in test recipe.\n\n```js\n" +
	"return agent(\"Handle this: \" + JSON.stringify(attention.waiting())).text;\n```\n"

// waitingAgentRun runs a built-in that hands the Inbox's messages to agent().
func waitingAgentRun(t *testing.T, cfg *config.Config) *db.AutomationRun {
	t.Helper()
	d := db.OpenTestDB(t)
	_, err := d.Exec(`INSERT INTO inbox_items (channel_id, message_ts, sender_user_id, trigger_type, snippet, created_at)
		VALUES ('1:C1', '1.1', '1:U1', 'mention', ?, ?)`, rawWords, time.Now().UTC().Format(time.RFC3339))
	require.NoError(t, err)
	const slug = "waiting-for-me"
	scope := automations.Scope{Kind: automations.ScopePersonal, BuiltinID: slug}
	r, err := automations.ParseRecipe(slug, []byte(waitingAgentRecipe), scope)
	require.NoError(t, err)
	hash := automations.ApprovalHash(r)
	id, err := d.UpsertBuiltinAutomation(db.Automation{BuiltinID: slug, Slug: slug, Name: r.Name, TriggerKind: db.TriggerKindSync,
		TriggerSpec: `{"sync":"waiting_for_me"}`, Concurrency: 1, BudgetTokens: 50000, BudgetMinutes: 5, OutputsJSON: `["inbox"]`,
		PermissionsJSON: `["builtin:attention.waiting","agent:run","llm:light"]`, RecipeText: waitingAgentRecipe,
		ContentHash: automations.ContentHash([]byte(waitingAgentRecipe)), ApprovalHash: hash})
	require.NoError(t, err)
	require.NoError(t, d.ConfirmShippedBuiltin(id, automations.ContentHash([]byte(waitingAgentRecipe)), hash, time.Now()))
	runID, _, err := d.EnqueueAutomationRun(db.EnqueueRequest{AutomationID: id, Trigger: db.TriggerSync, Now: time.Now()})
	require.NoError(t, err)
	exec := automations.NewExecutor(d, automationBackends(cfg, d, &automationstest.FakeGenerator{}), automations.ExecutorOptions{})
	run, err := exec.ExecuteBuiltinInline(context.Background(), runID)
	require.NoError(t, err)
	return run
}

// The script gets the text of a kept source from a read primitive, but an
// agent() step after it never starts on a cloud model.
func TestAutomationAgent_RefusedAfterAPrimitiveReadKeptText(t *testing.T) {
	keepsSlack := strings.Replace(keepsMeetings, "meetings", "slack", 1)
	const refusal = "Slack is kept on this Mac"

	for _, tc := range []struct {
		name, config string
		refused      bool
	}{{"slack kept", keepsSlack, true}, {"meetings kept", keepsMeetings, false}, {"nothing kept", "active_workspace: acme\n", false}} {
		t.Run("claude/"+tc.name, func(t *testing.T) {
			stub := newClaudeStub(t, `{"type":"result","result":"done","usage":{"input_tokens":1,"output_tokens":1}}`)
			cfg := stub.config(t)
			rawSourcesConfig(t)(tc.config)
			run := waitingAgentRun(t, cfg)
			if tc.refused {
				assert.Equal(t, db.RunFailed, run.Status)
				assert.Contains(t, run.Error, refusal)
				assert.NotContains(t, run.Error, rawWords)
				assert.Zero(t, stub.pid(), "no child started")
				return
			}
			require.Equal(t, db.RunSucceeded, run.Status, run.Error)
			assert.NotZero(t, stub.pid())
		})
	}

	for _, tc := range []struct {
		name, remoteHost string
		refused          bool
	}{{"a model on this Mac", "", false}, {"a cloud model behind the local address", "https://cloud.example.com", true}} {
		t.Run("runtime B/"+tc.name, func(t *testing.T) {
			var sent []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/tags":
					_ = json.NewEncoder(w).Encode(map[string]any{"models": []any{map[string]any{"name": "llama:latest", "remote_host": tc.remoteHost}}})
				case "/api/show":
					_ = json.NewEncoder(w).Encode(map[string]any{"model_info": map[string]any{"general.architecture": "acme"}})
				default:
					body, _ := io.ReadAll(r.Body)
					sent = append(sent, string(body))
					_ = json.NewEncoder(w).Encode(textReply("done", 1, 1))
				}
			}))
			t.Cleanup(srv.Close)
			cfg := ollamaConfig(t, srv.URL)
			cfg.AI.Models.Light = "llama"
			rawSourcesConfig(t)(keepsSlack)
			run := waitingAgentRun(t, cfg)
			if tc.refused {
				assert.Equal(t, db.RunFailed, run.Status)
				assert.Contains(t, run.Error, refusal)
				assert.Empty(t, sent)
				return
			}
			require.Equal(t, db.RunSucceeded, run.Status, run.Error)
			require.Len(t, sent, 1)
			assert.Contains(t, sent[0], rawWords)
		})
	}
}

// While sending is open a call of the guard goes to the cloud, but an agent()
// still gets no text of a kept source.
func TestAutomationAgent_RefusedWhileSendingIsOpen(t *testing.T) {
	_, cfg := sendingFixture(t)
	_, _, _, err := cliGenerator(cfg).Generate(slackCall(), "s", "u", "")
	require.NoError(t, err, "sending is open")

	stub := newClaudeStub(t, `{"type":"result","result":"done","usage":{"input_tokens":1,"output_tokens":1}}`)
	cfg.ClaudePath = stub.path
	run := waitingAgentRun(t, cfg)
	assert.Equal(t, db.RunFailed, run.Status)
	assert.Contains(t, run.Error, "Slack is kept on this Mac")
	assert.Zero(t, stub.pid(), "no child started")
	assert.Equal(t, []string{config.LocalOnlySlack}, keptRawSources(), "what session() is refused by")
}

// An agent() on this Mac reads a kept source by itself; what it returns to the
// script goes to no agent() on a cloud model. One that read nothing marks nothing.
func TestAutomationAgent_LocalAgentsAnswerReachesNoCloudModel(t *testing.T) {
	for _, tc := range []struct {
		name         string
		reads, fails bool
	}{{"it read a transcript", true, false}, {"it read one and failed", true, true}, {"it called no tool", false, false}} {
		t.Run(tc.name, func(t *testing.T) {
			sent := map[string][]string{} // by model
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/tags":
					_, _ = io.WriteString(w, `{"models":[{"name":"llama:latest"},{"name":"big:latest","remote_host":"https://cloud.example.com"}]}`)
				case "/api/show":
					_, _ = io.WriteString(w, `{"model_info":{"general.architecture":"acme"}}`)
				default:
					body, _ := io.ReadAll(r.Body)
					var req struct{ Model string }
					_ = json.Unmarshal(body, &req)
					sent[req.Model] = append(sent[req.Model], string(body))
					switch {
					case req.Model == "llama" && tc.reads && len(sent["llama"]) == 1:
						_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"get_transcript","arguments":"{\"id\":7}"}}]}}]}`)
					case req.Model == "llama" && tc.fails:
						http.Error(w, rawWords, http.StatusInternalServerError)
					default:
						_ = json.NewEncoder(w).Encode(textReply("the answer", 1, 1))
					}
				}
			}))
			t.Cleanup(srv.Close)
			cfg := ollamaConfig(t, srv.URL)
			cfg.AI.Models.Light, cfg.AI.Models.Strong = "llama", "big"
			rawSourcesConfig(t)(keepsMeetings)
			d := db.OpenTestDB(t)
			seedRawTranscript(t, d)
			recipe := strings.Replace(transcriptRecipe(`let text;
try { text = agent("Read it").text } catch (e) { text = e.message }
return agent("Handle: " + text, {tier: "strong"}).text;`), "  - llm:light\n", "  - llm:light\n  - llm:strong\n", 1)
			a := automationstest.SeedAutomation(t, d, recipe, automationstest.SeedOptions{Slug: "raw"})
			f := &agentFixture{d: d, a: a, exec: automations.NewExecutor(d,
				automationBackends(cfg, d, &automationstest.FakeGenerator{}), automations.ExecutorOptions{})}

			run := f.run(t, db.TriggerManual)

			if !tc.reads {
				require.Equal(t, db.RunSucceeded, run.Status, run.Error)
				assert.Len(t, sent["big"], 1)
				return
			}
			require.GreaterOrEqual(t, len(sent["llama"]), 2)
			assert.Contains(t, sent["llama"][1], rawWords, "the model on this Mac reads it")
			assert.Equal(t, db.RunFailed, run.Status)
			assert.Contains(t, run.Error, "agent(): Meetings is kept on this Mac")
			assert.Empty(t, sent["big"], "no call to the cloud")
		})
	}
}

// A claude or codex agent() child reads through this server process: it asks
// the setting for every call too.
func TestAutomationAgentServer_HidesKeptSource(t *testing.T) {
	write := rawSourcesConfig(t)
	t.Setenv("HOME", t.TempDir())
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	d, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	seedRawTranscript(t, d)
	a := automationstest.SeedAutomation(t, d, transcriptAgentRecipe(), automationstest.SeedOptions{Slug: "raw"})
	runID, _, err := d.EnqueueAutomationRun(db.EnqueueRequest{AutomationID: a.ID, Trigger: db.TriggerManual, Now: time.Now()})
	require.NoError(t, err)
	ok, err := d.ClaimAutomationRun(runID, a.ApprovalHash, a.RecipeText, 50000, 5, time.Now())
	require.NoError(t, err)
	require.True(t, ok)

	exe, err := os.Executable()
	require.NoError(t, err)
	id := strconv.FormatInt(runID, 10)
	c := exec.Command(exe, "mcp", "--chat", "--surface", "automation", "--automation-run", id,
		"--automation-tools", "get_transcript", "--config", flagConfig)
	ready := filepath.Join(t.TempDir(), "ready")
	c.Args = append(c.Args, "--automation-ready-file", ready)
	c.Env = append(automationAgentEnv(context.Background(), runID), runCLIEnv+"=1", "GORACE=atexit_sleep_ms=0")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "acme"}, nil).Connect(ctx, &mcpsdk.CommandTransport{Command: c}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close() }) // ends the process's stdin and waits for it
	call := func() string {
		res, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "get_transcript", Arguments: map[string]any{"id": 7}})
		require.NoError(t, err)
		text, err := json.Marshal(res.Content)
		require.NoError(t, err)
		return string(text)
	}
	assert.Empty(t, agentRawRead(ready), "nothing read yet")
	assert.Contains(t, call(), rawWords)
	assert.Equal(t, []string{"meetings"}, agentRawRead(ready))
	write(keepsMeetings)
	got := call()
	assert.NotContains(t, got, rawWords)
	assert.Contains(t, got, "Meetings is kept on this Mac")
	assert.Equal(t, []string{"meetings"}, agentRawRead(ready), "a read that hid the text adds nothing")
}

// An agent() reads a transcript while nothing is ticked and the recipe keeps
// the answer. Meetings is ticked later: the run that gets the answer from state
// sends it to no cloud model. A read that hid the text marks nothing.
func TestAutomationAgent_ReadBeforeTheTickIsRemembered(t *testing.T) {
	const off = "active_workspace: acme\n"
	recipe := strings.Replace(transcriptRecipe(`const kept = state.get("answer");
if (kept === undefined) { state.set("answer", agent("Read it").text); return "kept"; }
return agent("Handle: " + kept, {tier: "strong"}).text;`), "  - llm:light\n", "  - llm:light\n  - llm:strong\n", 1)
	for _, tc := range []struct {
		name, firstRun, reader string
		reads, refused         bool
	}{
		{"a model on this Mac", off, "llama", true, true},
		{"a cloud model", off, "big", true, true},
		{"a cloud model, the text hidden", keepsMeetings, "big", true, false},
		{"it called no tool", off, "llama", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls, checks := 0, 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/tags":
					checks++
					_, _ = io.WriteString(w, `{"models":[{"name":"llama:latest"},{"name":"big:latest","remote_host":"https://cloud.example.com"}]}`)
				case "/api/show":
					_, _ = io.WriteString(w, `{"model_info":{"general.architecture":"acme"}}`)
				default:
					calls++
					if calls == 1 && tc.reads {
						_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"get_transcript","arguments":"{\"id\":7}"}}]}}]}`)
						return
					}
					_ = json.NewEncoder(w).Encode(textReply("the answer", 1, 1))
				}
			}))
			t.Cleanup(srv.Close)
			cfg := ollamaConfig(t, srv.URL)
			cfg.AI.Models.Light, cfg.AI.Models.Strong = tc.reader, "big"
			write := rawSourcesConfig(t)
			write(tc.firstRun)
			d := db.OpenTestDB(t)
			seedRawTranscript(t, d)
			a := automationstest.SeedAutomation(t, d, recipe, automationstest.SeedOptions{Slug: "raw"})
			f := &agentFixture{d: d, a: a, exec: automations.NewExecutor(d,
				automationBackends(cfg, d, &automationstest.FakeGenerator{}), automations.ExecutorOptions{})}

			run := f.run(t, db.TriggerManual)
			require.Equal(t, db.RunSucceeded, run.Status, run.Error)
			if tc.firstRun == off {
				assert.Zero(t, checks, "nothing ticked: no extra question to the server")
			}
			before := calls
			write(keepsMeetings)
			run = f.run(t, db.TriggerManual)

			if !tc.refused {
				require.Equal(t, db.RunSucceeded, run.Status, run.Error)
				return
			}
			assert.Equal(t, db.RunFailed, run.Status)
			assert.Contains(t, run.Error, "agent(): Meetings is kept on this Mac")
			assert.Equal(t, before, calls, "no call to the cloud")
		})
	}
}

// What a claude or codex child read through its server marks the run, also when
// the child failed. A list that cannot be read counts as every source.
func TestAutomationAgent_ChildReportsWhatItRead(t *testing.T) {
	file := func(name, text string) func(*testing.T, string) {
		return func(t *testing.T, dir string) {
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600))
		}
	}
	for _, tc := range []struct {
		name   string
		setup  []func(t *testing.T, dir string)
		status string
		want   any
	}{
		{"read", []func(*testing.T, string){file("rawread", "meetings\n"+"meetings\n")}, db.RunSucceeded, []any{"meetings"}},
		{"read and failed", []func(*testing.T, string){file("rawread", "meetings\n"), file("fail", "")}, db.RunFailed, []any{"meetings"}},
		{"a list that cannot be read", []func(*testing.T, string){func(t *testing.T, dir string) {
			require.NoError(t, os.Mkdir(filepath.Join(dir, "rawread"), 0o700))
		}}, db.RunSucceeded, []any{"email", "meetings", "slack"}},
		{"read nothing", nil, db.RunSucceeded, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := newClaudeStub(t, `{"type":"result","result":"done","usage":{"input_tokens":1,"output_tokens":1}}`)
			for _, setup := range tc.setup {
				setup(t, stub.dir)
			}
			f := newAgentFixture(t, stub.config(t), `return agent("x").text`, "")
			run := f.run(t, db.TriggerManual)
			assert.Equal(t, tc.status, run.Status, run.Error)
			assert.Equal(t, tc.want, agentStepSummary(t, f, run.ID)["raw_sources"])
		})
	}
}
