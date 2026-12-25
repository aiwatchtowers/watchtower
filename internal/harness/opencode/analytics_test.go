package opencode

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/harness/opencode/opencodetest"
)

// analyticsRig is a workbench with one OpenCode row, both databases and a
// fake CLI whose answers the test changes between scans.
type analyticsRig struct {
	t      *testing.T
	d      *db.DB
	al     *agentlogdb.DB
	wb     int64
	row    int64
	folder string
	now    time.Time
	bin    string
	calls  func()         // runs as an import looks for the CLI
	live   map[int64]bool // rows whose program runs
	budget time.Duration
}

// idleAt is after everything the captures hold.
var idleAt = time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)

func newAnalyticsRig(t *testing.T, script opencodetest.Script) *analyticsRig {
	t.Helper()
	dir := t.TempDir()
	d, err := db.Open(filepath.Join(dir, "acme.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	al, err := agentlogdb.Open(filepath.Join(dir, "agentlog.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = al.Close() })
	_, err = agentlogdb.MoveFromMain(t.Context(), d, al, filepath.Join(dir, "agentlog.db.move.lock"))
	require.NoError(t, err)
	folder := realPath(t.TempDir())
	wb, err := d.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	g := &analyticsRig{t: t, d: d, al: al, wb: wb, folder: folder, now: idleAt.Add(time.Minute), live: map[int64]bool{}}
	g.row = g.addRow(feedConv)
	g.state(g.row, "waiting", idleAt)
	g.answers(script)
	return g
}

func (g *analyticsRig) addRow(conv string) int64 {
	g.t.Helper()
	res, err := g.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id) VALUES (?, 'opencode', 'T', ?, ?)`,
		g.wb, g.folder, conv)
	require.NoError(g.t, err)
	id, err := res.LastInsertId()
	require.NoError(g.t, err)
	_, err = g.d.Exec(`UPDATE terminal_session_agent_sessions SET first_seen_at = '2027-01-01T09:00:00Z' WHERE terminal_session_id = ?`, id)
	require.NoError(g.t, err)
	return id
}

func (g *analyticsRig) state(row int64, state string, at time.Time) {
	g.t.Helper()
	_, err := g.d.Exec(`UPDATE terminal_sessions SET agent_state = NULLIF(?, ''), agent_state_at = ? WHERE id = ?`,
		state, at.UTC().Format(analyticsTime), row)
	require.NoError(g.t, err)
}

// answers replaces the CLI. $FOLDER in an answer is the workbench folder.
func (g *analyticsRig) answers(script opencodetest.Script) {
	g.t.Helper()
	out := opencodetest.Script{}
	for argv, step := range script {
		step.Stdout = strings.ReplaceAll(step.Stdout, "$FOLDER", g.folder)
		out[argv] = step
	}
	g.bin = opencodetest.FakeBinary(g.t, out)
}

func (g *analyticsRig) env() harness.Env {
	return harness.Env{Overrides: map[harness.ID]harness.Override{ID: {Binary: func() (string, error) {
		if g.calls != nil {
			g.calls()
		}
		if g.bin == "" {
			return "", errors.New("not installed")
		}
		return g.bin, nil
	}}}}
}

func (g *analyticsRig) scanCtx(ctx context.Context) *agentlog.Result {
	g.t.Helper()
	res, err := agentlog.Scan(ctx, g.d, g.al, g.wb, agentlog.Options{ClaudeDir: g.t.TempDir(), CodexHome: g.t.TempDir(),
		Env: g.env(), Budget: g.budget, Now: func() time.Time { return g.now },
		LiveRows: func(context.Context) (map[int64]bool, error) { return g.live, nil }})
	require.NoError(g.t, err)
	return res
}

func (g *analyticsRig) scan() *agentlog.Result { return g.scanCtx(g.t.Context()) }

// exports is how often the current CLI was asked for a conversation.
func (g *analyticsRig) exports(id string) int {
	g.t.Helper()
	n := 0
	for _, c := range opencodetest.Calls(g.t, g.bin) {
		if c == argvOf(id) {
			n++
		}
	}
	return n
}

func (g *analyticsRig) cursor(id string) agentlogdb.AgentLogCursor {
	g.t.Helper()
	all, err := g.al.AgentLogCursors(string(ID), g.folder)
	require.NoError(g.t, err)
	return all[id]
}

func (g *analyticsRig) strings(query string) []string {
	g.t.Helper()
	rows, err := g.al.Query(query)
	require.NoError(g.t, err)
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		require.NoError(g.t, rows.Scan(&s))
		out = append(out, s)
	}
	require.NoError(g.t, rows.Err())
	return out
}

func (g *analyticsRig) keys() []string {
	return g.strings(`SELECT key FROM agent_log_events ORDER BY key`)
}

// dump is every table an import could write, with its rows; ids of rows left
// out.
func (g *analyticsRig) dump() string {
	g.t.Helper()
	var b strings.Builder
	for _, table := range g.strings(`SELECT name FROM sqlite_master WHERE type = 'table' AND name LIKE 'agent_log_%' AND name <> 'agent_log_meta' ORDER BY name`) {
		g.dumpTable(&b, table)
	}
	return b.String()
}

func (g *analyticsRig) dumpTable(b *strings.Builder, table string) {
	g.t.Helper()
	rows, err := g.al.Query(`SELECT * FROM ` + table + ` ORDER BY 1, 2`)
	require.NoError(g.t, err)
	defer rows.Close()
	cols, err := rows.Columns()
	require.NoError(g.t, err)
	fmt.Fprintf(b, "%s\n", table)
	for rows.Next() {
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		require.NoError(g.t, rows.Scan(ptrs...))
		for i, c := range cols {
			if v := vals[i]; c != "id" && v.Valid && v.String != "" && v.String != "0" {
				fmt.Fprintf(b, "  %s=%s", c, strings.ReplaceAll(v.String, g.folder, "$FOLDER"))
			}
		}
		b.WriteString("\n")
	}
	require.NoError(g.t, rows.Err())
}

func argvOf(id string) string { return "session export " + id + " --standalone" }

func captured(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "l0", name))
	require.NoError(t, err)
	return strings.ReplaceAll(string(raw), "$TMP/proj", "$FOLDER")
}

func capturedScript(t *testing.T) opencodetest.Script {
	return opencodetest.Script{exportCall: {Stdout: captured(t, "L0-5-export-full.json")},
		childCall: {Stdout: captured(t, "L0-5-export-child.json")}}
}

const msAt = 1797275000000 // before idleAt

func docOf(id, parent string, messages ...string) string {
	return fmt.Sprintf(`{"info":{"id":%q,"parentID":%q,"agent":"general","location":{"directory":"$FOLDER"},"time":{"updated":%d}},"messages":[%s]}`,
		id, parent, msAt+900, strings.Join(messages, ","))
}

func script(docs ...string) opencodetest.Script {
	out := opencodetest.Script{}
	for _, d := range docs {
		var doc struct {
			Info struct{ ID string }
		}
		if err := json.Unmarshal([]byte(d), &doc); err != nil {
			panic(err)
		}
		out[argvOf(doc.Info.ID)] = opencodetest.Step{Stdout: d}
	}
	return out
}

func userMsg(id string, ms int) string {
	return fmt.Sprintf(`{"id":%q,"type":"user","time":{"created":%d},"text":"go","files":[],"agents":[]}`, id, msAt+ms)
}

func idleMsg(id string, ms int, outcome string) string {
	return fmt.Sprintf(`{"id":%q,"type":"idle","time":{"created":%d},"outcome":%q}`, id, msAt+ms, outcome)
}

func answerMsg(id string, ms int, content ...string) string {
	return fmt.Sprintf(`{"id":%q,"type":"assistant","time":{"created":%d,"streamed":%d,"completed":%d},"model":{"id":"m1","providerID":"acme"},
		"cost":0.25,"tokens":{"input":10,"output":20,"reasoning":5,"cache":{"read":30,"write":40}},"content":[%s]}`,
		id, msAt+ms, msAt+ms+1, msAt+ms+2, strings.Join(content, ","))
}

// workingMsg is an answer still being written.
func workingMsg(id string, ms int, content ...string) string {
	return fmt.Sprintf(`{"id":%q,"type":"assistant","time":{"created":%d},"model":{"id":"m1","providerID":"acme"},"content":[%s]}`,
		id, msAt+ms, strings.Join(content, ","))
}

func toolItem(id, name, status string, ms int, input, metadata string) string {
	return fmt.Sprintf(`{"type":"tool","id":%q,"name":%q,"state":{"status":%q,"input":%s,"content":[{"type":"text","text":"out"}],"metadata":%s},
		"time":{"created":%d,"ran":%d,"completed":%d}}`, id, name, status, input, metadata, msAt+ms, msAt+ms, msAt+ms+1)
}

func spawnItem(id, child string, ms int) string {
	return toolItem(id, subagentTool, "completed", ms, `{"agent":"general"}`, fmt.Sprintf(`{"sessionID":%q,"status":"running"}`, child))
}

func resultMsg(id, child string, ms int) string {
	return fmt.Sprintf(`{"id":%q,"type":"synthetic","time":{"created":%d},"text":"<background-result kind=\"subagent\">x</background-result>",
		"metadata":{"source":"subagent","childID":%q,"agent":"General","state":"completed"}}`, id, msAt+ms, child)
}

func ownerKey(conv, id string) string { return "owner_turn:opencode:" + conv + "/" + id }
func callKey(conv, id string) string  { return "api_call:opencode:" + conv + "/" + id }

var updateAnalytics = flag.Bool("update", false, "rewrite testdata/analytics.golden")

// The rows of the captured conversation and its sub-agent.
func TestOpenCodeAnalyticsGolden(t *testing.T) {
	g := newAnalyticsRig(t, capturedScript(t))
	res := g.scan()
	assert.Empty(t, res.FirstFailure)
	assert.False(t, res.Incomplete)
	assert.Empty(t, res.UnknownRecords)
	assert.Equal(t, 1, res.Sessions)
	file := filepath.Join("testdata", "analytics.golden")
	if *updateAnalytics {
		require.NoError(t, os.WriteFile(file, []byte(g.dump()), 0o600))
	}
	want, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, string(want), g.dump())
}

func TestOpenCodeAnalyticsImportIdempotent(t *testing.T) {
	g := newAnalyticsRig(t, capturedScript(t))
	require.Positive(t, g.scan().EventsWritten)
	want := g.dump()

	assert.Zero(t, g.scan().EventsWritten)
	assert.Equal(t, 1, g.exports(feedConv), "an idle that was read is not read again")
	assert.Equal(t, want, g.dump())

	// The next idle with nothing new, then a lost cursor: the same rows.
	g.state(g.row, "waiting", idleAt.Add(time.Minute))
	assert.Zero(t, g.scan().EventsWritten)
	assert.Equal(t, 2, g.exports(feedConv))
	_, err := g.al.Exec(`DELETE FROM agent_log_cursors`)
	require.NoError(t, err)
	g.state(g.row, "waiting", idleAt)
	assert.Positive(t, g.scan().EventsWritten)
	assert.Equal(t, want, g.dump())
}

// The cursor's idle_at is the state the choice was made on: an idle that comes
// while the export runs is newer, and is read by the next scan.
func TestOpenCodeAnalyticsCursorAfterIdle(t *testing.T) {
	g := newAnalyticsRig(t, script(docOf(feedConv, "", userMsg("msg_1", 0), answerMsg("msg_2", 10), idleMsg("msg_3", 20, "succeeded"))))
	landed := idleAt.Add(time.Second) // before the import's own time
	g.calls = func() { g.state(g.row, "waiting", landed) }
	g.scan()
	assert.Equal(t, agentlogdb.AgentLogCursor{Agent: "opencode", SessionID: feedConv, Folder: g.folder, LastMessageID: "msg_3",
		ImportedAt: agentlogdb.CursorStamp(g.now), IdleAt: agentlogdb.CursorStamp(idleAt), Revision: 1}, g.cursor(feedConv))

	g.calls = nil
	g.answers(script(docOf(feedConv, "", userMsg("msg_1", 0), answerMsg("msg_2", 10), idleMsg("msg_3", 20, "succeeded"),
		userMsg("msg_4", 30), answerMsg("msg_5", 40), idleMsg("msg_6", 50, "succeeded"))))
	assert.Equal(t, 2, g.scan().EventsWritten, "only what comes after the cursor")
	assert.Contains(t, g.keys(), callKey(feedConv, "msg_5"))
	assert.Equal(t, agentlogdb.CursorStamp(landed), g.cursor(feedConv).IdleAt)
	g.scan()
	assert.Equal(t, 1, g.exports(feedConv))
}

func TestOpenCodeAnalyticsSessionsToImport(t *testing.T) {
	first, since, idle, next := idleAt.Add(-4*time.Hour), idleAt.Add(-3*time.Hour), idleAt, idleAt.Add(-time.Hour)
	current := db.AgentConversation{RowID: 1, SessionID: "ses_1", Current: true, State: "waiting", StateAt: idle, RunSince: since, FirstSeen: first}
	with := func(f func(*db.AgentConversation)) db.AgentConversation {
		c := current
		f(&c)
		return c
	}
	working := with(func(c *db.AgentConversation) { c.State = "working" })
	replaced := with(func(c *db.AgentConversation) { c.Current, c.State, c.ReplacedAt = false, "working", next })
	newer := db.AgentConversation{RowID: 1, SessionID: "ses_2", Current: true, State: "working", StateAt: idle, FirstSeen: next}
	for _, tc := range []struct {
		name string
		rows []db.AgentConversation
		read time.Time // the cursor's idle_at
		live bool
		want []time.Time
	}{
		{name: "idle, never read", rows: []db.AgentConversation{current}, live: true, want: []time.Time{idle}},
		{name: "idle, read at that idle", rows: []db.AgentConversation{current}, read: idle},
		{name: "idle again after the read", rows: []db.AgentConversation{current}, read: idle.Add(-time.Millisecond), want: []time.Time{idle}},
		{name: "working", rows: []db.AgentConversation{working}, live: true},
		{name: "asks for approval", rows: []db.AgentConversation{with(func(c *db.AgentConversation) { c.State = "approval" })}, live: true},
		{name: "ended while it worked", rows: []db.AgentConversation{working}, want: []time.Time{idle}},
		{name: "ended while it worked, read since", rows: []db.AgentConversation{working}, read: idle},
		{name: "relaunched after it died working", rows: []db.AgentConversation{with(func(c *db.AgentConversation) { c.State, c.StateAt = "", time.Time{} })}, live: true, want: []time.Time{since}},
		{name: "replaced while the row works on", rows: []db.AgentConversation{replaced, newer}, live: true, want: []time.Time{next.Add(time.Second)}},
		{name: "replaced, read since", rows: []db.AgentConversation{replaced, newer}, live: true, read: next.Add(time.Second)},
		{name: "idle in one row, working in another", rows: []db.AgentConversation{current, with(func(c *db.AgentConversation) { c.RowID, c.State = 2, "working" })}, live: true},
		{name: "no id an export takes", rows: []db.AgentConversation{with(func(c *db.AgentConversation) { c.SessionID = "--help" })}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cursors := map[string]agentlogdb.AgentLogCursor{}
			if !tc.read.IsZero() {
				cursors["ses_1"] = agentlogdb.AgentLogCursor{IdleAt: agentlogdb.CursorStamp(tc.read)}
			}
			var got []time.Time
			for _, c := range (module{}).SessionsToImport(tc.rows, cursors, idleAt, func(int64) bool { return tc.live }) {
				assert.Equal(t, "ses_1", c.SessionID)
				got = append(got, c.Stamp)
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

// A crash leaves the row working: once its program is gone it is read, and
// what it was in the middle of stays before the cursor.
func TestOpenCodeAnalyticsClosedMidTurn(t *testing.T) {
	g := newAnalyticsRig(t, script(docOf(feedConv, "", userMsg("msg_1", 0), answerMsg("msg_2", 10), workingMsg("msg_3", 20))))
	g.state(g.row, "working", idleAt)
	g.live[g.row] = true
	g.scan()
	assert.Zero(t, g.exports(feedConv), "it works now")
	delete(g.live, g.row)
	g.scan()
	assert.Equal(t, []string{callKey(feedConv, "msg_2"), ownerKey(feedConv, "msg_1")}, g.keys())
	assert.Equal(t, "msg_2", g.cursor(feedConv).LastMessageID)
	g.scan()
	assert.Equal(t, 1, g.exports(feedConv))
}

// An unfinished answer or a running tool holds the cursor; finished, they are
// read again and settle the same rows.
func TestOpenCodeAnalyticsCursorStopsBeforeUnfinished(t *testing.T) {
	running := toolItem("call_1", "shell", "running", 21, `{"command":"git status"}`, `{}`)
	g := newAnalyticsRig(t, script(docOf(feedConv, "", userMsg("msg_1", 0), answerMsg("msg_2", 20, running), answerMsg("msg_3", 30))))
	g.scan()
	assert.Equal(t, "msg_1", g.cursor(feedConv).LastMessageID)
	assert.Equal(t, []string{"pending"}, g.strings(`SELECT outcome FROM agent_log_events WHERE kind = 'tool'`))

	g.state(g.row, "waiting", idleAt.Add(time.Minute))
	done := toolItem("call_1", "shell", "completed", 21, `{"command":"git status"}`, `{"exit":2}`)
	g.answers(script(docOf(feedConv, "", userMsg("msg_1", 0), answerMsg("msg_2", 20, done), answerMsg("msg_3", 30), idleMsg("msg_4", 40, "succeeded"))))
	g.scan()
	assert.Equal(t, "msg_4", g.cursor(feedConv).LastMessageID)
	assert.Equal(t, []string{"Bash|git status|error|exit_code"},
		g.strings(`SELECT name || '|' || target || '|' || outcome || '|' || error_class FROM agent_log_events WHERE kind = 'tool'`))
	assert.Len(t, g.keys(), 4)
}

// The owner undid the message the cursor names: all is read again, and the
// rows of what was undone stay (AGENTLOG-03).
func TestOpenCodeAnalyticsUndoneCursorKeepsRows(t *testing.T) {
	g := newAnalyticsRig(t, script(docOf(feedConv, "", userMsg("msg_1", 0), answerMsg("msg_2", 10), userMsg("msg_3", 20), answerMsg("msg_4", 30))))
	g.scan()
	before := g.keys()
	require.Equal(t, "msg_4", g.cursor(feedConv).LastMessageID)
	g.state(g.row, "waiting", idleAt.Add(time.Minute))
	g.answers(script(docOf(feedConv, "", userMsg("msg_1", 0), answerMsg("msg_2", 10), userMsg("msg_5", 40))))
	g.scan()
	assert.ElementsMatch(t, append(before, ownerKey(feedConv, "msg_5")), g.keys())
	assert.Equal(t, "msg_5", g.cursor(feedConv).LastMessageID)
}

func TestOpenCodeAnalyticsReplacedConversationReadOnce(t *testing.T) {
	g := newAnalyticsRig(t, script(docOf("ses_0000", "", userMsg("msg_1", 0), answerMsg("msg_2", 10)), docOf("ses_0002", "", userMsg("msg_1", 50))))
	_, err := g.d.Exec(`UPDATE terminal_sessions SET agent_session_id = 'ses_0002' WHERE id = ?`, g.row)
	require.NoError(t, err)
	g.scan()
	g.scan()
	assert.Equal(t, 1, g.exports("ses_0000"))
	assert.Equal(t, 1, g.exports("ses_0002"))
	assert.Equal(t, []string{callKey("ses_0000", "msg_2"), ownerKey("ses_0000", "msg_1"), ownerKey("ses_0002", "msg_1")}, g.keys())
}

func TestOpenCodeAnalyticsOwnership(t *testing.T) {
	here := docOf(feedConv, "", userMsg("msg_1", 0), answerMsg("msg_2", 10, toolItem("call_1", "read", "completed", 11, `{"filePath":"$DIR/a/b.go"}`, `{}`)))
	in := func(dir string) opencodetest.Script {
		return script(strings.ReplaceAll(strings.ReplaceAll(here, "$FOLDER", dir), "$DIR", dir))
	}
	t.Run("another folder stores nothing and is not asked again", func(t *testing.T) {
		g := newAnalyticsRig(t, in("/somewhere/else"))
		res := g.scan()
		assert.Zero(t, res.FailedFiles, "a definite answer, no failure")
		assert.Empty(t, g.keys())
		assert.Empty(t, g.strings(`SELECT session_uuid FROM agent_log_sessions`))
		g.scan()
		assert.Equal(t, 1, g.exports(feedConv))
		g.state(g.row, "waiting", idleAt.Add(time.Minute))
		g.scan()
		assert.Equal(t, 2, g.exports(feedConv), "a newer idle asks once more")
	})
	t.Run("a nested workbench owns its own", func(t *testing.T) {
		g := newAnalyticsRig(t, nil)
		nested := filepath.Join(g.folder, "nested")
		require.NoError(t, os.Mkdir(nested, 0o700))
		_, err := g.d.CreateWorkbench("nested", nested)
		require.NoError(t, err)
		g.answers(in(nested))
		g.scan()
		assert.Empty(t, g.keys())
	})
	t.Run("the folder by a link", func(t *testing.T) {
		g := newAnalyticsRig(t, nil)
		link := filepath.Join(t.TempDir(), "link")
		require.NoError(t, os.Symlink(g.folder, link))
		g.answers(in(link))
		g.scan()
		assert.Len(t, g.keys(), 3)
		assert.Equal(t, []string{"a/b.go"}, g.strings(`SELECT target FROM agent_log_events WHERE kind = 'tool'`))
	})
	t.Run("a stored session stays when its folder is gone", func(t *testing.T) {
		g := newAnalyticsRig(t, in("$FOLDER"))
		g.scan()
		require.Len(t, g.keys(), 3)
		g.state(g.row, "waiting", idleAt.Add(time.Minute))
		g.answers(script(strings.Replace(docOf(feedConv, "", userMsg("msg_1", 0), userMsg("msg_9", 90)), "$FOLDER", "/gone", 1)))
		g.scan()
		assert.Contains(t, g.keys(), ownerKey(feedConv, "msg_9"))
	})
}

// Children run in the background: one still at work holds the parent's cursor
// before the call that started it, and is read when it is done.
func TestOpenCodeAnalyticsRunningChildIsReadLater(t *testing.T) {
	parent := []string{userMsg("msg_1", 0), answerMsg("msg_2", 10, spawnItem("call_1", "ses_0001", 11)), idleMsg("msg_3", 20, "succeeded")}
	child := []string{userMsg("msg_1", 12), answerMsg("msg_2", 13, spawnItem("call_1", "ses_0002", 14))}
	g := newAnalyticsRig(t, script(docOf(feedConv, "", parent...), docOf("ses_0001", feedConv, child...),
		docOf("ses_0002", "ses_0001", userMsg("msg_1", 15), workingMsg("msg_2", 16))))
	g.live[g.row] = true
	g.scan()
	assert.Equal(t, "msg_1", g.cursor(feedConv).LastMessageID)
	assert.Empty(t, g.cursor(feedConv).IdleAt, "still to be read, without a new idle")
	assert.Equal(t, "msg_1", g.cursor("ses_0001").LastMessageID)
	assert.Equal(t, []string{"ses_0001|1|-", "ses_0002|2|-"},
		g.strings(`SELECT agent_id || '|' || depth || '|' || COALESCE(finished, '-') FROM agent_log_subagents ORDER BY agent_id`))

	child = append(child, resultMsg("msg_3", "ses_0002", 30), answerMsg("msg_4", 31), idleMsg("msg_5", 40, "succeeded"))
	parent = append(parent, resultMsg("msg_4", "ses_0001", 41), answerMsg("msg_5", 42), idleMsg("msg_6", 50, "succeeded"))
	g.answers(script(docOf(feedConv, "", parent...), docOf("ses_0001", feedConv, child...),
		docOf("ses_0002", "ses_0001", userMsg("msg_1", 15), answerMsg("msg_2", 16), idleMsg("msg_3", 25, "succeeded"))))
	g.state(g.row, "waiting", idleAt.Add(30*time.Second)) // the parent's turn after the result
	g.scan()
	assert.Equal(t, "msg_6", g.cursor(feedConv).LastMessageID)
	assert.Equal(t, []string{"ses_0001|1|1", "ses_0002|2|1"},
		g.strings(`SELECT agent_id || '|' || depth || '|' || COALESCE(finished, '-') FROM agent_log_subagents ORDER BY agent_id`))
	assert.Equal(t, []string{feedConv}, g.strings(`SELECT DISTINCT session_uuid FROM agent_log_events`))
	assert.Equal(t, []string{"-ses_0001", "ses_0001-ses_0002"},
		g.strings(`SELECT agent_id || '-' || spawned_agent_id FROM agent_log_events WHERE kind = 'tool' ORDER BY 1`))
	assert.Equal(t, []string{"api_call ses_0001 1 2", "api_call ses_0002 1 1"},
		g.strings(`SELECT kind || ' ' || agent_id || ' ' || is_sidechain || ' ' || COUNT(*) FROM agent_log_events WHERE agent_id <> '' AND kind <> 'tool' GROUP BY kind, agent_id, is_sidechain ORDER BY 1`))
	g.scan()
	assert.Equal(t, 1, g.exports(feedConv))
	assert.Equal(t, 1, g.exports("ses_0002"))
}

// A child that never ends because its program is gone does not hold its parent.
func TestOpenCodeAnalyticsChildOfEndedSession(t *testing.T) {
	g := newAnalyticsRig(t, script(docOf(feedConv, "", userMsg("msg_1", 0), answerMsg("msg_2", 10, spawnItem("call_1", "ses_0001", 11))),
		docOf("ses_0001", feedConv, userMsg("msg_1", 12), workingMsg("msg_2", 13))))
	g.scan()
	assert.Equal(t, "msg_2", g.cursor(feedConv).LastMessageID)
	assert.Equal(t, []string{"-"}, g.strings(`SELECT COALESCE(finished, '-') FROM agent_log_subagents`))
	g.scan()
	assert.Equal(t, 1, g.exports(feedConv))
}

func TestOpenCodeAnalyticsChildAnswers(t *testing.T) {
	parent := docOf(feedConv, "", userMsg("msg_1", 0), answerMsg("msg_2", 10, spawnItem("call_1", "ses_0001", 11)), resultMsg("msg_3", "ses_0001", 30))
	t.Run("no such session", func(t *testing.T) {
		s := script(parent)
		s[childCall] = opencodetest.Step{Stderr: "Session not found", Exit: 1}
		g := newAnalyticsRig(t, s)
		assert.Zero(t, g.scan().FailedFiles)
		assert.Equal(t, "msg_3", g.cursor(feedConv).LastMessageID)
	})
	t.Run("another session's", func(t *testing.T) {
		g := newAnalyticsRig(t, script(parent, docOf("ses_0001", "ses_0009", userMsg("msg_1", 12), answerMsg("msg_2", 13))))
		g.scan()
		assert.Empty(t, g.strings(`SELECT key FROM agent_log_events WHERE agent_id <> ''`))
		assert.Equal(t, "msg_3", g.cursor(feedConv).LastMessageID)
		assert.Zero(t, g.cursor("ses_0001"), "its own scan would take it for read")
	})
	t.Run("a failed export holds the parent, not the other child", func(t *testing.T) {
		both := docOf(feedConv, "", answerMsg("msg_2", 10, spawnItem("call_1", "ses_0001", 11)), answerMsg("msg_3", 20, spawnItem("call_2", "ses_0002", 21)),
			resultMsg("msg_4", "ses_0001", 30), resultMsg("msg_5", "ses_0002", 31))
		s := script(both, docOf("ses_0002", feedConv, answerMsg("msg_1", 22)))
		s[childCall] = opencodetest.Step{Exit: 1}
		g := newAnalyticsRig(t, s)
		res := g.scan()
		assert.Equal(t, 1, res.FailedFiles)
		assert.Contains(t, res.FirstFailure.Error(), "ses_0001")
		assert.Contains(t, g.keys(), callKey("ses_0002", "msg_1"))
		assert.Empty(t, g.cursor(feedConv).LastMessageID)
		assert.Empty(t, g.cursor(feedConv).IdleAt)
		assert.Equal(t, agentlogdb.CursorStamp(g.now), g.cursor("ses_0001").ImportedAt)

		g.answers(script(both, docOf("ses_0002", feedConv, answerMsg("msg_1", 22)), docOf("ses_0001", feedConv, answerMsg("msg_1", 12))))
		g.scan()
		assert.Zero(t, g.exports("ses_0002"), "it was read to its end")
		assert.Contains(t, g.keys(), callKey("ses_0001", "msg_1"))
		assert.Equal(t, "msg_5", g.cursor(feedConv).LastMessageID)
	})
}

func TestOpenCodeAnalyticsNoSuchSession(t *testing.T) {
	g := newAnalyticsRig(t, opencodetest.Script{exportCall: {Stderr: "Session not found", Exit: 1}})
	assert.Zero(t, g.scan().FailedFiles)
	g.scan()
	assert.Equal(t, 1, g.exports(feedConv))
	assert.Equal(t, agentlogdb.CursorStamp(idleAt), g.cursor(feedConv).IdleAt)
	g.state(g.row, "waiting", idleAt.Add(time.Minute))
	g.scan()
	assert.Equal(t, 2, g.exports(feedConv))
}

// A passing failure leaves the conversation to be read, and the next one is
// read in the same scan.
func TestOpenCodeAnalyticsFailedExportStaysCandidate(t *testing.T) {
	good := docOf("ses_0002", "", userMsg("msg_1", 0))
	for name, step := range map[string]opencodetest.Step{
		"exit code":    {Stderr: "secret text", Exit: 3},
		"bad JSON":     {Stdout: `{"info":{"id":"ses_0000"},"messages":[`},
		"other format": {Stdout: docOf(feedConv, "", `{"id":"msg_1","kind":"renamed"}`)},
		"other id":     {Stdout: docOf("ses_0003", "", userMsg("msg_1", 0))},
	} {
		t.Run(name, func(t *testing.T) {
			s := script(good)
			s[exportCall] = step
			g := newAnalyticsRig(t, s)
			g.state(g.addRow("ses_0002"), "waiting", idleAt)
			res := g.scan()
			assert.Equal(t, 1, res.FailedFiles)
			assert.Contains(t, res.FirstFailure.Error(), "opencode session ses_0000")
			assert.NotContains(t, res.FirstFailure.Error(), "secret")
			assert.Equal(t, []string{ownerKey("ses_0002", "msg_1")}, g.keys())
			assert.Empty(t, g.cursor(feedConv).IdleAt)
			g.answers(script(docOf(feedConv, "", userMsg("msg_1", 0)), good))
			assert.Zero(t, g.scan().FailedFiles)
			assert.Contains(t, g.keys(), ownerKey(feedConv, "msg_1"))
		})
	}
	t.Run("no CLI", func(t *testing.T) {
		g := newAnalyticsRig(t, nil)
		g.bin = ""
		assert.Equal(t, 1, g.scan().FailedFiles)
		g.answers(script(docOf(feedConv, "", userMsg("msg_1", 0))))
		g.scan()
		assert.Len(t, g.keys(), 1)
	})
}

func (g *analyticsRig) request(ctx context.Context) agentlog.ImportRequest {
	return agentlog.ImportRequest{ImportCandidate: agentlog.ImportCandidate{SessionID: feedConv, RowID: g.row, Stamp: idleAt},
		Env: g.env(), Main: g.d, Folder: g.folder, Owns: func(string) bool { return true }, Ended: func() bool { return ctx.Err() != nil },
		Stop: func() bool { return false }, Now: func() time.Time { return g.now }}
}

// The reader's own limit ends an export that hangs, with its process group.
func TestOpenCodeAnalyticsExportTimesOut(t *testing.T) {
	g := newAnalyticsRig(t, opencodetest.Script{exportCall: {Hang: true}})
	r := newReader()
	r.login = func() []string { return nil }
	started := make(chan context.CancelCauseFunc, 1)
	r.bound = func(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
		assert.Equal(t, exportTimeout, d)
		ctx, expire := context.WithCancelCause(ctx)
		started <- expire
		return ctx, func() { expire(nil) }
	}
	type answer struct {
		res *agentlog.ImportResult
		err error
	}
	got := make(chan answer, 1)
	go func() {
		res, err := importWith(t.Context(), r, g.request(t.Context()))
		got <- answer{res, err}
	}()
	hang := opencodetest.WaitHang(t, g.bin)
	(<-started)(context.DeadlineExceeded)
	a := <-got
	hang.WaitGone()
	assert.Error(t, a.err)
	assert.Nil(t, a.res)
}

// A stopped scan is no failure of the conversation it was reading.
func TestOpenCodeAnalyticsScanStopped(t *testing.T) {
	g := newAnalyticsRig(t, opencodetest.Script{exportCall: {Hang: true}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	got := make(chan *agentlog.Result, 1)
	go func() { got <- g.scanCtx(ctx) }()
	hang := opencodetest.WaitHang(t, g.bin)
	cancel()
	res := <-got
	hang.WaitGone()
	assert.True(t, res.Incomplete)
	assert.Zero(t, res.FailedFiles)
	assert.Zero(t, g.cursor(feedConv))
}

// With the budget spent one export still runs per scan, and the one that
// always fails goes after the others.
func TestOpenCodeAnalyticsBudgetAndStarvation(t *testing.T) {
	s := script(docOf("ses_0002", "", userMsg("msg_1", 0)), docOf("ses_0003", "", userMsg("msg_1", 0)))
	s[exportCall] = opencodetest.Step{Exit: 1}
	g := newAnalyticsRig(t, s)
	g.state(g.addRow("ses_0002"), "waiting", idleAt)
	g.state(g.addRow("ses_0003"), "waiting", idleAt)
	g.budget = time.Second
	g.calls = func() { g.now = g.now.Add(time.Minute) } // every export takes longer than the budget
	for i, want := range []string{feedConv, "ses_0002", "ses_0003", feedConv} {
		before := g.exports(want)
		res := g.scan()
		assert.Equal(t, before+1, g.exports(want), "scan %d", i)
		assert.Equal(t, i < 3, res.Incomplete, "scan %d: more to read", i)
	}
	assert.Len(t, opencodetest.Calls(t, g.bin), 4)
}

// The budget also holds between children: what was not reached is read next.
func TestOpenCodeAnalyticsBudgetBetweenChildren(t *testing.T) {
	parent := docOf(feedConv, "", answerMsg("msg_1", 10, spawnItem("call_1", "ses_0001", 11), spawnItem("call_2", "ses_0002", 12)),
		resultMsg("msg_2", "ses_0001", 30), resultMsg("msg_3", "ses_0002", 31))
	g := newAnalyticsRig(t, script(parent, docOf("ses_0001", feedConv, answerMsg("msg_1", 13)), docOf("ses_0002", feedConv, answerMsg("msg_1", 14))))
	g.budget = time.Second
	g.calls = func() { g.now = g.now.Add(time.Minute) }
	assert.True(t, g.scan().Incomplete)
	assert.Zero(t, g.exports("ses_0002"))
	assert.Empty(t, g.cursor(feedConv).IdleAt)
	assert.False(t, g.scan().Incomplete)
	assert.Equal(t, 1, g.exports("ses_0001"))
	assert.Equal(t, "msg_3", g.cursor(feedConv).LastMessageID)
}

// Two scans of one idle: the one that comes second writes nothing.
func TestOpenCodeAnalyticsLostRaceWritesNothing(t *testing.T) {
	g := newAnalyticsRig(t, script(docOf(feedConv, "", userMsg("msg_1", 0))))
	g.calls = func() {
		_, err := g.al.ApplyPulledBatch(agentlogdb.AgentLogBatch{}, agentlogdb.AgentLogCursor{},
			agentlogdb.AgentLogCursor{Agent: "opencode", SessionID: feedConv, Folder: g.folder, LastMessageID: "msg_7", IdleAt: agentlogdb.CursorStamp(idleAt)})
		assert.NoError(t, err)
	}
	res := g.scan()
	assert.Zero(t, res.EventsWritten)
	assert.Zero(t, res.FailedFiles)
	assert.Empty(t, g.keys())
	assert.Equal(t, "msg_7", g.cursor(feedConv).LastMessageID)
}

// OpenCode's own cost is a known price, a 0 too; reasoning is added to the
// output it is counted beside.
func TestOpenCodeAnalyticsCostAndTokens(t *testing.T) {
	free := strings.Replace(answerMsg("msg_2", 20), `"cost":0.25`, `"cost":0`, 1)
	unpriced := strings.Replace(answerMsg("msg_3", 30), `"cost":0.25,`, ``, 1)
	g := newAnalyticsRig(t, script(docOf(feedConv, "", answerMsg("msg_1", 10), free, unpriced)))
	g.scan()
	read := func() []string {
		return g.strings(`SELECT cost_usd || ' ' || cost_estimated FROM agent_log_events WHERE kind = 'api_call' ORDER BY key`)
	}
	want := []string{"0.25 0", "0.0 0", "0.0 1"}
	assert.Equal(t, want, read())
	assert.Equal(t, []string{"acme/m1 10 25 5 30 40"}, g.strings(`SELECT DISTINCT name || ' ' || input_tokens || ' ' || output_tokens || ' ' ||
		thinking_tokens || ' ' || cache_read_tokens || ' ' || cache_write_5m_tokens FROM agent_log_events`))
	_, err := g.al.RepriceAgentLogEvents(agentlog.PriceVersion+1, func(_, _, _ string, _, _, _, _, _ int64) (float64, bool) { return 99, false })
	require.NoError(t, err)
	assert.Equal(t, want, read())
}

func TestOpenCodeAnalyticsTurnTriggers(t *testing.T) {
	said := func(id, text, typed string) string {
		return fmt.Sprintf(`{"id":%q,"type":"user","time":{"created":%d},"text":%q%s}`, id, msAt, text, typed)
	}
	byHand := `,"files":[]`
	g := newAnalyticsRig(t, script(docOf(feedConv, "", said("msg_1", "do it", byHand), said("msg_2", "Watchtower workbench #1", byHand),
		said("msg_3", "keep going", ""), resultMsg("msg_4", "ses_0001", 5), idleMsg("msg_5", 9, "interrupted"))))
	g.scan()
	assert.Equal(t, []string{"owner", "hook", "hook", "notification", "interrupt"},
		g.strings(`SELECT "trigger" FROM agent_log_events WHERE kind = 'owner_turn' ORDER BY key`))
}

// AGENTLOG-09 with AGENTLOG-01: nothing of what was said, run, read or shown
// is stored, in any column of any table.
func TestAGENTLOG09_OpenCodeStoresNoContent(t *testing.T) {
	const s = "SENTINEL"
	text := func(doc string) string {
		for _, field := range []string{"text", "description", "title", "message", "command", "pattern", "url", "prompt", "patchText"} {
			doc = strings.ReplaceAll(doc, `"`+field+`":"?`, `"`+field+`":"`+s+` `+field)
		}
		return doc
	}
	tools := strings.Join([]string{
		`{"type":"text","text":"?"}`, `{"type":"reasoning","text":"?"}`,
		toolItem("call_1", "shell", "completed", 11, `{"command":"git commit -m '`+s+`'","description":"?"}`, `{"exit":1,"output":"`+s+`"}`),
		toolItem("call_2", "read", "completed", 12, `{"filePath":"/`+s+`/a"}`, `{"title":"?"}`),
		toolItem("call_3", "grep", "error", 13, `{"pattern":"?","path":"`+s+`"}`, `{}`),
		toolItem("call_4", s+" tool", "completed", 14, `{"url":"?"}`, `{}`),
		toolItem("call_5", subagentTool, "completed", 15, `{"agent":"`+s+` one","description":"?","prompt":"?"}`, `{"sessionID":"ses_0001"}`),
		toolItem(s+" id", "read", "completed", 16, `{}`, `{}`),
		`{"type":"tool","id":"call_6","name":"apply_patch","state":{"status":"failed","input":{"patchText":"?"},"error":{"type":"x","message":"?"}},"time":{"created":1797275000000}}`,
	}, ",")
	failed := strings.Replace(idleMsg("msg_4", 40, s), `"outcome"`, `"error":{"message":"?"},"outcome"`, 1)
	doc := strings.Replace(docOf(feedConv, "", strings.Replace(userMsg("msg_1", 0), `"go"`, `"?"`, 1),
		strings.Replace(answerMsg("msg_2", 10, tools), `"id":"m1"`, `"id":"`+s+` model"`, 1),
		strings.Replace(resultMsg("msg_3", "ses_0001", 30), ">x<", ">"+s+"<", 1), failed), `"agent":"general"`, `"title":"?","agent":"general"`, 1)
	child := strings.Replace(docOf("ses_0001", feedConv, answerMsg("msg_1", 20, `{"type":"text","text":"?"}`)), `"agent":"general"`, `"agent":"`+s+` two"`, 1)
	odd := strings.Replace(userMsg("msg_9", 50), `"user"`, `"`+s+` type"`, 1)
	doc = strings.TrimSuffix(doc, "]}") + "," + odd + "]}"
	g := newAnalyticsRig(t, script(text(doc), text(child)))
	res := g.scan()
	require.Empty(t, res.FirstFailure)
	require.GreaterOrEqual(t, len(g.keys()), 9)
	assert.NotContains(t, g.dump(), s)
	assert.NotContains(t, fmt.Sprint(res.UnknownRecords), s)
	assert.Contains(t, g.strings(`SELECT target FROM agent_log_events WHERE kind = 'tool'`), "<outside>")
}
