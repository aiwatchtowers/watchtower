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
	"sync"
	"sync/atomic"
	"time"

	"watchtower/internal/agentfiles"
	"watchtower/internal/sessionfeed"
)

const (
	exportTimeout = 15 * time.Second
	// rereadEvery is the least time between two exports of one chat, from
	// the end of the last one and whatever came of it. It holds within one
	// process and, through the cursor, for the reads that follow it in others.
	rereadEvery = time.Minute
)

// theFeed is the process's reader: a long-lived host's chats stay parsed in
// it, in memory only and only while they are read (feedhold.go).
var theFeed = newReader()

// reader reads OpenCode chats: the plugin's event log, and OpenCode's own
// export where the log has a hole. It writes neither.
type reader struct {
	now     func() time.Time
	timeout time.Duration
	limit   int64
	maxHeld int64
	bound   func(context.Context, time.Duration) (context.Context, context.CancelFunc)
	pause   func(context.Context, time.Duration) error
	after   func(time.Duration, func()) (stop func())
	lines   atomic.Int64    // log lines decoded
	login   func() []string // the login shell environment
	onRun   func()          // a read of a whole chat starts; for tests
	onJoin  func()          // a caller waits for one; for tests

	mu    sync.Mutex
	chats map[string]*chat
	kids  map[string]*kid
	held  map[*held]struct{} // the chats and kids no read is using
	tick  int64
	// behind names the chats whose log an export has shown to miss
	// something: what a first read of them needs an export for. It holds no
	// text and outlives the chats.
	behind map[string]struct{}
}

func newReader() *reader {
	return &reader{now: time.Now, timeout: exportTimeout, limit: maxExport, maxHeld: maxHeld, bound: context.WithTimeout, pause: pause, login: loginEnv,
		after: after, onRun: func() {}, onJoin: func() {}, chats: map[string]*chat{}, kids: map[string]*kid{},
		held: map[*held]struct{}{}, behind: map[string]struct{}{}}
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

// read is c's entries after the cursor, all of them for nil. A cursor that
// cannot go on, or a chat an export knows more of than the caller was given,
// is answered with the whole chat, marked as a replacement.
func (r *reader) read(ctx context.Context, c sessionfeed.Conversation, after *sessionfeed.Cursor) (*sessionfeed.Result, error) {
	if !feedID.MatchString(c.AgentSessionID) {
		return &sessionfeed.Result{}, nil
	}
	if after == nil {
		o, err := r.whole(ctx, request{c: c, follow: c.FollowUp})
		if err != nil {
			return nil, err
		}
		return r.answer(c, o, false), nil
	}
	p, ok := positionOf(*after)
	f := openLog(c.Path)
	if f != nil {
		defer func() { _ = f.Close() }()
	}
	fits := ok && p.fits(f, c.AgentSessionID)
	m := newMapper(c.AgentSessionID)
	if fits {
		m.earlier = earlierIn(f, c.AgentSessionID, p.off)
		if err := p.scanAt(ctx, r.now(), f, m, &r.lines); err != nil {
			return nil, err
		}
		p.again(r.now())
	}
	var o outcome
	hole := p.wants()
	asks := (hole || p.unchecked) && r.due(p.exported)
	if c.LogEnough {
		asks = hole
	}
	switch {
	case !fits, asks && c.Env != nil:
		var err error
		if o, err = r.whole(ctx, request{c: c, follow: true, known: !fits || p.seq >= 0, owed: !fits || p.owed || c.LogEnough && hole,
			check: p.unchecked && !c.LogEnough, exported: p.exported, midway: p.midway}); err != nil {
			return nil, err
		}
		if !fits || o.exported && o.p.digest != 0 && o.p.digest != p.digest {
			res := r.answer(c, o, p.failed)
			res.Replaced = o.exported && len(o.m.entries) > 0
			return res, nil
		}
		p.exported, p.unchecked, p.owed = o.p.exported, o.p.unchecked, o.p.owed
		if o.exported {
			p.behind, p.digest, p.midway, p.stirred = o.p.behind, o.p.digest, o.p.midway, o.p.stirred
		}
	case hole && c.Env == nil && (p.exported == 0 || c.LogEnough):
		p.owed = true
	}
	return r.answer(c, outcome{m: m, p: p, since: o.since, format: o.format}, p.failed), nil
}

const problemSuffix = ":feed-error"

// answer is o for one caller, as its own copies. A chat with a known hole
// carries one entry that says so, unless the caller was told already; one
// that was told is told of the end.
func (r *reader) answer(c sessionfeed.Conversation, o outcome, told bool) *sessionfeed.Result {
	p := o.p
	p.failed, p.seen = p.owed, r.now().Unix()
	res := copyOf(&sessionfeed.Result{Entries: o.m.entries, Offset: p.off, Mark: p.mark(), Skipped: o.m.skipped, Unknown: o.m.unknown, Partial: p.owed, Passed: o.m.passed})
	if p.owed == told {
		return res
	}
	e := sessionfeed.Entry{Title: "OpenCode's transcript is readable again", At: r.now().UTC()}
	if p.owed {
		e = sessionfeed.Entry{Title: "Couldn't read OpenCode's transcript",
			Text: "Part of this chat may be missing here; the terminal has all of it. Watchtower tries again by itself."}
		if o.format {
			e = formatEntry()
		}
		if e.At = o.since; e.At.IsZero() {
			e.At = r.now().UTC()
		}
	}
	e.ID, e.Kind, e.Conversation = c.AgentSessionID+problemSuffix, sessionfeed.KindEvent, c.AgentSessionID
	res.Entries = append(res.Entries, e)
	return res
}

// wants reports that only an export can complete what p's reader has: a hole
// in the log, a log that ended or fell behind, or a chat it has nothing of.
func (p logPos) wants() bool { return p.owed || p.truncated || p.behind || p.seq < 0 }

// due reports that an export that last ended at exported may run again.
func (r *reader) due(exported int64) bool {
	since := r.now().Sub(time.Unix(exported, 0))
	return exported == 0 || since < 0 || since >= rereadEvery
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
	follow   bool  // the caller reads on in a chat it has shown
	known    bool  // the caller has seen entries of it: an export without any is wrong
	owed     bool  // what the caller has misses something, or its cursor did not fit
	check    bool  // nothing has said yet that it has everything
	exported int64 // when the caller's cursor knows of an export
	midway   int64 // the answer whose end it waits for (logPos.midway)
	now      bool  // a hole's export does not wait for its minute
}

// outcome is a chat as one read left it.
type outcome struct {
	m        *mapper // entries, skipped and unknown only; never changed again
	p        logPos
	exported bool      // an export is in it
	since    time.Time // the chat has had a hole since
	format   bool      // because the export's format is unknown
	hole     bool      // chat.hole, after it
}

// chat is one conversation read so far. One flight at a time changes it.
type chat struct {
	held
	key           string
	running, next *flight
	log           *mapper // what the log has said, whatever the export says
	exp           *mapper // the last export that could be read, nil without one
	lost          int     // its messages neither source can give
	p             logPos
	reads         int
	hole          bool // the log misses something that the last read's export did not give; a check that failed is none
	since         time.Time
	format        bool
}

// flight is one read of the whole chat with everybody who waits for it.
type flight struct {
	req     request
	ctx     context.Context
	cancel  context.CancelFunc
	waiters int
	done    chan struct{}
	out     outcome
	err     error
}

// whole reads the chat through its single flight: a caller that comes while
// one runs shares the next, which starts when that one ends. An export and
// the tail reads of a chat are thus never side by side.
func (r *reader) whole(ctx context.Context, req request) (outcome, error) {
	enough := req.c.LogEnough
	req.now = enough && req.c.Env != nil
	r.mu.Lock()
	ch := r.chatOf(req.c)
	f, starts := ch.next, false
	if f != nil {
		req.c.LogEnough = enough && f.req.c.LogEnough // one that wants the log checked has it checked for all
	} else {
		f = &flight{done: make(chan struct{})}
		f.ctx, f.cancel = context.WithCancel(context.WithoutCancel(ctx)) //nolint:gosec // fly calls it when the flight ends
		if ch.running == nil {
			ch.running, starts = f, true
		} else {
			ch.next = f
		}
	}
	req.follow = req.follow || f.req.follow
	req.known = req.known || f.req.known
	req.owed = req.owed || f.req.owed
	req.check = req.check || f.req.check
	req.exported = max(req.exported, f.req.exported)
	req.midway = max(req.midway, f.req.midway)
	req.now = req.now || f.req.now
	if req.c.Env == nil {
		req.c.Env = f.req.c.Env // one that may ask the CLI asks for all
	}
	f.req = req
	f.waiters++
	r.mu.Unlock()
	if starts {
		go r.fly(ch, f)
	}
	r.onJoin()
	select {
	case <-f.done:
		out := f.out
		if enough {
			out.p.owed = out.hole
		}
		return out, f.err
	case <-ctx.Done():
		r.mu.Lock()
		if f.waiters--; f.waiters == 0 {
			f.cancel() // nobody waits: its export ends too
			if ch.next == f {
				ch.next = nil
			}
		}
		r.mu.Unlock()
		return outcome{}, ctx.Err()
	}
}

// fly runs f, then the flight that gathered meanwhile, until none did.
func (r *reader) fly(ch *chat, f *flight) {
	for f != nil {
		r.onRun()
		f.out, f.err = r.run(f.ctx, ch, f.req)
		f.cancel()
		done := f.done
		r.mu.Lock()
		ch.running, ch.next = ch.next, nil
		f = ch.running
		if ch.exp != nil {
			r.noteBehind(ch.key, ch.p.digest != 0 || ch.lost > 0)
		}
		if f == nil && r.chats[ch.key] == ch {
			r.hold(&ch.held, ch.log.size()+ch.exp.size(), func() { delete(r.chats, ch.key) })
		}
		close(done)
		r.mu.Unlock()
	}
}

// chatOf is c's chat, taken for a read. r.mu is held.
func (r *reader) chatOf(c sessionfeed.Conversation) *chat {
	key := chatKey(c, c.AgentSessionID)
	ch := r.chats[key]
	if ch == nil {
		ch = &chat{key: key, log: newMapper(c.AgentSessionID), p: start()}
		_, ch.p.owed = r.behind[key]
		r.chats[key] = ch
	}
	r.take(&ch.held)
	return ch
}

func chatKey(c sessionfeed.Conversation, id string) string { return c.Path + "\x00" + id }

// run reads the log on and, when only an export has the rest or can say that
// there is none, and one is due, the export. A chat's first read leaves out
// the second reason: it shows a whole log at once; so does every read for
// callers to whom that is enough (sessionfeed.Conversation.LogEnough).
func (r *reader) run(ctx context.Context, ch *chat, req request) (outcome, error) {
	c := req.c
	f := openLog(c.Path)
	if f != nil {
		defer func() { _ = f.Close() }()
	}
	checked := ch.reads > 0 && ch.p.owed && !ch.hole // owed since a check failed, which shows no hole
	ch.p.owed = ch.p.owed && !checked
	if !ch.p.fits(f, c.AgentSessionID) {
		// Another log: it is read from its start, over the entries there are.
		ch.log.passed = nil
		ch.p = logPos{seq: -1, exported: ch.p.exported, digest: ch.p.digest, owed: true, unchecked: true}
	}
	err := ch.p.scanAt(ctx, r.now(), f, ch.log, &r.lines)
	ch.p.owed = ch.p.owed || req.owed
	ch.hole = ch.p.wants()
	ch.p.owed = ch.p.owed || checked
	if err != nil {
		return outcome{}, err
	}
	if now := r.now().Unix(); req.exported > ch.p.exported && req.exported <= now {
		ch.p.exported = req.exported
	}
	if ch.exp == nil && !ch.log.done[req.midway] {
		ch.p.midway = max(ch.p.midway, req.midway)
	}
	ch.p.again(r.now())
	ch.p.unchecked = ch.p.unchecked || req.check && r.due(ch.p.exported)
	switch {
	case !ch.p.wants() && (!ch.p.unchecked || !req.follow && ch.reads == 0), c.LogEnough && !ch.hole:
	case c.Env == nil:
		ch.p.owed = ch.p.owed || ch.p.wants() && ch.p.exported == 0
	case ch.hole && req.now, r.due(ch.p.exported):
		if err := r.rebuild(ctx, ch, f, req); err != nil {
			return outcome{}, err
		}
	}
	switch {
	case !ch.p.owed:
		ch.since, ch.format = time.Time{}, false
	case ch.since.IsZero():
		ch.since = r.now().UTC()
	}
	ch.reads++
	m := &mapper{entries: copyOf(&sessionfeed.Result{Entries: merge(ch.exp, ch.log).entries}).Entries,
		skipped: ch.log.skipped + ch.lost, unknown: maps.Clone(ch.log.unknown), passed: slices.Clone(ch.log.passed)}
	if ch.exp != nil {
		for kind, n := range ch.exp.unknown {
			m.unknown[kind] += n
		}
	}
	return outcome{m: m, p: ch.p, exported: ch.exp != nil, since: ch.since, format: ch.format, hole: ch.hole}, nil
}

// rebuild puts an export beside the log; one that fails leaves the chat as it
// is, and one that was cancelled leaves its time too. What was logged
// meanwhile is read before the two are compared: they differ only when the
// log misses something. The error is ctx's, or the log's.
func (r *reader) rebuild(ctx context.Context, ch *chat, f *os.File, req request) error {
	m := newMapper(req.c.AgentSessionID)
	_, err := r.export(ctx, *req.c.Env, filepath.Dir(req.c.Path), req.c.AgentSessionID, m)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	ended := r.now().Unix()
	if err == nil && len(m.entries) == 0 && !ch.log.onlyPrompts() {
		err = errNoSession
	}
	switch {
	case errors.Is(err, errNoSession) && !req.known && ch.p.seq < 0 && len(ch.log.entries) == 0 && ch.exp == nil:
		ch.p.owed, ch.hole = false, false // it has not started yet; the next export looks again
	case err != nil:
		ch.p.owed, ch.format = true, errors.Is(err, errFormat)
	default:
		ch.p.owed, ch.p.unchecked = false, false
		ch.p.exported = ended // whatever becomes of the log below
		ch.log.exportEnded()
		if err := ch.p.scan(context.WithoutCancel(ctx), f, ch.log, &r.lines); err != nil {
			ch.p.owed = true // the export is lost with it: the next read asks again
			return err
		}
		ch.exp = m
		ch.lost, ch.p.stirred = m.settle(ch.log), 0
		if m.open != "" {
			ch.p.midway = answerKey(m.open)
		}
		if m.done[ch.p.midway] || ch.log.done[ch.p.midway] {
			ch.p.midway = 0
		}
		v := merge(ch.exp, ch.log)
		ch.p.behind, ch.p.digest = v.behind, v.digest
		if ch.lost > 0 {
			ch.p.owed, ch.format = true, true
		}
		ch.hole = ch.p.owed
	}
	ch.p.exported = ended
	return nil
}

// onlyPrompts reports that m has prompts and no answer to them yet: the CLI
// may know the session and still have no message of it.
func (m *mapper) onlyPrompts() bool {
	return len(m.entries) > 0 && !slices.ContainsFunc(m.entries, func(e sessionfeed.Entry) bool {
		return e.Kind == sessionfeed.KindAgent || e.Subagent != nil
	})
}

// PulledFeed: the module reads its chats itself (sessionfeed).

func (module) ReadConversation(ctx context.Context, c sessionfeed.Conversation, after *sessionfeed.Cursor) (*sessionfeed.Result, error) {
	return theFeed.read(ctx, c, after)
}

func (module) ReadSubagent(ctx context.Context, c sessionfeed.Conversation, id string) (*sessionfeed.Result, error) {
	return theFeed.subagent(ctx, c, id)
}

func (module) DropConversation(c sessionfeed.Conversation, id string) {
	theFeed.dropConversation(c, id)
}

func (module) DropAll() { theFeed.dropAll() }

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
		if !bytes.Contains(raw, []byte(stepStarted)) {
			continue
		}
		var l logLine
		if json.Unmarshal(raw, &l) != nil || l.Type != stepStarted {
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
