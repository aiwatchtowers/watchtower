package cmd

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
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
	text := agentRecipeText(`let seen;
try { seen = JSON.stringify(tool("get_transcript", {id: 7})); } catch (e) { seen = e.message; }
return agent("Handle this: " + seen).text;`, "")
	return strings.Replace(text, "  - tool:list_targets\n", "  - tool:get_transcript\n", 1)
}

// An agent() step on a cloud model gets a kept source's raw text neither from
// an earlier tool() step in its instruction nor from its own tools. Unticked,
// both carry it.
func TestAutomationAgent_KeptSourceReachesNoCloudModel(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		raw          bool
	}{
		{"ticked", keepsMeetings, false},
		{"unticked", "active_workspace: acme\n", true},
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
			a := automationstest.SeedAutomation(t, d, transcriptAgentRecipe(), automationstest.SeedOptions{Slug: "raw"})
			f := &agentFixture{d: d, a: a, exec: automations.NewExecutor(d,
				automationBackends(cfg, d, &automationstest.FakeGenerator{}), automations.ExecutorOptions{})}

			run := f.run(t, db.TriggerManual)

			require.Equal(t, db.RunSucceeded, run.Status, run.Error)
			require.Len(t, sent, 2)
			assert.Equal(t, tc.raw, strings.Contains(sent[0], rawWords), "the instruction, from the earlier step")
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
	assert.Contains(t, call(), rawWords)
	write(keepsMeetings)
	got := call()
	assert.NotContains(t, got, rawWords)
	assert.Contains(t, got, "Meetings is kept on this Mac")
}
