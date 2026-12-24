package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/watchmangoal"
)

// localTurnMarks: an answer of the model on this Mac may hold text of every
// source, so a chat leaves it out while anything is ticked.
var localTurnMarks = []string{"slack/localturn", "email/localturn", "meetings/localturn"}

// readByServer are the markers askServer's calls return.
var readByServer = []string{"slack/message", "email/ideaquote", "meetings/transcript"}

// proofChat adds a chat whose last turn the model on this Mac answered with
// raw text of every source.
func proofChat(t *testing.T, e *proofEnv, contextType, contextID string) int64 {
	t.Helper()
	conv := e.add(t, "chat", `INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at) VALUES ('', NULLIF(?, ''), NULLIF(?, ''), 1, 1)`,
		contextType, contextID)
	e.localTurns(t, conv)
	return conv
}

// localTurns fills chat conv: a turn a cloud model answered, then one the
// model on this Mac answered.
func (e *proofEnv) localTurns(t *testing.T, conv int64) {
	t.Helper()
	e.exec(t, `INSERT INTO chat_messages (id, conversation_id, parent_id, role, text, status, created_at, turn_id, provider)
		VALUES (90, ?, NULL, 'user', 'what about the plan', 'complete', 1, 'a', NULL), (91, ?, 90, 'assistant', 'the plan is fine', 'complete', 2, 'a', 'claude'),
		(92, ?, 91, 'user', 'what about the budget', 'complete', 3, 'b', NULL), (93, ?, 92, 'assistant', ?, 'complete', 4, 'b', 'ollama')`,
		conv, conv, conv, conv, "budget "+mark("slack", "localturn")+" "+mark("email", "localturn")+" "+mark("meetings", "localturn"))
	e.exec(t, `UPDATE chat_conversations SET active_leaf_message_id = 93, actual_provider = 'ollama' WHERE id = ?`, conv)
	t.Cleanup(func() { chat.LeaveOutLocalTurns(conv, false) })
}

// sessionTurn is one message to a warm chat session. The engine sends LocalText
// to a model on this Mac only.
func sessionTurn(t *testing.T, e *proofEnv) {
	t.Helper()
	policytest.Set(t, nil)
	t.Setenv("ANTHROPIC_API_KEY", "test-key")
	startSession(t, e, proofChat(t, e, "", ""), chat.Command{TurnID: "c", Text: "and now",
		LocalText: "and now " + mark("slack", "attached") + mark("email", "attached") + mark("meetings", "attached")})
	askServers(t, e)
}

// startSession sends c to a new session of chat id.
func startSession(t *testing.T, e *proofEnv, id int64, c chat.Command) {
	t.Helper()
	resetAISessionFlags(t)
	conv, err := e.d.GetChatConversation(id)
	require.NoError(t, err)
	cmd := &cobra.Command{}
	cmd.SetErr(io.Discard)
	cmd.Flags().String("model", "", "")
	turnFile, err := newTurnFile()
	require.NoError(t, err)
	defer func() { _ = os.Remove(turnFile) }()
	b, err := routedSessionBackend(cmd, e.cfg, e.d, e.cfg.DBPath(), conv, turnFile, nil, 0, sessionMCPArgs("main", conv, turnFile, 0), func() {})
	require.NoError(t, err)
	defer func() { _ = b.Close() }()
	_, err = b.Start(t.Context())
	require.NoError(t, err)
	require.NoError(t, b.Turn(t.Context(), c, func(chat.Event) {}))
}

// embeddedChat is a message in the chat of a meeting or an idea: a process of
// its own, whose prompt the app builds (LocalOnlyPromptProofTests).
func embeddedChat(contextType, row string) func(*testing.T, *proofEnv) {
	return func(t *testing.T, e *proofEnv) {
		t.Helper()
		clearAgentMarkers(t)
		conv := proofChat(t, e, contextType, e.id(row))
		e.query(t, "--persist", "--conversation", fmt.Sprint(conv), "--tools", "chat", "--surface", "main", "--context-type", contextType, "--context-id", e.id(row))
		askServers(t, e)
	}
}

func (e *proofEnv) query(t *testing.T, args ...string) {
	t.Helper()
	question := "and now"
	runQuery(t, query(t, question, &question, ""), append([]string{"ai", "query", "--config", flagConfig, "--events", "v2",
		"--prompt-stdin", "--turn", "t1"}, args...)...)
}

// seedThread adds a Slack thread: only a thread's document has a title that
// quotes a message.
func seedThread(t *testing.T, e *proofEnv) {
	t.Helper()
	at := time.Now().Add(-time.Hour).Unix()
	root := sql.NullString{String: fmt.Sprintf("%d.000500", at), Valid: true}
	for i, text := range []string{"budget " + mark("slack", "headline"), "agreed", "thanks"} {
		require.NoError(t, e.d.UpsertMessage(db.Message{ChannelID: "C1", UserID: "U002", TS: fmt.Sprintf("%d.000500", at+int64(i)),
			Text: text, ThreadTS: root, ReplyCount: 2}))
	}
}

// goalChat is a message in the chat of a goal, whose prompt this program builds.
func goalChat(t *testing.T, e *proofEnv) {
	t.Helper()
	clearAgentMarkers(t)
	id, err := e.d.CreateTarget(db.Target{Text: "Agree the budget", Level: "day", PeriodStart: "2026-01-02", PeriodEnd: "2026-01-02",
		Status: "todo", Priority: "medium", Ownership: "mine", SourceType: "manual"})
	require.NoError(t, err)
	var conv int64
	require.NoError(t, e.d.WithTx(func(tx *sql.Tx) (err error) {
		conv, err = watchmangoal.ConversationFor(tx, id)
		return err
	}))
	e.localTurns(t, conv)
	e.query(t, "--persist", "--compose", "watchman_goal", "--conversation", fmt.Sprint(conv))
}

// mcpServerOf finds the Watchtower server a started agent was given: the JSON
// of Claude's --mcp-config or the mcp_servers of Codex's override or config.toml.
func mcpServerOf(t *testing.T, s cloudStart) (args []string, ok bool) {
	t.Helper()
	if i := strings.Index(s.all, `{"mcpServers"`); i >= 0 {
		var got struct {
			Servers map[string]struct {
				Args []string `json:"args"`
			} `json:"mcpServers"`
		}
		require.NoError(t, json.NewDecoder(strings.NewReader(s.all[i:])).Decode(&got))
		server, found := got.Servers["watchtower"]
		return server.Args, found
	}
	m := codexServerArgs.FindStringSubmatch(s.all)
	if m == nil {
		return nil, false
	}
	require.NoError(t, json.Unmarshal([]byte(m[1]), &args), m[1])
	return args, true
}

var codexServerArgs = regexp.MustCompile(`(?s)mcp_servers(?:=\{|\.watchtower\]).*?args ?= ?(\["mcp"[^\]]*\])`)

// askServers starts the server each cloud agent was given, exactly as given,
// and hands the agent what it answers: the agent reads the same.
func askServers(t *testing.T, e *proofEnv) {
	t.Helper()
	served := 0
	for _, s := range e.cloud.starts(t) {
		args, ok := mcpServerOf(t, s)
		if !ok {
			continue
		}
		served++
		require.Equal(t, "mcp", args[0])
		uses := []toolUse{{"list_messages", `{"channel":"backend"}`}, {"get_idea", rowArgs("idea gmail")(e)}, {"get_transcript", rowArgs("transcript")(e)}}
		e.cloud.record(t, strings.Join(mcpResults(t, uses, args[1:]...), "\n"))
	}
	require.NotZero(t, served, "no cloud agent was given the Watchtower tools")
}

// jiraAnalyzer is the client that jira boards analyze, fields discover and
// fields map build.
func jiraAnalyzer(t *testing.T, e *proofEnv) {
	t.Helper()
	_, _, err := newAIClient(e.cfg, e.cfg.DBPath()).QuerySync(t.Context(), "", "describe the board", "")
	require.NoError(t, err)
	askServers(t, e)
}

// asDefaultConfig runs a path with the config file at the default place, where
// the app and its daemon keep it: every process started reads the same file.
func asDefaultConfig(run func(*testing.T, *proofEnv)) func(*testing.T, *proofEnv) {
	return func(t *testing.T, e *proofEnv) {
		t.Helper()
		t.Setenv("WATCHTOWER_CONFIG_PATH", flagConfig)
		run(t, e)
	}
}

var chatPaths = []proofPath{
	{name: "chat session", noLocal: true, shows: slices.Concat(localTurnMarks, readByServer, []string{"slack/attached", "email/attached", "meetings/attached"}),
		run: asDefaultConfig(sessionTurn)},
	{name: "chat session of another config file", noLocal: true, shows: readByServer, run: sessionTurn},
	// Without --tools a message still gets the read-only Watchtower server.
	{name: "message without chat tools, of another config file", noLocal: true, shows: readByServer, run: func(t *testing.T, e *proofEnv) {
		clearAgentMarkers(t)
		runQuery(t, query(t, "and now", nil, ""), "ai", "query", "--config", flagConfig, "--events", "v2", "--prompt-stdin")
		askServers(t, e)
	}},
	{name: "meeting chat", noLocal: true, shows: readByServer, run: embeddedChat("meeting", "transcript")},
	{name: "idea chat", noLocal: true, shows: readByServer, run: embeddedChat("idea", "idea slack")},
	{name: "Inbox tuning chat", noLocal: true, shows: localTurnMarks, run: func(t *testing.T, e *proofEnv) {
		clearAgentMarkers(t)
		e.query(t, "--persist", "--compose", "inbox_tuning", "--conversation", fmt.Sprint(proofChat(t, e, "inbox_tuning", "1")))
	}},
	{name: "goal chat", noLocal: true, shows: localTurnMarks, run: goalChat},
	{name: "chat title", noLocal: true, tags: []string{"chat.title"}, shows: []string{"slack/firstanswer", "email/firstanswer", "meetings/firstanswer"},
		run: func(t *testing.T, e *proofEnv) {
			conv := e.add(t, "chat", `INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('', 1, 1)`)
			e.exec(t, `INSERT INTO chat_messages (id, conversation_id, parent_id, role, text, status, created_at, turn_id, provider)
				VALUES (90, ?, NULL, 'user', 'what about the budget', 'complete', 1, 'a', NULL), (91, ?, 90, 'assistant', ?, 'complete', 2, 'a', 'ollama')`, conv, conv,
				"budget "+mark("slack", "firstanswer")+" "+mark("email", "firstanswer")+" "+mark("meetings", "firstanswer"))
			e.exec(t, `UPDATE chat_conversations SET active_leaf_message_id = 91 WHERE id = ?`, conv)
			e.cli(t, "chat", "title", fmt.Sprint(conv))
		}},
	{name: "next step of a target", noLocal: true, tags: []string{"targets.next_step"}, shows: localTurnMarks, run: func(t *testing.T, e *proofEnv) {
		id := e.add(t, "target", `INSERT INTO targets (text, level, period_start, period_end, status, priority, ownership, source_type)
			VALUES ('Agree the budget', 'day', '2026-01-02', '2026-01-02', 'todo', 'high', 'mine', 'manual')`)
		proofChat(t, e, "target", fmt.Sprint(id))
		e.cli(t, "targets", "next-step", fmt.Sprint(id))
	}},
	{name: "ask", noLocal: true, tags: []string{"ask"}, shows: readByServer, run: func(t *testing.T, e *proofEnv) {
		code, out := e.cli(t, "ask", "what about the budget?")
		if len(e.ticked) > 0 {
			require.NotZero(t, code, "ask reads the whole database: it refuses while a source is ticked")
			require.Contains(t, out, "kept on this Mac")
			require.Empty(t, e.cloud.starts(t))
			return
		}
		askServers(t, e)
	}},
	{name: "Jira analyzers", noLocal: true, shows: readByServer, run: asDefaultConfig(jiraAnalyzer)},
	{name: "Jira analyzers of another config file", noLocal: true, shows: readByServer, run: jiraAnalyzer},
	{name: "session brief", noLocal: true, shows: []string{"slack/headline"}, run: func(t *testing.T, e *proofEnv) {
		id := proofWorkbench(t, e)
		seedThread(t, e)
		e.exec(t, `INSERT INTO project_sources (project_id, kind, ref) VALUES (?, 'slack_channel', 'C1')`, id)
		e.index(t)
		_, out := e.cli(t, "workbench", "brief", "--workbench", fmt.Sprint(id))
		require.NotEmpty(t, out)
		e.cloud.record(t, out) // the hook's output is the agent's first context
	}},
}

func TestLocalOnlyProof_ChatsClaude(t *testing.T) {
	for _, p := range chatPaths {
		t.Run(p.name, func(t *testing.T) { prove(t, p, "claude") })
	}
}

func TestLocalOnlyProof_ChatsCodex(t *testing.T) {
	for _, p := range chatPaths {
		t.Run(p.name, func(t *testing.T) { prove(t, p, "codex") })
	}
}

// --config names the built-in file while WATCHTOWER_CONFIG_PATH, which a child
// inherits, names another: the agent's server judges by the parent's file.
func TestLocalOnlyProof_TheParentsFileDecides(t *testing.T) {
	slack := []string{config.LocalOnlySlack}
	for name, tc := range map[string]struct{ parent, variable []string }{
		"Slack ticked in the parent's file":   {parent: slack},
		"Slack ticked in the variable's file": {variable: slack},
	} {
		for path, run := range map[string]func(*testing.T, *proofEnv){"chat session": sessionTurn, "Jira analyzers": jiraAnalyzer} {
			t.Run(path+", "+name, func(t *testing.T) {
				e := newProofEnv(t, proofRun{provider: "claude", ticked: tc.variable}, nil)
				t.Setenv(configPathEnv, flagConfig)
				flagConfig = builtinConfigPath() // writeActionsConfig gave the test a home of its own and restores the flag
				require.NoError(t, os.MkdirAll(filepath.Dir(flagConfig), 0o700))
				e.ticked = tc.parent
				e.tick(t, proofRun{provider: "claude", ticked: tc.parent})
				run(t, e)
				got := marksIn(joinStarts(e.cloud.starts(t)))
				if len(tc.parent) > 0 {
					assert.Empty(t, marksOf(got, slack...))
					assert.Contains(t, got, "meetings/transcript")
				} else {
					assert.Contains(t, got, "slack/message")
				}
			})
		}
	}
}

// A chat session whose model answers at the address of the server on this Mac
// and runs elsewhere: its reads are a cloud model's.
func TestLocalOnlyProof_CloudModelBehindTheLocalAddress(t *testing.T) {
	for _, ticked := range [][]string{nil, proofSources} {
		t.Run("ticked "+strings.Join(ticked, "+"), func(t *testing.T) {
			e := newProofEnv(t, proofRun{provider: "claude", ticked: ticked}, nil)
			cloudHTTPModel(t, e, []toolUse{{"get_transcript", rowArgs("transcript")(e)}})
			loop := runtimeBSessionClient(sessionWiring{cfg: e.cfg, database: e.d, conv: &db.ChatConversation{ID: 1}, model: "llama", turnFile: t.TempDir() + "/turn"})
			_, _, err := loop.QuerySync(context.Background(), "", "and now", "")
			require.NoError(t, err)
			got := marksIn(joinStarts(e.cloud.starts(t)))
			if len(ticked) == 0 {
				assert.Contains(t, got, "meetings/transcript")
			}
			assert.Empty(t, marksOf(got, ticked...))
		})
	}
}
