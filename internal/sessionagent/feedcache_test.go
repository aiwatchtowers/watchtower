package sessionagent

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentfiles"
	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionfeed"
)

const (
	codexOne = "11111111-1111-4111-8111-111111111111"
	codexTwo = "22222222-2222-4222-8222-222222222222"
)

// cacheRig is one session with its transcripts and a cache whose parsed
// bytes are counted.
type cacheRig struct {
	t      *testing.T
	d      *db.DB
	id     int64
	dir    string // where the transcripts are
	env    harness.Env
	cache  *FeedCache
	parsed int
	stamp  int
}

// newCacheRig is a session of kind in a workbench with ask #1 open; its
// conversations are conv, then whatever use names.
func newCacheRig(t *testing.T, kind, conv string) *cacheRig {
	t.Helper()
	r := &cacheRig{t: t, d: db.OpenTestDB(t), cache: NewFeedCache(nil)}
	r.cache.parsed = func(n int) { r.parsed += n }
	folder, home := t.TempDir(), t.TempDir()
	r.dir = filepath.Join(home, "projects", agentfiles.Slug(folder))
	if kind == string(agentkind.Codex) {
		r.dir = filepath.Join(home, "sessions", "2026", "10", "12")
	}
	require.NoError(t, os.MkdirAll(r.dir, 0o700))
	r.env = harness.Env{Overrides: map[harness.ID]harness.Override{
		harness.ID(kind): {Home: func() string { return home }},
	}}
	wb, err := r.d.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	_, err = r.d.Exec(`INSERT INTO owner_asks (id, project_id, kind, title, payload) VALUES (1, ?, 'question', 'Which color?', '{}')`, wb)
	require.NoError(t, err)
	res, err := r.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id) VALUES (?, ?, 'T', ?, ?)`,
		wb, kind, folder, conv)
	require.NoError(t, err)
	r.id, err = res.LastInsertId()
	require.NoError(t, err)
	return r
}

// use makes conv the session's current conversation, the last of its ledger.
func (r *cacheRig) use(conv string) {
	r.t.Helper()
	_, err := r.d.Exec(`UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?`, conv, r.id)
	require.NoError(r.t, err)
}

func (r *cacheRig) path(conv string) string {
	if sessionfeed.IsCodexThreadID(conv) {
		conv = "rollout-2026-10-12T12-00-00-" + conv
	}
	return filepath.Join(r.dir, conv+".jsonl")
}

// write appends text to conv's transcript as it is.
func (r *cacheRig) write(conv, text string) {
	r.t.Helper()
	f, err := os.OpenFile(r.path(conv), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	require.NoError(r.t, err)
	_, err = f.WriteString(text)
	require.NoError(r.t, err)
	require.NoError(r.t, f.Close())
}

// file writes a file beside the transcripts.
func (r *cacheRig) file(name, text string) {
	r.t.Helper()
	path := filepath.Join(r.dir, name)
	require.NoError(r.t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(r.t, os.WriteFile(path, []byte(text), 0o600))
}

func (r *cacheRig) whole() []sessionfeed.Entry {
	r.t.Helper()
	es, err := ReadSession(context.Background(), r.d, r.id, "", r.env)
	require.NoError(r.t, err)
	return es
}

// read is a cached read that must equal ReadSession; it returns the entries
// and how many bytes it parsed.
func (r *cacheRig) read(msg ...any) ([]sessionfeed.Entry, int) {
	r.t.Helper()
	before := r.parsed
	got, err := r.cache.Read(context.Background(), r.d, r.id, r.env)
	require.NoError(r.t, err)
	require.Equal(r.t, r.whole(), got, msg...)
	return got, r.parsed - before
}

func (r *cacheRig) size(conv string) int {
	r.t.Helper()
	st, err := os.Stat(r.path(conv))
	require.NoError(r.t, err)
	return int(st.Size())
}

// at is the next record's time, one second after the last.
func (r *cacheRig) at() string {
	r.stamp++
	return fmt.Sprintf("2026-10-12T12:%02d:%02dZ", r.stamp/60, r.stamp%60)
}

func jsonOf(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

type obj = map[string]any

func (r *cacheRig) userRecord(uuid string, content any) string {
	return jsonOf(obj{"type": "user", "uuid": uuid, "timestamp": r.at(), "message": obj{"role": "user", "content": content}}) + "\n"
}

func (r *cacheRig) agentRecord(msgID string, blocks ...obj) string {
	return jsonOf(obj{"type": "assistant", "uuid": "u-" + msgID, "timestamp": r.at(),
		"message": obj{"id": msgID, "role": "assistant", "content": blocks}}) + "\n"
}

func textBlock(s string) obj { return obj{"type": "text", "text": s} }

func callBlock(id, name string, input obj) obj {
	return obj{"type": "tool_use", "id": id, "name": name, "input": input}
}

func resultBlock(id, text string, isError bool) obj {
	return obj{"type": "tool_result", "tool_use_id": id, "content": text, "is_error": isError}
}

func taskNotice(toolUse string) string {
	return "<task-notification><task-id>t1</task-id><tool-use-id>" + toolUse + "</tool-use-id><status>completed</status>" +
		"<summary>Agent \"look around\" completed</summary><result>This agent's report was delivered to you as a message.</result></task-notification>"
}

func entryByID(es []sessionfeed.Entry, id string) *sessionfeed.Entry {
	for i := range es {
		if es[i].ID == id {
			return &es[i]
		}
	}
	return nil
}

func TestFeedCacheReadOnEqualsReadWhole(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-a")
	const sidecar = "conv-a/subagents/agent-x1"
	handback := func(text string) string { // before the task notice's time
		return jsonOf(obj{"type": "assistant", "isSidechain": true, "timestamp": "2026-10-12T12:00:01Z",
			"message": obj{"id": "h", "content": []obj{callBlock("h1", "SubagentHandback", obj{"message": text})}}}) + "\n"
	}
	a := func(line string) func() { return func() { r.write("conv-a", line) } }
	b := func(line string) func() { return func() { r.write("conv-b", line) } }
	steps := []struct {
		name string
		do   func()
	}{
		{"no transcript yet", func() {}},
		{"empty transcript", a("")},
		{"owner", a(r.userRecord("u1", "please add a flag"))},
		{"agent starts", a(r.agentRecord("m1", textBlock("Looking")))},
		{"agent grows", a(r.agentRecord("m1", textBlock("Looking at the code")))},
		{"calls", a(r.agentRecord("m2",
			callBlock("agent1", "Agent", obj{"subagent_type": "Explore", "description": "look around"}),
			callBlock("agent2", "Agent", obj{"description": "second"}),
			callBlock("send1", "mcp__watchtower-workbench__send_to_session", obj{"session_id": 7, "text": "hello"}),
			callBlock("send2", "send_to_session", obj{"session_id": 8, "text": "hello too"}),
			callBlock("start1", "mcp__watchtower-workbench__start_session", obj{"folder": "api", "title": "Fix it"}),
			callBlock("start2", "start_session", obj{"title": "No room"})))},
		{"agent grows after its calls", a(r.agentRecord("m1", textBlock("Looking at the code, done")))},
		{"a call told twice", a(r.agentRecord("m2", callBlock("agent1", "Agent", obj{"description": "again"}),
			callBlock("send1", "send_to_session", obj{"session_id": 9, "text": "again"})))},
		{"broken line", a("{not json\n")},
		{"unknown record", a(`{"type":"brand-new"}` + "\n")},
		{"parent report", a(r.userRecord("u2", []obj{resultBlock("agent1", "  the first report\n\nmore ", false)}))},
		{"message accepted", a(r.userRecord("u3", []obj{resultBlock("send1", `{"queued":true}`, false)}))},
		{"message refused", a(r.userRecord("u4", []obj{resultBlock("send2", "no such session\ndetails", true)}))},
		{"session started", a(r.userRecord("u5", []obj{resultBlock("start1", `{"session_id":12,"place":"worktree","worktree":"fix-it"}`, false)}))},
		{"session refused", a(r.userRecord("u6", []obj{resultBlock("start2", "too many sessions", true)}))},
		{"a later record between", a(r.userRecord("u7", "go on"))},
		{"second report replaces", a(r.userRecord("u8", []obj{resultBlock("agent1", "the second report", false)}))},
		{"empty report", a(r.userRecord("u9", []obj{resultBlock("agent2", "", false)}))},
		{"answer after a refusal", a(r.userRecord("u10", []obj{resultBlock("start2", `{"session_id":13,"place":"folder","folder":"web"}`, false)}))},
		{"result without a call", a(r.userRecord("u11", []obj{resultBlock("start9", `{"session_id":14,"place":"folder","folder":"web"}`, false)}))},
		{"meta written", func() {
			r.file(sidecar+".meta.json", `{"toolUseId":"agent1","agentType":"Explore","description":"look around"}`)
		}},
		{"task notice", a(r.userRecord("u12", taskNotice("agent1")))},
		{"handback written later", func() { r.file(sidecar+".jsonl", handback("Found two things.\n\nDetails.")) }},
		{"a second handback", func() {
			r.file(sidecar+".jsonl", handback("Found one.")+handback("Found three things."))
		}},
		{"agent finished", func() {
			r.file(sidecar+".meta.json", `{"toolUseId":"agent1","agentType":"Explore","finished":true}`)
		}},
		{"agent in the background", func() {
			r.file(sidecar+".meta.json", `{"toolUseId":"agent1","finished":true,"requestShape":"background"}`)
		}},
		{"agent not in the background", func() {
			r.file(sidecar+".meta.json", `{"toolUseId":"agent1","finished":true}`)
		}},
		{"ask line", a(r.userRecord("u13", "Ask #1 answered by the owner: blue"))},
		{"ask answered", func() {
			_, err := r.d.Exec(`UPDATE owner_asks SET title = 'Which colour?', status = 'answered', answer = '{"text":"blue"}', answered_at = '2026-10-12T13:00:00Z' WHERE id = 1`)
			require.NoError(t, err)
		}},
		{"second conversation, no file", func() { r.use("conv-b") }},
		{"second conversation, empty", b("")},
		{"second conversation, nothing shown", b(`{"type":"mode"}` + "\n")},
		{"second conversation speaks", b(r.userRecord("v1", "a new chat"))},
		{"an id of the first conversation", b(r.agentRecord("m1", textBlock("other text")))},
		{"a call id of the first conversation", b(r.userRecord("v2", []obj{resultBlock("agent1", "not this one", false)}))},
		{"the same user id again", b(r.userRecord("v1", "twice"))},
		{"a call without a time", b(jsonOf(obj{"type": "assistant", "uuid": "v3", "message": obj{"id": "n1",
			"content": []obj{callBlock("agent1", "Agent", obj{"description": "timeless"})}}}) + "\n")},
	}
	for _, s := range steps {
		s.do()
		r.read(s.name)
		_, again := r.read(s.name + ", again")
		if s.name != "no transcript yet" && s.name != "second conversation, no file" {
			assert.Zero(t, again, "%s: a second read parses nothing", s.name)
		}
	}

	// The fixture shows what it is for.
	es, _ := r.read()
	assert.Equal(t, "Looking at the code, done", entryByID(es, "m1").Text)
	assert.Equal(t, "the second report", entryByID(es, "agent1").Subagent.ParentReport)
	assert.Equal(t, "no such session", entryByID(es, "send2").Peer.Error)
	assert.Equal(t, int64(12), entryByID(es, "start1").Peer.SessionID)
	assert.Equal(t, "Found three things.", entryByID(es, "u12").Task.Result)
	assert.Equal(t, "Which colour?", entryByID(es, "u13").Title)
	assert.False(t, entryByID(es, "conv-b:sep").At.IsZero())
}

func TestFeedCacheReadOnEqualsReadWholeForARollout(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Codex), codexOne)
	line := func(typ string, payload obj) string {
		return jsonOf(obj{"timestamp": r.at(), "type": typ, "payload": payload}) + "\n"
	}
	item := func(id, text string) string {
		return line("event_msg", obj{"type": "item_completed", "item": obj{"type": "AgentMessage", "id": id,
			"content": []obj{{"type": "Text", "text": text}}}})
	}
	call := func(id, name string, args obj) string {
		return line("response_item", obj{"type": "function_call", "name": name, "arguments": jsonOf(args), "call_id": id})
	}
	output := func(id, text string) string {
		return line("response_item", obj{"type": "function_call_output", "call_id": id, "output": text})
	}
	lines := []string{
		line("session_meta", obj{"id": "x"}),
		line("event_msg", obj{"type": "user_message", "message": "add a flag"}),
		item("m1", "on it"),
		item("m1", "on it, again"), // a rollout repeats an id: both show
		call("c1", "send_to_session", obj{"session_id": 7, "text": "hello"}),
		call("c2", "watchtower-workbench__start_session", obj{"title": "Fix it", "folder": "api"}),
		line("event_msg", obj{"type": "agent_message", "message": "legacy line"}),
		output("c1", jsonOf(obj{"content": []obj{{"text": "no such session"}}, "isError": true})),
		output("c2", `{"session_id":12,"place":"worktree","worktree":"fix-it"}`),
		line("event_msg", obj{"type": "agent_message", "message": "last legacy line"}),
	}
	for i, l := range lines {
		r.write(codexOne, l)
		_, n := r.read("line %d", i)
		if !strings.Contains(l, "function_call_output") { // it names a call: the parser is told of that one
			assert.Equal(t, len(l), n, "line %d", i)
		}
	}
	r.write(codexTwo, line("event_msg", obj{"type": "user_message", "message": "a new chat"}))
	r.use(codexTwo)
	r.read()
	r.write(codexTwo, item("m1", "same id, other chat"))
	es, _ := r.read()
	assert.Equal(t, "no such session", entryByID(es, "c1").Peer.Error)
	assert.Equal(t, "fix-it", entryByID(es, "c2").Peer.Worktree)
}

func TestFeedCacheWarmReadParsesOnlyTheAppendedBytes(t *testing.T) {
	for _, records := range []int{200, 2000} {
		r := newCacheRig(t, string(agentkind.Claude), "conv-a")
		var b strings.Builder
		for i := range records {
			b.WriteString(r.userRecord(fmt.Sprintf("u%d", i), "line"))
		}
		r.write("conv-a", b.String())
		_, n := r.read()
		assert.Equal(t, b.Len(), n, "the first read is whole")
		_, n = r.read()
		assert.Zero(t, n, "nothing was written")

		more := r.userRecord("late", "go on") + r.agentRecord("m9", textBlock("done"))
		r.write("conv-a", more)
		_, n = r.read()
		assert.Equal(t, len(more), n, "%d records", records)
	}
}

func TestFeedCacheCutFileReadsWhole(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-a")
	r.write("conv-a", r.userRecord("u1", "one"))
	kept := r.size("conv-a")
	r.write("conv-a", r.userRecord("u2", "two"))
	r.read()
	require.NoError(t, os.Truncate(r.path("conv-a"), int64(kept)))
	es, n := r.read()
	assert.Len(t, es, 1)
	assert.Equal(t, kept, n)
}

// The same bytes count on the same file, written over: only the time tells.
func TestFeedCacheRewrittenFileOfTheSameSizeReadsWhole(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-a")
	r.write("conv-a", r.userRecord("u1", "one"))
	r.read()
	st, err := os.Stat(r.path("conv-a"))
	require.NoError(t, err)
	text, err := os.ReadFile(r.path("conv-a"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(r.path("conv-a"), []byte(strings.Replace(string(text), `"one"`, `"two"`, 1)), 0o600))
	require.NoError(t, os.Chtimes(r.path("conv-a"), st.ModTime(), st.ModTime().Add(1)))
	es, n := r.read()
	assert.Equal(t, "two", es[0].Text)
	assert.Equal(t, len(text), n)
}

func TestFeedCacheReplacedFileReadsWhole(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-a")
	r.write("conv-a", r.userRecord("u1", "one"))
	r.read()
	// Longer than what was read, so only the inode tells.
	r.file("new", r.userRecord("w1", "another chat")+r.userRecord("w2", "its second line"))
	require.NoError(t, os.Rename(filepath.Join(r.dir, "new"), r.path("conv-a")))
	es, n := r.read()
	assert.Nil(t, entryByID(es, "u1"))
	assert.Equal(t, r.size("conv-a"), n)
}

func TestFeedCacheReorderedConversationsReadWhole(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-a")
	r.write("conv-a", r.userRecord("u1", "one"))
	r.use("conv-b")
	r.write("conv-b", r.userRecord("v1", "two"))
	r.read()
	total := r.size("conv-a") + r.size("conv-b")

	_, err := r.d.Exec(`UPDATE terminal_session_agent_sessions SET first_seen_at = '2020-01-01T00:00:00Z' WHERE agent_session_id = 'conv-b'`)
	require.NoError(t, err)
	es, n := r.read("reordered")
	assert.Equal(t, "v1", es[0].ID)
	assert.Equal(t, total, n)

	_, err = r.d.Exec(`DELETE FROM terminal_session_agent_sessions WHERE agent_session_id = 'conv-b'`)
	require.NoError(t, err)
	r.read("removed")
}

func TestFeedCacheAnEarlierFileThatGrewReadsWhole(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-a")
	r.write("conv-a", r.userRecord("u1", "one"))
	r.use("conv-b")
	r.write("conv-b", r.userRecord("v1", "two"))
	r.read()
	r.write("conv-a", r.userRecord("u2", "late"))
	es, n := r.read()
	assert.NotNil(t, entryByID(es, "u2"))
	assert.Equal(t, r.size("conv-a")+r.size("conv-b"), n)
}

// The last conversation can still get lines in the same read that finds a
// new one.
func TestFeedCacheNewConversationReadsTheOldOneToItsEnd(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-a")
	r.write("conv-a", r.userRecord("u1", "one"))
	r.read()
	last, first := r.userRecord("u2", "last words"), r.userRecord("v1", "hello")
	r.write("conv-a", last)
	r.use("conv-b")
	r.write("conv-b", first)
	es, n := r.read()
	assert.Len(t, es, 4)
	assert.Equal(t, len(last)+len(first), n)
}

func TestFeedCacheFailedReadKeepsTheEntry(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-a")
	r.write("conv-a", r.userRecord("u1", "one"))
	r.read()
	more := r.userRecord("u2", "two") + r.userRecord("u3", "three")
	r.write("conv-a", more)

	ended, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := r.cache.Read(ended, r.d, r.id, r.env)
	require.ErrorIs(t, err, context.Canceled)

	// Ends in the middle: the parse has begun.
	midway, cancel := context.WithCancel(context.Background())
	count := r.cache.parsed
	r.cache.parsed = func(int) { cancel() }
	_, err = r.cache.Read(midway, r.d, r.id, r.env)
	require.ErrorIs(t, err, context.Canceled)
	r.cache.parsed = count

	es, n := r.read()
	assert.Len(t, es, 3)
	assert.Equal(t, len(more), n)
}

func TestFeedCacheHalfWrittenLastLine(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-a")
	r.write("conv-a", r.userRecord("u1", "one"))
	r.read()
	line := r.agentRecord("m1", textBlock("half and half"))
	for _, cut := range []int{1, len(line) / 2, len(line) - 1} { // the last: all but the newline
		next := strings.ReplaceAll(line, `"m1"`, fmt.Sprintf(`"m%d"`, cut+10))
		r.write("conv-a", next[:cut])
		es, _ := r.read("half")
		assert.Nil(t, entryByID(es, fmt.Sprintf("m%d", cut+10)))
		r.write("conv-a", next[cut:])
		_, n := r.read("whole line")
		assert.Equal(t, len(next), n, "the line is parsed from its start")
	}
	es, _ := r.read()
	assert.Len(t, es, 4)

	// The first read can meet a half line too.
	r.write("conv-a", line[:9])
	r.cache.DropAll()
	r.read()
	r.write("conv-a", line[9:])
	es, _ = r.read()
	assert.Len(t, es, 5)
}

func TestFeedCacheStoresNothingForAFeedReadWhole(t *testing.T) {
	t.Run("pulled", func(t *testing.T) {
		const conv = "33333333-3333-4333-8333-333333333333"
		r := newCacheRig(t, "agy", conv)
		home := t.TempDir()
		r.env = harness.Env{Overrides: map[harness.ID]harness.Override{"agy": {Home: func() string { return home }}}}
		logs := filepath.Join(home, "brain", conv, ".system_generated", "logs")
		require.NoError(t, os.MkdirAll(logs, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(logs, "transcript_full.jsonl"),
			[]byte(jsonOf(obj{"step_index": 1, "type": "USER_INPUT", "status": "DONE", "created_at": "2026-12-27T10:00:01Z",
				"content": "<USER_REQUEST>\nhello\n</USER_REQUEST>"})+"\n"), 0o600))
		es, _ := r.read()
		assert.NotEmpty(t, es)
		assert.Zero(t, r.cache.Len())
	})
	t.Run("compressed", func(t *testing.T) {
		r := newCacheRig(t, string(agentkind.Codex), codexOne)
		line := jsonOf(obj{"timestamp": r.at(), "type": "event_msg", "payload": obj{"type": "user_message", "message": "hello"}}) + "\n"
		r.write(codexOne, line)
		r.read()
		require.Equal(t, 1, r.cache.Len())

		// Codex packs an old rollout under the same name.
		r.file("packed", packed(t, line+line))
		require.NoError(t, os.Rename(filepath.Join(r.dir, "packed"), r.path(codexOne)))
		es, _ := r.read()
		assert.Len(t, es, 2)
		assert.Zero(t, r.cache.Len(), "the entry of the plain file is dropped")
	})
	t.Run("no transcript", func(t *testing.T) {
		r := newCacheRig(t, string(agentkind.Claude), "conv-a")
		es, _ := r.read()
		assert.Empty(t, es)
		assert.Zero(t, r.cache.Len())
	})
}

func TestFeedCacheReturnsACopy(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-a")
	r.write("conv-a", r.userRecord("u1", "one")+
		r.agentRecord("m1", callBlock("agent1", "Agent", obj{"description": "look"}), callBlock("send1", "send_to_session", obj{"session_id": 7, "text": "hi"}))+
		r.userRecord("u2", taskNotice("agent1"))+
		r.userRecord("u3", strings.Replace(taskNotice(""), `Agent "look around" completed`, `Background command "make" failed (exit code 2)`, 1)))
	es, _ := r.read()
	require.NotNil(t, entryByID(es, "u3").Task.ExitCode)
	for i := range es {
		if es[i].Subagent != nil {
			es[i].Subagent.Description = "changed"
		}
		if es[i].Peer != nil {
			es[i].Peer.Title = "changed"
		}
		if es[i].Task != nil {
			es[i].Task.Result = "changed"
			if es[i].Task.ExitCode != nil {
				*es[i].Task.ExitCode = 99
			}
		}
		es[i].Text = "changed"
	}
	_ = append(es[:1], sessionfeed.Entry{ID: "added"})
	_, n := r.read()
	assert.Zero(t, n)
}

// A session that is gone, or one no agent runs in, fails as ReadSession does.
func TestFeedCacheReadFailsAsReadSession(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-a")
	r.write("conv-a", r.userRecord("u1", "one"))
	r.read()
	res, err := r.d.Exec(`INSERT INTO terminal_sessions (kind, title, folder_path) VALUES ('shell', 'Terminal', '/tmp/acme')`)
	require.NoError(t, err)
	shell, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = r.d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, r.id)
	require.NoError(t, err)
	for _, id := range []int64{shell, r.id} {
		_, want := ReadSession(context.Background(), r.d, id, "", r.env)
		require.Error(t, want)
		_, got := r.cache.Read(context.Background(), r.d, id, r.env)
		require.EqualError(t, got, want.Error())
	}
	_, err = r.cache.Read(context.Background(), r.d, r.id, r.env)
	require.ErrorIs(t, err, db.ErrTerminalSessionNotFound)
	assert.Zero(t, r.cache.Len(), "a deleted session is not held")
}

// The calls of a long history cost a warm read nothing, answered or not; a
// record that names one costs that one.
func TestFeedCacheWarmReadDoesNotParseTheCallsBefore(t *testing.T) {
	var plain, naming []int
	for _, calls := range []int{100, 1000} { // ids of one length
		r := newCacheRig(t, string(agentkind.Claude), "conv-a")
		var b strings.Builder
		for i := 1000; i < 1000+calls; i++ {
			agent, send, open := fmt.Sprintf("agent%d", i), fmt.Sprintf("send%d", i), fmt.Sprintf("open%d", i)
			b.WriteString(r.agentRecord(fmt.Sprintf("m%d", i), callBlock(agent, "Agent", obj{"description": "look"}),
				callBlock(send, "send_to_session", obj{"session_id": 7, "text": "hi"}), callBlock(open, "Agent", obj{})))
			b.WriteString(r.userRecord(fmt.Sprintf("r%d", i), []obj{resultBlock(agent, "report", false), resultBlock(send, `{"queued":true}`, false)}))
		}
		r.write("conv-a", b.String())
		r.read()

		more := r.userRecord("late", "go on")
		r.write("conv-a", more)
		_, n := r.read()
		assert.Equal(t, len(more), n)
		plain = append(plain, n)

		// A second answer to an answered call, and a call told again.
		more = r.userRecord("again", []obj{resultBlock("agent1001", "the second report", false)}) +
			r.agentRecord("told", callBlock("send1002", "send_to_session", obj{"session_id": 7, "text": "hi"}))
		r.write("conv-a", more)
		es, n := r.read()
		assert.Equal(t, "the second report", entryByID(es, "agent1001").Subagent.ParentReport)
		// The appended bytes and the prelude of the two named calls, no more.
		pre, err := prelude(sessionfeed.Conversation{}, []sessionfeed.Entry{*entryByID(es, "agent1001"), *entryByID(es, "send1002")},
			[]int{0, 1}, strings.Repeat("x", len(rand.Text())))
		require.NoError(t, err)
		assert.Equal(t, len(more)+len(pre), n)
		naming = append(naming, n)
	}
	assert.Equal(t, plain[0], plain[1])
	assert.Equal(t, naming[0], naming[1])
}

// A message that quotes JSON holds `\u003c` as text, and Go's encoder writes
// `<` as an escape: neither can spell an id, so neither names a call.
func TestFeedCacheAnEscapeThatSpellsNoIDNamesNoCall(t *testing.T) {
	for name, text := range map[string]string{
		"a literal backslash-u": `quoted: \u003c \u005f`,
		"real escapes":          "a <b> & c",
	} {
		t.Run(name, func(t *testing.T) {
			var costs []int
			for _, calls := range []int{100, 1000} {
				r := newCacheRig(t, string(agentkind.Claude), "conv-a")
				var b strings.Builder
				for i := range calls {
					b.WriteString(r.agentRecord(fmt.Sprintf("m%d", i), callBlock(fmt.Sprintf("agent%d", i), "Agent", obj{})))
				}
				r.write("conv-a", b.String())
				r.read()

				more := r.userRecord("late", text)
				require.Contains(t, more, `\u00`)
				r.write("conv-a", more)
				_, n := r.read()
				assert.Equal(t, len(more), n)
				costs = append(costs, n)
			}
			assert.Equal(t, costs[0], costs[1])
		})
	}
}

// Only a real escape of a character a plain id can hold hides an id.
func TestMarkNamedEscapes(t *testing.T) {
	for text, want := range map[string]bool{
		`\u005f`: true, `\u005F`: true, `\u002D`: true, `\u002d`: true, `\u0074`: true, `\u0030`: true,
		`\\\u005f`: true, `\\\\\u002D`: true,
		`\\u005f`: false, `\\\\u002D`: false,
		`\u003c`: false, `\u003e`: false, `\u0026`: false, `\u00e9`: false, `\u2028`: false,
		`\n u005f`: false,
	} {
		all, err := markNamed(map[string]bool{"toolu_1": false}, strings.NewReader(`"`+text+`"`))
		require.NoError(t, err)
		assert.Equal(t, want, all, text)
	}
}

// Subagent calls and peer calls are matched apart, so one id can be both.
func TestFeedCacheOneIDForTwoCalls(t *testing.T) {
	started := `{"session_id":12,"place":"worktree","worktree":"w"}`
	for name, lines := range map[string]func(r *cacheRig) []string{
		"an agent's result that looks like a started session": func(r *cacheRig) []string {
			return []string{r.agentRecord("m1", callBlock("toolu_1", "Agent", obj{})),
				r.userRecord("u1", []obj{resultBlock("toolu_1", started, false)})}
		},
		"both calls in one record": func(r *cacheRig) []string {
			return []string{r.agentRecord("m1", callBlock("toolu_1", "Agent", obj{}),
				callBlock("toolu_1", "send_to_session", obj{"session_id": 7, "text": "hi"}))}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCacheRig(t, string(agentkind.Claude), "conv-a")
			for _, l := range lines(r) {
				r.write("conv-a", l)
				r.read()
			}
			for _, l := range []string{
				r.userRecord("u2", "go on"),
				r.userRecord("u3", `about "toolu_1"`),
				r.agentRecord("m2", callBlock("toolu_1", "Agent", obj{}), callBlock("toolu_1", "start_session", obj{})),
				r.userRecord("u4", "last"),
				r.userRecord("u5", []obj{resultBlock("toolu_1", "\x00", false)}),
				r.userRecord("u6", []obj{resultBlock("toolu_1", "", false)}),
			} {
				r.write("conv-a", l)
				r.read(l)
			}
		})
	}
}

// An id the appended bytes do not hold as plain text is found all the same.
func TestFeedCacheFindsAnEscapedCallID(t *testing.T) {
	for _, id := range []string{"toolu_1", "tool/1", "tööl<1>", `tool"1\`} {
		r := newCacheRig(t, string(agentkind.Claude), "conv-a")
		r.write("conv-a", r.agentRecord("m1", callBlock(id, "Agent", obj{})))
		r.read()
		line := r.userRecord("u1", []obj{resultBlock(id, "report", false)})
		line = strings.Replace(strings.Replace(line, `"toolu`, `"\u0074oolu`, 1), `tool/`, `tool\/`, 1)
		r.write("conv-a", line)
		es, _ := r.read(id)
		assert.Equal(t, "report", entryByID(es, id).Subagent.ParentReport, id)
	}
	for escaped, id := range map[string]string{`toolu\u005f1`: "toolu_1", `toolu\u002D1`: "toolu-1", `toolu\u002d1`: "toolu-1"} {
		r := newCacheRig(t, string(agentkind.Claude), "conv-a")
		r.write("conv-a", r.agentRecord("m1", callBlock(id, "Agent", obj{})))
		r.read()
		line := r.userRecord("u1", []obj{resultBlock(id, "report", false)})
		require.Contains(t, line, id)
		r.write("conv-a", strings.ReplaceAll(line, id, escaped))
		es, _ := r.read(escaped)
		assert.Equal(t, "report", entryByID(es, id).Subagent.ParentReport, escaped)
	}
}

func TestFeedCacheCancelledReadOfAFeedNotHeldKeepsTheEntry(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Codex), codexOne)
	line := jsonOf(obj{"timestamp": r.at(), "type": "event_msg", "payload": obj{"type": "user_message", "message": "hello"}}) + "\n"
	r.write(codexOne, line)
	r.read()
	r.file("packed", packed(t, line))
	require.NoError(t, os.Rename(filepath.Join(r.dir, "packed"), r.path(codexOne)))

	ctx := &endsAfterLock{Context: context.Background()}
	_, err := r.cache.Read(ctx, r.d, r.id, r.env)
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, 1, r.cache.Len())
	r.read()
	assert.Zero(t, r.cache.Len())
}

// A cancelled read does not start the whole read of a feed that is not held:
// that one would parse the other files and fail on this one.
func TestFeedCacheCancelledReadDoesNotStartTheWholeRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	r := newCacheRig(t, string(agentkind.Claude), "conv-a")
	r.write("conv-a", r.userRecord("u1", "one"))
	r.use("conv-b")
	r.write("conv-b", r.userRecord("v1", "two"))
	r.read()
	require.NoError(t, os.Chmod(r.path("conv-a"), 0))
	t.Cleanup(func() { _ = os.Chmod(r.path("conv-a"), 0o600) })

	held, parsed, count := r.cache.get(r.id), 0, r.cache.parsed
	r.cache.parsed = func(n int) { parsed += n }
	_, err := r.cache.Read(&endsAfterLock{Context: context.Background()}, r.d, r.id, r.env)
	r.cache.parsed = count
	require.ErrorIs(t, err, context.Canceled)
	assert.Zero(t, parsed)
	assert.Same(t, held, r.cache.get(r.id))
}

// endsAfterLock is a context that ends once the read has begun.
type endsAfterLock struct {
	context.Context //nolint:containedctx // a test double
	asked           int
}

func (c *endsAfterLock) Err() error {
	if c.asked++; c.asked > 1 {
		return context.Canceled
	}
	return nil
}

func packed(t *testing.T, text string) string {
	t.Helper()
	enc, err := zstd.NewWriter(nil)
	require.NoError(t, err)
	out := enc.EncodeAll([]byte(text), nil)
	require.NoError(t, enc.Close())
	return string(out)
}

// A plain rollout beside a compressed one is not parsed only to be read
// again by BuildContext, on a first read or on a read on.
func TestFeedCacheParsesNothingOfAFeedItCannotHold(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Codex), codexOne)
	line := jsonOf(obj{"timestamp": r.at(), "type": "event_msg", "payload": obj{"type": "user_message", "message": "hello"}}) + "\n"
	r.write(codexOne, line)
	r.read()
	r.write(codexOne, line)
	r.use(codexTwo)
	r.write(codexTwo, packed(t, line))
	for _, msg := range []string{"held before", "not held"} {
		es, n := r.read(msg)
		assert.Len(t, es, 4)
		assert.Zero(t, n, msg)
		assert.Zero(t, r.cache.Len())
	}
}

func TestFeedCacheAnEarlierFileThatCannotBeReadFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	r := newCacheRig(t, string(agentkind.Claude), "conv-a")
	r.write("conv-a", r.userRecord("u1", "one"))
	r.use("conv-b")
	r.write("conv-b", r.userRecord("v1", "two"))
	r.read()
	require.NoError(t, os.Chmod(r.path("conv-a"), 0))
	_, want := ReadSession(context.Background(), r.d, r.id, "", r.env)
	require.ErrorIs(t, want, os.ErrPermission)
	_, err := r.cache.Read(context.Background(), r.d, r.id, r.env)
	require.EqualError(t, err, want.Error())
	require.NoError(t, os.Chmod(r.path("conv-a"), 0o600))
	r.read()
}

func TestFeedCacheAnEarlierFileRewrittenAtTheSameSizeReadsWhole(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-a")
	r.write("conv-a", r.userRecord("u1", "one"))
	r.use("conv-b")
	r.write("conv-b", r.userRecord("v1", "two"))
	r.read()
	st, err := os.Stat(r.path("conv-a"))
	require.NoError(t, err)
	text, err := os.ReadFile(r.path("conv-a"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(r.path("conv-a"), []byte(strings.Replace(string(text), `"one"`, `"six"`, 1)), 0o600))
	require.NoError(t, os.Chtimes(r.path("conv-a"), st.ModTime(), st.ModTime().Add(1)))
	es, n := r.read()
	assert.Equal(t, "six", es[0].Text)
	assert.Equal(t, r.size("conv-a")+r.size("conv-b"), n)
}

// The same conversation id on another file, or read by another harness, is
// not what was read. The identity checks alone would catch a moved copy, so
// here the path leads to the very same file.
func TestFeedCacheAConversationThatMovedReadsWhole(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-a")
	r.write("conv-a", r.userRecord("u1", "one"))
	r.read()
	held := r.cache.get(r.id)
	link := filepath.Join(r.dir, "linked.jsonl")
	require.NoError(t, os.Link(r.path("conv-a"), link))
	for name, change := range map[string]func(*sessionfeed.Conversation){
		"path":    func(c *sessionfeed.Conversation) { c.Path = link },
		"harness": func(c *sessionfeed.Conversation) { c.Harness = harness.ID(agentkind.Codex) },
	} {
		convs := append([]sessionfeed.Conversation(nil), held.convs...)
		_, ok, err := r.cache.readOn(context.Background(), held, convs)
		require.NoError(t, err)
		require.True(t, ok)
		change(&convs[0])
		_, ok, err = r.cache.readOn(context.Background(), held, convs)
		require.NoError(t, err)
		assert.False(t, ok, name)
	}
}
