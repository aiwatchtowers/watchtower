package opencode

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/sessionfeed"
)

const (
	feedConv   = "ses_0000"
	exportCall = "session export ses_0000 --standalone"
	childCall  = "session export ses_0001 --standalone"
)

// feedRig is one session's folder with a reader whose clock the test moves
// and whose CLI is the fake.
type feedRig struct {
	r    *reader
	at   time.Time
	c    sessionfeed.Conversation
	bin  string
	path string

	timers []*fakeTimer
}

type fakeTimer struct {
	d       time.Duration
	fire    func()
	stopped bool
}

// idle is the end of every idle timer still set.
func (g *feedRig) idle() {
	for _, t := range g.timers {
		if !t.stopped {
			t.fire()
		}
	}
	g.timers = nil
}

func (g *feedRig) after(d time.Duration, f func()) func() {
	t := &fakeTimer{d: d, fire: f}
	g.timers = append(g.timers, t)
	return func() { t.stopped = true }
}

// slow makes every export take d of the test's clock.
func (g *feedRig) slow(d time.Duration) {
	g.r.bound = func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		g.at = g.at.Add(d)
		return context.WithCancel(ctx)
	}
}

func newFeedRig(t *testing.T, script opencodetest.Script) *feedRig {
	t.Helper()
	g := &feedRig{at: time.Unix(1_800_000_000, 0), bin: opencodetest.FakeBinary(t, script)}
	dir := filepath.Join(t.TempDir(), "sessions", "12", "opencode")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	g.path = filepath.Join(dir, logName)
	env := envFor(g.bin)
	g.c = sessionfeed.Conversation{AgentSessionID: feedConv, Path: g.path, Harness: ID, Env: &env}
	g.r = newReader()
	g.r.now = func() time.Time { return g.at }
	g.r.pause = func(context.Context, time.Duration) error { return nil }
	g.r.after = g.after
	g.r.login = func() []string { return nil }
	return g
}

func (g *feedRig) write(t *testing.T, lines ...string) {
	t.Helper()
	require.NoError(t, os.WriteFile(g.path, []byte(strings.Join(lines, "")), 0o600))
}

func (g *feedRig) add(t *testing.T, lines ...string) {
	t.Helper()
	f, err := os.OpenFile(g.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = f.WriteString(strings.Join(lines, ""))
	require.NoError(t, err)
	require.NoError(t, f.Close())
}

func (g *feedRig) read(t *testing.T, after *sessionfeed.Cursor) *sessionfeed.Result {
	t.Helper()
	res, err := g.r.read(t.Context(), g.c, after)
	require.NoError(t, err)
	return res
}

// restart is the reader of another process.
func (g *feedRig) restart() {
	r := newReader()
	r.now, r.pause, r.timeout, r.limit, r.bound, r.after, r.login = g.r.now, g.r.pause, g.r.timeout, g.r.limit, g.r.bound, g.r.after, g.r.login
	g.r = r
}

func cursorOf(res *sessionfeed.Result) *sessionfeed.Cursor {
	return &sessionfeed.Cursor{Conv: feedConv, Offset: res.Offset, Mark: res.Mark}
}

// recorded is the durable events of a recorded probe file, as the plugin
// logs them: one line each.
func recorded(t *testing.T, name string) []string {
	t.Helper()
	var out []string
	for line := range strings.SplitSeq(strings.TrimSpace(golden(t, name)), "\n") {
		var rec struct {
			Kind string
			Data json.RawMessage
		}
		require.NoError(t, json.Unmarshal([]byte(line), &rec))
		if rec.Kind == "event" && strings.Contains(string(rec.Data), `"durable"`) {
			out = append(out, string(rec.Data)+"\n")
		}
	}
	require.NotEmpty(t, out)
	return out
}

// ev is one made log line of the test's conversation.
func ev(seq int64, kind, data string) string {
	version := 1
	if kind == "session.tool.success" || kind == "session.tool.failed" {
		version = 2
	}
	return evOf(feedConv, seq, version, kind, data)
}

func evOf(conv string, seq int64, version int, kind, data string) string {
	return fmt.Sprintf(`{"id":"evt_%d","created":%d,"type":%q,"durable":{"aggregateID":%q,"seq":%d,"version":%d},"data":%s}`+"\n",
		seq, 1_797_275_000_000+seq*1000, kind, conv, seq, version, data)
}

func typed(seq int64, id, text string) string {
	return ev(seq, "session.inbox.enqueued", fmt.Sprintf(`{"inboxID":%q,"item":{"type":"user","payload":{"text":%q,"files":[],"agents":[]}}}`, id, text))
}

func said(seq int64, id, text string) string {
	return ev(seq, "session.text.ended", fmt.Sprintf(`{"assistantMessageID":%q,"ordinal":0,"text":%q}`, id, text))
}

func texts(res *sessionfeed.Result) []string {
	out := []string{}
	for _, e := range res.Entries {
		s := e.Text
		if e.Subagent != nil {
			s = e.Subagent.Description + "/" + e.Subagent.Status
		} else if e.Title != "" {
			s = e.Title
		}
		out = append(out, string(e.Kind)+": "+s)
	}
	return out
}

func exportOf(messages ...string) string {
	return `{"info":{"id":"ses_0000"},"messages":[` + strings.Join(messages, ",") + `]}`
}

func exportSaid(id, text string) string {
	return fmt.Sprintf(`{"id":%q,"type":"assistant","time":{"created":1797275000000,"completed":1797275000001},"content":[{"type":"text","text":%q}]}`, id, text)
}

// exportSaying is an answer that is still being written.
func exportSaying(id, text string) string {
	return fmt.Sprintf(`{"id":%q,"type":"assistant","time":{"created":1797275000000},"content":[{"type":"text","text":%q}]}`, id, text)
}

func exportTyped(id, text string) string {
	return fmt.Sprintf(`{"id":%q,"type":"user","time":{"created":1797275000000},"text":%q,"files":[],"agents":[]}`, id, text)
}

const readable = "event: OpenCode's transcript is readable again"

const problem = "event: Couldn't read OpenCode's transcript"

func TestOpenCodeFeedMapsTheRecordedLog(t *testing.T) {
	g := newFeedRig(t, nil)
	g.write(t, recorded(t, "L0-2-plugin-events.jsonl")...)
	res := g.read(t, nil)
	require.Len(t, res.Entries, 2)
	assert.Equal(t, sessionfeed.KindOwner, res.Entries[0].Kind)
	assert.Equal(t, "msg_0000", res.Entries[0].ID)
	assert.Equal(t, sessionfeed.KindAgent, res.Entries[1].Kind)
	assert.Equal(t, "msg_0002:0", res.Entries[1].ID)
	assert.Equal(t, feedConv, res.Entries[1].Conversation)
	assert.False(t, res.Entries[1].At.IsZero())
	assert.Empty(t, res.Unknown)
	assert.Zero(t, res.Skipped)
	st, err := os.Stat(g.path)
	require.NoError(t, err)
	assert.Equal(t, st.Size(), res.Offset)

	g.write(t, recorded(t, "L0-13-idle-prompt.jsonl")...)
	g.restart()
	res = g.read(t, nil)
	assert.Equal(t, []string{"owner: Say the single word hi.", "agent: hi",
		"watchtower: Now say the single word bye.", "agent: bye"}, texts(res),
		"a prompt with neither files nor agents came through the API, not from the owner's keyboard")
	assert.Empty(t, opencodetest.Calls(t, g.bin), "a whole log needs no export")
}

func TestOpenCodeFeedPartialLine(t *testing.T) {
	g := newFeedRig(t, nil)
	g.c.Env = nil
	last := said(18, "msg_2", "done")
	g.write(t, typed(16, "msg_1", "go"), ev(17, "session.execution.started", `{}`), last[:len(last)/2])
	res := g.read(t, nil)
	assert.Equal(t, []string{"owner: go"}, texts(res))
	g.add(t, last[len(last)/2:])
	assert.Equal(t, []string{"agent: done"}, texts(g.read(t, cursorOf(res))))
	assert.Equal(t, []string{"owner: go", "agent: done"}, texts(g.read(t, nil)), "the cached chat reads on too")

	// The plugin ends a half line its predecessor left before it appends.
	g.write(t, typed(16, "msg_1", "go"), last[:20]+"\n", ev(17, "session.execution.started", `{}`), last)
	g.restart()
	res = g.read(t, nil)
	assert.Equal(t, []string{"owner: go", "agent: done"}, texts(res))
	assert.Equal(t, 1, res.Skipped)
	assert.Empty(t, opencodetest.Calls(t, g.bin))
}

// Each odd line costs itself, never a panic, an error or more than the one
// export every chat that is read on gets.
func TestOpenCodeFeedOddLines(t *testing.T) {
	long := `{"type":"session.text.ended","x":"` + strings.Repeat("a", sessionfeed.MaxLineBytes) + "\"}\n"
	for name, line := range map[string]string{
		"not json":              "{{{\n",
		"empty":                 "\n",
		"null":                  "null\n",
		"another shape":         `{"type":7,"durable":"x"}` + "\n",
		"negative seq":          ev(-4, "session.text.ended", `{}`),
		"no data":               ev(17, "session.text.ended", `null`),
		"data of another shape": ev(17, "session.text.ended", `[1]`),
		"an id that is a path":  said(17, "../../x", "no"),
		"time past the years":   strings.Replace(ev(17, "session.execution.started", `{}`), `"created":`, `"created":99999`, 1),
		"unknown type":          ev(17, "session.new.thing", `{}`),
		"another session":       evOf("ses_9999", 700, 1, "session.text.ended", `{"assistantMessageID":"msg_8","text":"no"}`),
		"over-long line":        long,
		"a huge seq":            ev(1<<52, "session.execution.started", `{}`),
		"a seq past any count":  ev(1<<62, "session.execution.started", `{}`),
	} {
		t.Run(name, func(t *testing.T) {
			g := newFeedRig(t, opencodetest.Script{exportCall: {Stdout: exportOf(exportTyped("msg_1", "go"), exportSaid("msg_2", "done"))}})
			g.write(t, typed(16, "msg_1", "go"), line, said(17, "msg_2", "done"))
			res := g.read(t, nil)
			_, err := json.Marshal(res.Entries)
			require.NoError(t, err)
			for range 6 {
				g.read(t, nil)
				res = g.read(t, cursorOf(res))
				g.at = g.at.Add(rereadEvery / 2)
			}
			assert.Len(t, opencodetest.Calls(t, g.bin), 1)
			assert.Equal(t, []string{"owner: go", "agent: done"}, texts(g.read(t, nil)))
		})
	}
}

func TestOpenCodeFeedSeqGapRereads(t *testing.T) {
	whole := []string{typed(16, "msg_1", "go"), said(17, "msg_2", "one"), said(18, "msg_3", "two")}
	export := opencodetest.Script{exportCall: {Stdout: exportOf(exportSaid("msg_2", "one"), exportSaid("msg_x", "lost"), exportSaid("msg_3", "two"))}}
	rebuilt := []string{"agent: one", "agent: lost", "agent: two"}

	t.Run("a gap", func(t *testing.T) {
		g := newFeedRig(t, export)
		g.write(t, whole[0], said(17, "msg_2", "one"))
		res := g.read(t, nil)
		g.add(t, said(20, "msg_3", "two"))
		res = g.read(t, cursorOf(res))
		joined := append([]string{"owner: go"}, rebuilt...)
		assert.Equal(t, joined, texts(res), "the export misses the prompt, the log has it")
		assert.False(t, res.Partial)
		assert.True(t, res.Replaced)
		g.add(t, said(21, "msg_4", "three"))
		g.at = g.at.Add(rereadEvery / 2)
		res = g.read(t, cursorOf(res))
		assert.Equal(t, []string{"agent: three"}, texts(res), "the log is read on from where the export left it")
		for range 10 {
			g.at = g.at.Add(rereadEvery / 2)
			res = g.read(t, cursorOf(res))
			assert.Empty(t, res.Entries)
		}
		assert.Equal(t, append(slices.Clone(joined), "agent: three"), texts(g.read(t, nil)))
		assert.Equal(t, []string{exportCall}, opencodetest.Calls(t, g.bin))
	})
	t.Run("the log starts mid-conversation", func(t *testing.T) {
		g := newFeedRig(t, export)
		g.write(t, said(72, "msg_3", "two"))
		assert.Equal(t, rebuilt, texts(g.read(t, nil)))
		assert.Equal(t, []string{exportCall}, opencodetest.Calls(t, g.bin))
	})
	t.Run("no log", func(t *testing.T) {
		g := newFeedRig(t, export)
		assert.Equal(t, rebuilt, texts(g.read(t, nil)))
		assert.Equal(t, rebuilt, texts(g.read(t, nil)))
		assert.Len(t, opencodetest.Calls(t, g.bin), 1)
		g.at = g.at.Add(rereadEvery)
		g.read(t, nil)
		assert.Len(t, opencodetest.Calls(t, g.bin), 2, "a chat only the export has is read again once a minute")
	})
	t.Run("shorter than the cursor", func(t *testing.T) {
		g := newFeedRig(t, export)
		g.write(t, whole...)
		res := g.read(t, nil)
		g.write(t, whole[0])
		g.restart()
		res = g.read(t, cursorOf(res))
		assert.ElementsMatch(t, append([]string{"owner: go"}, rebuilt...), texts(res))
		assert.True(t, res.Replaced)
		assert.Len(t, opencodetest.Calls(t, g.bin), 1)
	})
	t.Run("the log is a link", func(t *testing.T) {
		g := newFeedRig(t, export)
		other := filepath.Join(t.TempDir(), "other")
		require.NoError(t, os.WriteFile(other, []byte(whole[0]), 0o600))
		require.NoError(t, os.Symlink(other, g.path))
		assert.Equal(t, rebuilt, texts(g.read(t, nil)))
	})
	for name, step := range map[string]opencodetest.Step{
		"a session that never started": {Stderr: "Session not found: ses_0000\n", Exit: 1},
		"an export without messages":   {Stdout: exportOf()},
	} {
		t.Run(name, func(t *testing.T) {
			g := newFeedRig(t, opencodetest.Script{exportCall: step})
			res := g.read(t, nil)
			for i := range 3 {
				assert.Empty(t, res.Entries)
				assert.False(t, res.Partial)
				assert.Len(t, opencodetest.Calls(t, g.bin), i+1, "one look a minute, for as long as nothing is there")
				g.at = g.at.Add(rereadEvery - time.Second)
				res = g.read(t, cursorOf(res))
				assert.Len(t, opencodetest.Calls(t, g.bin), i+1)
				g.at = g.at.Add(time.Second)
				g.restart()
				res = g.read(t, cursorOf(res))
			}
			env := envFor(opencodetest.FakeBinary(t, export))
			g.c.Env = &env
			g.at = g.at.Add(rereadEvery)
			res = g.read(t, cursorOf(res))
			assert.Equal(t, rebuilt, texts(res), "it started without a log")
			assert.True(t, res.Replaced)
		})
	}
	t.Run("no program may be started", func(t *testing.T) {
		g := newFeedRig(t, export)
		g.c.Env = nil
		g.write(t, whole[0], whole[2])
		res := g.read(t, nil)
		assert.Equal(t, []string{"owner: go", "agent: two", problem}, texts(res))
		assert.True(t, res.Partial)
		assert.Empty(t, opencodetest.Calls(t, g.bin))
	})
}

// A failed export keeps what is there, says so once, and is started again
// only a minute after its end.
func TestOpenCodeFeedExportFails(t *testing.T) {
	for name, step := range map[string]opencodetest.Step{
		"exits 1":                  {Stdout: exportOf(exportSaid("msg_9", "no")), Exit: 1},
		"half an answer":           {Stdout: exportOf(exportSaid("msg_9", "no"))[:60]},
		"no JSON":                  {Stdout: "Error: something\n"},
		"nothing":                  {},
		"another session":          {Stdout: `{"info":{"id":"ses_7777"},"messages":[]}`},
		"does not know the id":     {Stdout: "Session not found: ses_0000\n"},
		"more than the size limit": {Stdout: exportOf(exportSaid("msg_9", strings.Repeat("a", 5000)))},
	} {
		t.Run(name, func(t *testing.T) {
			g := newFeedRig(t, opencodetest.Script{exportCall: step})
			g.r.limit = 4096
			g.write(t, typed(16, "msg_1", "go"))
			res := g.read(t, nil)
			g.add(t, said(19, "msg_2", "after the gap"))
			res = g.read(t, cursorOf(res))
			assert.Equal(t, []string{"agent: after the gap", problem}, texts(res))
			assert.False(t, res.Replaced)
			assert.True(t, res.Partial)
			calls := func(n int) { t.Helper(); assert.Len(t, opencodetest.Calls(t, g.bin), n) }
			calls(1)
			for range 5 { // signals within the minute start nothing
				res = g.read(t, cursorOf(res))
				assert.Empty(t, res.Entries)
				g.restart() // another process has the minute from the cursor
			}
			calls(1)
			g.at = g.at.Add(rereadEvery)
			res = g.read(t, cursorOf(res))
			assert.NotContains(t, texts(res), problem, "said once")
			calls(2)
		})
	}
}

// A cursor that fits no more within a failed export's minute: the chat is
// read from the log there is, and the failure is not called over.
func TestOpenCodeFeedFailureOutlivesTheLog(t *testing.T) {
	g := newFeedRig(t, opencodetest.Script{exportCall: {Exit: 1}})
	g.write(t, typed(16, "msg_1", "go"), said(19, "msg_2", "late"))
	res := g.read(t, nil)
	g.restart()
	g.write(t, typed(0, "msg_3", "again"))
	for range 2 {
		res = g.read(t, cursorOf(res))
		assert.Subset(t, []string{"owner: again"}, texts(res))
		assert.True(t, res.Partial)
	}
	assert.Len(t, opencodetest.Calls(t, g.bin), 1)
	g.at = g.at.Add(rereadEvery)
	res = g.read(t, cursorOf(res))
	assert.Empty(t, res.Entries, "the second failure is not said again")
	assert.Len(t, opencodetest.Calls(t, g.bin), 2)
}

func TestOpenCodeFeedExportRecovers(t *testing.T) {
	g := newFeedRig(t, opencodetest.Script{exportCall: {Exit: 1}})
	g.write(t, typed(16, "msg_1", "go"), said(19, "msg_2", "late"))
	res := g.read(t, nil)
	require.Contains(t, texts(res), problem)
	id := res.Entries[len(res.Entries)-1].ID
	env := envFor(opencodetest.FakeBinary(t, opencodetest.Script{exportCall: {Stdout: exportOf(exportSaid("msg_2", "late"))}}))
	g.c.Env = &env
	g.at = g.at.Add(rereadEvery)
	res = g.read(t, cursorOf(res))
	last := res.Entries[len(res.Entries)-1]
	assert.Equal(t, id, last.ID)
	assert.Equal(t, "OpenCode's transcript is readable again", last.Title)
	assert.False(t, res.Partial)
	assert.False(t, res.Replaced, "the export has nothing the caller has not")
	assert.Equal(t, []string{"owner: go", "agent: late"}, texts(g.read(t, nil)))
}

func TestOpenCodeFeedExportHangs(t *testing.T) {
	t.Run("its own time ends it", func(t *testing.T) {
		g := newFeedRig(t, opencodetest.Script{exportCall: {Hang: true}})
		g.write(t, typed(16, "msg_1", "go"), said(19, "msg_2", "late"))
		timeout := make(chan struct{})
		g.r.bound = func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancelCause(ctx)
			go func() { <-timeout; cancel(context.DeadlineExceeded) }()
			return ctx, func() { cancel(nil) }
		}
		got := make(chan *sessionfeed.Result, 1)
		go func() {
			res, err := g.r.read(context.Background(), g.c, nil)
			assert.NoError(t, err)
			got <- res
		}()
		h := opencodetest.WaitHang(t, g.bin)
		close(timeout)
		assert.Equal(t, []string{"owner: go", "agent: late", problem}, texts(<-got))
		h.WaitGone()
	})
	t.Run("the caller leaves", func(t *testing.T) {
		g := newFeedRig(t, opencodetest.Script{exportCall: {Hang: true}})
		g.write(t, typed(16, "msg_1", "go"), said(19, "msg_2", "late"))
		ctx, cancel := context.WithCancel(t.Context())
		got := make(chan error, 1)
		go func() { _, err := g.r.read(ctx, g.c, nil); got <- err }()
		h := opencodetest.WaitHang(t, g.bin)
		cancel()
		assert.ErrorIs(t, <-got, context.Canceled)
		h.WaitGone()
		// The next read, at the same moment, owes nothing to the one that left.
		env := envFor(opencodetest.FakeBinary(t, opencodetest.Script{exportCall: {Stdout: exportOf(exportSaid("msg_2", "whole"))}}))
		g.c.Env = &env
		res := g.read(t, nil)
		assert.Equal(t, []string{"owner: go", "agent: whole"}, texts(res))
		assert.False(t, res.Partial)
	})
	t.Run("the caller of an empty chat leaves", func(t *testing.T) {
		g := newFeedRig(t, opencodetest.Script{exportCall: {Hang: true}})
		ctx, cancel := context.WithCancel(t.Context())
		got := make(chan error, 1)
		go func() { _, err := g.r.read(ctx, g.c, nil); got <- err }()
		h := opencodetest.WaitHang(t, g.bin)
		cancel()
		assert.ErrorIs(t, <-got, context.Canceled)
		h.WaitGone()
		mute := g.c
		mute.Env = nil
		res, err := g.r.read(t.Context(), mute, nil)
		require.NoError(t, err)
		assert.Equal(t, []string{problem}, texts(res), "a chat that may be there is not shown as an empty one")
		env := envFor(opencodetest.FakeBinary(t, opencodetest.Script{exportCall: {Stdout: exportOf(exportSaid("msg_2", "whole"))}}))
		g.c.Env = &env
		assert.Equal(t, []string{"agent: whole"}, texts(g.read(t, nil)))
	})
	t.Run("a child holds its output", func(t *testing.T) {
		g := newFeedRig(t, opencodetest.Script{exportCall: {Stdout: exportOf(exportSaid("msg_2", "late")), LeaveChild: true}})
		g.write(t, said(72, "msg_2", "late"))
		res, err := g.r.read(quick(t.Context()), g.c, nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"agent: late"}, texts(res))
		opencodetest.WaitChildGone(t, g.bin)
	})
}

// The export sees what the session's launch gives OpenCode, and none of
// Watchtower's own names: with WATCHTOWER_SESSION_ID the session's plugin
// would load as a second writer of the log.
func TestOpenCodeFeedExportEnvironment(t *testing.T) {
	g := newFeedRig(t, opencodetest.Script{exportCall: {Stdout: exportOf()}})
	t.Setenv("WATCHTOWER_SESSION_ID", "ses_0000")
	t.Setenv("OPENCODE_CONFIG_DIR", "/owner")
	t.Setenv("ACME_FROM", "process")
	g.r.login = func() []string {
		return []string{"ACME_FROM=login", "OPENCODE_CONFIG_DIR=/profile", "WATCHTOWER_X=1", "PWD=/x"}
	}
	g.read(t, nil)
	env := opencodetest.Environ(t, g.bin)
	assert.Contains(t, env, "OPENCODE_CONFIG_DIR="+filepath.Dir(g.path))
	assert.Contains(t, env, "ACME_FROM=login")
	for _, kv := range env {
		assert.False(t, strings.HasPrefix(kv, "WATCHTOWER_"), kv)
	}
	assert.NoFileExists(t, g.path)
}

func TestOpenCodeFeedLoginEnv(t *testing.T) {
	sh := filepath.Join(t.TempDir(), "sh")
	require.NoError(t, os.WriteFile(sh, []byte("#!/bin/sh\necho 'hello A=1'\nexport ACME='two\nlines'\nexec /bin/sh -c \"$3\"\n"), 0o700))
	assert.Contains(t, loginShellEnv(quick(t.Context()), sh), "ACME=two\nlines")
	assert.Empty(t, loginShellEnv(quick(t.Context()), "/usr/bin/false"))
}

func TestOpenCodeFeedUnsupportedFormat(t *testing.T) {
	const unsupported = "event: This OpenCode writes a chat format Watchtower does not know"
	g := newFeedRig(t, nil)
	g.write(t, typed(16, "msg_1", "go"),
		evOf(feedConv, 17, 9, "session.text.ended", `{"assistantMessageID":"msg_2","text":"x"}`),
		evOf(feedConv, 18, 9, "session.text.ended", `{"assistantMessageID":"msg_3","text":"y"}`), said(19, "msg_4", "known"))
	assert.Equal(t, []string{"owner: go", unsupported, "agent: known"}, texts(g.read(t, nil)))
	assert.Empty(t, opencodetest.Calls(t, g.bin))

	for name, out := range map[string]string{"another document": `{"version":3,"parts":[]}`, "no messages": `{"info":{"id":"ses_0000"}}`,
		"messages of another shape": `{"info":{"id":"ses_0000"},"messages":{"a":1}}`} {
		t.Run(name, func(t *testing.T) {
			g := newFeedRig(t, opencodetest.Script{exportCall: {Stdout: out}})
			g.write(t, said(72, "msg_4", "known"))
			res := g.read(t, nil)
			assert.Equal(t, []string{"agent: known", unsupported}, texts(res))
			assert.True(t, res.Partial)
		})
	}
}

func TestOpenCodeFeedLogTruncatedMarker(t *testing.T) {
	g := newFeedRig(t, opencodetest.Script{exportCall: {Stdout: exportOf(exportSaid("msg_2", "one"), exportSaid("msg_3", "past the log"))}})
	g.write(t, typed(16, "msg_1", "go"), said(17, "msg_2", "one"))
	res := g.read(t, nil)
	g.add(t, `{"truncated":true}`+"\n")
	res = g.read(t, cursorOf(res))
	assert.Equal(t, []string{"owner: go", "agent: one", "agent: past the log"}, texts(res), "the session switches to the export")
	for range 3 {
		res = g.read(t, cursorOf(res))
		assert.Empty(t, res.Entries)
	}
	assert.Len(t, opencodetest.Calls(t, g.bin), 1)
	g.at = g.at.Add(rereadEvery)
	g.restart()
	res = g.read(t, cursorOf(res))
	assert.Empty(t, res.Entries, "nothing new, nothing sent")
	assert.Len(t, opencodetest.Calls(t, g.bin), 2, "a full log is followed through the export, once a minute")
	g.exports(t, exportSaid("msg_2", "one"), exportSaid("msg_3", "past the log"), exportSaid("msg_4", "further"))
	g.at = g.at.Add(rereadEvery)
	res = g.read(t, cursorOf(res))
	assert.Equal(t, []string{"owner: go", "agent: one", "agent: past the log", "agent: further"}, texts(res))
	assert.True(t, res.Replaced)

	_, err := sessionfeed.LiveOf(g.c, false, g.at)
	assert.Error(t, err, "a full log says nothing about now")
}

func TestOpenCodeFeedCursorResume(t *testing.T) {
	log := []string{typed(16, "msg_1", "go"), said(17, "msg_2", "one"), ev(18, "session.execution.succeeded", `{}`)}
	export := opencodetest.Script{exportCall: {Stdout: exportOf(exportSaid("msg_9", "rebuilt"))}}
	resume := func(t *testing.T, g *feedRig, between func()) *sessionfeed.Result {
		t.Helper()
		env := g.c.Env
		g.c.Env = nil // these are about the log alone
		defer func() { g.c.Env = env }()
		g.write(t, log...)
		res := g.read(t, nil)
		between()
		g.restart()
		cur, err := sessionfeed.ParseCursor(cursorOf(res).String())
		require.NoError(t, err)
		return g.read(t, &cur)
	}
	t.Run("reads on", func(t *testing.T) {
		g := newFeedRig(t, export)
		res := resume(t, g, func() { g.add(t, typed(19, "msg_3", "more")) })
		assert.Equal(t, []string{"owner: more"}, texts(res))
		assert.Empty(t, opencodetest.Calls(t, g.bin))
	})
	t.Run("resume after PrepareSession", func(t *testing.T) {
		_, in := prepareHome(t)
		g := newFeedRig(t, export)
		dir, _ := prepare(t, in)
		g.path = filepath.Join(dir, logName)
		g.c.Path = g.path
		res := resume(t, g, func() { prepare(t, in); g.add(t, typed(19, "msg_3", "more")) })
		assert.Equal(t, []string{"owner: more"}, texts(res))
		assert.Empty(t, opencodetest.Calls(t, g.bin))
	})
	t.Run("a relaunch logs events again", func(t *testing.T) {
		g := newFeedRig(t, export)
		res := resume(t, g, func() { g.add(t, log[1], log[2], typed(19, "msg_3", "more")) })
		assert.Equal(t, []string{"agent: one", "owner: more"}, texts(res), "the same ids again")
		g.c.Env = nil
		assert.Equal(t, []string{"owner: go", "agent: one", "owner: more"}, texts(g.read(t, nil)))
		assert.Empty(t, opencodetest.Calls(t, g.bin))
	})
	for name, body := range map[string][]string{
		"offset past the end": {log[0]},
		"another seq there":   {log[0], said(17, "msg_2", "one"), ev(17, "session.execution.succeeded", `{}`)},
		"no log":              nil,
	} {
		t.Run(name, func(t *testing.T) {
			g := newFeedRig(t, export)
			g.write(t, log...)
			res := g.read(t, nil)
			func() {
				if body == nil {
					require.NoError(t, os.Remove(g.path))
					return
				}
				g.write(t, body...)
			}()
			g.restart()
			res = g.read(t, cursorOf(res))
			assert.Contains(t, texts(res), "agent: rebuilt")
			assert.Len(t, res.Entries, 1+min(len(body), 2), "with every entry of the log there is")
			assert.True(t, res.Replaced)
			assert.Empty(t, g.read(t, cursorOf(res)).Entries)
			assert.Len(t, opencodetest.Calls(t, g.bin), 1)
		})
	}
	for _, mark := range []string{"", "...", "1.2.3", "99999999999999999999.1.1.1", "-1.0.0.0", "18.999999.0.0", "18.0.99999999999.0"} {
		t.Run("mark "+strconv.Quote(mark), func(t *testing.T) {
			g := newFeedRig(t, export)
			g.write(t, log...)
			res := g.read(t, &sessionfeed.Cursor{Conv: feedConv, Offset: 30, Mark: mark})
			assert.ElementsMatch(t, []string{"owner: go", "agent: one", "agent: rebuilt"}, texts(res))
			for range 3 {
				res = g.read(t, cursorOf(res))
			}
			assert.Len(t, opencodetest.Calls(t, g.bin), 1)
		})
	}
}

// One read runs at a time; every signal during it shares exactly one more;
// the export's copy stands over the tail read before it.
func TestOpenCodeFeedSingleFlight(t *testing.T) {
	g := newFeedRig(t, opencodetest.Script{exportCall: {Stdout: exportOf(exportSaid("msg_2", "rebuilt"))}})
	g.write(t, typed(16, "msg_1", "go"), said(19, "msg_2", "tail"))
	entered, release := make(chan struct{}), make(chan struct{})
	runs := 0
	g.r.onRun = func() {
		if runs++; runs == 1 {
			close(entered)
			<-release
		}
	}
	joined := make(chan struct{}, 8)
	g.r.onJoin = func() { joined <- struct{}{} }
	got := make(chan []string, 8)
	call := func() {
		res, err := g.r.read(context.Background(), g.c, nil)
		assert.NoError(t, err)
		got <- texts(res)
	}
	go call()
	<-entered
	for range 5 {
		go call()
	}
	for range 6 {
		<-joined
	}
	close(release)
	for range 6 {
		assert.Equal(t, []string{"owner: go", "agent: rebuilt"}, <-got)
	}
	assert.Equal(t, 2, runs)
	assert.Len(t, opencodetest.Calls(t, g.bin), 1)
}

// A caller that may start no program does not keep the export from the ones
// it shares a read with.
func TestOpenCodeFeedSharedReadMayExport(t *testing.T) {
	g := newFeedRig(t, opencodetest.Script{exportCall: {Stdout: exportOf(exportSaid("msg_9", "rebuilt"))}})
	mute := g.c
	mute.Env = nil
	entered, release, once := make(chan struct{}), make(chan struct{}), sync.Once{}
	g.r.onRun = func() { once.Do(func() { close(entered); <-release }) }
	joined, got := make(chan struct{}, 3), make(chan []string, 3)
	g.r.onJoin = func() { joined <- struct{}{} }
	call := func(c sessionfeed.Conversation) {
		res, err := g.r.read(context.Background(), c, nil)
		assert.NoError(t, err)
		got <- texts(res)
	}
	go call(mute)
	<-entered
	<-joined
	for _, c := range []sessionfeed.Conversation{g.c, mute} {
		go call(c)
		<-joined
	}
	close(release)
	assert.ElementsMatch(t, [][]string{{problem}, {"agent: rebuilt"}, {"agent: rebuilt"}}, [][]string{<-got, <-got, <-got})
}

// A waiter that leaves does not take the read from the others.
func TestOpenCodeFeedOneWaiterLeaves(t *testing.T) {
	g := newFeedRig(t, nil)
	g.write(t, typed(16, "msg_1", "go"))
	entered, release := make(chan struct{}), make(chan struct{})
	runs := 0
	g.r.onRun = func() {
		if runs++; runs == 1 {
			close(entered)
			<-release
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	first := make(chan error, 1)
	go func() { _, err := g.r.read(ctx, g.c, nil); first <- err }()
	<-entered
	cancel()
	assert.ErrorIs(t, <-first, context.Canceled)
	second := make(chan []string, 1)
	go func() {
		res, err := g.r.read(context.Background(), g.c, nil)
		assert.NoError(t, err)
		second <- texts(res)
	}()
	close(release)
	assert.Equal(t, []string{"owner: go"}, <-second)
}

// The caller's entries are its own: the feed builder writes into them.
func TestOpenCodeFeedEntriesAreCopies(t *testing.T) {
	g := newFeedRig(t, opencodetest.Script{exportCall: {Stdout: golden(t, "L0-5-export-full.json")}})
	res := g.read(t, nil)
	for i := range res.Entries {
		res.Entries[i].Text = "changed"
		if s := res.Entries[i].Subagent; s != nil {
			s.Status = "changed"
		}
		if k := res.Entries[i].Task; k != nil {
			k.Result = "changed"
		}
	}
	b, err := json.Marshal(g.read(t, nil).Entries)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "changed")
}

func TestOpenCodeFeedLargeLogMapsOnlyNew(t *testing.T) {
	g := newFeedRig(t, nil)
	g.c.Env = nil
	var b strings.Builder
	b.WriteString(typed(16, "msg_1", "go"))
	const lines = 20_000
	for i := range int64(lines) {
		b.WriteString(said(17+i, "msg_2", "text"))
	}
	g.write(t, b.String())
	res := g.read(t, nil)
	assert.Equal(t, int64(lines+1), g.r.lines.Load())
	g.add(t, said(17+lines, "msg_3", "new"))
	g.r.lines.Store(0)
	assert.Len(t, g.read(t, nil).Entries, 3)
	assert.Equal(t, int64(1), g.r.lines.Load(), "the chat in memory reads only the new line")
	g.restart()
	assert.Equal(t, []string{"agent: new"}, texts(g.read(t, cursorOf(res))))
	assert.Equal(t, int64(1), g.r.lines.Load(), "so does a cursor in another process")
}

const (
	subCalled = `{"id":"call_1","name":"subagent","input":{"agent":"general","description":"List files","prompt":"ls"}}`
	subDone   = `{"id":"call_1","content":[],"metadata":{"sessionID":"ses_0001","status":"running"}}`
	subBack   = `{"inboxID":"msg_5","item":{"type":"synthetic","payload":{"text":"<background-result kind=\"subagent\" sessionID=\"ses_0001\" state=\"completed\" description=\"List files\">\nFound two.\n\nMore.\n</background-result>","metadata":{"source":"subagent","childID":"ses_0001","agent":"General","state":"completed"}}}}`
)

func TestOpenCodeFeedSubagents(t *testing.T) {
	g := newFeedRig(t, nil)
	g.c.Env = nil
	g.write(t, typed(16, "msg_1", "go"), ev(17, "session.execution.started", `{}`),
		ev(18, "session.tool.input.started", `{"id":"call_1","name":"subagent"}`), ev(19, "session.tool.called", subCalled),
		ev(20, "session.tool.success", subDone))
	res := g.read(t, nil)
	require.Len(t, res.Entries, 2)
	m := res.Entries[1]
	assert.Equal(t, "opencode:ses_0001", m.ID)
	assert.Equal(t, sessionfeed.SubagentRef{ToolUseID: "opencode:ses_0001", AgentID: "ses_0001", Type: "general",
		Description: "List files", Status: sessionfeed.StatusRunning, StartedAt: m.At}, *m.Subagent)
	live, err := sessionfeed.LiveOf(g.c, false, g.at)
	require.NoError(t, err)
	require.Len(t, live.Agents, 1)
	assert.Equal(t, sessionfeed.StatusRunning, live.Agents[0].Ref.Status)

	g.add(t, ev(21, "session.execution.succeeded", `{}`), ev(22, "session.inbox.enqueued", subBack))
	g.restart()
	on := g.read(t, cursorOf(res)) // the marker's own lines are before the cursor
	require.Len(t, on.Entries, 2)
	assert.Equal(t, m.ID, on.Entries[0].ID)
	assert.Equal(t, sessionfeed.StatusFinished, on.Entries[0].Subagent.Status)
	assert.Equal(t, "general", on.Entries[0].Subagent.Type)
	assert.Equal(t, m.At, on.Entries[0].At)
	task := on.Entries[1]
	assert.Equal(t, sessionfeed.EventTask, task.EventType)
	assert.Equal(t, "Found two.", task.Task.Result)
	assert.Equal(t, "agent", task.Task.Kind)
	assert.Equal(t, m.ID, task.Task.ToolUseID)
	whole := g.read(t, nil)
	assert.Equal(t, []string{"owner: go", "subagent: List files/finished", `event: Agent "List files" finished`}, texts(whole))
	live, err = sessionfeed.LiveOf(g.c, false, g.at)
	require.NoError(t, err)
	assert.Equal(t, sessionfeed.StatusFinished, live.Agents[0].Ref.Status)
	assert.False(t, live.TurnActive)
}

// The recorded export maps as the log does.
func TestOpenCodeFeedExportMapping(t *testing.T) {
	g := newFeedRig(t, opencodetest.Script{exportCall: {Stdout: golden(t, "L0-5-export-full.json")},
		childCall: {Stdout: golden(t, "L0-5-export-child.json")}})
	res := g.read(t, nil)
	var kinds []string
	for _, e := range res.Entries {
		kinds = append(kinds, string(e.Kind)+" "+e.ID)
	}
	assert.Contains(t, kinds, "owner msg_0003")
	assert.Contains(t, kinds, "subagent opencode:ses_0001")
	assert.Contains(t, kinds, "event msg_0008")
	assert.Contains(t, kinds, "agent msg_0009:0")
	assert.Empty(t, res.Unknown)
	for _, e := range res.Entries {
		if e.Subagent != nil {
			assert.Equal(t, sessionfeed.StatusFinished, e.Subagent.Status)
			assert.Equal(t, "List files in current directory", e.Subagent.Description)
		}
	}

	kid, err := g.r.subagent(t.Context(), g.c, "opencode:ses_0001")
	require.NoError(t, err)
	require.NotEmpty(t, kid.Entries)
	assert.Equal(t, sessionfeed.KindBrief, kid.Entries[0].Kind)
	assert.Equal(t, "ses_0001", kid.Entries[0].Conversation)

	other := g.c
	other.AgentSessionID = "ses_0002"
	none, err := g.r.subagent(t.Context(), other, "opencode:ses_0001")
	require.NoError(t, err)
	assert.Nil(t, none, "another conversation's child")
	for _, id := range []string{"toolu_1", "opencode:", "opencode:../x", "opencode:--help", "opencode:a b"} {
		none, err = g.r.subagent(t.Context(), g.c, id)
		require.NoError(t, err)
		assert.Nil(t, none, id)
	}
	assert.Equal(t, []string{exportCall, childCall}, opencodetest.Calls(t, g.bin))
}

func TestOpenCodeFeedSubagentUnknown(t *testing.T) {
	g := newFeedRig(t, opencodetest.Script{childCall: {Stdout: "Session not found: ses_0001\n"}})
	res, err := g.r.subagent(t.Context(), g.c, "opencode:ses_0001")
	require.NoError(t, err)
	assert.Nil(t, res)
}

func TestOpenCodeFeedLive(t *testing.T) {
	g := newFeedRig(t, nil)
	events := recorded(t, "L0-2-plugin-events.jsonl")
	i := slices.IndexFunc(events, func(s string) bool { return strings.Contains(s, "session.tool.called") })
	g.write(t, events[:i+1]...)
	live, err := sessionfeed.LiveOf(g.c, false, g.at)
	require.NoError(t, err)
	assert.True(t, live.TurnActive)
	require.NotNil(t, live.Current)
	assert.Equal(t, "Bash", live.Current.Tool)
	assert.NotEqual(t, "Bash", live.Current.Summary)
	g.write(t, events...)
	live, err = sessionfeed.LiveOf(g.c, false, g.at)
	require.NoError(t, err)
	assert.False(t, live.TurnActive)
	assert.Nil(t, live.Current)
	assert.NotNil(t, live.LastCompleted())
}

// sessionRow is a real database beside a session row of one OpenCode
// session, whose config folder exists.
func sessionRow(t *testing.T) (*db.DB, *db.TerminalSession, string) {
	t.Helper()
	ws := t.TempDir()
	d, err := db.Open(filepath.Join(ws, "acme.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	res, err := d.Exec(`INSERT INTO terminal_sessions (kind, title, folder_path, agent_session_id) VALUES ('opencode', 'T', '/tmp/acme', ?)`, feedConv)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	row, err := d.GetTerminalSession(id)
	require.NoError(t, err)
	dir := filepath.Join(ws, "sessions", strconv.FormatInt(id, 10), "opencode")
	return d, row, dir
}

func TestOpenCodeConversationsAreTheRowsLog(t *testing.T) {
	d, row, dir := sessionRow(t)
	env := envFor(filepath.Join(t.TempDir(), "none"))
	convs, err := adapter{}.Conversations(t.Context(), d, row.ID, "", "", env)
	require.NoError(t, err)
	assert.Empty(t, convs, "never prepared")
	all, err := adapter{}.AllConversations(t.Context(), d, row.ID, "", "", env)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Empty(t, all[0].Path)

	require.NoError(t, os.MkdirAll(dir, 0o700))
	convs, err = adapter{}.Conversations(t.Context(), d, row.ID, "", "", env)
	require.NoError(t, err)
	require.Len(t, convs, 1)
	assert.Equal(t, feedConv, convs[0].AgentSessionID)
	assert.Equal(t, ID, convs[0].Harness)
	assert.Equal(t, resolved(t, filepath.Join(dir, logName)), resolved(t, convs[0].Path))
	assert.NotNil(t, convs[0].Env)
	assert.True(t, convs[0].Pulled())

	feed, err := sessionfeed.BuildContext(t.Context(), writeLog(t, convs, typed(14, "msg_1", "go"), said(15, "msg_2", "done")), nil, nil)
	require.NoError(t, err)
	require.Len(t, feed.Entries, 2)
	assert.Equal(t, sessionfeed.KindOwner, feed.Entries[0].Kind)
	assert.Equal(t, "done", feed.Entries[1].Text)
}

func writeLog(t *testing.T, convs []sessionfeed.Conversation, lines ...string) []sessionfeed.Conversation {
	t.Helper()
	require.NoError(t, os.WriteFile(convs[0].Path, []byte(strings.Join(lines, "")), 0o600))
	return convs
}

// resolved is path with its folder's links followed (the temp folder has one).
func resolved(t *testing.T, path string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	require.NoError(t, err)
	return filepath.Join(dir, filepath.Base(path))
}

func TestOpenCodeSessionModelFromLog(t *testing.T) {
	d, row, dir := sessionRow(t)
	model := func() string {
		t.Helper()
		m, err := adapter{}.SessionModel(t.Context(), d, row, envFor(""))
		require.NoError(t, err)
		return m
	}
	step := func(conv string, seq int64, provider, id string) string {
		return evOf(conv, seq, 1, "session.step.started", fmt.Sprintf(`{"assistantMessageID":"msg_2","model":{"id":%q,"providerID":%q}}`, id, provider))
	}
	assert.Empty(t, model(), "never prepared")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	assert.Empty(t, model(), "no log")
	path := filepath.Join(dir, logName)
	log := func(lines ...string) {
		t.Helper()
		require.NoError(t, os.WriteFile(path, []byte(strings.Join(lines, "")), 0o600))
	}
	log(typed(14, "msg_1", "session.step.started"))
	assert.Empty(t, model(), "no step yet")
	log(step(feedConv, 15, "acme", "small"), step(feedConv, 16, "acme", "large"), step("ses_0009", 1, "acme", "other"),
		"junk session.step.started\n", ev(17, "session.step.started", `{"model":7}`), step(feedConv, 18, "", "nameless"),
		strings.TrimSuffix(step(feedConv, 19, "acme", "cut"), "\n"))
	assert.Equal(t, "acme/large", model(), "the last whole step of this conversation")
	require.NoError(t, os.Rename(path, path+".real"))
	require.NoError(t, os.Symlink(path+".real", path))
	assert.Empty(t, model(), "a link is no log")
}

// A main-thread read keeps the text of the log and says that the export, which
// had the rest, was not read.
func TestOpenCodeFeedMainReadExportFails(t *testing.T) {
	g := newFeedRig(t, opencodetest.Script{exportCall: {Exit: 1}})
	prev := theFeed
	theFeed = g.r
	t.Cleanup(func() { theFeed = prev })
	g.write(t, typed(16, "msg_1", "go"), said(19, "msg_2", "after the gap"))
	entries, err := sessionfeed.ReadMain(t.Context(), g.c)
	require.ErrorIs(t, err, sessionfeed.ErrPartial)
	assert.Contains(t, texts(&sessionfeed.Result{Entries: entries}), "agent: after the gap")
}
