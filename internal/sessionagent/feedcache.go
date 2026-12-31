package sessionagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"sync"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/rollout"
	"watchtower/internal/sessionfeed"
)

// FeedCache holds the parsed main feeds of sessions, in memory only, so a
// read of one held costs the bytes its transcripts got since the last read.
// What it returns is always what ReadSession returns.
//
// It keeps the entries as the parser gave them and adds what can change
// without new transcript bytes (ask answers, task results, subagents'
// statuses) to a copy on every read. It does not read on with a
// sessionfeed.Cursor: a parser started at a cursor does not know the calls
// before it, so their later results would be lost (see prelude).
//
// A file rewritten in place to a greater size is taken for one that grew:
// no agent writes its transcript so.
type FeedCache struct {
	now    func() time.Time
	parsed func(n int) // told of each piece of transcript read, for tests

	mu    sync.Mutex
	held  map[int64]*heldFeed
	locks map[int64]*feedLock
}

// heldFeed is one session's feed as of its last read. It is never changed
// once stored: a read builds the next one, so a failed read changes nothing.
type heldFeed struct {
	convs []sessionfeed.Conversation
	files []heldFile // of convs
	raw   []sessionfeed.Entry
	last  int // index in raw where the last conversation starts, its separator included
	// fill adds the late data; used under the session's lock.
	fill   func([]sessionfeed.Conversation, []sessionfeed.Entry, sessionfeed.AskLookup)
	opened time.Time
}

// heldFile is a transcript as of its last read: its state before that read,
// and the offset after the last complete line.
type heldFile struct {
	info   os.FileInfo
	offset int64
}

// feedLock serialises the reads of one session; users counts who holds or
// waits for it.
type feedLock struct {
	busy  chan struct{}
	users int
}

// NewFeedCache returns an empty cache. now nil is time.Now.
func NewFeedCache(now func() time.Time) *FeedCache {
	if now == nil {
		now = time.Now
	}
	return &FeedCache{now: now, held: map[int64]*heldFeed{}, locks: map[int64]*feedLock{}}
}

// Read returns what ReadSession(ctx, d, sessionID, "", e) returns; the caller
// may change it. An error leaves what is held as it was, except that a
// session that is gone is dropped.
func (c *FeedCache) Read(ctx context.Context, d *db.DB, sessionID int64, e harness.Env) ([]sessionfeed.Entry, error) {
	unlock, err := c.lock(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	defer unlock()

	convs, lookup, err := feedOf(ctx, d, sessionID, e)
	if err != nil {
		if errors.Is(err, db.ErrTerminalSessionNotFound) {
			c.drop(sessionID)
		}
		return nil, err
	}
	next, ok, err := c.readOn(ctx, c.get(sessionID), convs)
	if err == nil && !ok {
		next, ok, err = c.readWhole(ctx, convs)
	}
	if err != nil {
		return nil, err
	}
	if !ok {
		entries, err := readFeed(ctx, convs, lookup)
		if err != nil {
			return nil, err
		}
		c.drop(sessionID)
		return entries, nil
	}
	entries := cloneEntries(next.raw)
	next.fill(next.convs, entries, lookup)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	next.opened = c.now()
	c.mu.Lock()
	c.held[sessionID] = next
	c.mu.Unlock()
	return entries, nil
}

// DropAll forgets every feed.
func (c *FeedCache) DropAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.held)
}

// Len is the number of sessions held, for tests.
func (c *FeedCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.held)
}

func (c *FeedCache) get(sessionID int64) *heldFeed {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held[sessionID]
}

func (c *FeedCache) drop(sessionID int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.held, sessionID)
}

// lock waits for the session's other reads to end, or for ctx.
func (c *FeedCache) lock(ctx context.Context, sessionID int64) (unlock func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	l := c.locks[sessionID]
	if l == nil {
		l = &feedLock{busy: make(chan struct{}, 1)}
		c.locks[sessionID] = l
	}
	l.users++
	c.mu.Unlock()
	leave := func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if l.users--; l.users == 0 {
			delete(c.locks, sessionID)
		}
	}
	select {
	case l.busy <- struct{}{}:
		return func() { <-l.busy; leave() }, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}

// readOn is held plus what convs' transcripts got since. ok is false when
// only a whole read can tell what the feed is now; nothing was parsed then,
// unless a file was replaced while it was read.
func (c *FeedCache) readOn(ctx context.Context, held *heldFeed, convs []sessionfeed.Conversation) (_ *heldFeed, ok bool, _ error) {
	if held == nil || len(convs) < len(held.convs) {
		return nil, false, nil
	}
	last := len(held.convs) - 1
	for i, h := range held.convs {
		if h.AgentSessionID != convs[i].AgentSessionID || h.Path != convs[i].Path || h.Harness != convs[i].Harness {
			return nil, false, nil
		}
		if i == last {
			break
		}
		if st, err := os.Lstat(h.Path); err != nil || !held.files[i].same(st) {
			return nil, false, nil //nolint:nilerr // the whole read reports it
		}
	}
	next := &heldFeed{convs: convs, files: slices.Clone(held.files), raw: held.raw, last: held.last, fill: held.fill}
	if ok, err := c.extend(ctx, next, last); !ok || err != nil {
		return nil, false, err
	}
	for i := last + 1; i < len(convs); i++ {
		if ok, err := c.add(ctx, next, convs[i]); !ok || err != nil {
			return nil, false, err
		}
	}
	return next, true, nil
}

// readWhole parses convs from their start. ok is false when their feed is
// not one the cache holds: no conversation, one its harness reads itself, a
// compressed rollout, or a transcript that is not there or cannot be opened.
func (c *FeedCache) readWhole(ctx context.Context, convs []sessionfeed.Conversation) (_ *heldFeed, ok bool, _ error) {
	if len(convs) == 0 || slices.ContainsFunc(convs, sessionfeed.Conversation.Pulled) {
		return nil, false, nil
	}
	next := &heldFeed{convs: convs, fill: sessionfeed.LateFiller()}
	for _, conv := range convs {
		if ok, err := c.add(ctx, next, conv); !ok || err != nil {
			return nil, false, err
		}
	}
	return next, true, nil
}

// add appends conversation conv, read from its start, to next.
func (c *FeedCache) add(ctx context.Context, next *heldFeed, conv sessionfeed.Conversation) (ok bool, _ error) {
	parse, ok := parserOf(conv)
	if !ok {
		return false, nil
	}
	f, info, ok := openFeedFile(conv)
	if !ok {
		return false, nil
	}
	defer func() { _ = f.Close() }()
	res, err := parse(c.section(ctx, f, 0, info.Size()), 0, conv.AgentSessionID)
	if err != nil {
		return false, err
	}
	next.last = len(next.raw)
	if len(next.files) > 0 {
		sep := sessionfeed.Entry{ID: conv.AgentSessionID + ":sep", Kind: sessionfeed.KindSeparator, Conversation: conv.AgentSessionID}
		if len(res.Entries) > 0 {
			sep.At = res.Entries[0].At
		}
		next.raw = append(slices.Clip(next.raw), sep)
	}
	next.raw = append(slices.Clip(next.raw), res.Entries...)
	next.files = append(next.files, heldFile{info: info, offset: res.Offset})
	return true, nil
}

// extend adds to next what the transcript of its last held conversation i
// got since it was read.
func (c *FeedCache) extend(ctx context.Context, next *heldFeed, i int) (ok bool, _ error) {
	conv, was := next.convs[i], next.files[i]
	f, info, ok := openFeedFile(conv)
	if !ok {
		return false, nil
	}
	defer func() { _ = f.Close() }()
	if was.same(info) {
		return true, nil
	}
	if !os.SameFile(was.info, info) || info.Size() <= was.info.Size() {
		return false, nil
	}
	parse, ok := parserOf(conv)
	if !ok {
		return false, nil
	}
	raw := slices.Clone(next.raw)
	chat := raw[next.last:]
	calls := openCalls(chat)
	pre, err := prelude(conv, chat, calls)
	if err != nil {
		return false, err
	}
	res, err := parse(io.MultiReader(bytes.NewReader(pre), c.section(ctx, f, was.offset, info.Size())),
		was.offset-int64(len(pre)), conv.AgentSessionID)
	if err != nil {
		return false, err
	}
	if !takeOutcomes(chat, calls, res.Entries) {
		return false, nil
	}
	fresh := res.Entries[len(calls):]
	if !conv.Rollout() {
		fresh = growMessages(chat, fresh)
	}
	if len(chat) == 1 && chat[0].Kind == sessionfeed.KindSeparator && len(fresh) > 0 {
		chat[0].At = fresh[0].At
	}
	next.raw = append(raw, fresh...)
	next.files[i] = heldFile{info: info, offset: res.Offset}
	return true, nil
}

func (f heldFile) same(info os.FileInfo) bool {
	return os.SameFile(f.info, info) && f.info.Size() == info.Size() && f.info.ModTime().Equal(info.ModTime())
}

// parserOf is how conv's transcript is parsed; not ok for a harness with no
// dialect, whose error BuildContext gives.
func parserOf(conv sessionfeed.Conversation) (func(io.Reader, int64, string) (*sessionfeed.Result, error), bool) {
	if !conv.Rollout() {
		return sessionfeed.Parse, true
	}
	h, err := harness.Lookup(conv.Harness)
	if err != nil {
		return nil, false
	}
	r, ok := harness.As[sessionfeed.Rollouts](h)
	if !ok {
		return nil, false
	}
	return r.ParseRollout, true
}

// openFeedFile opens conv's transcript, with its state taken before any byte
// is read. Not ok when it is no plain regular file that opens.
func openFeedFile(conv sessionfeed.Conversation) (*os.File, os.FileInfo, bool) {
	// Before the open: opening a named pipe would wait for its writer.
	st, err := os.Lstat(conv.Path)
	if err != nil || !st.Mode().IsRegular() {
		return nil, nil, false
	}
	f, err := os.Open(conv.Path)
	if err != nil {
		return nil, nil, false
	}
	if conv.Rollout() {
		rc, compressed, err := rollout.OpenFile(f) // closes f on an error
		if err != nil {
			return nil, nil, false
		}
		if compressed {
			_ = rc.Close()
			return nil, nil, false
		}
	}
	info, err := f.Stat()
	if err != nil || !os.SameFile(st, info) {
		_ = f.Close()
		return nil, nil, false
	}
	return f, info, true
}

// section reads f's bytes [from, to) and stops when ctx ends.
func (c *FeedCache) section(ctx context.Context, f *os.File, from, to int64) io.Reader {
	return sectionReader{ctx: ctx, r: io.NewSectionReader(f, from, to-from), parsed: c.parsed}
}

type sectionReader struct {
	ctx    context.Context //nolint:containedctx // one read's, not kept
	r      io.Reader
	parsed func(int)
}

func (s sectionReader) Read(p []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := s.r.Read(p)
	if n > 0 && s.parsed != nil {
		s.parsed(n)
	}
	return n, err //nolint:wrapcheck // io.EOF stays io.EOF
}

// openCalls are the indices in chat of the entries a later record can still
// change by its call's id: subagent calls and messages to other sessions.
func openCalls(chat []sessionfeed.Entry) []int {
	var out []int
	for i := range chat {
		e := &chat[i]
		if e.ID != "" && (e.Subagent != nil || e.Peer != nil && e.Peer.Direction == sessionfeed.PeerOut) {
			out = append(out, i)
		}
	}
	return out
}

// reportKept stands for a subagent's report the new records do not touch.
// Parsing returns it as it is, and no tool result is this text.
const reportKept = "\x00"

// prelude is the transcript lines that tell a parser of the calls it would
// have met before the place it starts at, one entry for each in order, so it
// matches their later results as it does on a whole read. The calls carry
// only their ids and kinds: takeOutcomes takes from them what a new result
// said, nothing else.
func prelude(conv sessionfeed.Conversation, chat []sessionfeed.Entry, calls []int) ([]byte, error) {
	type m = map[string]any
	var lines, reports []any
	for _, i := range calls {
		e := &chat[i]
		name, input := "Agent", m{}
		switch {
		case e.Subagent != nil:
			reports = append(reports, m{"type": "tool_result", "tool_use_id": e.ID, "content": reportKept})
		case e.Peer.Kind == sessionfeed.PeerStarted:
			name = "start_session"
		default:
			name, input = "send_to_session", m{"session_id": e.Peer.SessionID}
		}
		if conv.Rollout() {
			args, err := json.Marshal(input)
			if err != nil {
				return nil, err
			}
			lines = append(lines, m{"type": "response_item", "payload": m{
				"type": "function_call", "name": name, "arguments": string(args), "call_id": e.ID}})
			continue
		}
		lines = append(lines, m{"type": "assistant", "message": m{"content": []any{
			m{"type": "tool_use", "id": e.ID, "name": name, "input": input}}}})
	}
	if len(reports) > 0 {
		lines = append(lines, m{"type": "user", "message": m{"content": reports}})
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b) // a line each
	for _, l := range lines {
		if err := enc.Encode(l); err != nil {
			return nil, err
		}
	}
	return b.Bytes(), nil
}

// takeOutcomes writes into chat what the new records said of its open calls;
// parsed starts with the prelude's entry for each. False when it does not:
// then the parser did not take the prelude, and only a whole read is right.
func takeOutcomes(chat []sessionfeed.Entry, calls []int, parsed []sessionfeed.Entry) bool {
	if len(parsed) < len(calls) {
		return false
	}
	for k, i := range calls {
		e, now := &chat[i], &parsed[k]
		if now.ID != e.ID || now.Kind != e.Kind {
			return false
		}
		if e.Subagent != nil {
			if now.Subagent == nil {
				return false
			}
			if now.Subagent.ParentReport != reportKept {
				ref := *e.Subagent
				ref.ParentReport = now.Subagent.ParentReport
				e.Subagent = &ref
			}
			continue
		}
		if now.Peer == nil || now.Peer.Kind != e.Peer.Kind {
			return false
		}
		ref := *e.Peer
		if now.Peer.Error != "" {
			ref.Error = now.Peer.Error
		}
		if ref.Kind == sessionfeed.PeerStarted && now.Peer.SessionID > 0 {
			ref.SessionID, ref.Worktree = now.Peer.SessionID, now.Peer.Worktree
			if now.Peer.Folder != "" {
				ref.Folder = now.Peer.Folder
			}
		}
		e.Peer = &ref
	}
	return true
}

// growMessages writes the new text of agent messages already in chat, which
// keep their place and time, and returns the other fresh entries. Claude
// Code only: a rollout never writes a message twice, it repeats ids.
func growMessages(chat, fresh []sessionfeed.Entry) []sessionfeed.Entry {
	at := map[string]int{}
	for i := range chat {
		if chat[i].Kind == sessionfeed.KindAgent {
			at[chat[i].ID] = i
		}
	}
	out := make([]sessionfeed.Entry, 0, len(fresh))
	for _, e := range fresh {
		if i, ok := at[e.ID]; ok && e.Kind == sessionfeed.KindAgent {
			chat[i].Text = e.Text
			continue
		}
		out = append(out, e)
	}
	return out
}

// cloneEntries copies entries with everything they point to; nil when there
// are none, as BuildContext returns.
func cloneEntries(entries []sessionfeed.Entry) []sessionfeed.Entry {
	out := append([]sessionfeed.Entry(nil), entries...)
	for i := range out {
		e := &out[i]
		e.Subagent, e.Peer, e.Task = clonePtr(e.Subagent), clonePtr(e.Peer), clonePtr(e.Task)
		if e.Task != nil {
			e.Task.ExitCode = clonePtr(e.Task.ExitCode)
		}
	}
	return out
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
