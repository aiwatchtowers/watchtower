package sessionagent

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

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
		{"agent says nothing", a(r.agentRecord("q1", textBlock("No response requested.")))},
		{"agent says nothing again", a(r.agentRecord("q2", textBlock("No response requested.")))},
		{"the silent answer grows into a text", a(r.agentRecord("q2", textBlock("No response requested. But look at this")))},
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
		{"second conversation starts with a silent answer", b(r.agentRecord("q3", textBlock("No response requested.")))},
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
	assert.Nil(t, entryByID(es, "q1"), "a silent answer is not shown")
	assert.Nil(t, entryByID(es, "q3"), "a silent answer is not shown")
	assert.Equal(t, "No response requested. But look at this", entryByID(es, "q2").Text)
	assert.Equal(t, "the second report", entryByID(es, "agent1").Subagent.ParentReport)
	assert.Equal(t, "no such session", entryByID(es, "send2").Peer.Error)
	assert.Equal(t, int64(12), entryByID(es, "start1").Peer.SessionID)
	assert.Equal(t, "Found three things.", entryByID(es, "u12").Task.Result)
	assert.Equal(t, "Which colour?", entryByID(es, "u13").Title)
	assert.Equal(t, entryByID(es, "v1").At, entryByID(es, "conv-b:sep").At, "the separator has the time of the first entry shown")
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
		// Control bytes, which a transcript cannot hold in a string, are no
		// hex digits: 0x13 is not '3'.
		"\\u00\x13\x10": false, "\\u007\x14": false,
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

	held := r.cache.get(r.id)
	_, err := r.cache.Read(&endsAfterLock{Context: context.Background()}, r.d, r.id, r.env)
	require.ErrorIs(t, err, context.Canceled, "a whole read would give the file's error")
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

// tick gives the cache a clock that moves a second at each look.
func (r *cacheRig) tick() {
	var seconds atomic.Int64
	r.cache.now = func() time.Time { return time.Unix(seconds.Add(1), 0) }
}

// session adds another Claude session beside the rig's, in conversation conv
// with one owner line of text.
func (r *cacheRig) session(conv, text string) int64 {
	r.t.Helper()
	res, err := r.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id)
		SELECT project_id, kind, title, folder_path, ? FROM terminal_sessions WHERE id = ?`, conv, r.id)
	require.NoError(r.t, err)
	id, err := res.LastInsertId()
	require.NoError(r.t, err)
	r.write(conv, r.userRecord("u-"+conv, text))
	return id
}

// sessions is n sessions, the rig's own first; session i is in "conv-i".
func (r *cacheRig) sessions(n int) []int64 {
	r.t.Helper()
	r.use("conv-0")
	r.write("conv-0", r.userRecord("u-conv-0", "line"))
	ids := []int64{r.id}
	for i := 1; i < n; i++ {
		ids = append(ids, r.session(fmt.Sprintf("conv-%d", i), "line"))
	}
	return ids
}

func (r *cacheRig) readID(id int64) []sessionfeed.Entry {
	r.t.Helper()
	got, err := r.cache.Read(context.Background(), r.d, id, r.env)
	require.NoError(r.t, err)
	return got
}

// held is which of ids the cache holds.
func (r *cacheRig) held(ids []int64) []bool {
	out := make([]bool, len(ids))
	for i, id := range ids {
		out[i] = r.cache.get(id) != nil
	}
	return out
}

func (r *cacheRig) keepWarm(ctx context.Context) int {
	return r.cache.KeepWarm(ctx, r.d, r.env, func() bool { return false })
}

// once is a KeepWarm that stops after its first session: stop is asked twice
// for each, before the wait for its lock and after.
func (r *cacheRig) once() int {
	asked := 0
	return r.cache.KeepWarm(context.Background(), r.d, r.env, func() bool { asked++; return asked > 2 })
}

// park blocks the next read at the first piece it gives a parser, until the
// returned release. Call it inside the synctest bubble.
func (r *cacheRig) park() (release func()) {
	var armed atomic.Bool
	armed.Store(true)
	open, count := make(chan struct{}), r.cache.parsed
	r.cache.parsed = func(n int) {
		count(n)
		if armed.CompareAndSwap(true, false) {
			<-open
		}
	}
	release = sync.OnceFunc(func() { close(open) })
	r.t.Cleanup(release) // a failed test must not leave the read parked
	return release
}

type cacheResult struct {
	entries []sessionfeed.Entry
	err     error
}

// start is a Read of the rig's session in its own goroutine.
func (r *cacheRig) start(ctx context.Context) <-chan cacheResult {
	done := make(chan cacheResult, 1)
	go func() {
		es, err := r.cache.Read(ctx, r.d, r.id, r.env)
		done <- cacheResult{es, err}
	}()
	return done
}

func TestFeedCacheSessionBound(t *testing.T) {
	require.Equal(t, 8, FeedCacheMaxSessions)
	t.Run("the first read goes first", func(t *testing.T) {
		r := newCacheRig(t, string(agentkind.Claude), "conv-0")
		r.tick()
		ids := r.sessions(9)
		for _, id := range ids {
			r.readID(id)
		}
		assert.Equal(t, 8, r.cache.Len())
		assert.Equal(t, []bool{false, true, true, true, true, true, true, true, true}, r.held(ids))
	})
	t.Run("a read again keeps a session", func(t *testing.T) {
		r := newCacheRig(t, string(agentkind.Claude), "conv-0")
		r.tick()
		ids := r.sessions(9)
		for _, id := range ids[:8] {
			r.readID(id)
		}
		r.readID(ids[0])
		r.readID(ids[8])
		assert.Equal(t, []bool{true, false, true, true, true, true, true, true, true}, r.held(ids))
	})
	t.Run("a read in flight does not leave the cache over it", func(t *testing.T) {
		r := newCacheRig(t, string(agentkind.Claude), "conv-0")
		r.tick()
		ids := r.sessions(9)
		r.readID(ids[0])
		r.write("conv-0", r.userRecord("u2", "more"))
		synctest.Test(t, func(t *testing.T) {
			r.t = t
			release := r.park()
			done := r.start(context.Background())
			synctest.Wait()
			for _, id := range ids[1:] {
				r.readID(id)
			}
			require.Nil(t, r.cache.get(ids[0]), "pushed out while its read is parked")
			release()
			res := <-done
			require.NoError(t, res.err)
			assert.Len(t, res.entries, 2)
			assert.Equal(t, 8, r.cache.Len())
			assert.Equal(t, []bool{true, false, true, true, true, true, true, true, true}, r.held(ids))
		})
	})
}

func TestFeedCacheByteCap(t *testing.T) {
	require.Equal(t, 64<<20, FeedCacheMaxBytes)
	r := newCacheRig(t, string(agentkind.Claude), "conv-0")
	r.tick()
	ids := r.sessions(3)
	r.readID(ids[0])
	one := r.cache.get(ids[0]).size
	require.Positive(t, one)
	r.cache.maxBytes = 2 * one

	r.readID(ids[1])
	r.readID(ids[2])
	assert.Equal(t, []bool{false, true, true}, r.held(ids))
	r.readID(ids[1])
	r.readID(ids[0])
	assert.Equal(t, []bool{true, true, false}, r.held(ids), "the least recently opened goes first")

	big := r.session("conv-big", strings.Repeat("x", 3*one))
	es := r.readID(big)
	require.Len(t, es, 1)
	assert.Len(t, es[0].Text, 3*one)
	assert.Nil(t, r.cache.get(big), "larger than the cap alone")
	assert.Equal(t, []bool{true, true, false}, r.held(ids), "and it pushes nothing out")

	// A held feed that outgrows the cap goes.
	r.write("conv-1", r.userRecord("u2", strings.Repeat("y", 3*one)))
	assert.Len(t, r.readID(ids[1]), 2)
	assert.Equal(t, []bool{true, false, false}, r.held(ids))
}

// The size is of every text an entry holds, not of its own line alone.
func TestFeedCacheTextBytes(t *testing.T) {
	long := strings.Repeat("x", 100)
	for name, e := range map[string]sessionfeed.Entry{
		"text":          {Text: long},
		"title":         {Title: long},
		"parent report": {Subagent: &sessionfeed.SubagentRef{ParentReport: long}},
		"description":   {Subagent: &sessionfeed.SubagentRef{Description: long}},
		"peer error":    {Peer: &sessionfeed.PeerRef{Error: long}},
		"task result":   {Task: &sessionfeed.TaskRef{Result: long}},
		"task summary":  {Task: &sessionfeed.TaskRef{Summary: long}},
	} {
		assert.Equal(t, 100, textBytes([]sessionfeed.Entry{e}), name)
	}
}

func TestFeedCacheDeletedSession(t *testing.T) {
	for name, read := range map[string]func(r *cacheRig, id int64){
		"a read": func(r *cacheRig, id int64) {
			_, err := r.cache.Read(context.Background(), r.d, id, r.env)
			require.ErrorIs(r.t, err, db.ErrTerminalSessionNotFound)
		},
		"keep-warm": func(r *cacheRig, _ int64) { assert.Equal(r.t, 1, r.keepWarm(context.Background())) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newCacheRig(t, string(agentkind.Claude), "conv-0")
			ids := r.sessions(2)
			r.readID(ids[0])
			r.readID(ids[1])
			_, err := r.d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, ids[1])
			require.NoError(t, err)
			read(r, ids[1])
			assert.Equal(t, []bool{true, false}, r.held(ids))
		})
	}
}

func TestFeedCacheDropAll(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-0")
	ids := r.sessions(2)
	r.readID(ids[0])
	r.readID(ids[1])
	r.cache.DropAll()
	assert.Zero(t, r.cache.Len())
	_, n := r.read()
	assert.Equal(t, r.size("conv-0"), n)
	assert.Equal(t, 1, r.cache.Len(), "a read after it is held again")
}

// Review Focus 3: what was read before an unlink is not put back by a read
// that was under way.
func TestFeedCacheDropAllDuringARead(t *testing.T) {
	for _, held := range []bool{true, false} {
		t.Run(fmt.Sprintf("read, held before %v", held), func(t *testing.T) {
			r := newCacheRig(t, string(agentkind.Claude), "conv-a")
			r.write("conv-a", r.userRecord("u1", "one"))
			if held {
				r.read()
				r.write("conv-a", r.userRecord("u2", "two"))
			}
			want := r.whole()
			synctest.Test(t, func(t *testing.T) {
				r.t = t
				release := r.park()
				done := r.start(context.Background())
				synctest.Wait()
				queued := r.start(context.Background()) // waits, and began before too
				synctest.Wait()
				r.cache.DropAll()
				release()
				for _, ch := range []<-chan cacheResult{done, queued} {
					res := <-ch
					require.NoError(t, res.err)
					assert.Equal(t, want, res.entries)
				}
				assert.Zero(t, r.cache.Len())
				_, n := r.read()
				assert.Equal(t, r.size("conv-a"), n)
				assert.Equal(t, 1, r.cache.Len())
			})
		})
	}
	t.Run("keep-warm", func(t *testing.T) {
		r := newCacheRig(t, string(agentkind.Claude), "conv-a")
		r.write("conv-a", r.userRecord("u1", "one"))
		r.read()
		r.write("conv-a", r.userRecord("u2", "two"))
		synctest.Test(t, func(t *testing.T) {
			r.t = t
			release := r.park()
			done := make(chan int, 1)
			go func() { done <- r.keepWarm(context.Background()) }()
			synctest.Wait()
			r.cache.DropAll()
			release()
			assert.Equal(t, 1, <-done)
			assert.Zero(t, r.cache.Len())
			_, n := r.read()
			assert.Equal(t, r.size("conv-a"), n)
		})
	})
}

func TestFeedCacheSecondReaderWaits(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-a")
	r.write("conv-a", r.userRecord("u1", "one"))
	r.read()
	more := r.userRecord("u2", "two")
	r.write("conv-a", more)
	want := r.whole()
	synctest.Test(t, func(t *testing.T) {
		r.t = t
		held, before := r.cache.get(r.id), r.parsed
		release := r.park()
		first := r.start(context.Background())
		synctest.Wait()

		second := r.start(context.Background())
		warm := make(chan int, 1)
		go func() { warm <- r.keepWarm(context.Background()) }()
		ctx, cancel := context.WithCancel(context.Background())
		gone := r.start(ctx)
		synctest.Wait()
		assert.Empty(t, second, "waits for the first")
		if assert.Len(t, warm, 1, "keep-warm does not wait") {
			assert.Zero(t, <-warm, "it skipped the session")
		}

		cancel()
		require.ErrorIs(t, (<-gone).err, context.Canceled)
		assert.Same(t, held, r.cache.get(r.id))

		release()
		for _, ch := range []<-chan cacheResult{first, second} {
			res := <-ch
			require.NoError(t, res.err)
			assert.Equal(t, want, res.entries)
		}
		assert.Equal(t, len(more), r.parsed-before, "only the first parsed")
	})
}

func TestFeedCacheKeepWarmReadsOn(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-0")
	r.tick()
	ids := r.sessions(2)
	assert.Zero(t, r.keepWarm(context.Background()), "nothing held")
	r.readID(ids[0])
	r.readID(ids[1])
	zero, one := r.userRecord("late0", "go on"), r.userRecord("late1", "and on")
	r.write("conv-0", zero)
	r.write("conv-1", one)

	before := r.parsed
	assert.Equal(t, 2, r.keepWarm(context.Background()))
	assert.Equal(t, len(zero)+len(one), r.parsed-before)
	before = r.parsed
	assert.Len(t, r.readID(ids[0]), 2)
	assert.Len(t, r.readID(ids[1]), 2)
	assert.Zero(t, r.parsed-before)
}

// A keep-warm read is no open: it does not save a feed from the bound.
func TestFeedCacheKeepWarmIsNoOpen(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-0")
	r.tick()
	ids := r.sessions(9)
	for _, id := range ids[:8] {
		r.readID(id)
	}
	require.Equal(t, 1, r.once()) // session 0 alone, opened least recently
	r.readID(ids[8])
	assert.Equal(t, []bool{false, true, true, true, true, true, true, true, true}, r.held(ids))
}

func TestFeedCacheKeepWarmStops(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-0")
	r.tick()
	ids := r.sessions(2)
	r.readID(ids[0])
	r.readID(ids[1])
	zero, one := r.userRecord("late0", "go on"), r.userRecord("late1", "a longer line")
	r.write("conv-0", zero)
	r.write("conv-1", one)

	before := r.parsed
	assert.Zero(t, r.cache.KeepWarm(context.Background(), r.d, r.env, func() bool { return true }))
	assert.Zero(t, r.parsed-before)
	assert.Equal(t, 1, r.once())
	assert.Equal(t, len(zero), r.parsed-before, "the least recently warmed first")
	before = r.parsed
	assert.Equal(t, 1, r.once())
	assert.Equal(t, len(one), r.parsed-before, "then the one the last round left")
}

func TestFeedCacheKeepWarmFailureKeepsTheEntry(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-a")
	r.write("conv-a", r.userRecord("u1", "one"))
	r.tick()
	r.read()
	more := r.userRecord("u2", "two")
	r.write("conv-a", more)
	held := r.cache.get(r.id)
	kept := func(ctx context.Context, msg string) {
		t.Helper()
		assert.Zero(t, r.keepWarm(ctx), msg)
		assert.Same(t, held, r.cache.get(r.id), msg+": not sent back")
	}

	ended, cancel := context.WithCancel(context.Background())
	cancel()
	kept(ended, "ended before")

	midway, cancel := context.WithCancel(context.Background())
	count := r.cache.parsed
	r.cache.parsed = func(int) { cancel() }
	kept(midway, "ends in the parse")
	r.cache.parsed = count

	_, err := r.d.Exec(`UPDATE terminal_sessions SET kind = 'shell' WHERE id = ?`, r.id)
	require.NoError(t, err)
	assert.Zero(t, r.keepWarm(context.Background()))
	sent := r.cache.get(r.id)
	require.NotNil(t, sent)
	assert.Equal(t, held.files, sent.files)
	assert.Equal(t, held.raw, sent.raw)
	assert.Equal(t, held.opened, sent.opened)
	assert.True(t, sent.warmed.After(held.warmed), "sent back")
	held = sent
	_, err = r.d.Exec(`UPDATE terminal_sessions SET kind = 'claude' WHERE id = ?`, r.id)
	require.NoError(t, err)

	// A new conversation is probed before it is read: a context that ends
	// there does not say the feed needs a whole read.
	r.use("conv-b")
	r.write("conv-b", r.userRecord("v1", "new"))
	kept(&endsAfter{Context: context.Background(), free: 2}, "ends at the probe")

	assert.Equal(t, 1, r.keepWarm(context.Background()))
	_, n := r.read()
	assert.Zero(t, n)
}

// endsAfter is a context that ends after it was asked free times.
type endsAfter struct {
	context.Context //nolint:containedctx // a test double
	free            int
}

func (c *endsAfter) Err() error {
	if c.free--; c.free < 0 {
		return context.Canceled
	}
	return nil
}

func TestFeedCacheKeepWarmDropsInsteadOfAWholeRead(t *testing.T) {
	for name, change := range map[string]func(r *cacheRig){
		"replaced": func(r *cacheRig) {
			r.file("new", r.userRecord("w1", "another chat")+r.userRecord("w2", "its second line"))
			require.NoError(r.t, os.Rename(filepath.Join(r.dir, "new"), r.path("conv-a")))
		},
		"cut":     func(r *cacheRig) { require.NoError(r.t, os.Truncate(r.path("conv-a"), 0)) },
		"removed": func(r *cacheRig) { require.NoError(r.t, os.Remove(r.path("conv-a"))) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newCacheRig(t, string(agentkind.Claude), "conv-a")
			r.write("conv-a", r.userRecord("u1", "one"))
			r.read()
			change(r)
			before := r.parsed
			assert.Zero(t, r.keepWarm(context.Background()))
			assert.Zero(t, r.cache.Len())
			assert.Zero(t, r.parsed-before)
		})
	}
}

func TestAllHoldableStopsWhenTheContextEnds(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-a")
	r.write("conv-a", r.userRecord("u1", "one"))
	r.use("conv-b")
	r.write("conv-b", r.userRecord("v1", "two"))
	r.read()
	convs := r.cache.get(r.id).convs
	require.Len(t, convs, 2)
	ok, err := allHoldable(context.Background(), convs)
	require.NoError(t, err)
	assert.True(t, ok)
	ok, err = allHoldable(&endsAfter{Context: context.Background(), free: 1}, convs)
	require.NoError(t, err)
	assert.False(t, ok, "between two probes")
}

// A transcript that cannot be looked at says nothing of the feed: the entry
// stays for the next round.
func TestFeedCacheKeepWarmKeepsAFeedItCannotProbe(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	for name, conv := range map[string]string{"the last conversation": "conv-b", "an earlier one": "conv-a"} {
		t.Run(name, func(t *testing.T) {
			r := newCacheRig(t, string(agentkind.Claude), "conv-a")
			r.write("conv-a", r.userRecord("u1", "one"))
			r.use("conv-b")
			r.write("conv-b", r.userRecord("v1", "two"))
			r.read()
			more := r.userRecord("v2", "three")
			r.write("conv-b", more)
			require.NoError(t, os.Chmod(r.path(conv), 0))
			t.Cleanup(func() { _ = os.Chmod(r.path(conv), 0o600) })

			assert.Zero(t, r.keepWarm(context.Background()))
			assert.Equal(t, 1, r.cache.Len())
			_, err := r.cache.Read(context.Background(), r.d, r.id, r.env)
			require.ErrorIs(t, err, os.ErrPermission, "a Read still reads it whole")

			require.NoError(t, os.Chmod(r.path(conv), 0o600))
			_, n := r.read()
			assert.Equal(t, len(more), n)
		})
	}
}

// A session another read holds is left to that read: the round goes on to the
// others and waits for nothing.
func TestFeedCacheKeepWarmSkipsABusySession(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-0")
	r.tick()
	ids := r.sessions(3)
	for _, id := range ids {
		r.readID(id) // the rig's own session is the least recently warmed
	}
	one, two := r.userRecord("late1", "go on"), r.userRecord("late2", "and on")
	r.write("conv-0", r.userRecord("late0", "busy"))
	r.write("conv-1", one)
	r.write("conv-2", two)
	synctest.Test(t, func(t *testing.T) {
		r.t = t
		release := r.park()
		busy := r.start(context.Background())
		synctest.Wait()
		before := r.parsed
		warm := make(chan int, 1)
		go func() { warm <- r.keepWarm(context.Background()) }()
		synctest.Wait()
		require.Len(t, warm, 1, "waits for the busy session")
		assert.Equal(t, 2, <-warm)
		assert.Equal(t, len(one)+len(two), r.parsed-before)

		release()
		require.NoError(t, (<-busy).err)
		assert.Equal(t, 3, r.keepWarm(context.Background()), "the session is free again")
	})
}

// Sessions opened at one instant go by their ids, never the one being stored.
func TestFeedCacheEvictionOfATie(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-0")
	r.cache.now = func() time.Time { return time.Unix(1, 0) }
	ids := r.sessions(9)
	for range 10 {
		r.cache.DropAll()
		for _, id := range ids {
			r.readID(id)
		}
		require.Equal(t, []bool{false, true, true, true, true, true, true, true, true}, r.held(ids))
	}
	// The lowest id is stored last: another one goes for it.
	r.cache.DropAll()
	for _, id := range append(ids[1:], ids[0]) {
		r.readID(id)
	}
	assert.Equal(t, []bool{true, false, true, true, true, true, true, true, true}, r.held(ids))
}

// A session whose keep-warm read fails goes to the back of the round.
func TestFeedCacheKeepWarmFailureDoesNotStarveTheRest(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-0")
	r.tick()
	ids := r.sessions(2)
	r.readID(ids[0])
	r.readID(ids[1])
	_, err := r.d.Exec(`UPDATE terminal_sessions SET kind = 'shell' WHERE id = ?`, ids[0])
	require.NoError(t, err)
	more := r.userRecord("late1", "go on")
	r.write("conv-1", more)

	before := r.parsed
	assert.Zero(t, r.once())
	assert.Equal(t, 1, r.once())
	assert.Equal(t, len(more), r.parsed-before)
	assert.Equal(t, []bool{true, true}, r.held(ids))
}

func TestFeedCacheKeepWarmAppliesTheBound(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-0")
	r.tick()
	ids := r.sessions(3)
	total := 0
	for _, id := range ids {
		r.readID(id)
		total += r.cache.get(id).size
	}
	r.cache.maxBytes = total + 100
	r.write("conv-1", r.userRecord("late", strings.Repeat("x", 100)))

	assert.Equal(t, 3, r.keepWarm(context.Background()))
	require.Equal(t, []bool{false, true, true}, r.held(ids))
	assert.LessOrEqual(t, r.cache.get(ids[1]).size+r.cache.get(ids[2]).size, r.cache.maxBytes)
}

// What was read least recently is warmed first, whatever its id.
func TestFeedCacheKeepWarmGoesByTheReads(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-0")
	r.tick()
	ids := r.sessions(2)
	r.readID(ids[1])
	r.readID(ids[0])
	r.write("conv-0", r.userRecord("late0", "go on"))
	one := r.userRecord("late1", "a longer line")
	r.write("conv-1", one)

	before := r.parsed
	assert.Equal(t, 1, r.once())
	assert.Equal(t, len(one), r.parsed-before)
}

func TestFeedCacheKeepWarmWithNoStop(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-a")
	r.write("conv-a", r.userRecord("u1", "one"))
	r.read()
	assert.Equal(t, 1, r.cache.KeepWarm(context.Background(), r.d, r.env, nil))
}

// An entry removed while a keep-warm read of it fails is not put back.
func TestFeedCacheKeepWarmFailureDoesNotUndoARemoval(t *testing.T) {
	for name, remove := range map[string]func(r *cacheRig, other int64){
		"DropAll": func(r *cacheRig, _ int64) { r.cache.DropAll() },
		"the bound": func(r *cacheRig, other int64) {
			r.cache.maxBytes = r.cache.get(r.id).size
			r.readID(other)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCacheRig(t, string(agentkind.Claude), "conv-0")
			ids := r.sessions(2)
			r.tick()
			r.readID(ids[0])
			_, err := r.d.Exec(`UPDATE terminal_sessions SET kind = 'shell' WHERE id = ?`, ids[0])
			require.NoError(t, err)

			// The first use of the clock is the stamp of the failed read.
			clock := r.cache.now
			r.cache.now = func() time.Time {
				r.cache.now = clock
				remove(r, ids[1])
				return clock()
			}
			assert.Zero(t, r.keepWarm(context.Background()))
			assert.Nil(t, r.cache.get(ids[0]))
		})
	}
}

// onFirstErr runs do the first time Err is asked.
type onFirstErr struct {
	context.Context //nolint:containedctx // a test double
	do              func()
}

func (c *onFirstErr) Err() error {
	if do := c.do; do != nil {
		c.do = nil
		do()
	}
	return c.Context.Err()
}

// A keep-warm read that DropAll overtook stamps nothing, not even a feed read
// again since.
func TestFeedCacheKeepWarmFailureAfterDropAllStampsNothing(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-a")
	r.write("conv-a", r.userRecord("u1", "one"))
	r.tick()
	r.read()

	var again *heldFeed
	// warm first asks its context between its start and the session's lock.
	ctx := &onFirstErr{Context: context.Background(), do: func() {
		r.cache.DropAll()
		r.read()
		again = r.cache.get(r.id)
		_, err := r.d.Exec(`UPDATE terminal_sessions SET kind = 'shell' WHERE id = ?`, r.id)
		require.NoError(t, err)
	}}
	read, _ := r.cache.warm(ctx, r.d, r.id, r.env, func() bool { return false })
	assert.False(t, read)
	require.NotNil(t, again)
	assert.Same(t, again, r.cache.get(r.id))
}

// A transcript that is not there says the feed changed. feedOf lists no such
// file, so it goes missing between the listing and the read.
func TestReadOnOfAMissingTranscriptNeedsAWholeRead(t *testing.T) {
	for name, conv := range map[string]string{"the last conversation": "conv-b", "an earlier one": "conv-a"} {
		t.Run(name, func(t *testing.T) {
			r := newCacheRig(t, string(agentkind.Claude), "conv-a")
			r.write("conv-a", r.userRecord("u1", "one"))
			r.use("conv-b")
			r.write("conv-b", r.userRecord("v1", "two"))
			r.read()
			held := r.cache.get(r.id)
			require.Len(t, held.convs, 2)
			require.NoError(t, os.Remove(r.path(conv)))

			_, ok, err := r.cache.readOn(context.Background(), held, held.convs)
			require.NoError(t, err, "no probe error: KeepWarm drops the entry")
			assert.False(t, ok)
		})
	}
}

// A last transcript that is another file or cut is gone, whether it opens or
// not.
func TestFeedCacheKeepWarmDropsAnUnreadableReplacement(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	for name, change := range map[string]func(r *cacheRig){
		"replaced": func(r *cacheRig) {
			r.file("new", r.userRecord("w1", "another chat")+r.userRecord("w2", "its second line"))
			require.NoError(r.t, os.Rename(filepath.Join(r.dir, "new"), r.path("conv-a")))
		},
		"cut": func(r *cacheRig) { require.NoError(r.t, os.Truncate(r.path("conv-a"), 1)) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newCacheRig(t, string(agentkind.Claude), "conv-a")
			r.write("conv-a", r.userRecord("u1", "one"))
			r.read()
			change(r)
			require.NoError(t, os.Chmod(r.path("conv-a"), 0))
			t.Cleanup(func() { _ = os.Chmod(r.path("conv-a"), 0o600) })

			assert.Zero(t, r.keepWarm(context.Background()))
			assert.Zero(t, r.cache.Len())
		})
	}
}

// A stop seen once the lock is held ends the round.
func TestFeedCacheKeepWarmStopAfterTheLockEndsTheRound(t *testing.T) {
	r := newCacheRig(t, string(agentkind.Claude), "conv-0")
	r.tick()
	for _, id := range r.sessions(2) {
		r.readID(id)
	}
	r.write("conv-1", r.userRecord("late", "go on"))
	before, asked := r.parsed, 0
	assert.Zero(t, r.cache.KeepWarm(context.Background(), r.d, r.env, func() bool { asked++; return asked == 2 }))
	assert.Zero(t, r.parsed-before)
}
