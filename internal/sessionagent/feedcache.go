package sessionagent

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/rollout"
	"watchtower/internal/sessionfeed"
)

// The bound of a FeedCache: past either, the least recently opened feed goes
// first. Opened is a Read; a KeepWarm read is not.
const (
	FeedCacheMaxSessions = 8
	FeedCacheMaxBytes    = 64 << 20 // of the entries' text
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
//
// Writers: a session's entry is stored only by Read and KeepWarm, both under
// that session's lock, so the one that runs second reads on from the first
// one's offsets. The bound (in any store) and DropAll remove entries under mu
// alone, and DropAll wins over every read that began before it.
type FeedCache struct {
	now      func() time.Time
	parsed   func(n int) // told of each piece of text given to a parser, for tests
	maxBytes int         // FeedCacheMaxBytes; lowered by tests

	mu    sync.Mutex
	held  map[int64]*heldFeed
	locks map[int64]*feedLock
	drops uint64 // how many times DropAll ran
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
	opened time.Time // the last Read, what the bound goes by
	warmed time.Time // the last Read or KeepWarm read, what KeepWarm goes by
	size   int       // textBytes of raw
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
	return &FeedCache{now: now, maxBytes: FeedCacheMaxBytes, held: map[int64]*heldFeed{}, locks: map[int64]*feedLock{}}
}

// Read returns what ReadSession(ctx, d, sessionID, "", e) returns; the caller
// may change it. An error leaves what is held as it was, except that a
// session that is gone is dropped.
func (c *FeedCache) Read(ctx context.Context, d *db.DB, sessionID int64, e harness.Env) ([]sessionfeed.Entry, error) {
	began := c.dropCount() // before the wait for the lock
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
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entries, err := readFeed(ctx, convs, lookup)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil { // the files' parser does not look at it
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
	next.warmed = next.opened
	c.store(sessionID, next, began)
	return entries, nil
}

// KeepWarm reads on every held session, least recently warmed first, and
// stops before the next one when stop() is true or ctx ends. It never reads
// whole: an entry that would need it is dropped. A read that fails leaves its
// entry as it was. It returns how many it read.
func (c *FeedCache) KeepWarm(ctx context.Context, d *db.DB, e harness.Env, stop func() bool) int {
	read := 0
	for _, id := range c.coldestFirst() {
		if ctx.Err() != nil || stop() {
			break
		}
		if c.warm(ctx, d, id, e) {
			read++
		}
	}
	return read
}

// warm reads on the feed held for sessionID, if one still is.
func (c *FeedCache) warm(ctx context.Context, d *db.DB, sessionID int64, e harness.Env) bool {
	began := c.dropCount()
	unlock, err := c.lock(ctx, sessionID)
	if err != nil {
		return false
	}
	defer unlock()
	held := c.get(sessionID)
	if held == nil {
		return false
	}
	convs, _, err := feedOf(ctx, d, sessionID, e)
	if err != nil {
		if errors.Is(err, db.ErrTerminalSessionNotFound) {
			c.drop(sessionID)
		}
		return false
	}
	next, ok, err := c.readOn(ctx, held, convs)
	if err != nil || ctx.Err() != nil { // an ended ctx makes readOn not ok too
		return false
	}
	if !ok {
		c.drop(sessionID)
		return false
	}
	next.opened, next.warmed = held.opened, c.now()
	c.store(sessionID, next, began)
	return true
}

// coldestFirst is the held sessions, least recently warmed first.
func (c *FeedCache) coldestFirst() []int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.SortedFunc(maps.Keys(c.held), func(a, b int64) int {
		return cmp.Or(c.held[a].warmed.Compare(c.held[b].warmed), cmp.Compare(a, b))
	})
}

// store holds next as sessionID's feed and applies the bound, unless DropAll
// ran since began.
func (c *FeedCache) store(sessionID int64, next *heldFeed, began uint64) {
	next.size = textBytes(next.raw)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.drops != began {
		return
	}
	if next.size > c.maxBytes { // alone over the bound: nothing else goes for it
		delete(c.held, sessionID)
		return
	}
	c.held[sessionID] = next
	total := 0
	for _, h := range c.held {
		total += h.size
	}
	for len(c.held) > FeedCacheMaxSessions || total > c.maxBytes {
		oldest := slices.MinFunc(slices.Collect(maps.Keys(c.held)), func(a, b int64) int {
			return c.held[a].opened.Compare(c.held[b].opened)
		})
		total -= c.held[oldest].size
		delete(c.held, oldest)
	}
}

// textBytes is the bytes of the texts entries hold.
func textBytes(entries []sessionfeed.Entry) int {
	n := 0
	for i := range entries {
		e := &entries[i]
		n += len(e.ID) + len(e.Text) + len(e.Title) + len(e.Via) + len(e.EventType) + len(e.Conversation)
		if s := e.Subagent; s != nil {
			n += len(s.ToolUseID) + len(s.AgentID) + len(s.Type) + len(s.Description) + len(s.Status) + len(s.ParentReport)
		}
		if p := e.Peer; p != nil {
			n += len(p.Direction) + len(p.Kind) + len(p.Title) + len(p.Folder) + len(p.Worktree) + len(p.Error)
		}
		if t := e.Task; t != nil {
			n += len(t.TaskID) + len(t.ToolUseID) + len(t.Status) + len(t.Summary) + len(t.Result) + len(t.OutputFile) + len(t.Kind)
		}
	}
	return n
}

// DropAll forgets every feed; a read under way stores nothing.
func (c *FeedCache) DropAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drops++
	clear(c.held)
}

// Len is the number of sessions held, for tests.
func (c *FeedCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.held)
}

func (c *FeedCache) dropCount() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.drops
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
	if !allHoldable(ctx, convs[last+1:]) {
		return nil, false, nil
	}
	// Clipped: the first append copies, so held keeps its entries.
	next := &heldFeed{convs: convs, files: slices.Clone(held.files), raw: slices.Clip(held.raw), last: held.last, fill: held.fill}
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
	if len(convs) == 0 || !allHoldable(ctx, convs) {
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

// allHoldable reports whether the cache can hold every one of convs. It is
// asked before any of them is parsed: a feed that is not held is then parsed
// once, by BuildContext. False too once ctx ends.
func allHoldable(ctx context.Context, convs []sessionfeed.Conversation) bool {
	for _, conv := range convs {
		if ctx.Err() != nil || conv.Pulled() {
			return false
		}
		if _, ok := parserOf(conv); !ok {
			return false
		}
		f, _, ok := openFeedFile(conv)
		if !ok {
			return false
		}
		_ = f.Close()
	}
	return true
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
	res, err := parse(c.counted(section(ctx, f, 0, info.Size())), 0, conv.AgentSessionID)
	if err != nil {
		return false, err
	}
	next.last = len(next.raw)
	if len(next.files) > 0 {
		sep := sessionfeed.Entry{ID: conv.AgentSessionID + ":sep", Kind: sessionfeed.KindSeparator, Conversation: conv.AgentSessionID}
		if len(res.Entries) > 0 {
			sep.At = res.Entries[0].At
		}
		next.raw = append(next.raw, sep)
	}
	next.raw = append(next.raw, res.Entries...)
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
	calls, err := namedCalls(chat, section(ctx, f, was.offset, info.Size()))
	if err != nil {
		return false, err
	}
	unchanged := rand.Text()
	pre, err := prelude(conv, chat, calls, unchanged)
	if err != nil {
		return false, err
	}
	res, err := parse(c.counted(io.MultiReader(bytes.NewReader(pre), section(ctx, f, was.offset, info.Size()))),
		was.offset-int64(len(pre)), conv.AgentSessionID)
	if err != nil {
		return false, err
	}
	if !takeOutcomes(chat, calls, res.Entries, unchanged) {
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

// same reports that the file is as it was read. The mode counts: a file that
// can no longer be read fails a whole read.
func (f heldFile) same(info os.FileInfo) bool {
	return os.SameFile(f.info, info) && f.info.Mode() == info.Mode() && f.info.Size() == info.Size() && f.info.ModTime().Equal(info.ModTime())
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
func section(ctx context.Context, f *os.File, from, to int64) io.Reader {
	return readerFunc(func(p []byte) (int, error) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		n, err := f.ReadAt(p[:min(int64(len(p)), to-from)], from)
		if from += int64(n); from >= to {
			return n, io.EOF
		}
		return n, err //nolint:wrapcheck // io.EOF stays io.EOF
	})
}

// counted is r with every piece read from it told to c.parsed.
func (c *FeedCache) counted(r io.Reader) io.Reader {
	if c.parsed == nil {
		return r
	}
	return readerFunc(func(p []byte) (int, error) {
		n, err := r.Read(p)
		if n > 0 {
			c.parsed(n)
		}
		return n, err //nolint:wrapcheck // io.EOF stays io.EOF
	})
}

type readerFunc func(p []byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// namedCalls are the indices in chat of the calls the appended records can
// touch: subagent calls first, then messages to other sessions. A record
// touches a call only by its id, but it can do so after the call's answer
// too (a second result replaces the first, a repeated call must not show
// twice), so what counts is not whether a call is answered but whether
// appended names it.
func namedCalls(chat []sessionfeed.Entry, appended io.Reader) ([]int, error) {
	ids := map[string]bool{} // id -> named
	for i := range chat {
		if isAgentCall(&chat[i]) || isPeerCall(&chat[i]) {
			ids[chat[i].ID] = false
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	all, err := markNamed(ids, appended)
	if err != nil {
		return nil, err
	}
	var out []int
	for _, is := range []func(*sessionfeed.Entry) bool{isAgentCall, isPeerCall} {
		for i := range chat {
			if is(&chat[i]) && (all || ids[chat[i].ID] || !plainID(chat[i].ID)) {
				out = append(out, i)
			}
		}
	}
	return out, nil
}

func isAgentCall(e *sessionfeed.Entry) bool { return e.ID != "" && e.Subagent != nil }

func isPeerCall(e *sessionfeed.Entry) bool {
	return e.ID != "" && e.Peer != nil && e.Peer.Direction == sessionfeed.PeerOut
}

// markNamed sets ids[id] for each plain id that r holds as a whole JSON
// string. It looks at bytes, not records: a match inside a text only costs a
// prelude line. all is true when r writes a character of a plain id as a \u
// escape: then any id may be there unseen.
func markNamed(ids map[string]bool, r io.Reader) (all bool, _ error) {
	longest := 0
	for id := range ids {
		longest = max(longest, len(id))
	}
	// What has been seen of `\u00XX`, the escape of an ASCII character, from
	// its backslash; that one escaped by another backslash starts nothing.
	const escape = `\u00`
	matched, code := 0, 0
	br := bufio.NewReaderSize(r, 64<<10)
	word, inWord := make([]byte, 0, longest), false
	for {
		b, err := br.ReadByte()
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		if err != nil {
			return false, err //nolint:wrapcheck // the file's read or ctx, as the parse gives it
		}
		switch {
		case b == '\\':
			if matched == 1 { // the second of a pair
				matched = 0
			} else {
				matched = 1
			}
		case matched >= 1 && matched < len(escape) && b == escape[matched]:
			matched++
		case matched >= len(escape):
			digit := hexDigit(b)
			switch {
			case digit < 0:
				matched = 0
			case matched == len(escape):
				code, matched = digit<<4, matched+1
			default:
				if plainIDByte(byte(code | digit)) {
					return true, nil
				}
				matched = 0
			}
		default:
			matched = 0
		}
		switch {
		case b == '"':
			if inWord {
				if _, ok := ids[string(word)]; ok {
					ids[string(word)] = true
				}
			}
			word, inWord = word[:0], true
		case inWord && plainIDByte(b) && len(word) < longest:
			word = append(word, b)
		default:
			inWord = false
		}
	}
}

// hexDigit is the value of the hex digit b, -1 when it is none.
func hexDigit(b byte) int {
	if b >= 'A' && b <= 'F' {
		b += 'a' - 'A'
	}
	return strings.IndexByte("0123456789abcdef", b)
}

// plainID reports that JSON writes id as it is, but for \u escapes.
func plainID(id string) bool {
	for i := range len(id) {
		if !plainIDByte(id[i]) {
			return false
		}
	}
	return true
}

func plainIDByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '-'
}

// prelude is the transcript lines that tell a parser of the calls it would
// have met before the place it starts at, one entry for each in order, so it
// matches their later results as it does on a whole read. The calls carry
// only their ids and kinds: takeOutcomes takes from them what a new result
// said, nothing else.
//
// unchanged, random for each read, is given as every subagent call's report:
// one still there after the parse had no new result (an empty report is a
// result too). calls has the subagents first, so the parser meets those
// results before any peer call, which could have the same id.
func prelude(conv sessionfeed.Conversation, chat []sessionfeed.Entry, calls []int, unchanged string) ([]byte, error) {
	type m = map[string]any
	call := func(e *sessionfeed.Entry, name string, input m) (any, error) {
		if conv.Rollout() {
			args, err := json.Marshal(input)
			return m{"type": "response_item", "payload": m{
				"type": "function_call", "name": name, "arguments": string(args), "call_id": e.ID}}, err
		}
		return m{"type": "assistant", "message": m{"content": []any{
			m{"type": "tool_use", "id": e.ID, "name": name, "input": input}}}}, nil
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b) // a line each
	for _, i := range calls {
		e := &chat[i]
		name, input := "Agent", m{}
		switch {
		case e.Subagent != nil:
		case e.Peer.Kind == sessionfeed.PeerStarted:
			name = "start_session"
		default:
			name, input = "send_to_session", m{"session_id": e.Peer.SessionID}
		}
		line, err := call(e, name, input)
		if err != nil {
			return nil, err
		}
		if err := enc.Encode(line); err != nil {
			return nil, err
		}
		if e.Subagent == nil {
			continue
		}
		if err := enc.Encode(m{"type": "user", "message": m{"content": []any{
			m{"type": "tool_result", "tool_use_id": e.ID, "content": unchanged}}}}); err != nil {
			return nil, err
		}
	}
	return b.Bytes(), nil
}

// takeOutcomes writes into chat what the new records said of its calls;
// parsed starts with the prelude's entry for each. False when it does not:
// then the parser did not take the prelude, and only a whole read is right.
func takeOutcomes(chat []sessionfeed.Entry, calls []int, parsed []sessionfeed.Entry, unchanged string) bool {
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
			if now.Subagent.ParentReport != unchanged {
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
