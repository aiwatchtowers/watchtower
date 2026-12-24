package opencode

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"watchtower/internal/agentfiles"
	"watchtower/internal/sessionfeed"
)

const (
	exportTimeout = 15 * time.Second
	// rereadEvery is the least time between two exports of one chat, by when
	// they started and whatever came of them; the cursor carries it from one
	// process to the next.
	rereadEvery = time.Minute
	// kidEvery is the same for a subagent's chat, which only the export has.
	// Its processes share it through the stamp file.
	kidEvery = 10 * time.Second
	// stampName is beside the session's config folder; it is empty, its
	// time is what counts.
	stampName = "feed-export.stamp"
	maxChats  = 16
)

// errSubagent is a subagent's chat that could not be read.
var errSubagent = errors.New("couldn't read OpenCode's transcript of this agent")

// theFeed is the process's reader: a long-lived host's chats stay parsed in
// it, in memory only.
var theFeed = newReader()

// reader reads OpenCode chats: the plugin's event log, and OpenCode's own
// export where the log has a hole. It writes neither.
type reader struct {
	now     func() time.Time
	timeout time.Duration
	limit   int64
	bound   func(context.Context, time.Duration) (context.Context, context.CancelFunc)
	pause   func(context.Context, time.Duration) error
	lines   atomic.Int64 // log lines decoded
	onRun   func()       // a read of a whole chat starts; for tests
	onJoin  func()       // a caller waits for one; for tests

	mu    sync.Mutex
	chats map[string]*chat
	kids  map[string]*kid
}

func newReader() *reader {
	return &reader{now: time.Now, timeout: exportTimeout, limit: maxExport, bound: context.WithTimeout, pause: pause,
		onRun: func() {}, onJoin: func() {}, chats: map[string]*chat{}, kids: map[string]*kid{}}
}

func pause(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// read is c's entries after the cursor, all of them for nil.
func (r *reader) read(ctx context.Context, c sessionfeed.Conversation, after *sessionfeed.Cursor) (*sessionfeed.Result, error) {
	if !feedID.MatchString(c.AgentSessionID) {
		return &sessionfeed.Result{}, nil
	}
	if after == nil {
		return r.whole(ctx, request{c: c})
	}
	p, ok := positionOf(*after)
	f := openLog(c.Path)
	if f != nil {
		defer func() { _ = f.Close() }()
	}
	if !ok || !p.fits(f, c.AgentSessionID) {
		// The log is not the one the cursor was made from.
		return r.reread(ctx, request{c: c, force: true, exported: p.exported, failed: p.failed})
	}
	owed := p.owed
	m := newMapper(c.AgentSessionID)
	m.earlier = earlierIn(f, c.AgentSessionID, p.off)
	if err := p.scan(ctx, f, m, &r.lines); err != nil {
		return nil, err
	}
	if p.wants() && c.Env != nil && r.due(p.exported) {
		return r.reread(ctx, request{c: c, force: owed, exported: p.exported, failed: p.failed})
	}
	p.owed = p.owed || p.wants() && c.Env == nil
	return result(m, p), nil
}

// reread is the whole chat for a caller whose cursor cannot go on. One that
// was told of a failure (req.failed) is not told again, but of its end.
func (r *reader) reread(ctx context.Context, req request) (*sessionfeed.Result, error) {
	res, err := r.whole(ctx, req)
	if err != nil || !req.failed {
		return res, err
	}
	id := req.c.AgentSessionID + problemSuffix
	n := len(res.Entries)
	res.Entries = slices.DeleteFunc(res.Entries, func(e sessionfeed.Entry) bool { return e.ID == id })
	if n == len(res.Entries) && !res.Partial {
		res.Entries = append(res.Entries, sessionfeed.Entry{ID: id, Kind: sessionfeed.KindEvent, At: r.now().UTC(),
			Title: "OpenCode's transcript is readable again", Conversation: req.c.AgentSessionID})
	}
	return res, nil
}

const problemSuffix = ":feed-error"

// wants reports that only an export can complete what p's reader has: a hole
// in the log, a log that ended, or a chat it has nothing of.
func (p logPos) wants() bool {
	return p.owed || p.truncated || (p.seq < 0 && (p.exported == 0 || p.unlogged))
}

// due reports that an export last started at exported may be started again.
func (r *reader) due(exported int64) bool {
	since := r.now().Sub(time.Unix(exported, 0))
	return exported == 0 || since < 0 || since >= rereadEvery
}

// result is m's entries, as the caller's own copies.
func result(m *mapper, p logPos) *sessionfeed.Result {
	return copyOf(&sessionfeed.Result{Entries: m.entries, Offset: p.off, Mark: p.mark(), Skipped: m.skipped,
		Unknown: m.unknown, Partial: p.wants()})
}

func copyOf(of *sessionfeed.Result) *sessionfeed.Result {
	res := *of
	res.Entries = slices.Clone(of.Entries)
	for i := range res.Entries {
		if s := res.Entries[i].Subagent; s != nil {
			cp := *s
			res.Entries[i].Subagent = &cp
		}
		if t := res.Entries[i].Task; t != nil {
			cp := *t
			res.Entries[i].Task = &cp
		}
	}
	res.Unknown = maps.Clone(of.Unknown)
	return &res
}

// request is one read of a whole chat.
type request struct {
	c        sessionfeed.Conversation
	force    bool  // the caller's cursor did not fit: only an export settles it
	exported int64 // when the caller's cursor knows of an export
	failed   bool  // and that it was told of a failed one
}

// chat is one conversation read so far. One flight at a time changes it.
type chat struct {
	used          time.Time
	running, next *flight
	m             *mapper
	p             logPos
	failedAt      time.Time
	badFormat     bool
}

// flight is one read of the whole chat with everybody who waits for it.
type flight struct {
	req     request
	ctx     context.Context
	cancel  context.CancelFunc
	waiters int
	done    chan struct{}
	res     *sessionfeed.Result
	err     error
}

// whole reads the chat through its single flight: a caller that comes while
// one runs shares the next, which starts when that one ends. An export and
// the tail reads of a chat are thus never side by side, and the entries an
// export rebuilt replace the ones read before it.
func (r *reader) whole(ctx context.Context, req request) (*sessionfeed.Result, error) {
	r.mu.Lock()
	ch := r.chatOf(req.c)
	f, starts := ch.next, false
	if f == nil {
		f = &flight{done: make(chan struct{})}
		f.ctx, f.cancel = context.WithCancel(context.WithoutCancel(ctx)) //nolint:gosec // fly calls it when the flight ends
		if ch.running == nil {
			ch.running, starts = f, true
		} else {
			ch.next = f
		}
	}
	req.force = req.force || f.req.force
	req.exported = max(req.exported, f.req.exported)
	req.failed = req.failed || f.req.failed
	if req.c.Env == nil {
		req.c.Env = f.req.c.Env // one that may ask the CLI asks for all
	}
	f.req = req
	f.waiters++
	r.mu.Unlock()
	if starts {
		go r.fly(ch, f)
	}
	return r.wait(ctx, ch, f)
}

func (r *reader) wait(ctx context.Context, ch *chat, f *flight) (*sessionfeed.Result, error) {
	r.onJoin()
	select {
	case <-f.done:
		if f.err != nil {
			return nil, f.err
		}
		return copyOf(f.res), nil
	case <-ctx.Done():
		r.mu.Lock()
		if f.waiters--; f.waiters == 0 {
			f.cancel() // nobody waits: its export ends too
			if ch.next == f {
				ch.next = nil
			}
		}
		r.mu.Unlock()
		return nil, ctx.Err()
	}
}

// fly runs f, then the flight that gathered meanwhile, until none did.
func (r *reader) fly(ch *chat, f *flight) {
	for f != nil {
		r.onRun()
		f.res, f.err = r.run(f.ctx, ch, f.req)
		f.cancel()
		r.mu.Lock()
		close(f.done)
		ch.running, ch.next = ch.next, nil
		f = ch.running
		r.mu.Unlock()
	}
}

// chatOf is c's chat; the one idle longest makes room. r.mu is held.
func (r *reader) chatOf(c sessionfeed.Conversation) *chat {
	key := c.Path + "\x00" + c.AgentSessionID
	ch := r.chats[key]
	if ch == nil {
		if len(r.chats) >= maxChats {
			oldest := ""
			for k, o := range r.chats {
				if o.running == nil && (oldest == "" || o.used.Before(r.chats[oldest].used)) {
					oldest = k
				}
			}
			delete(r.chats, oldest)
		}
		ch = &chat{m: newMapper(c.AgentSessionID), p: start()}
		r.chats[key] = ch
	}
	ch.used = r.now()
	return ch
}

// run reads the log on and, when only an export has the rest and one is due,
// the export.
func (r *reader) run(ctx context.Context, ch *chat, req request) (*sessionfeed.Result, error) {
	c := req.c
	f := openLog(c.Path)
	if f != nil {
		defer func() { _ = f.Close() }()
	}
	if !ch.p.fits(f, c.AgentSessionID) {
		// Another log: it is read from its start over the entries there are,
		// which stand until an export replaces them.
		ch.p = logPos{seq: -1, exported: ch.p.exported, failed: ch.p.failed, owed: true}
	}
	if err := ch.p.scan(ctx, f, ch.m, &r.lines); err != nil {
		return nil, err
	}
	ch.p.owed = ch.p.owed || req.force
	if now := r.now().Unix(); req.exported > ch.p.exported && req.exported <= now {
		ch.p.exported = req.exported
	}
	if req.failed && ch.p.owed && !ch.p.failed {
		ch.p.failed, ch.failedAt = true, r.now().UTC() // another process's failure, not over yet
	}
	fetched := false // the export of this very read has all there is
	switch {
	case !ch.p.wants():
	case c.Env == nil:
		ch.p.owed = true
	case r.due(ch.p.exported):
		if err := r.rebuild(ctx, ch, c); err != nil {
			return nil, err
		}
		fetched = !ch.p.failed
	}
	res := result(ch.m, ch.p)
	res.Partial = res.Partial && !fetched
	if ch.p.failed {
		e := sessionfeed.Entry{Title: "Couldn't read OpenCode's transcript",
			Text: "Part of this chat may be missing here; the terminal has all of it. Watchtower tries again by itself."}
		if ch.badFormat {
			e = formatEntry()
		}
		e.ID, e.Kind, e.At, e.Conversation = c.AgentSessionID+problemSuffix, sessionfeed.KindEvent, ch.failedAt, c.AgentSessionID
		res.Entries = append(res.Entries, e)
	}
	return res, nil
}

// rebuild replaces ch's entries with the export's; a failed export leaves
// them. The log is read on from where it was before the export started, so
// what came meanwhile is mapped again onto the same ids. The error is ctx's.
func (r *reader) rebuild(ctx context.Context, ch *chat, c sessionfeed.Conversation) error {
	ch.p.exported = r.now().Unix()
	m := newMapper(c.AgentSessionID)
	_, err := r.export(ctx, *c.Env, filepath.Dir(c.Path), c.AgentSessionID, m)
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, errNoSession) && ch.p.seq < 0 && len(ch.m.entries) == 0:
		ch.p.owed, ch.p.failed = false, false // it has not started yet
	case err != nil:
		if !ch.p.failed {
			ch.failedAt = r.now().UTC()
		}
		ch.p.owed, ch.p.failed, ch.badFormat = true, true, errors.Is(err, errFormat)
	default:
		m.calls = ch.m.calls
		ch.m = m
		ch.p.owed, ch.p.failed = false, false
		ch.p.unlogged = ch.p.seq < 0 && len(m.entries) > 0
	}
	return nil
}

// kid is a subagent's chat as last exported, good for kidEvery.
type kid struct {
	at     time.Time
	parent string
	res    *sessionfeed.Result
	err    error
}

// subagent is the chat of the child session whose marker in c is id.
func (r *reader) subagent(ctx context.Context, c sessionfeed.Conversation, id string) (*sessionfeed.Result, error) {
	child, ok := strings.CutPrefix(id, markerPrefix)
	if !ok || !feedID.MatchString(child) || !feedID.MatchString(c.AgentSessionID) {
		return nil, nil
	}
	key := c.Path + "\x00" + child
	k := r.kidOf(key)
	if k == nil {
		if c.Env == nil {
			return nil, errSubagent
		}
		stamp := filepath.Join(filepath.Dir(filepath.Dir(c.Path)), stampName)
		if err := r.throttle(ctx, stamp); err != nil {
			return nil, err
		}
		if k = r.kidOf(key); k == nil {
			r.stamp(stamp)
			k = &kid{at: r.now()}
			m := newMapper(child)
			m.child = true
			info, err := r.export(ctx, *c.Env, filepath.Dir(c.Path), child, m)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if k.parent = info.ParentID; err != nil && !errors.Is(err, errNoSession) {
				k.err = errSubagent
			} else {
				k.res = result(m, start())
			}
			r.mu.Lock()
			maps.DeleteFunc(r.kids, func(_ string, o *kid) bool { return !r.fresh(o) })
			r.kids[key] = k
			r.mu.Unlock()
		}
	}
	switch {
	case k.err != nil:
		return nil, k.err
	case k.parent != c.AgentSessionID:
		return nil, nil // another conversation's
	}
	return copyOf(k.res), nil
}

func (r *reader) fresh(k *kid) bool {
	age := r.now().Sub(k.at)
	return age >= 0 && age < kidEvery
}

func (r *reader) kidOf(key string) *kid {
	r.mu.Lock()
	defer r.mu.Unlock()
	if k := r.kids[key]; k != nil && r.fresh(k) {
		return k
	}
	return nil
}

// throttle waits until kidEvery after the session's last subagent export, by
// the stamp. Only a file's time counts, and not one from the future.
func (r *reader) throttle(ctx context.Context, stamp string) error {
	st, err := os.Lstat(stamp)
	if err != nil || !st.Mode().IsRegular() {
		return nil //nolint:nilerr // no stamp: nothing to wait for
	}
	if age := r.now().Sub(st.ModTime()); age >= 0 && age < kidEvery {
		return r.pause(ctx, kidEvery-age)
	}
	return nil
}

// stamp notes the start of a subagent export. A new file each time: what
// the agent put in its place is never followed. One that cannot be written
// throttles nothing.
func (r *reader) stamp(path string) {
	_ = os.Remove(path)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return
	}
	now := syscall.NsecToTimeval(r.now().UnixNano())
	_ = syscall.Futimes(int(f.Fd()), []syscall.Timeval{now, now})
	_ = f.Close()
}

// PulledFeed: the module reads its chats itself (sessionfeed).

func (module) ReadConversation(ctx context.Context, c sessionfeed.Conversation, after *sessionfeed.Cursor) (*sessionfeed.Result, error) {
	return theFeed.read(ctx, c, after)
}

func (module) ReadSubagent(ctx context.Context, c sessionfeed.Conversation, id string) (*sessionfeed.Result, error) {
	return theFeed.subagent(ctx, c, id)
}

// errLogFull: the plugin stopped writing the log, so its end is not now.
var errLogFull = errors.New("OpenCode's event log is full")

// LiveLines reads the turn, its tool calls and its subagents from the log.
func (module) LiveLines(c sessionfeed.Conversation) func(line []byte) (sessionfeed.LiveEvent, error) {
	m := newMapper(c.AgentSessionID)
	var marked *sessionfeed.SubagentRef
	m.onMarker = func(ref sessionfeed.SubagentRef) { marked = &ref }
	return func(line []byte) (sessionfeed.LiveEvent, error) {
		var l logLine
		if json.Unmarshal(line, &l) != nil {
			return sessionfeed.LiveEvent{}, nil //nolint:nilerr // a bad line costs that line
		}
		if l.Truncated {
			return sessionfeed.LiveEvent{}, errLogFull
		}
		if _, ok := l.of(c.AgentSessionID); !ok {
			return sessionfeed.LiveEvent{}, nil
		}
		newest, mapped := eventVersions[l.Type]
		out := sessionfeed.LiveEvent{Known: mapped || slices.Contains(plainEvents, l.Type), At: at(l.Created)}
		if !mapped || l.Durable.Version > newest {
			return out, nil
		}
		marked = nil
		m.event(l)
		switch l.Type {
		case "session.execution.started":
			out.TurnStart = true
		case "session.execution.succeeded", "session.execution.failed", "session.execution.interrupted":
			out.TurnEnd = true
		case "session.tool.called":
			var d toolEvent
			if json.Unmarshal(l.Data, &d) == nil && d.ID != "" {
				name := first(m.calls[d.ID].name, "tool")
				if name == shellTool {
					name = "Bash"
				}
				out.Start = &sessionfeed.LiveAction{ID: d.ID, Tool: name, Summary: sessionfeed.ToolSummary(name, d.Input), StartedAt: out.At}
			}
		case "session.tool.success", "session.tool.failed":
			var d toolEvent
			if json.Unmarshal(l.Data, &d) == nil {
				out.Done = d.ID
			}
		}
		if marked != nil {
			out.Agent = &sessionfeed.LiveAgent{Ref: *marked, StartedAt: marked.StartedAt}
		}
		return out, nil
	}
}

// logModel is the model of the conversation's last step in the log, as
// provider/model; "" when the log names none.
func logModel(ctx context.Context, path, conv string) (string, error) {
	f := openLog(path)
	if f == nil {
		return "", nil
	}
	defer func() { _ = f.Close() }()
	const step = "session.step.started"
	model := ""
	br := bufio.NewReaderSize(io.LimitReader(f, maxLog), 64<<10)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		raw, _, complete, err := agentfiles.NextLine(br, sessionfeed.MaxLineBytes)
		if !complete {
			if err != nil && !errors.Is(err, io.EOF) {
				return "", err
			}
			return model, nil
		}
		if !bytes.Contains(raw, []byte(step)) {
			continue
		}
		var l logLine
		if json.Unmarshal(raw, &l) != nil || l.Type != step {
			continue
		}
		var d struct {
			Model struct {
				ID       string `json:"id"`
				Provider string `json:"providerID"`
			} `json:"model"`
		}
		if _, ok := l.of(conv); ok && json.Unmarshal(l.Data, &d) == nil && d.Model.ID != "" && d.Model.Provider != "" {
			model = d.Model.Provider + "/" + d.Model.ID
		}
	}
}
