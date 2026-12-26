package cmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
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
	"watchtower/internal/tools"
)

// rawSourcesConfig points --config at a fresh file and returns its writer.
func rawSourcesConfig(t *testing.T) func(body string) {
	t.Helper()
	old := flagConfig
	t.Cleanup(func() { flagConfig = old })
	flagConfig = filepath.Join(t.TempDir(), "config.yaml")
	write := func(body string) { require.NoError(t, os.WriteFile(flagConfig, []byte(body), 0o600)) }
	write("active_workspace: acme\n")
	return write
}

const keepsMeetings = "active_workspace: acme\nai:\n  local_only:\n    enabled: true\n    sources: [meetings]\n    model: llama\n"

// keepsNothing is keepsMeetings with the main switch off.
var keepsNothing = strings.Replace(keepsMeetings, "enabled: true", "enabled: false", 1)

func TestKeptRawSources(t *testing.T) {
	write := rawSourcesConfig(t)
	assert.Empty(t, keptRawSources(), "nothing ticked")

	write(keepsMeetings)
	assert.Equal(t, []string{"meetings"}, keptRawSources())

	write(keepsNothing)
	assert.Empty(t, keptRawSources(), "the main switch is off")

	for name, body := range map[string]string{
		"broken YAML":     "ai: [",
		"unknown source":  strings.Replace(keepsMeetings, "[meetings]", "[pigeons]", 1),
		"ambiguous twice": keepsMeetings + "ai.local_only.enabled: false\n",
	} {
		write(body)
		assert.Equal(t, tools.AllLocalSources(), keptRawSources(), name)
	}
}

// A process that never saw the switch on is held up only by a file that names
// the setting and cannot be read.
func TestKeptRawSources_NeverSeenOn(t *testing.T) {
	write := rawSourcesConfig(t)
	write("ai: [broken\n")
	assert.Empty(t, keptRawSources(), "broken elsewhere")
	write("ai:\n  local_only: [broken\n")
	assert.Equal(t, tools.AllLocalSources(), keptRawSources(), "broken where the setting is")
	require.NoError(t, os.Remove(flagConfig))
	assert.Empty(t, keptRawSources(), "no config file")
}

// Whatever serves tools for hours starts from a loaded config. The switch it
// saw on there counts, also when the file is gone before the first call.
func TestHiddenSources_SwitchSeenAtTheStart(t *testing.T) {
	database := rawSourcesDB(t)
	registry := func(build func(*config.Config, *db.DB) *tools.Registry) func(*testing.T, *config.Config) []string {
		return func(t *testing.T, cfg *config.Config) []string {
			reg := build(cfg, database)
			require.NoError(t, os.Remove(flagConfig))
			return reg.HiddenFor(tools.Binding{Surface: "main"})
		}
	}
	// The loops and runners get a registry of a config that never saw the switch
	// on, so their own note is what counts.
	loop := func(name string) func(*testing.T, *config.Config) []string {
		return func(t *testing.T, cfg *config.Config) []string {
			url, result := rawSourcesOllama(t, "https://cloud.example.com")
			cfg.AI.Provider, cfg.AI.OllamaURL = "ollama", url
			cfg.AI.Models.Light, cfg.AI.Models.Strong = "llama", "llama"
			require.NoError(t, os.Remove(flagConfig))
			require.NoError(t, inProcessLoops(t)[name](cfg, &config.Config{ActiveWorkspace: "acme"}, rawSourcesDB(t)))
			assert.Contains(t, *result, "kept on this Mac")
			return keptRawSources()
		}
	}
	for name, hidden := range map[string]func(*testing.T, *config.Config) []string{
		"chat session loop":           loop("chat session"),
		"ai query loop":               loop("ai query"),
		"automation agent, runtime B": loop("automation agent"),
		"automation agent, claude": func(t *testing.T, cfg *config.Config) []string {
			stub := newClaudeStub(t, `{"type":"result","result":"done"}`)
			cfg.ClaudePath = stub.path
			require.NoError(t, os.Remove(flagConfig))
			runner := &cliAgentRunner{cfg: cfg, provider: "claude", prepared: true}
			_, err := runner.Run(context.Background(), automations.AgentRequest{
				Instruction: "hi", Deadline: time.Now().Add(time.Minute), RawSources: []string{config.LocalOnlySlack},
			})
			assert.ErrorIs(t, err, tools.ErrKeptOnThisMac)
			assert.Zero(t, stub.pid(), "no child started")
			return keptRawSources()
		},
		"chat registry":       registry(buildToolRegistry),
		"automation registry": registry(buildAutomationRegistry),
		"server or loop": func(t *testing.T, cfg *config.Config) []string {
			hidden := hiddenSourcesFor(cfg)
			require.NoError(t, os.Remove(flagConfig))
			return hidden()
		},
		"printing command": func(t *testing.T, cfg *config.Config) []string {
			t.Setenv(agentEnvMarkers[0], "1")
			require.NoError(t, os.Remove(flagConfig))
			return rawHiddenFromAgent(cfg)
		},
		"printing command that opened the workspace": func(t *testing.T, _ *config.Config) []string {
			t.Setenv(agentEnvMarkers[0], "1")
			_, err := workspaceConfigFromFlags()
			require.NoError(t, err)
			require.NoError(t, os.Remove(flagConfig))
			return rawHiddenFromAgent(nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			rawSourcesConfig(t)(keepsMeetings)
			cfg, err := config.Load(flagConfig)
			require.NoError(t, err)
			assert.Equal(t, tools.AllLocalSources(), hidden(t, cfg))
		})
	}
}

func rawSourcesDB(t *testing.T) *db.DB {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "watchtower.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	return database
}

// Every process that serves tools builds this registry once and keeps it: a
// tick in Settings holds for the very next call.
func TestToolRegistry_TickHoldsForTheNextCall(t *testing.T) {
	write := rawSourcesConfig(t)
	cfg := &config.Config{ActiveWorkspace: "acme"}
	database := rawSourcesDB(t)
	for name, reg := range map[string]*tools.Registry{
		"chat":       buildToolRegistry(cfg, database),
		"automation": buildAutomationRegistry(cfg, database),
	} {
		t.Run(name, func(t *testing.T) {
			call := func() error {
				_, err := reg.CallRead(context.Background(), "get_transcript", json.RawMessage(`{"id":1}`), tools.Binding{Surface: "main"})
				return err
			}
			write(keepsNothing)
			require.NotErrorIs(t, call(), tools.ErrKeptOnThisMac)
			write(keepsMeetings)
			require.ErrorIs(t, call(), tools.ErrKeptOnThisMac)
			write("active_workspace: acme\n")
			require.ErrorIs(t, call(), tools.ErrKeptOnThisMac, "a file that no longer says is not an off")
			write(keepsNothing)
			require.NotErrorIs(t, call(), tools.ErrKeptOnThisMac)
		})
	}
}

// The session brief lands in a cloud agent's context: a kept source's recent
// documents are left out, the others stay.
func TestWorkbenchBrief_RecentLeavesOutKeptSources(t *testing.T) {
	write := rawSourcesConfig(t)
	database := rawSourcesDB(t)
	pid, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO channels (id, name, type) VALUES ('1:C1', 'general', 'public')`)
	require.NoError(t, err)
	for kind, ref := range map[string]string{"slack_channel": "1:C1", "jira_project": "PROJ"} {
		_, err = database.AddWorkbenchSource(db.WorkbenchSource{WorkbenchID: pid, Kind: kind, Ref: ref})
		require.NoError(t, err)
	}
	now := time.Now()
	_, err = database.Exec(`INSERT INTO kb_documents (id, source, title, doc_time_unix, anchor_json) VALUES
		('slack:1', 'slack', 'secret words', ?1, '{"channel_id":"1:C1"}'),
		('jira:1', 'jira', 'PROJ-1 plan', ?1, '{"key":"PROJ-1"}')`, now.Add(-time.Hour).Unix())
	require.NoError(t, err)
	refs := func() (out []string) {
		r := readBriefRecent(context.Background(), database, pid, now)
		require.NotNil(t, r)
		require.NoError(t, r.err)
		for _, h := range r.hits {
			out = append(out, h.Ref)
		}
		return out
	}
	assert.ElementsMatch(t, []string{"slack:1", "jira:1"}, refs())
	write(strings.Replace(keepsMeetings, "meetings", "slack", 1))
	assert.Equal(t, []string{"jira:1"}, refs())

	const title = "Recent in workbench sources (last 14 days):"
	section := func() string {
		return briefRecentSection(readBriefRecent(context.Background(), database, pid, now), briefRecentChars)
	}
	assert.Contains(t, section(), tools.KeptOnThisMac("slack")+"\n- [jira ", "the list says what it leaves out")
	_, err = database.Exec(`DELETE FROM kb_documents WHERE id = 'jira:1'`)
	require.NoError(t, err)
	assert.Equal(t, title+" "+tools.KeptOnThisMac("slack"), section(), "not \"none\": there are recent documents")
	_, err = database.Exec(`UPDATE kb_documents SET doc_time_unix = 1`)
	require.NoError(t, err)
	assert.Equal(t, title+" none.", section(), "an old hidden document is not a recent one")
}

// rawSourcesOllama is an Ollama server with a model that asks for a transcript
// once and then answers. toolResult is what it was sent back.
func rawSourcesOllama(t *testing.T, remoteHost string) (url string, toolResult *string) {
	t.Helper()
	toolResult = new(string)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_ = json.NewEncoder(w).Encode(map[string]any{"models": []any{map[string]any{"name": "llama:latest", "remote_host": remoteHost}}})
		case "/api/show":
			_ = json.NewEncoder(w).Encode(map[string]any{"model_info": map[string]any{"general.architecture": "acme"}})
		default:
			var in struct {
				Messages []struct{ Role, Content string } `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			last := in.Messages[len(in.Messages)-1]
			if last.Role == "tool" {
				*toolResult = last.Content
				_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"done"}}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"get_transcript","arguments":"{\"id\":1}"}}]}}]}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, toolResult
}

// inProcessLoops runs one turn of each of the three in-process loops. regCfg is
// the config of the registry a loop is given; the chat session builds its own
// from cfg.
func inProcessLoops(t *testing.T) map[string]func(cfg, regCfg *config.Config, database *db.DB) error {
	t.Helper()
	return map[string]func(cfg, regCfg *config.Config, database *db.DB) error{
		"chat session": func(cfg, _ *config.Config, database *db.DB) error {
			loop := runtimeBSessionClient(sessionWiring{cfg: cfg, database: database,
				conv: &db.ChatConversation{ID: 1}, model: "llama", turnFile: filepath.Join(t.TempDir(), "turn")})
			_, _, err := loop.QuerySync(context.Background(), "", "hi", "")
			return err
		},
		"ai query": func(cfg, regCfg *config.Config, database *db.DB) error {
			loop := newRuntimeBQuerier(cfg, "llama", buildToolRegistry(regCfg, database), tools.Binding{Surface: "main"}, nil, false)
			_, _, err := loop.QuerySync(context.Background(), "", "hi", "")
			return err
		},
		"automation agent": func(cfg, regCfg *config.Config, database *db.DB) error {
			runner := &runtimeBAgentRunner{cfg: cfg, database: database, reg: buildAutomationRegistry(regCfg, database)}
			manifest, err := automations.ParseManifest([]string{"transcripts:read", "agent:run"}, nil, automations.Scope{Kind: automations.ScopePersonal})
			if err != nil {
				return err
			}
			a := automationstest.SeedAutomation(t, database, agentRecipeText(`return 1`, ""), automationstest.SeedOptions{Slug: "acme"})
			runID, _, err := database.EnqueueAutomationRun(db.EnqueueRequest{AutomationID: a.ID, Trigger: db.TriggerManual, Now: time.Now()})
			if err != nil {
				return err
			}
			if _, err := database.ClaimAutomationRun(runID, "h", "snapshot", 50000, 5, time.Now()); err != nil {
				return err
			}
			_, err = runner.Run(context.Background(), automations.AgentRequest{
				Instruction: "hi", Deadline: time.Now().Add(time.Minute), Tools: []string{"get_transcript"},
				Manifest: manifest, RunID: runID,
				Binding: tools.Binding{Surface: tools.AutomationSurface},
			})
			return err
		},
	}
}

// The three in-process loops read raw text of a kept source only when the
// server at ai.ollama_url runs the model on this Mac.
func TestInProcessLoops_ReadRawTextOnlyOnThisMac(t *testing.T) {
	rawSourcesConfig(t)(keepsMeetings)
	for name, run := range inProcessLoops(t) {
		for _, tc := range []struct {
			name, remoteHost string
			hidden           bool
		}{
			{name: "on this Mac"},
			{name: "a cloud model behind the local address", remoteHost: "https://cloud.example.com", hidden: true},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				url, result := rawSourcesOllama(t, tc.remoteHost)
				cfg := &config.Config{ActiveWorkspace: "acme"}
				cfg.AI.Provider, cfg.AI.OllamaURL = "ollama", url
				cfg.AI.Models.Light, cfg.AI.Models.Strong = "llama", "llama"
				require.NoError(t, run(cfg, cfg, rawSourcesDB(t)))
				require.NotEmpty(t, *result)
				if tc.hidden {
					assert.Contains(t, *result, "kept on this Mac")
				} else {
					assert.NotContains(t, *result, "kept on this Mac")
				}
			})
		}
	}
}

// A running `watchtower mcp` (a terminal agent's server) hides the text from
// the call after the tick, without a restart.
func TestMCPProcess_TickHoldsForTheNextCall(t *testing.T) {
	write := rawSourcesConfig(t)
	call := mcpProcessCaller(t)
	assert.NotContains(t, call(), "kept on this Mac")
	write(keepsMeetings)
	assert.Contains(t, call(), "Meetings is kept on this Mac")
}

// Only an explicit off opens the text again: a file that vanished, or was cut
// by whatever writes it, hides every source for the server's whole life.
func TestMCPProcess_LostConfigKeepsHiding(t *testing.T) {
	write := rawSourcesConfig(t)
	write(strings.Replace(keepsMeetings, "meetings", "slack", 1))
	call := mcpProcessCaller(t)
	const hidden = "Meetings is kept on this Mac"
	require.NoError(t, os.Remove(flagConfig))
	assert.Contains(t, call(), hidden, "gone before the first call")

	write(keepsNothing)
	assert.NotContains(t, call(), "kept on this Mac", "an explicit off")
	for name, body := range map[string]string{
		"empty":                  "",
		"cut before the setting": "active_workspace: acme\nai:\n",
		"cut inside the setting": "active_workspace: acme\nai:\n  local_only:\n",
		"broken":                 "ai: [broken\n",
	} {
		write(body)
		assert.Contains(t, call(), hidden, name)
	}
	write(keepsNothing)
	assert.NotContains(t, call(), "kept on this Mac")
}

// mcpProcessCaller starts `watchtower mcp` on flagConfig and returns a call of
// get_transcript.
func mcpProcessCaller(t *testing.T) func() string {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	c := exec.Command(exe, "mcp", "--config", flagConfig)
	c.Env = append(os.Environ(), runCLIEnv+"=1", "HOME="+t.TempDir(), "GORACE=atexit_sleep_ms=0")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "acme"}, nil).Connect(ctx, &mcpsdk.CommandTransport{Command: c}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close() }) // ends the process's stdin and waits for it
	return func() string {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "get_transcript", Arguments: map[string]any{"id": 1}})
		require.NoError(t, err)
		require.NotEmpty(t, res.Content)
		text, ok := res.Content[0].(*mcpsdk.TextContent)
		require.True(t, ok)
		return text.Text
	}
}

// A cloud agent runs this command as easily as it calls the tool; the owner's
// own terminal and the Desktop see everything (cmd/local_only_guard.go).
func TestToolsCall_HidesKeptSourcesFromAnAgent(t *testing.T) {
	cleanup := setupWatchTestEnv(t)
	defer cleanup()
	for _, marker := range agentEnvMarkers {
		t.Setenv(marker, "")
	}
	body, err := os.ReadFile(flagConfig)
	require.NoError(t, err)
	call := func() string {
		out, err := runToolsSubcommand(t, runToolsCall, toolsCallCmd, []string{"get_transcript", "id=1"})
		require.Error(t, err, "no such transcript, or refused")
		return out + err.Error()
	}
	assert.NotContains(t, call(), "kept on this Mac")
	require.NoError(t, os.WriteFile(flagConfig, append(body, strings.TrimPrefix(keepsMeetings, "active_workspace: acme\n")...), 0o600))
	assert.NotContains(t, call(), "kept on this Mac", "the owner's terminal")
	t.Setenv(agentEnvMarkers[0], "1")
	assert.Contains(t, call(), "kept on this Mac")
}
