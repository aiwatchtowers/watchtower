package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/agentreport"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionfeed"
)

var updateAnalytics = flag.Bool("update", false, "rewrite testdata/analytics/import.golden.json")

// importFixture is a workbench with its two stores and an agy home.
type importFixture struct {
	t      *testing.T
	dir    string
	home   string
	d      *db.DB
	al     *agentlogdb.DB
	folder string
	wb     int64
}

func newImportFixture(t *testing.T) *importFixture {
	t.Helper()
	dir := t.TempDir()
	d, err := db.Open(filepath.Join(dir, "w.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	al, err := agentlogdb.Open(filepath.Join(dir, "agentlog.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = al.Close() })
	_, err = agentlogdb.MoveFromMain(context.Background(), d, al, filepath.Join(dir, "agentlog.db.move.lock"))
	require.NoError(t, err)
	folder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	wb, err := d.CreateWorkbench("app", folder)
	require.NoError(t, err)
	require.NoError(t, d.SetWorkbenchAgentAnalytics(wb, true))
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return &importFixture{t: t, dir: dir, home: home, d: d, al: al, folder: folder, wb: wb}
}

// imported is a fixture whose session parentID has the transcript text, read once.
func imported(t *testing.T, text string) (*importFixture, *agentlog.Result) {
	t.Helper()
	f := newImportFixture(t)
	f.session(f.wb, string(ID), parentID)
	f.write(parentID, text)
	return f, f.scan()
}

func (f *importFixture) session(wb int64, kind, sid string) {
	f.t.Helper()
	_, err := f.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, agent_transcript_path)
		VALUES (?, ?, 't', ?, ?, ?)`, wb, kind, f.folder, sid, f.logPath(sid))
	require.NoError(f.t, err)
}

func (f *importFixture) logPath(sid string) string {
	return filepath.Join(logsIn(filepath.Join(f.home, "brain"), sid), fullTranscript)
}

// write appends text to sid's transcript.
func (f *importFixture) write(sid, text string) {
	f.t.Helper()
	p := f.logPath(sid)
	require.NoError(f.t, os.MkdirAll(filepath.Dir(p), 0o700))
	fh, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	require.NoError(f.t, err)
	_, err = fh.WriteString(text)
	require.NoError(f.t, err)
	require.NoError(f.t, fh.Close())
}

func (f *importFixture) env() harness.Env {
	return harness.Env{Overrides: map[harness.ID]harness.Override{ID: {Home: func() string { return f.home }}}}
}

func (f *importFixture) options() agentlog.Options {
	return agentlog.Options{ClaudeDir: filepath.Join(f.dir, "claude"), CodexHome: filepath.Join(f.dir, "codex"), Env: f.env()}
}

func (f *importFixture) scan() *agentlog.Result {
	f.t.Helper()
	res, err := agentlog.Scan(context.Background(), f.d, f.al, f.wb, f.options())
	require.NoError(f.t, err)
	return res
}

// importRow is a stored event as the tests compare it.
type importRow struct {
	Key, Kind, Name, Target, Trigger, Outcome, ErrorClass string
	In, Out, CacheRead                                    int64
	Cost                                                  float64
	CostEstimated                                         bool
}

func (f *importFixture) rows() []importRow {
	f.t.Helper()
	rs, err := f.al.Query(`SELECT key, kind, name, target, trigger, outcome, error_class, input_tokens, output_tokens,
		cache_read_tokens, cost_usd, cost_estimated FROM agent_log_events ORDER BY src_offset, key`)
	require.NoError(f.t, err)
	defer func() { _ = rs.Close() }()
	var out []importRow
	for rs.Next() {
		var r importRow
		require.NoError(f.t, rs.Scan(&r.Key, &r.Kind, &r.Name, &r.Target, &r.Trigger, &r.Outcome, &r.ErrorClass, &r.In, &r.Out,
			&r.CacheRead, &r.Cost, &r.CostEstimated))
		out = append(out, r)
	}
	require.NoError(f.t, rs.Err())
	return out
}

// says is the tools' outcomes and the turns' triggers of sid, in the order of its transcript.
func (f *importFixture) says(sid string) (tools, turns []string) {
	f.t.Helper()
	for _, r := range f.rows() {
		if !strings.Contains(r.Key, sid) {
			continue
		}
		switch r.Kind {
		case "tool":
			said := strings.TrimSpace(r.Name + " " + r.Target)
			said += ": " + r.Outcome
			if r.ErrorClass != "" {
				said += ", " + r.ErrorClass
			}
			tools = append(tools, said)
		case "owner_turn":
			turns = append(turns, r.Trigger)
		}
	}
	return tools, turns
}

// offset is the stored read offset of sid's transcript, -1 without a file row.
func (f *importFixture) offset(sid string) int64 {
	f.t.Helper()
	file, err := f.al.GetAgentLogFile(f.logPath(sid))
	require.NoError(f.t, err)
	if file == nil {
		return -1
	}
	return file.ReadOffset
}

func (f *importFixture) count(query string) int {
	f.t.Helper()
	var n int
	require.NoError(f.t, f.al.QueryRow(query).Scan(&n))
	return n
}

func (f *importFixture) overview() *agentreport.Overview {
	f.t.Helper()
	ov, err := agentreport.BuildOverview(f.d, f.al, f.wb, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), agentreport.English, "")
	require.NoError(f.t, err)
	return ov
}

func capture(t *testing.T, name string) string {
	t.Helper()
	return string(readFile(t, "testdata/l0/tui-1.6.4/transcript_"+name+".golden.jsonl"))
}

func analyticsLog(t *testing.T) string {
	t.Helper()
	return string(readFile(t, "testdata/conformance/analytics/events.jsonl"))
}

var stepIndexRe = regexp.MustCompile(`("step_index": ?)\d+`)

// numbered gives the steps of text the numbers agy gives them: 0, 1, 2 and so on.
func numbered(text string) string {
	n := -1
	return stepIndexRe.ReplaceAllStringFunc(text, func(field string) string {
		n++
		return stepIndexRe.FindStringSubmatch(field)[1] + strconv.Itoa(n)
	})
}

// parsed reads text from offset start on, in slices of maxRows rows.
func parsed(t *testing.T, text string, start, maxRows int) (events []agentlogdb.AgentLogEvent, results []agentlogdb.AgentToolResult, end int) {
	t.Helper()
	for range len(text) + 1 {
		pr, err := module{}.ParseSessionLog(strings.NewReader(text[start:]), int64(start), agentlog.ParseOptions{SessionUUID: parentID, MaxRows: maxRows})
		require.NoError(t, err)
		events, results, start = append(events, pr.Events...), append(results, pr.ToolResults...), start+int(pr.Consumed)
		if !pr.More {
			return events, results, start
		}
	}
	t.Fatal("the slices do not reach the end")
	return nil, nil, 0
}

// exited is a command's result with that exit code.
func exited(code string) string { return stepLine(stepResult, "x", `,"exit_code":`+code) }

// failedWith is a result with status ERROR.
func failedWith(text string) string {
	return strings.Replace(stepLine(stepResult, "x", `,"error":`+quoted(text)), `"DONE"`, `"ERROR"`, 1)
}

// checkpointLine is a compaction whose summary is text.
func checkpointLine(text string) string {
	return stepLine("CHECKPOINT", text, `,"input_tokens":30,"cache_read_tokens":12,"output_tokens":6`)
}

func madeKid(id string) string {
	at := "2026-12-27T10:00:01Z"
	return resultLine("Created At: " + at + "\nCompleted At: " + at + "\nCreated the following subagent:\n{\n  \"conversationId\":  \"" + id + "\"\n}\n")
}

func TestAgyAnalyticsGolden(t *testing.T) {
	text := analyticsLog(t)
	f, res := imported(t, text)
	require.NoError(t, res.FirstFailure)
	assert.Equal(t, 1, res.Sessions)
	assert.Equal(t, 1, res.FilesScanned)
	assert.Equal(t, map[string]int{"X_CONFORMANCE_UNKNOWN": 1}, res.UnknownRecords)

	var s struct {
		Agent, Model, StartedAt, EndedAt string
		Project, Terminal                bool
	}
	require.NoError(t, f.al.QueryRow(`SELECT agent, model, started_at, ended_at, project_id = ?, terminal_session_id IS NOT NULL
		FROM agent_log_sessions WHERE session_uuid = ?`, f.wb, parentID).
		Scan(&s.Agent, &s.Model, &s.StartedAt, &s.EndedAt, &s.Project, &s.Terminal))
	file, err := f.al.GetAgentLogFile(f.logPath(parentID))
	require.NoError(t, err)
	require.NotNil(t, file)
	assert.Equal(t, int64(len(text)), file.ReadOffset)
	assert.Equal(t, string(ID), file.Agent)
	assert.Equal(t, analyticsParserVersion, file.ParserVersion)

	got, err := json.MarshalIndent(struct {
		Session any
		Rows    []importRow
	}{s, f.rows()}, "", "  ")
	require.NoError(t, err)
	got = append(got, '\n')
	path := filepath.Join("testdata", "analytics", "import.golden.json")
	if *updateAnalytics {
		require.NoError(t, os.WriteFile(path, got, 0o600))
	}
	assert.Equal(t, string(readFile(t, path)), string(got), "go test ./internal/harness/agy -run TestAgyAnalyticsGolden -update")

	again := f.scan()
	assert.Equal(t, 1, again.FilesSkipped)
	assert.Zero(t, again.EventsWritten)
}

// What the captured transcripts say of a call's end. A call whose end is not
// told stays pending.
func TestAgyAnalyticsOutcomes(t *testing.T) {
	const run = "Bash"
	f := newImportFixture(t)
	n := 0
	twoCommands := answerWith("run_command", "run_command")
	for name, c := range map[string]struct {
		text         string
		tools, turns []string
	}{
		"captured: run, then an interrupted answer": {capture(t, "tool_run"), []string{"Bash echo: ok"}, []string{"owner", "owner", "owner", "interrupt"}},
		"captured: declined":                        {capture(t, "declined_tool"), []string{"Bash touch: denied, user-rejected"}, []string{"owner"}},
		"captured: denied by a hook":                {capture(t, "denied_by_hook"), []string{"Bash echo: denied, permission-rule"}, []string{"owner", "owner", "owner"}},
		"captured: interrupted call":                {capture(t, "interrupted_tool"), []string{"Bash sleep: interrupted"}, []string{"owner", "interrupt"}},
		"captured: two, one declined":               {capture(t, "parallel_declined"), []string{"Bash cat: interrupted", "Bash cat: denied, user-rejected"}, []string{"owner"}},
		"captured: a subagent":                      {capture(t, "subagent_parent"), []string{"Agent research: ok"}, []string{"owner", "notification"}},
		"exit code":                                 {twoCommands + exited("2") + exited("0"), []string{run + ": error, exit_code", run + ": ok"}, nil},
		"exit code of another type":                 {twoCommands + exited(`"2"`) + exited("0"), []string{run + ": pending", run + ": ok"}, nil},
		"another error":                             {answerWith("run_command") + failedWith("example"), []string{run + ": error, other"}, nil},
		"a status we do not know":                   {answerWith("run_command") + endedAs("PAUSED"), []string{run + ": pending"}, nil},
		"both canceled is one interrupt":            {twoCommands + endedAs("CANCELED") + endedAs("CANCELED"), []string{run + ": interrupted", run + ": interrupted"}, []string{"interrupt"}},
		"no result":                                 {answerWith("run_command") + answerWith(), []string{run + ": pending"}, nil},
		"more results than calls":                   {answerWith("run_command") + exited("0") + exited("1"), []string{run + ": ok"}, nil},
		"a broken line may have been a result":      {twoCommands + "not json\n" + exited("1"), []string{run + ": pending", run + ": pending"}, nil},
		"a broken answer has the next results":      {answerWith("run_command") + "not json\n" + exited("1"), []string{run + ": pending"}, nil},
		"captured: compacted":                       {capture(t, "compacted"), []string{"Bash echo: ok"}, []string{"owner", "owner", "owner", "owner"}},
		"a compaction in between":                   {twoCommands + exited("1") + checkpointLine("x") + exited("0"), []string{run + ": error, exit_code", run + ": ok"}, nil},
		"a subagent that came late": {answerWith("A", "run_command", "read_file") + exited("1") + endedAs("DONE") + madeKid(kidID),
			[]string{"Agent: ok", run + ": error, exit_code", "Read: ok"}, nil},
		"two subagents, both late": {answerWith("A", "B", "run_command") + exited("1") + madeKid(kidID) + madeKid(rootID),
			[]string{"Agent: ok", "Agent: ok", run + ": error, exit_code"}, nil},
	} {
		n++
		sid := fmt.Sprintf("00000000-0000-0000-0000-%012d", n)
		f.session(f.wb, string(ID), sid)
		f.write(sid, numbered(c.text))
		require.NoError(t, f.scan().FirstFailure, name)
		t.Run(name, func(t *testing.T) {
			tools, turns := f.says(sid)
			assert.Equal(t, c.tools, tools)
			assert.Equal(t, c.turns, turns)
		})
	}
}

// A line that may have been a result leaves the plain results after it to no
// call; after any other line they go on.
func TestAgyAnalyticsLostLineBeforeResults(t *testing.T) {
	f := newImportFixture(t)
	n := 0
	tools := func(text string) []string {
		n++
		sid := fmt.Sprintf("00000000-0000-0000-0000-%012d", n)
		f.session(f.wb, string(ID), sid)
		f.write(sid, numbered(text))
		require.NoError(t, f.scan().FirstFailure)
		got, _ := f.says(sid)
		return got
	}
	for name, c := range lostLines {
		want := []string{"Bash: error, exit_code", "Read: ok"}
		if c.lost {
			want = []string{"Bash: pending", "Read: pending"}
		}
		assert.Equal(t, want, tools(answerWith("run_command", "read_file")+c.line+exited("1")+exited("0")), name)

		// A subagent's start is told by its result: only its one call can have it.
		assert.Equal(t, "Agent: ok", tools(answerWith("run_command", "A") + c.line + madeKid(kidID))[1], name)
		want = []string{"Agent: ok", "Agent: pending"}
		if c.lost {
			want[0] = "Agent: pending"
		}
		assert.Equal(t, want, tools(answerWith("A", "B")+c.line+madeKid(kidID)), name)
	}
}

// A compaction is the model's call that wrote the summary, and a compaction of
// the context that call was given.
func TestAgyAnalyticsCompaction(t *testing.T) {
	f, res := imported(t, capture(t, "compacted"))
	require.NoError(t, res.FirstFailure)
	assert.Empty(t, res.UnknownRecords)
	assert.Equal(t, 5, f.count(`SELECT COUNT(*) FROM agent_log_events WHERE kind = 'api_call'`))
	assert.Equal(t, 12184+2429+2145+3129+12887, f.count(`SELECT SUM(input_tokens) FROM agent_log_events`))
	assert.Equal(t, 24+62+38+670+21, f.count(`SELECT SUM(output_tokens) FROM agent_log_events`))
	assert.Equal(t, 1, f.count(`SELECT COUNT(*) FROM agent_log_events WHERE kind = 'compaction'
		AND pre_tokens = 3129 + 10465 AND post_tokens IS NULL AND trigger = ''`))
	assert.Equal(t, 1, f.count(`SELECT COUNT(*) FROM agent_log_sessions WHERE model = 'gemini-helium-high'`))

	signals := f.overview().Signals // the coach's "compactions per session"
	assert.Equal(t, 1, signals.CompactionSessions)
	assert.Equal(t, 1, signals.Compactions)

	for name, c := range map[string]struct {
		line        string
		compactions int
		unknown     map[string]int
	}{
		"no tokens": {stepLine("CHECKPOINT", "x", ""), 1, map[string]int{}},
		"canceled":  {strings.Replace(checkpointLine("x"), `"DONE"`, `"CANCELED"`, 1), 0, map[string]int{"<agy-status>": 1}},
	} {
		pr, err := module{}.ParseSessionLog(strings.NewReader(c.line), 0, agentlog.ParseOptions{SessionUUID: parentID})
		require.NoError(t, err, name)
		require.Len(t, pr.Events, 1+c.compactions, name)
		assert.Equal(t, "api_call", pr.Events[0].Kind, name)
		assert.Nil(t, pr.Events[len(pr.Events)-1].PreTokens, name)
		assert.Equal(t, c.unknown, pr.Unknown, name)
	}
}

// stored is every column of sid's rows, with the session's and the file's name
// taken out and without the rows' own numbers.
func (f *importFixture) stored(sid string) []string {
	f.t.Helper()
	var out []string
	for _, query := range []string{
		`SELECT * FROM agent_log_events WHERE session_uuid = ? ORDER BY src_offset, key`,
		`SELECT * FROM agent_log_sessions WHERE session_uuid = ?`,
	} {
		rs, err := f.al.Query(query, sid)
		require.NoError(f.t, err)
		names, err := rs.Columns()
		require.NoError(f.t, err)
		for rs.Next() {
			values, into := make([]any, len(names)), make([]any, len(names))
			for i := range values {
				into[i] = &values[i]
			}
			require.NoError(f.t, rs.Scan(into...))
			var row strings.Builder
			for i, name := range names {
				if name != "id" && name != "terminal_session_id" && name != "updated_at" {
					fmt.Fprintf(&row, "%s=%v ", name, values[i])
				}
			}
			out = append(out, strings.ReplaceAll(row.String(), sid, "<sid>"))
		}
		require.NoError(f.t, rs.Err())
		require.NoError(f.t, rs.Close())
	}
	return out
}

// However many reads a transcript is taken in, and wherever the first of them
// ends, the ledger holds what one read of it gives.
func TestAgyAnalyticsEveryCutGivesTheSameRows(t *testing.T) {
	odd := endedAs("PAUSED") // its outcome is not known
	unread := `{"step_index":1,"type":"GENERIC","status":"DONE","content":[{"text":"x"}]}` + "\n"
	texts := map[string]string{
		"conformance":                         analyticsLog(t),
		"chat":                                string(readFile(t, "testdata/feed/chat.jsonl")),
		"made: canceled, declined":            answerWith("run_command", "run_command") + endedAs("CANCELED") + failedWith(ownerDeclined),
		"made: canceled, ok, canceled":        answerWith("run_command", "run_command", "run_command") + endedAs("CANCELED") + exited("0") + endedAs("CANCELED") + userLine("x"),
		"made: canceled answer":               strings.Replace(answerWith("run_command", "run_command"), `"DONE"`, `"CANCELED"`, 1) + failedWith(ownerDeclined),
		"made: canceled subagent, new answer": answerWith("A") + endedAs("CANCELED") + answerWith(),
		"made: late subagent, not known, ok":  answerWith("A", "run_command", "run_command") + odd + exited("0") + madeKid(kidID),
		"made: late subagent, ok, not known":  answerWith("A", "run_command", "run_command") + exited("2") + odd + madeKid(kidID),
		"made: late subagent, unread, ok":     answerWith("A", "run_command", "run_command") + unread + exited("0") + madeKid(kidID),
		"made: late subagent, ok, unread":     answerWith("A", "run_command", "run_command") + exited("0") + unread + madeKid(kidID),
		"made: two late subagents":            answerWith("A", "B", "run_command", "run_command") + exited("0") + odd + madeKid(kidID) + madeKid(rootID),
		"made: lost line":                     answerWith("A", "run_command") + exited("1") + "not json\n" + madeKid(kidID) + exited("0") + answerWith("run_command") + exited("0"),
		"made: compacted between":             answerWith("run_command", "run_command") + exited("0") + checkpointLine("x") + exited("1"),
	}
	files, err := filepath.Glob("testdata/l0/tui-1.6.4/transcript_*.golden.jsonl")
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(files), 9, "the captures")
	for _, file := range files {
		texts["captured: "+strings.TrimSuffix(filepath.Base(file), ".golden.jsonl")] = string(readFile(t, file))
	}

	type reading struct {
		text, sid string
		parts     []string // one for each read
	}
	var all []reading
	whole := map[string]string{} // text -> its session read at once
	f := newImportFixture(t)
	add := func(name string, parts ...string) string {
		sid := fmt.Sprintf("00000000-0000-0000-0000-%012d", 1000+len(all))
		f.session(f.wb, string(ID), sid)
		all = append(all, reading{name, sid, parts})
		return sid
	}
	reads := 0
	for name, text := range texts {
		text = numbered(text)
		lines := strings.SplitAfter(strings.TrimSuffix(text, "\n"), "\n")
		lines[len(lines)-1] += "\n"
		reads = max(reads, len(lines))
		whole[name] = add(name, text)
		add(name, lines...)
		for n := 1; n < len(lines); n++ {
			add(name, strings.Join(lines[:n], ""), strings.Join(lines[n:], ""))
		}
	}
	for n := range reads {
		for _, r := range all {
			if n < len(r.parts) {
				f.write(r.sid, r.parts[n])
			}
		}
		require.NoError(t, f.scan().FirstFailure)
	}
	for _, r := range all {
		want := f.stored(whole[r.text])
		require.NotEmpty(t, want, r.text)
		assert.Equal(t, want, f.stored(r.sid), "%s, first read of %d lines, %d reads", r.text, strings.Count(r.parts[0], "\n"), len(r.parts))
	}
}

// AGENTLOG-01, agy: nothing the owner, the model or a command said is in any
// table of the ledger.
func TestAgentlog01_AgyStoresNoText(t *testing.T) {
	const secret = "zqprivatezq"
	f, res := imported(t, numbered(userLine(secret)+
		stepLine(stepModel, secret, `,"thinking":"`+secret+`","model":"example-model","tool_calls":[{"name":"run_command","args":{"CommandLine":"git commit -m '`+secret+`'","toolSummary":"`+secret+`"}},{"name":"read_file","args":{"Path":"/`+secret+`/x"}},{"name":"invoke_subagent","args":{"Role":"`+secret+`","Prompt":"`+secret+`"}},{"name":"call_mcp_tool","args":{"ServerName":"s","ToolName":"t","Arguments":{"a":"`+secret+`"}}}]`)+
		resultLine(secret)+failedWith(secret)+madeKid(kidID)+failedWith(hookDenied+" "+secret)+
		checkpointLine(secret)+messageLine(kidID, secret)+messageLine("system", secret)+
		stepLine("NEW_STEP", secret, "")+secret+"\n"))
	require.NoError(t, res.FirstFailure)
	kinds := f.count(`SELECT COUNT(DISTINCT kind) FROM agent_log_events`)
	require.Equal(t, 4, kinds, "turn, call, tool and compaction are stored")
	assert.NotContains(t, fmt.Sprintf("%v", res.UnknownRecords), secret)

	rs, err := f.al.Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
	require.NoError(t, err)
	var tables []string
	for rs.Next() {
		var name string
		require.NoError(t, rs.Scan(&name))
		tables = append(tables, name)
	}
	require.NoError(t, rs.Err())
	require.NoError(t, rs.Close())
	require.Contains(t, tables, "agent_log_events")
	for _, table := range tables {
		rs, err := f.al.Query(`SELECT * FROM "` + table + `"`)
		require.NoError(t, err)
		names, err := rs.Columns()
		require.NoError(t, err)
		for rs.Next() {
			values, into := make([]string, len(names)), make([]any, len(names))
			for i := range values {
				into[i] = &textOf{&values[i]}
			}
			require.NoError(t, rs.Scan(into...))
			assert.NotContains(t, strings.Join(values, " "), secret, table)
		}
		require.NoError(t, rs.Err())
		require.NoError(t, rs.Close())
	}
}

// textOf scans any column as text.
type textOf struct{ s *string }

func (v textOf) Scan(src any) error {
	if b, ok := src.([]byte); ok {
		src = string(b)
	}
	*v.s = fmt.Sprint(src)
	return nil
}

func TestAgyAnalyticsTurns(t *testing.T) {
	for name, c := range map[string]struct{ line, want string }{
		"owner":              {userLine("hello"), "owner"},
		"brief":              {userLine(sessionfeed.BriefPrefix + "1 x"), "hook"},
		"delivered line":     {userLine("[Message from #2 \"x\"] hello"), "notification"},
		"beside the draft":   {userLine("draft [Message from #2 \"x\"] hello"), "notification"},
		"an answer to it":    {messageLine(kidID, "pear"), "notification"},
		"agy's own":          {messageLine("system", "x"), ""},
		"no text":            {userLine(" "), ""},
		"unreadable message": {stepLine(stepSystem, "x", ""), ""},
	} {
		events, _, end := parsed(t, c.line, 0, 0)
		assert.Equal(t, len(c.line), end, name)
		got := ""
		if len(events) > 0 {
			got = events[0].Trigger
		}
		assert.Equal(t, c.want, got, name)
	}
}

// The ledger holds names and targets, never what was said (AGENTLOG-01).
func TestAgyAnalyticsStoredNames(t *testing.T) {
	for name, c := range map[string]struct{ call, name, target string }{
		"command":       {`{"name":"run_command","args":{"CommandLine":"git commit -m 'private words'"}}`, "Bash", "git commit"},
		"file":          {`{"name":"read_file","args":{"Path":"/w/a/b.go"}}`, "Read", "a/b.go"},
		"file outside":  {`{"name":"read_file","args":{"Path":"/private words"}}`, "Read", "<outside>"},
		"no whole path": {`{"name":"read_file","args":{"Path":"private words"}}`, "Read", ""},
		"subagent":      {`{"name":"invoke_subagent","args":{"TypeName":"private words","Role":"private"}}`, "Agent", ""},
		"mcp":           {`{"name":"call_mcp_tool","args":{"ServerName":"s","ToolName":"t","Arguments":{"a":"private"}}}`, "mcp__s__t", ""},
		"mcp, odd name": {`{"name":"call_mcp_tool","args":{"ServerName":"private words","ToolName":"t"}}`, "other", ""},
		"own tool":      {`{"name":"search_web","args":{"Query":"private"}}`, "search_web", ""},
		"odd name":      {`{"name":"private words"}`, "other", ""},
	} {
		pr, err := module{}.ParseSessionLog(strings.NewReader(stepLine(stepModel, "private", `,"tool_calls":[`+c.call+`]`)), 0,
			agentlog.ParseOptions{SessionUUID: parentID, Folder: "/w"})
		require.NoError(t, err, name)
		require.Len(t, pr.Events, 2, name)
		assert.Equal(t, [2]string{c.name, c.target}, [2]string{pr.Events[1].Name, pr.Events[1].Target}, name)
		assert.NotContains(t, fmt.Sprintf("%+v", pr.Events), "private", name)
	}
}

// Tokens are stored in the columns the report adds up; a model with no list
// price costs nothing and says so.
func TestAgyAnalyticsTokens(t *testing.T) {
	f, _ := imported(t, capture(t, "tool_run"))
	assert.Equal(t, 4, f.count(`SELECT COUNT(*) FROM agent_log_events WHERE kind = 'api_call' AND cost_usd = 0 AND cost_estimated = 1`))
	assert.Equal(t, 11488+2436+2276+2194, f.count(`SELECT SUM(input_tokens) FROM agent_log_events`))
	assert.Equal(t, 9278+9665+9892, f.count(`SELECT SUM(cache_read_tokens) FROM agent_log_events`))
	assert.Equal(t, 191+152+59+386, f.count(`SELECT SUM(output_tokens) FROM agent_log_events`))
	ov := f.overview()
	require.Len(t, ov.Sessions, 1)
	assert.Empty(t, ov.Sessions[0].TokensNote)

	// Numbers that cannot be right are none.
	for _, usage := range []string{`"input_tokens":"9"`, `"input_tokens":-9`} {
		pr, err := module{}.ParseSessionLog(strings.NewReader(stepLine(stepModel, "x", ","+usage+`,"output_tokens":4`)), 0, agentlog.ParseOptions{SessionUUID: parentID})
		require.NoError(t, err)
		require.Len(t, pr.Events, 1)
		assert.Zero(t, pr.Events[0].InputTokens+pr.Events[0].OutputTokens)
		assert.Equal(t, map[string]int{"<agy-usage>": 1}, pr.Unknown)
	}
}

// Only a transcript whose answers carry no tokens is reported so.
func TestAgyAnalyticsNoTokensSaysSo(t *testing.T) {
	f, res := imported(t, string(readFile(t, "testdata/feed/chat.jsonl")))
	require.NoError(t, res.FirstFailure)
	require.Positive(t, f.count(`SELECT COUNT(*) FROM agent_log_events WHERE kind = 'api_call'`))
	ov := f.overview()
	require.Len(t, ov.Sessions, 1)
	assert.Equal(t, "tokens not reported by Antigravity", ov.Sessions[0].TokensNote)
}

// A crash after some rows of a slice and before its commit leaves neither the
// rows nor the offset; the next scan, of a new process, reads on from the
// stored offset and every row is there once.
func TestAgyAnalyticsImportIdempotent(t *testing.T) {
	text := analyticsLog(t)
	lines := strings.SplitAfter(text, "\n")
	head := strings.Join(lines[:5], "")
	f, _ := imported(t, head)
	before := f.rows()
	require.NotEmpty(t, before)
	require.Equal(t, int64(len(head)), f.offset(parentID))

	f.write(parentID, text[len(head):])
	_, err := f.al.Exec(`CREATE TRIGGER test_fail BEFORE INSERT ON agent_log_events WHEN NEW.name = 'Agent'
		BEGIN SELECT RAISE(ABORT, 'synthetic failure'); END`)
	require.NoError(t, err)
	res := f.scan()
	require.Error(t, res.FirstFailure)
	assert.Equal(t, 1, res.FailedFiles)
	assert.NotContains(t, res.FirstFailure.Error(), f.home, "never the transcript's path")
	assert.Equal(t, before, f.rows(), "no row of the failed slice is stored")
	assert.Equal(t, int64(len(head)), f.offset(parentID))

	_, err = f.al.Exec(`DROP TRIGGER test_fail`)
	require.NoError(t, err)
	require.NoError(t, f.al.Close())
	f.al, err = agentlogdb.Open(filepath.Join(f.dir, "agentlog.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.al.Close() })
	late := numbered(text + userLine("late"))[len(text):]
	f.write(parentID, late[:20]) // agy is in the middle of a line
	require.NoError(t, f.scan().FirstFailure)
	assert.Equal(t, int64(len(text)), f.offset(parentID), "the half line waits")
	whole, _ := imported(t, text)
	assert.Equal(t, whole.rows(), f.rows())

	f.write(parentID, late[20:])
	f.scan()
	f.scan()
	assert.Equal(t, int64(len(text)+len(late)), f.offset(parentID))
	assert.Len(t, f.rows(), len(whole.rows())+1)
}

// The transcript is read while an answer's calls run: the offset stays before
// the answer, so the results that come later find their calls.
func TestAgyAnalyticsHostClosesBetweenCallAndResult(t *testing.T) {
	text := numbered(userLine("go") + answerWith("A", "run_command") + exited("1") + madeKid(kidID))
	start, turn, _ := strings.Cut(text, "\n")
	start += "\n"
	lines := strings.SplitAfter(turn, "\n")
	f, _ := imported(t, start)
	for i, tools := range [][]string{
		{"Agent: pending", "Bash: pending"},
		{"Agent: error, exit_code", "Bash: pending"}, // as the feed: the first call's until more is known
		{"Agent: ok", "Bash: error, exit_code"},
	} {
		f.write(parentID, lines[i])
		require.NoError(t, f.scan().FirstFailure)
		got, turns := f.says(parentID)
		assert.Equal(t, tools, got, "after line %d", i)
		assert.Equal(t, []string{"owner"}, turns)
		want := len(start)
		if i == 2 {
			want += len(turn)
		}
		assert.Equal(t, int64(want), f.offset(parentID), "after line %d", i)
	}
	assert.Equal(t, 1, f.count(`SELECT COUNT(*) FROM agent_log_events WHERE kind = 'api_call'`), "read three times, stored once")
}

// Slices of any size give what one read gives, also where a slice is full in
// the middle of an answer's results.
func TestAgyAnalyticsSliceCut(t *testing.T) {
	text := numbered(analyticsLog(t) + answerWith("A", "run_command", "run_command") + exited("1") + userLine("x") + exited("0") + madeKid(kidID) +
		answerWith("run_command") + answerWith("run_command") + exited("0") + answerWith("run_command"))
	events, results, end := parsed(t, text, 0, 0)
	assert.Equal(t, strings.LastIndex(text, "\n{")+1, end)
	for size := 1; size <= len(events)+len(results); size++ {
		e, r, at := parsed(t, text, 0, size)
		assert.Equal(t, events, e, size)
		assert.Equal(t, results, r, size)
		assert.Equal(t, end, at, size)
	}
}

// A transcript that was cut or written anew is read from its start.
func TestAgyAnalyticsShrunkTranscript(t *testing.T) {
	f, _ := imported(t, numbered(userLine("one")+capture(t, "tool_run")))
	text := numbered(userLine("one") + answerWith("run_command") + exited("0"))
	require.NoError(t, os.WriteFile(f.logPath(parentID), []byte(text), 0o600))
	require.NoError(t, f.scan().FirstFailure)
	assert.Equal(t, int64(len(text)), f.offset(parentID))
	assert.Equal(t, 1, f.count(`SELECT COUNT(*) FROM agent_log_events WHERE kind = 'owner_turn' AND src_offset = 0`), "the same line is the same row")
	assert.Equal(t, 1, f.count(fmt.Sprintf(`SELECT COUNT(*) FROM agent_log_events WHERE kind = 'tool' AND src_offset = %d AND outcome = 'ok'`, len(userLine("one")))))
}

// A transcript written anew without an earlier step, the others keeping their
// step_index, doubles nothing (AGENTLOG-03): a step kept is the same row, and
// the dropped step's rows stay.
func TestAgyAnalyticsRewrittenShorter(t *testing.T) {
	text := analyticsLog(t)
	for name, dropped := range map[string][]int{"a prompt": {1}, "an answer and its result": {5, 6}, "the first steps": {0, 1, 2, 3, 4}} {
		f, _ := imported(t, text)
		before := f.rows()
		var kept string
		for i, line := range strings.SplitAfter(text, "\n") {
			if !slices.Contains(dropped, i) {
				kept += line
			}
		}
		require.NoError(t, os.WriteFile(f.logPath(parentID), []byte(kept), 0o600))
		require.NoError(t, f.scan().FirstFailure)
		assert.Equal(t, int64(len(kept)), f.offset(parentID), name)
		assert.ElementsMatch(t, before, f.rows(), name)
	}
}

// Two steps with one step_index are one row of a kind, merged by the ledger's
// rule for a row stored twice: the later step's trigger, target and result win,
// the first one's time and place stay, and the tokens are of the answer that
// wrote more.
func TestAgyAnalyticsRepeatedStepIndex(t *testing.T) {
	answer := func(output string) string {
		return stepLine(stepModel, "x", `,"input_tokens":1`+output+`,"output_tokens":`+output)
	}
	command := func(line string) string {
		return stepLine(stepModel, "x", `,"tool_calls":[{"name":"run_command","args":{"CommandLine":"`+line+`"}}]`)
	}
	f, res := imported(t, userLine("one")+userLine(sessionfeed.BriefPrefix+"1 x")+answer("7")+answer("5"))
	require.NoError(t, res.FirstFailure)
	_, turns := f.says(parentID)
	assert.Equal(t, []string{"hook"}, turns)
	assert.Zero(t, f.count(`SELECT src_offset FROM agent_log_events WHERE kind = 'owner_turn'`))
	assert.Equal(t, 1, f.count(`SELECT COUNT(*) FROM agent_log_events WHERE kind = 'api_call'`))
	assert.Equal(t, 17, f.count(`SELECT input_tokens FROM agent_log_events WHERE kind = 'api_call'`))

	f, res = imported(t, command("ls")+exited("0")+command("cat")+exited("1"))
	require.NoError(t, res.FirstFailure)
	tools, _ := f.says(parentID)
	assert.Equal(t, []string{"Bash cat: error, exit_code"}, tools)
}

// A step whose step_index is no whole number has no key: it gives no row, and
// is to the calls what an unreadable line of its type is.
func TestAgyAnalyticsOddStepIndex(t *testing.T) {
	for _, index := range []string{"null", `"1"`, "-1", "1.5", "1e3", "[1]", "99999999999999999999"} {
		odd := func(line string) string {
			return strings.Replace(line, `"step_index":1,`, `"step_index":`+index+",", 1)
		}
		pr, err := module{}.ParseSessionLog(strings.NewReader(odd(userLine("x"))+odd(checkpointLine("x"))+odd(messageLine(kidID, "x"))), 0,
			agentlog.ParseOptions{SessionUUID: parentID})
		require.NoError(t, err, index)
		assert.Empty(t, pr.Events, index)
		assert.Equal(t, map[string]int{stepUser: 1, stepCompact: 1, stepSystem: 1}, pr.Unknown, index)

		// The result of an odd answer is not the call's before it; an odd result ends its call.
		events, results, _ := parsed(t, answerWith("run_command")+odd(answerWith("run_command"))+exited("0"), 0, 0)
		assert.Len(t, events, 2, index)
		assert.Empty(t, results, index)
		_, results, _ = parsed(t, answerWith("run_command", "read_file")+odd(exited("1"))+exited("0"), 0, 0)
		if assert.Len(t, results, 1, index) {
			assert.True(t, strings.HasSuffix(results[0].ToolUseID, ".1"), index)
			assert.Equal(t, "ok", results[0].Outcome, index)
		}
	}
}

// Two importers of one transcript: the first commit of a slice wins the
// compare-and-set of the offset, the other writes nothing.
func TestAgyAnalyticsConcurrentImporters(t *testing.T) {
	const calls, primed = 2500, 10 // more than one slice of the scan
	var body bytes.Buffer
	for i := range calls {
		body.WriteString(stepLine(stepModel, "x", fmt.Sprintf(`,"model":"example-model","input_tokens":%d`, i+1)))
	}
	text := numbered(body.String())
	head := strings.Join(strings.SplitAfter(text, "\n")[:primed], "")
	f, first := imported(t, head)
	require.Equal(t, primed, first.EventsWritten)
	f.write(parentID, text[len(head):])
	al2, err := agentlogdb.Open(filepath.Join(f.dir, "agentlog.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = al2.Close() })

	var wg sync.WaitGroup
	results, errs := make([]*agentlog.Result, 2), make([]error, 2)
	for i, al := range []*agentlogdb.DB{f.al, al2} {
		wg.Go(func() { results[i], errs[i] = agentlog.Scan(context.Background(), f.d, al, f.wb, f.options()) })
	}
	wg.Wait()
	written := first.EventsWritten
	for i := range results {
		require.NoError(t, errs[i])
		require.NoError(t, results[i].FirstFailure)
		written += results[i].EventsWritten
	}
	written += f.scan().EventsWritten // what a loser left
	assert.Equal(t, calls, written, "no slice is stored twice")
	assert.Equal(t, calls, f.count(`SELECT COUNT(*) FROM agent_log_events`))
	assert.Equal(t, calls*(calls+1)/2, f.count(`SELECT SUM(input_tokens) FROM agent_log_events`))
	assert.Equal(t, int64(len(text)), f.offset(parentID))
}

// While an answer waits for results the offset stays before it, so two scans
// can both store it: its rows are there once, with the outcomes of the whole.
func TestAgyAnalyticsConcurrentImportersOfAnOpenAnswer(t *testing.T) {
	open := numbered(answerWith("A", "run_command", "run_command") + exited("1") + exited("0"))
	want, _ := imported(t, open)
	parts := strings.SplitAfterN(open, "\n", 2)
	f, _ := imported(t, parts[0])
	f.write(parentID, parts[1])
	al2, err := agentlogdb.Open(filepath.Join(f.dir, "agentlog.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = al2.Close() })
	var wg sync.WaitGroup
	results, errs := make([]*agentlog.Result, 2), make([]error, 2)
	for i, al := range []*agentlogdb.DB{f.al, al2} {
		wg.Go(func() { results[i], errs[i] = agentlog.Scan(context.Background(), f.d, al, f.wb, f.options()) })
	}
	wg.Wait()
	for i := range results {
		require.NoError(t, errs[i])
		require.NoError(t, results[i].FirstFailure)
	}
	assert.Equal(t, want.rows(), f.rows())
	assert.Zero(t, f.offset(parentID))
}

// A reader that read less of an open answer and stores it last puts its older
// outcomes back; the next scan stores the newer ones again.
func TestAgyAnalyticsOlderReaderIsCorrected(t *testing.T) {
	older := numbered(answerWith("A", "run_command", "run_command", "B") + endedAs("PAUSED") + exited("0"))
	f, _ := imported(t, older)
	f.write(parentID, numbered(older + madeKid(kidID))[len(older):])
	require.NoError(t, f.scan().FirstFailure)
	newer := []string{"Agent: ok", "Bash: pending", "Bash: ok", "Agent: pending"}
	tools, _ := f.says(parentID)
	require.Equal(t, newer, tools)
	require.Zero(t, f.offset(parentID))

	file, err := f.al.GetAgentLogFile(f.logPath(parentID))
	require.NoError(t, err)
	pr, err := module{}.ParseSessionLog(strings.NewReader(older), 0, agentlog.ParseOptions{SessionUUID: parentID, Path: file.Path})
	require.NoError(t, err)
	file.Size = int64(len(older))
	applied, err := f.al.ApplyAgentLogBatch(agentlogdb.AgentLogBatch{File: *file, ExpectOffset: file.ReadOffset, Events: pr.Events, ToolResults: pr.ToolResults})
	require.NoError(t, err)
	require.True(t, applied, "the offset did not move, so the older reader passes")
	tools, _ = f.says(parentID)
	require.Equal(t, []string{"Agent: pending", "Bash: ok", "Bash: ok", "Agent: pending"}, tools)

	require.NoError(t, f.scan().FirstFailure)
	tools, _ = f.says(parentID)
	assert.Equal(t, newer, tools)
	assert.Len(t, f.rows(), 5)
}

// A terminal that has not told its conversation yet is not looked up.
func TestAgyAnalyticsSkipsRowWithoutID(t *testing.T) {
	f := newImportFixture(t)
	f.session(f.wb, string(ID), "")
	f.write(parentID, analyticsLog(t))
	res := f.scan()
	require.NoError(t, res.FirstFailure)
	assert.Zero(t, res.Sessions+res.FilesScanned+res.SessionLogsMissing)
	assert.Zero(t, f.count(`SELECT COUNT(*) FROM agent_log_events`))
}

// A chat and a background role talk to agy over ACP and have no terminal row:
// their conversations, and other workbenches', are not read. Nor is a
// subagent's: only its parent has a row.
func TestAgyAnalyticsSkipsACPConversations(t *testing.T) {
	f := newImportFixture(t)
	other, err := f.d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	f.write(parentID, capture(t, "subagent_parent"))
	f.write(kidID, capture(t, "subagent_child"))
	f.write(rootID, analyticsLog(t))
	f.session(f.wb, string(ID), parentID)
	f.session(other, string(ID), rootID)
	require.NoError(t, f.scan().FirstFailure)
	assert.Equal(t, 1, f.count(`SELECT COUNT(*) FROM agent_log_sessions`))
	assert.Equal(t, int64(-1), f.offset(kidID))
	assert.Equal(t, int64(-1), f.offset(rootID))
	assert.Positive(t, f.offset(parentID))
}

// Only the plain file of the row's own conversation is read.
func TestAgyAnalyticsLogFile(t *testing.T) {
	f := newImportFixture(t)
	f.write(parentID, "x")
	f.write(kidID, "x")
	find := func(id, stored string) (string, bool) {
		p, ok, err := module{}.SessionLogFile(f.env(), id, stored)
		require.NoError(t, err)
		return p, ok
	}
	for name, stored := range map[string]string{
		"its own": f.logPath(parentID), "none": "", "another conversation's": f.logPath(kidID),
		"the short one": filepath.Join(filepath.Dir(f.logPath(parentID)), "transcript.jsonl"), "outside": "/etc/hosts",
	} {
		p, ok := find(parentID, stored)
		assert.True(t, ok, name)
		assert.Equal(t, f.logPath(parentID), p, name)
	}
	for name, id := range map[string]string{"no file": rootID, "no id": "", "a path": "../" + parentID} {
		_, ok := find(id, f.logPath(parentID))
		assert.False(t, ok, name)
	}

	require.NoError(t, os.MkdirAll(filepath.Dir(f.logPath(rootID)), 0o700))
	require.NoError(t, os.Symlink(f.logPath(kidID), f.logPath(rootID)))
	_, ok := find(rootID, f.logPath(rootID))
	assert.False(t, ok, "a link to another conversation")
	require.NoError(t, os.Remove(f.logPath(rootID)))
	require.NoError(t, os.Mkdir(f.logPath(rootID), 0o700))
	_, ok = find(rootID, "")
	assert.False(t, ok, "a folder")
}

// A transcript that cannot be read fails its session only, and is read once it can.
func TestAgyAnalyticsUnreadableTranscript(t *testing.T) {
	text := analyticsLog(t)
	for name, path := range map[string]func(string) string{"file": func(p string) string { return p }, "folder": filepath.Dir} {
		t.Run(name, func(t *testing.T) {
			f := newImportFixture(t)
			for _, id := range []string{parentID, kidID} {
				f.session(f.wb, string(ID), id)
				f.write(id, text)
			}
			locked := path(f.logPath(parentID))
			st, err := os.Stat(locked)
			require.NoError(t, err)
			denyAccess(t, locked)
			res := f.scan()
			require.Error(t, res.FirstFailure)
			assert.Equal(t, 1, res.FailedFiles)
			assert.NotContains(t, res.FirstFailure.Error(), f.home)
			assert.Equal(t, int64(len(text)), f.offset(kidID))
			require.NoError(t, os.Chmod(locked, st.Mode().Perm()))
			require.NoError(t, f.scan().FirstFailure)
			assert.Equal(t, int64(len(text)), f.offset(parentID))
		})
	}
}

// AGENTLOG-05, agy: the import leaves agy's home as it was.
func TestAgentlog05_AgyReadOnly(t *testing.T) {
	f := newImportFixture(t)
	f.session(f.wb, string(ID), parentID)
	text := analyticsLog(t)
	f.write(parentID, text)
	read := 0
	for range 2 {
		before := homeSnapshot(t, f.home)
		require.NoError(t, f.scan().FirstFailure)
		n := f.count(`SELECT COUNT(*) FROM agent_log_events`)
		require.Greater(t, n, read, "the transcript was read")
		read = n
		assert.Equal(t, before, homeSnapshot(t, f.home))
		f.write(parentID, numbered(text + userLine("more"))[len(text):])
	}
}

// homeSnapshot is every entry under root: mode, time and a file's bytes.
func homeSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	require.NoError(t, filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		out[p] = fi.Mode().String() + " " + fi.ModTime().String()
		if fi.Mode().IsRegular() {
			out[p] += " " + string(readFile(t, p))
		}
		return nil
	}))
	return out
}
