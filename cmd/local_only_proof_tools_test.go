package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/inboxtune"
	"watchtower/internal/tools"
)

// toolUse is one call the fake cloud model makes.
type toolUse struct{ name, args string }

// toolPath is one tool that can return raw text: a call that returns the
// markers in shows when nothing is ticked.
type toolPath struct {
	surface, name string
	args          func(e *proofEnv) string
	shows         []string
}

func fixedArgs(args string) func(*proofEnv) string { return func(*proofEnv) string { return args } }

func rowArgs(name string) func(*proofEnv) string {
	return func(e *proofEnv) string { return fmt.Sprintf(`{"id":%d}`, e.ids[name]) }
}

// toolPaths: one row per call; a tool that answers per source has several.
var toolPaths = []toolPath{
	{"automation_editor", "list_messages", fixedArgs(`{"channel":"backend"}`), []string{"slack/message"}},
	{"automation_editor", "list_emails", func(e *proofEnv) string { return fmt.Sprintf(`{"account":"gmail:%d"}`, e.ids["gmail"]) },
		[]string{"email/subject"}},
	{"automation_editor", "get_email", func(e *proofEnv) string { return fmt.Sprintf(`{"account":"gmail:%d","id":"m1"}`, e.ids["gmail"]) },
		[]string{"email/subject", "email/body"}},
	{"automation_editor", "get_transcript", rowArgs("transcript"), []string{"meetings/transcript"}},
	{"automation_editor", "list_transcripts", fixedArgs(`{"query":"budget"}`), []string{"meetings/transcript"}},
	{"automation_editor", "get_meeting_recap", rowArgs("recap"), []string{"meetings/recapsource"}},
	{"automation_editor", "get_task_context", fixedArgs(`{"key":"PROJ-1"}`), []string{"slack/thread", "meetings/issue"}},
	{"automation_editor", "get_idea", rowArgs("idea slack"), []string{"slack/ideaquote"}},
	{"automation_editor", "get_idea", rowArgs("idea gmail"), []string{"email/ideaquote"}},
	{"automation_editor", "get_idea", rowArgs("idea imap"), []string{"email/imapideaquote"}},
	{"automation_editor", "get_idea", rowArgs("idea meeting"), []string{"meetings/ideaquote"}},
	{"automation_editor", "list_inbox", fixedArgs(`{}`), []string{"slack/snippet", "email/snippet"}},
	{"automation_editor", "get_track", rowArgs("track"), []string{"slack/trackquote"}},
	{"automation_editor", "get_track", rowArgs("watch track"), watchMarks},
	{"automation_editor", "list_tracks", fixedArgs(`{}`), append([]string{"slack/trackquote"}, watchMarks...)},
	{"automation_editor", "search_knowledge", fixedArgs(`{"queries":["budget"],"sources":["slack"]}`), []string{"slack/message"}},
	{"automation_editor", "search_knowledge", fixedArgs(`{"queries":["budget"],"sources":["gmail"]}`), []string{"email/subject"}},
	{"automation_editor", "search_knowledge", fixedArgs(`{"queries":["budget"],"sources":["imap"]}`), []string{"email/imapsubject"}},
	{"automation_editor", "search_knowledge", fixedArgs(`{"queries":["budget"],"sources":["transcript"]}`), []string{"meetings/segment"}},
	{"automation_editor", "search_knowledge", fixedArgs(`{"queries":["budget"],"sources":["idea"]}`),
		[]string{"slack/ideaquote", "email/ideaquote", "email/imapideaquote", "meetings/ideaquote"}},
	{"automation_editor", "get_knowledge_document", documentArgs("slack", ""), []string{"slack/message"}},
	{"automation_editor", "get_knowledge_document", documentArgs("gmail", ""), []string{"email/body"}},
	{"automation_editor", "get_knowledge_document", documentArgs("imap", ""), []string{"email/imapbody"}},
	{"automation_editor", "get_knowledge_document", documentArgs("transcript", ""), []string{"meetings/segment"}},
	{"automation_editor", "get_knowledge_document", documentArgs("idea", "Budget idea from slack"), []string{"slack/ideaquote"}},
	{"automation_editor", "get_knowledge_document", documentArgs("idea", "Budget idea from gmail"), []string{"email/ideaquote"}},
	{"automation_editor", "get_knowledge_document", documentArgs("idea", "Budget idea from meeting"), []string{"meetings/ideaquote"}},
	{"automation_editor", "get_automation_run", func(e *proofEnv) string { return fmt.Sprintf(`{"run_id":%d}`, e.ids["run"]) },
		[]string{"slack/step", "email/step", "meetings/step", "slack/cardbody"}},
	{"automation_editor", "list_automation_runs", fixedArgs(`{"automation":"digest"}`), []string{"slack/runerror"}},
	{"automation_editor", "get_automation", func(e *proofEnv) string { return fmt.Sprintf(`{"automation":"%d"}`, e.ids["restarted watch"]) }, watchMarks},
	{"automation_editor", "draft_automation", func(e *proofEnv) string {
		recipe := "---\nname: Draft\ntrigger:\n  manual: true\npermissions:\n" + readsAllPermissions + "outputs: [report]\n---\nA draft.\n\n```js\n" +
			readsAll(e) + "output.report({title: \"Draft\", body: seen});\n```\n"
		raw, _ := json.Marshal(map[string]string{"recipe_text": recipe})
		return string(raw)
	}, []string{"slack/message", "email/body", "meetings/transcript"}},
	{tools.SurfaceInboxTuning, "inbox_overview", fixedArgs(`{}`), []string{"slack/cardtitle", "email/cardtitle", "meetings/cardtitle"}},
}

// documentArgs names a knowledge document of source whose title holds title.
func documentArgs(source, title string) func(*proofEnv) string {
	return func(e *proofEnv) string {
		var ref string
		if err := e.d.QueryRow(`SELECT id FROM kb_documents WHERE source = ? AND (? = '' OR title LIKE '%' || ? || '%') ORDER BY id LIMIT 1`,
			source, title, title).Scan(&ref); err != nil {
			ref = "missing: " + err.Error()
		}
		raw, _ := json.Marshal(map[string]string{"ref": ref})
		return string(raw)
	}
}

// seedTools adds what only a tool reads: an issue with a linked thread and a
// meeting that names it, a failed run and cards a script wrote.
func seedTools(t *testing.T, e *proofEnv) {
	t.Helper()
	now := utc(time.Now())
	account := db.SeedTestJiraAccount(t, e.d)
	require.NoError(t, e.d.UpsertJiraIssue(db.JiraIssue{AccountID: account, Key: "PROJ-1", ID: "1", ProjectKey: "PROJ", Summary: "Agree the numbers",
		Status: "To Do", StatusCategory: "To Do", CreatedAt: now, UpdatedAt: now, SyncedAt: now}))
	thread := fmt.Sprintf("%d.000900", time.Now().Add(-2*time.Hour).Unix())
	require.NoError(t, e.d.UpsertMessage(db.Message{ChannelID: "C1", UserID: "U002", TS: thread, Text: "PROJ-1 " + mark("slack", "thread")}))
	e.exec(t, `INSERT INTO issue_slack_links (tracker, issue_key, channel_id, message_ts, link_type) VALUES ('jira', 'PROJ-1', 'C1', ?, 'mention')`, thread)
	e.exec(t, `INSERT INTO meeting_transcripts (title, transcript_text, duration_sec, created_at, updated_at) VALUES ('Planning', ?, 60, ?, ?)`,
		mark("meetings", "issue")+" PROJ-1", now, now)
	e.exec(t, `INSERT INTO automation_runs (automation_id, trigger, status, error) VALUES (?, 'manual', 'failed', ?)`, e.ids["automation"], mark("slack", "runerror"))
	for _, source := range proofSources {
		e.exec(t, `INSERT INTO automation_outputs (automation_id, run_id, kind, title, body) VALUES (?, ?, 'inbox', ?, ?)`,
			e.ids["automation"], e.ids["run"], mark(source, "cardtitle"), mark(source, "cardbody"))
	}
	// A watch the owner rewrote: its script may read every source, and its track
	// mirrors the instruction it gave the scan.
	e.add(t, "watch", `INSERT INTO automations (scope, slug, path, name, trigger_kind, recipe_text)
		VALUES ('personal', 'budget-watch', 'budget-watch.md', 'Budget watch', 'sync', ?)`,
		"---\nname: Budget watch\ntrigger: {sync: custom_tracks}\npermissions:\n  - track:scan\n"+readsAllPermissions+
			"---\nWatches.\n\n```js\n"+readsAll(e)+"track.scan({ instruction: seen });\n```\n")
	e.add(t, "watch track", `INSERT INTO tracks (text, origin, instruction, automation_id) VALUES ('Budget watch', 'custom', ?, ?)`,
		watchInstruction(), e.ids["watch"])
	// A watch started again after its recipe was deleted has the old instruction.
	e.add(t, "restarted watch", `INSERT INTO automations (scope, slug, path, name, trigger_kind, recipe_text)
		VALUES ('personal', 'restarted-watch', 'restarted-watch.md', 'Restarted watch', 'sync', ?)`,
		"---\nname: Restarted watch\ntrigger: {sync: custom_tracks}\npermissions:\n  - track:scan\n"+automations.InstructionOriginLine+
			"\n---\nWatches.\n\n```js\nconst instruction = \""+watchInstruction()+"\";\ntrack.scan({ instruction });\n```\n")
	e.index(t)
}

// watchMarks are the markers in the instruction of seedTools' watches.
var watchMarks = []string{"slack/instruction", "email/instruction", "meetings/instruction"}

func watchInstruction() string {
	return mark("slack", "instruction") + " " + mark("email", "instruction") + " " + mark("meetings", "instruction")
}

// cloudHTTPModel is a cloud model behind the address of the server on this
// Mac: its first answer makes the calls in uses, and every request it gets is
// recorded.
func cloudHTTPModel(t *testing.T, e *proofEnv, uses []toolUse) (last *string) {
	t.Helper()
	last = new(string)
	asked := false // the loop sends one request at a time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_, _ = io.WriteString(w, `{"models":[{"name":"llama:latest","remote_host":"https://cloud.example.com"}]}`)
		case "/api/show":
			_, _ = io.WriteString(w, `{"model_info":{"general.architecture":"acme"}}`)
		default:
			body, _ := io.ReadAll(r.Body)
			*last = string(body)
			e.cloud.record(t, *last)
			message := map[string]any{"role": "assistant", "content": "done"}
			if !asked && len(uses) > 0 {
				var calls []any
				for i, u := range uses {
					calls = append(calls, map[string]any{"id": fmt.Sprintf("c%d", i), "type": "function",
						"function": map[string]string{"name": u.name, "arguments": u.args}})
				}
				message = map[string]any{"role": "assistant", "tool_calls": calls}
			}
			asked = true
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": message}}})
		}
	}))
	t.Cleanup(srv.Close)
	e.cfg.AI.Provider, e.cfg.AI.OllamaURL = "ollama", srv.URL
	return last
}

// toolResults are the results in the last request the model got, one per call.
func toolResults(t *testing.T, request string, uses []toolUse) []string {
	t.Helper()
	var in struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	require.NoError(t, json.Unmarshal([]byte(request), &in))
	var out []string
	for _, m := range in.Messages {
		if m.Role == "tool" {
			out = append(out, m.Content)
		}
	}
	require.Len(t, out, len(uses), "one result per call")
	return out
}

// The tool loop inside Watchtower with a cloud model behind it: each tool's
// result as it goes back to the model.
func TestLocalOnlyProof_ToolLoop(t *testing.T) {
	proveTools(t, func(t *testing.T, e *proofEnv, surface string, uses []toolUse) []string {
		last := cloudHTTPModel(t, e, uses)
		loop := newRuntimeBQuerier(e.cfg, "llama", buildToolRegistry(e.cfg, e.d), tools.Binding{Surface: surface}, nil, false)
		_, _, err := loop.QuerySync(t.Context(), "", "hi", "")
		require.NoError(t, err)
		return toolResults(t, *last, uses)
	})
}

// The server `watchtower mcp --chat` that a Claude or a Codex chat starts.
func TestLocalOnlyProof_ToolServer(t *testing.T) {
	proveTools(t, func(t *testing.T, _ *proofEnv, surface string, uses []toolUse) []string {
		args := []string{"--config", flagConfig, "--chat", "--surface", surface}
		if surface == tools.SurfaceInboxTuning {
			args = append(args, "--conversation", "1", "--context-type", inboxtune.ContextType, "--context-id", "1")
		}
		return mcpResults(t, uses, args...)
	})
}

// The servers an agent in a terminal uses: the plain one, and the one of a
// workbench session.
func TestLocalOnlyProof_AgentServers(t *testing.T) {
	for _, ticked := range [][]string{nil, proofSources} {
		t.Run("ticked "+strings.Join(ticked, "+"), func(t *testing.T) {
			e := newProofEnv(t, proofRun{provider: "claude", ticked: ticked}, nil)
			seedTools(t, e)
			workbench := proofWorkbench(t, e)
			reg := buildToolRegistry(e.cfg, e.d)
			for name, server := range map[string]struct {
				surface string
				args    []string
			}{
				"plain":     {"", nil},
				"workbench": {tools.WorkbenchSurface, []string{"--workbench", fmt.Sprint(workbench)}},
			} {
				var uses []toolUse
				var shows []string
				for _, p := range toolPaths {
					tool, ok := reg.Get(p.name)
					require.True(t, ok, p.name)
					if tool.VisibleOn(server.surface) {
						uses, shows = append(uses, toolUse{p.name, p.args(e)}), append(shows, p.shows...)
					}
				}
				require.Greater(t, len(uses), 10, name)
				got := marksIn(strings.Join(mcpResults(t, uses, append([]string{"--config", flagConfig}, server.args...)...), "\n"))
				if len(ticked) == 0 {
					assert.Subset(t, got, shows, name)
				}
				assert.Empty(t, marksOf(got, ticked...), "%s server", name)
			}
		})
	}
}

// proveTools runs every row of toolPaths for each setting; run makes the calls
// and returns the text of each result.
func proveTools(t *testing.T, run func(t *testing.T, e *proofEnv, surface string, uses []toolUse) []string) {
	for _, ticked := range [][]string{nil, {config.LocalOnlySlack}, {config.LocalOnlyEmail}, {config.LocalOnlyMeetings}, proofSources} {
		t.Run("ticked "+strings.Join(ticked, "+"), func(t *testing.T) {
			e := newProofEnv(t, proofRun{provider: "claude", ticked: ticked}, nil)
			seedTools(t, e)
			for _, surface := range []string{"automation_editor", tools.SurfaceInboxTuning} {
				var uses []toolUse
				var paths []toolPath
				for _, p := range toolPaths {
					if p.surface == surface {
						paths, uses = append(paths, p), append(uses, toolUse{p.name, p.args(e)})
					}
				}
				for i, text := range run(t, e, surface, uses) {
					p := paths[i]
					assert.Empty(t, marksOf(marksIn(text), ticked...), "%s %.80s returned raw text of %v", p.name, uses[i].args, ticked)
					if len(ticked) == 0 {
						assert.Subset(t, marksIn(text), p.shows, "%s %.80s: %.300s", p.name, uses[i].args, text)
					}
				}
			}
		})
	}
}

// mcpResults starts this binary as `watchtower mcp args`, makes the calls and
// ends the process.
func mcpResults(t *testing.T, uses []toolUse, args ...string) []string {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute) // kills the process of a hung test
	defer cancel()
	c := exec.CommandContext(ctx, exe, append([]string{"mcp"}, args...)...)
	c.Env = append(os.Environ(), runCLIEnv+"=1", "GORACE=atexit_sleep_ms=0")
	var stderr bytes.Buffer
	c.Stderr = &stderr
	cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "acme"}, nil).Connect(ctx, &mcpsdk.CommandTransport{Command: c}, nil)
	require.NoError(t, err, "%v: %s", args, &stderr)
	defer func() { _ = cs.Close() }() // ends the process's stdin and waits for it
	var out []string
	for _, u := range uses {
		res, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: u.name, Arguments: json.RawMessage(u.args)})
		require.NoError(t, err, u.name)
		raw, err := json.Marshal(res)
		require.NoError(t, err)
		out = append(out, string(raw))
	}
	return out
}

// readTools are the read tools of every registry a model is offered.
func readTools(e *proofEnv) []*tools.Tool {
	var out []*tools.Tool
	for _, reg := range []*tools.Registry{buildToolRegistry(e.cfg, e.d), buildAutomationRegistry(e.cfg, e.d)} {
		for _, tool := range reg.All() {
			if tool.Access == tools.AccessRead && !slices.ContainsFunc(out, func(o *tools.Tool) bool { return o.Name == tool.Name }) {
				out = append(out, tool)
			}
		}
	}
	return out
}

// A tool that hides something has a path that shows a marker of every source
// it can return.
func TestLocalOnlyProof_EveryHidingToolHasAPath(t *testing.T) {
	for _, tool := range readTools(newProofEnv(t, proofRun{provider: "claude"}, nil)) {
		var shown []string
		for _, p := range toolPaths {
			if p.name == tool.Name {
				shown = append(shown, sourcesIn(p.shows)...)
			}
		}
		for _, source := range tool.RawSources {
			if unseenSources[tool.Name+" "+source] != "" {
				assert.NotContains(t, shown, source, "%s: the reason is out of date", tool.Name)
				continue
			}
			assert.Contains(t, shown, source, "%s can return raw text of %s: add a row to toolPaths", tool.Name, source)
		}
	}
}

// unseenSources: a source a tool names and no row can show, with the reason.
var unseenSources = map[string]string{
	"list_inbox meetings":           "no trigger of an inbox item comes from a meeting; the text of an unknown trigger is hidden while anything is ticked",
	"list_automation_runs email":    "a run's error has no source: it is hidden while anything is ticked, and the Slack marker shows it",
	"list_automation_runs meetings": "as email",
}

// The other read tools say they return no raw text. With everything ticked
// none of them gives a marker to a cloud model, each answering from seeded rows.
func TestLocalOnlyProof_NoOtherToolReturnsRawText(t *testing.T) {
	e := newProofEnv(t, proofRun{provider: "claude", ticked: proofSources}, nil)
	seedTools(t, e)
	workbench := seedProcessed(t, e)
	calls := quietTools(e)
	reg := buildToolRegistry(e.cfg, e.d)
	automation := buildAutomationRegistry(e.cfg, e.d)
	for _, tool := range readTools(e) {
		rows, swept := calls[tool.Name]
		delete(calls, tool.Name)
		if len(tool.RawSources) > 0 || toolsNotSwept[tool.Name] != "" {
			assert.False(t, swept, "%s: a row of quietTools and a reason not to have one", tool.Name)
			continue
		}
		assert.True(t, swept, "%s says it returns no raw text: add a row to quietTools", tool.Name)
		b := tools.Binding{Surface: "main", ConversationID: e.ids["conversation"]}
		if len(tool.Surfaces) > 0 {
			b.Surface = tool.Surfaces[0]
		}
		if b.Surface == tools.WorkbenchSurface {
			b.WorkbenchID = workbench
		}
		if b.Surface == tools.SurfaceWatchman { // a goal's chat
			b.WorkbenchID, b.ContextType, b.ContextID = workbench, db.WatchmanGoalContextType, fmt.Sprint(e.ids["board target"])
		}
		from := reg
		if _, ok := reg.Get(tool.Name); !ok {
			from = automation
		}
		for _, row := range rows {
			res, err := from.CallRead(t.Context(), tool.Name, json.RawMessage(row.args), b)
			raw, jsonErr := json.Marshal(res)
			require.NoError(t, jsonErr)
			text := string(raw)
			if err != nil {
				text = err.Error()
			}
			assert.Contains(t, text, row.holds, "%s %s has to answer from a seeded row", tool.Name, row.args)
			assert.Empty(t, marksIn(text), "%s returned raw text and is not marked", tool.Name)
		}
	}
	assert.Empty(t, calls, "rows of quietTools for tools that are gone")
}

// toolsNotSwept are left out, each with its reason.
var toolsNotSwept = map[string]string{
	"browser_request":     "opens the app's browser, reads nothing",
	"get_confluence_page": "reads the page from Confluence over the network; no source that can be ticked is asked",
	"session_work":        "reads git and the pull request of a session's folder; no source that can be ticked is asked",
	"session_file":        "reads a file of a session's folder; no source that can be ticked is asked",
}

// quietCall is a call of a tool that returns no raw text; its answer holds
// holds, which is in the row it reads.
type quietCall struct{ args, holds string }

// quietTools are the calls of the sweep, by tool.
func quietTools(e *proofEnv) map[string][]quietCall {
	one := func(args, holds string) []quietCall { return []quietCall{{args, holds}} }
	row := func(format, name string) []quietCall { return one(fmt.Sprintf(format, e.ids[name]), processed) }
	seeded := one(`{}`, processed)
	today, day := utc(time.Now()), utc(time.Now().AddDate(0, 0, -3))
	return map[string][]quietCall{
		"list_calendar_events":      one(fmt.Sprintf(`{"from":%q,"to":%q}`, day, today), processed),
		"list_upcoming_events":      seeded,
		"list_meeting_recaps":       seeded, // the title of the event
		"list_meeting_notes":        one(`{"event_id":"evt"}`, processed),
		"list_day_plans":            one(`{}`, `"plan_date"`),
		"get_day_plan":              seeded,
		"list_reminders":            seeded,
		"get_writing_style":         seeded,
		"list_automations":          seeded,
		"list_inbox_folders":        seeded,
		"inbox_presses":             seeded,
		"list_slack_channels":       seeded,
		"list_jira_sprints":         seeded,
		"list_jira_releases":        seeded,
		"list_jira_issues":          seeded,
		"list_jira_projects":        one(`{}`, "PROJ"),
		"get_jira_issue":            one(`{"key":"PROJ-1"}`, processed),
		"get_jira_status_history":   one(`{"keys":["PROJ-1"]}`, processed),
		"get_jira_time_in_status":   one(`{"issue_keys":["PROJ-1"]}`, processed),
		"list_linear_teams":         seeded,
		"list_linear_cycles":        one(`{"team":"ACME"}`, processed),
		"list_linear_issues":        seeded,
		"get_linear_issue":          one(`{"key":"ACME-1"}`, processed),
		"get_linear_status_history": one(`{"keys":["ACME-1"]}`, processed),
		"workbench_skills":          row(`{"workbench_id":%d}`, "workbench"),
		"workbench_info":            one(`{}`, "Budget"),
		"list_workbenches":          one(`{}`, "Budget"),
		"workbench_board":           seeded,
		"list_comments":             seeded,
		"list_asks":                 seeded,
		"get_ask":                   append(row(`{"ask_id":%d}`, "question"), row(`{"ask_id":%d}`, "spec")...),
		"get_spec_review":           row(`{"ask_id":%d}`, "spec"),
		"get_review":                row(`{"round_id":%d}`, "round"),
		"list_sessions":             one(`{"include_stopped":true}`, processed),
		"read_channel":              one(`{"channel":"bench"}`, processed),
		"read_goal_channel":         one(`{"channel":"bench"}`, processed),
		"session_replies":           one(fmt.Sprintf(`{"session_id":%d}`, e.ids["session"]), "no reply text can be read"),
		"get_chat_history":          seeded,
		"list_chat_artifacts":       one(`{}`, `"note"`),
		"get_chat_artifact":         {{`{"key":"note"}`, processed}, {`{"key":"plan"}`, "stays on this Mac"}},
		"get_today_briefing":        seeded,
		"list_digests":              seeded,
		"get_digest":                one(`{"id":1}`, processed),
		"list_ideas":                seeded,
		"list_targets":              seeded,
		"get_target":                row(`{"id":%d}`, "target"),
		"get_track_counts":          seeded,
		"list_people":               seeded,
		"get_person":                one(`{"query":"bob"}`, processed),
		"find_experts":              one(`{"topic":"budget"}`, "messages matching"),
		"get_agent_report":          one(`{"days":7}`, "model-x"),
		"list_agent_sessions":       one(`{"days":7}`, processed),
		"get_agent_session":         one(`{"session":"`+processed+`"}`, "model-x"),
		"get_llm_usage":             one(`{"period":"7d"}`, processed),
		// Watchtower's own prompts: the answer is built in, no row is read.
		"list_prompts":           one(`{}`, "Channel digest"),
		"get_prompt":             one(`{"prompt_id":"digest.channel"}`, "You are analyzing"),
		"list_skills":            seeded,
		"get_skill":              one(`{"agent":"claude","name":"`+processed+`"}`, "Budget."),
		"get_agent_instructions": seeded,
		"list_coach_proposals":   seeded,
		"memory_map":             one(`{}`, `"entity"`),
		"memory_open":            one(`{"ref":"`+processed+`-team"}`, "Owns the"),
		"memory_recall":          one(`{"query":"`+processed+`"}`, processed+" plan"),
	}
}
