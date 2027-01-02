// Package ownerlines tells what the owner wrote in a session Watchman covers
// (spec 2026-12-31-watchman-sub-sessions-view, Part 4).
package ownerlines

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/instructions"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/watchman"
)

var (
	// ErrUnread: what the owner wrote in the session could not be read or saved
	// now. Never "no lines".
	ErrUnread = errors.New("the owner's lines could not be read")
	// ErrGone: a conversation's transcript is missing and was not saved to the
	// end, so a line in it may be lost. It comes with the lines of the others,
	// until it is settled (settled).
	ErrGone = errors.New("a conversation of the session is gone")
	// errNoSession comes with ErrUnread for a session with no row and nothing
	// saved.
	errNoSession = errors.New("no such session")
	// errBusy comes with ErrUnread while an earlier read of the session has not
	// returned.
	errBusy = errors.New("an earlier read has not returned")
)

const (
	sessionLimit = 5 * time.Second
	saveLimit    = time.Minute
	// liveLimit is how long a read asks for the live sessions, and with less time
	// of its own a quarter of that: a host that does not answer must not use up the
	// read's own time.
	liveLimit = time.Second
)

// Source is where a session's conversations are read.
type Source interface {
	// Conversations lists every conversation of the session; one whose
	// transcript is not found has an empty Path.
	Conversations(ctx context.Context, sessionID int64) ([]sessionfeed.Conversation, error)
	// Read is sessionfeed.ReadMainFrom; nil with no error is a transcript that
	// is not there.
	Read(ctx context.Context, c sessionfeed.Conversation, after *sessionfeed.Cursor) (*sessionfeed.Result, error)
}

type transcripts struct {
	db         *db.DB
	env        harness.Env
	noPrograms bool
}

// SourceOption changes how a NewSource reads.
type SourceOption func(*transcripts)

// NoPrograms is for a caller with no time for an agent's CLI (the guard's hook):
// a transcript that only the CLI could complete is a failed read. git is still
// asked for the worktrees.
func NoPrograms() SourceOption { return func(s *transcripts) { s.noPrograms = true } }

// NewSource reads the agents' own transcripts, under their homes in e.
func NewSource(d *db.DB, e harness.Env, opts ...SourceOption) Source {
	s := transcripts{db: d, env: e}
	for _, o := range opts {
		o(&s)
	}
	return s
}

func (s transcripts) Conversations(ctx context.Context, sessionID int64) ([]sessionfeed.Conversation, error) {
	sess, err := sessionagent.LoadSession(s.db, sessionID)
	if err != nil {
		return nil, err //nolint:wrapcheck // the reader names the session
	}
	a, ok := sessionagent.Of(sess.Kind)
	if !ok {
		return nil, fmt.Errorf("no agent of kind %q", sess.Kind)
	}
	return a.AllConversations(ctx, s.db, sessionID, sess.FolderPath, sess.TranscriptPath.String, s.env) //nolint:wrapcheck // the reader names the session
}

func (s transcripts) Read(ctx context.Context, c sessionfeed.Conversation, after *sessionfeed.Cursor) (*sessionfeed.Result, error) {
	c.LogEnough = true
	if s.noPrograms {
		c.Env = nil
	}
	defer c.Drop("") // nobody reads on from what the module keeps in memory
	res, err := sessionfeed.ReadMainFrom(ctx, c, after)
	// A PulledFeed says "nothing yet" or "in part" also of a file that is gone.
	if c.Pulled() && (errors.Is(err, sessionfeed.ErrPartial) || (err == nil && res != nil && len(res.Entries) == 0)) {
		if _, statErr := os.Lstat(c.Path); errors.Is(statErr, fs.ErrNotExist) {
			return nil, nil
		}
	}
	return res, err //nolint:wrapcheck // the reader names the session
}

// Reader reads what the owner wrote in the sessions Watchman covers, and keeps
// it past their transcripts.
type Reader struct {
	db     *db.DB
	source Source
	now    func() time.Time
	live   Live

	due   sync.Mutex         // one SaveDue at a time; guards saves
	saves map[int64]saveNote // what SaveDue did in this process, by session

	mu    sync.Mutex              // guards busy and sizes
	busy  map[int64]chan struct{} // by session, the read that runs; closed when it returns
	sizes map[int64]transcript    // of the current conversation at the last save, by session
}

// Live is the sessions whose agent process is up now; an error = not known.
type Live func(context.Context) (map[int64]bool, error)

// New returns the Reader of d's sessions. live tells a turn that runs from one
// whose agent was killed in it, which the row calls running for ever; nil =
// not known.
func New(d *db.DB, read Source, live Live, now func() time.Time) *Reader {
	return &Reader{db: d, source: read, live: live, now: now, saves: map[int64]saveNote{}, busy: map[int64]chan struct{}{}, sizes: map[int64]transcript{}}
}

// Read is what the owner wrote in one session since its hand-over.
type Read struct {
	SessionID int64
	Title     string
	Lines     []db.OwnerLine // saved and new ones, by time
	// ReadTo is the time of the newest entry of any kind in its conversations;
	// with none, the start of the read.
	ReadTo time.Time
	// GoneAt is when the newest lost conversation was found gone; zero = none.
	// Set also when the loss is settled and Session gives no error.
	GoneAt time.Time
	// NotCovered: Watchman does not have the session now, so it was not read.
	// Lines are what was saved of it before; that there is no new one among them
	// does not say that the owner wrote nothing.
	NotCovered bool
}

// Session reads and saves the owner's lines of session id, within 5 s. The
// error is an ErrUnread, with no lines, or an ErrGone, with those of the
// conversations that are left. A session that never ran has no lines; of one that
// Watchman does not cover only the saved ones are given (Read.NotCovered). While
// a read of the session runs, another one waits for it, within its own 5 s.
func (r *Reader) Session(ctx context.Context, id int64) (Read, error) {
	return r.within(ctx, sessionLimit, id, false)
}

// within is read within limit.
func (r *Reader) within(ctx context.Context, limit time.Duration, id int64, stopped bool) (Read, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	type answer struct {
		read Read
		err  error
	}
	a, err := inTime(ctx, r, id, func() answer {
		read, err := r.read(ctx, id, stopped)
		return answer{read, err}
	})
	if err != nil {
		return Read{SessionID: id}, unread(id, err)
	}
	return a.read, a.err
}

// inTime runs f, which reads session id, beside the caller until ctx ends: a
// disk that does not answer does not see ctx. One f at a time runs for a
// session, so a disk that hangs holds one goroutine and not one for each try:
// the next waits until it returned. A panic in f is its error: no recover of the
// caller's would see it.
func inTime[T any](ctx context.Context, r *Reader, id int64, f func() T) (T, error) {
	var none T
	ended := make(chan struct{})
	for {
		r.mu.Lock()
		running := r.busy[id]
		if running == nil {
			r.busy[id] = ended
		}
		r.mu.Unlock()
		if running == nil {
			break
		}
		select {
		case <-running:
		case <-ctx.Done():
			return none, fmt.Errorf("%w: %w", errBusy, ctx.Err())
		}
	}
	type result struct {
		v   T
		err error
	}
	done := make(chan result, 1)
	go func() {
		var res result
		defer func() {
			if p := recover(); p != nil {
				res = result{err: fmt.Errorf("panic: %v", p)}
			}
			r.mu.Lock()
			delete(r.busy, id)
			r.mu.Unlock()
			close(ended)
			done <- res
		}()
		res.v = f()
	}()
	select {
	case res := <-done:
		return res.v, res.err
	case <-ctx.Done():
		return none, ctx.Err()
	}
}

func unread(id int64, err error) error { return fmt.Errorf("session %d: %w: %w", id, ErrUnread, err) }

// read reads and saves, anew while another process saves in between.
func (r *Reader) read(ctx context.Context, id int64, stopped bool) (Read, error) {
	for {
		if err := ctx.Err(); err != nil {
			return Read{SessionID: id}, unread(id, err)
		}
		read, done, err := r.readOnce(ctx, id, stopped)
		if err != nil {
			return Read{SessionID: id}, unread(id, err)
		}
		if !done {
			continue
		}
		if read.GoneAt.IsZero() {
			return read, nil
		}
		over, err := r.settled(ctx, read)
		switch {
		case err != nil:
			return Read{SessionID: id}, unread(id, err)
		case !over:
			return read, fmt.Errorf("session %d: %w", id, ErrGone)
		}
		return read, nil
	}
}

// settled reports whether the lost conversation of read stops nothing any
// more: after it was found gone the owner wrote in the session, or dealt with an
// item that was left to him for it. A line that may not be his settles nothing.
func (r *Reader) settled(ctx context.Context, read Read) (bool, error) {
	if slices.ContainsFunc(read.Lines, func(l db.OwnerLine) bool {
		return l.At.After(read.GoneAt) && !strings.HasPrefix(l.Text, sessionfeed.DoubtMark)
	}) {
		return true, nil
	}
	return r.db.OwnerLinesGoneSettled(ctx, read.SessionID, read.GoneAt) //nolint:wrapcheck // names the read
}

// readOnce is one try of read; done is false when the saved rows changed under
// it. stopped: the caller knows that the session's agent is not running.
func (r *Reader) readOnce(ctx context.Context, id int64, stopped bool) (read Read, done bool, err error) {
	start := r.now() // before the session's state: a report after it may be of a turn this read does not have
	saved, lines, err := r.db.OwnerSessionSaved(id)
	if err != nil {
		return Read{}, false, err //nolint:wrapcheck // names the read
	}
	now, err := r.db.OwnerSessionNow(ctx, id)
	if err != nil {
		return Read{}, false, err //nolint:wrapcheck // names the read
	}
	if now == nil {
		if saved == nil {
			return Read{}, false, errNoSession
		}
		return result(*saved, lines, start), true, nil // closed: what was saved is all there is
	}
	if now.Since.IsZero() {
		// Never handed over, or taken back: not opened (WATCHMAN-04). Handed over
		// again, it is read on from what was saved.
		read = Read{ReadTo: start}
		if saved != nil {
			read = result(*saved, lines, start)
		}
		read.SessionID, read.Title, read.NotCovered = id, now.Title, true
		return read, true, nil
	}
	now.Working = now.Working && !stopped && r.mayRun(ctx, id, now.StateAt) // after the state: a process that is down by now ended that turn
	p := pass{Reader: r, start: start, now: now, lines: lines, convs: map[string]db.OwnerConversation{}}
	var from map[string]db.OwnerConversation
	if saved != nil {
		from, p.convs = saved.Conversations, maps.Clone(saved.Conversations)
		p.readTo, p.firstSaved, p.savedAt = saved.ReadTo, saved.FirstSavedAt, saved.SavedAt
		if now.Since.Before(saved.Since) {
			p.readSince = saved.Since
		} else {
			now.Since = saved.Since // one of an earlier hand-over is in there: both say one thing of every conversation
		}
		if p.convs == nil {
			p.convs = map[string]db.OwnerConversation{}
		}
	}
	if err := p.conversations(ctx); err != nil {
		return Read{}, false, err
	}
	if err := ctx.Err(); err != nil {
		return Read{}, false, err
	}
	s := now.OwnerSession
	s.Conversations, s.Since, s.ReadTo, s.FirstSavedAt, s.SavedAt = p.convs, now.Since, p.readTo, start, start
	done, err = r.db.SaveOwnerLines(s, from, p.added, p.fixed...)
	if err != nil || !done {
		return Read{}, false, err //nolint:wrapcheck // names the write
	}
	r.mu.Lock()
	r.sizes[id] = p.current
	r.mu.Unlock()
	return result(s, p.lines, start), true, nil
}

// liveAnswer is the live sessions of one read of a set, asked for when the first
// of its sessions needs them.
type liveAnswer struct {
	mu    sync.Mutex
	asked time.Time
	live  map[int64]bool
	err   error
}

type liveAnswerKey struct{}

// withOneLiveAnswer is ctx for one read of a set: the host is asked once.
func withOneLiveAnswer(ctx context.Context) context.Context {
	return context.WithValue(ctx, liveAnswerKey{}, &liveAnswer{})
}

// mayRun reports whether session id's agent process may be up. stateAt is the
// time of its last report: one since the set's answer may be of a process that
// was not up then.
func (r *Reader) mayRun(ctx context.Context, id int64, stateAt time.Time) bool {
	if r.live == nil {
		return true
	}
	set, _ := ctx.Value(liveAnswerKey{}).(*liveAnswer)
	if set == nil {
		live, err := r.askLive(ctx)
		return err != nil || live[id]
	}
	set.mu.Lock()
	defer set.mu.Unlock()
	if set.asked.IsZero() {
		set.asked = r.now()
		set.live, set.err = r.askLive(ctx)
	}
	return set.err != nil || set.live[id] || reportedAfter(stateAt, set.asked)
}

func (r *Reader) askLive(ctx context.Context) (map[int64]bool, error) {
	limit := liveLimit
	if end, ok := ctx.Deadline(); ok {
		limit = min(limit, time.Until(end)/4)
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return r.live(ctx)
}

// result is what a reader gets of s with lines.
func result(s db.OwnerSession, lines []db.OwnerLine, start time.Time) Read {
	read := Read{SessionID: s.SessionID, Title: s.Title, Lines: slices.Clone(lines), ReadTo: s.ReadTo}
	if read.ReadTo.IsZero() {
		read.ReadTo = start
	}
	for _, c := range s.Conversations {
		if c.GoneAt.After(read.GoneAt) {
			read.GoneAt = c.GoneAt
		}
	}
	slices.SortStableFunc(read.Lines, func(a, b db.OwnerLine) int { return a.At.Compare(b.At) })
	return read
}

// pass is one read of a session's conversations.
type pass struct {
	*Reader
	start               time.Time
	now                 *db.OwnerSessionNow
	firstSaved, savedAt time.Time
	ran                 bool // the session may have had a turn
	// readSince is set when the session is handed over from an earlier time than
	// the one it was read with: lines between the two were passed over, so
	// every conversation is read from its start.
	readSince    time.Time
	firstSeen    map[string]time.Time // by conversation
	readTo       time.Time
	convs        map[string]db.OwnerConversation // as saved, then as read
	lines, added []db.OwnerLine                  // all, and the new ones
	fixed        []db.OwnerLine                  // saved ones whose text changes, "" = not the owner's
	current      transcript                      // of the current conversation
}

// conversations reads every conversation of the session on from its cursor.
func (p *pass) conversations(ctx context.Context) error {
	list, err := p.source.Conversations(ctx, p.now.SessionID)
	if err != nil {
		return err //nolint:wrapcheck // the caller names the session
	}
	ids := map[string]bool{}
	for _, c := range list {
		ids[c.AgentSessionID] = true
	}
	// The ledger may not name the current one yet, or one that was saved.
	for _, conv := range append(slices.Sorted(maps.Keys(p.convs)), p.now.Current) {
		if conv != "" && !ids[conv] {
			ids[conv] = true
			list = append(list, sessionfeed.Conversation{AgentSessionID: conv})
		}
	}
	p.firstSeen = map[string]time.Time{}
	ledger, err := p.db.ListTerminalAgentSessions(p.now.SessionID)
	if err != nil {
		return err //nolint:wrapcheck // names the read
	}
	for _, l := range ledger {
		p.firstSeen[l.AgentSessionID] = l.FirstSeenAt
	}
	// A new conversation wipes the row's report of the turns before it, so a
	// session that has had another one may have had a turn in it.
	p.ran = p.now.Ran || len(list) > 1 || len(p.convs) > 0
	for _, c := range list {
		res, onward, err := p.conversation(ctx, c)
		if err != nil {
			return err
		}
		if res == nil {
			if err := p.missing(c.AgentSessionID); err != nil {
				return err
			}
			continue
		}
		p.take(c.AgentSessionID, res, onward)
	}
	return nil
}

// conversation is what came in c since it was last read, or all of it; nil
// when its transcript is not there. onward: that transcript is the one that
// was read before, its cursor fits.
func (p *pass) conversation(ctx context.Context, c sessionfeed.Conversation) (res *sessionfeed.Result, onward bool, err error) {
	rec := p.convs[c.AgentSessionID]
	if c.AgentSessionID == p.now.Current {
		p.current = transcript{conv: c.AgentSessionID, path: c.Path, size: sizeOf(c.Path)} // before the read: what comes during it is growth
	}
	if c.Path == "" {
		return nil, false, nil
	}
	again := !p.readSince.IsZero()
	// Of a lost one the cursor also tells whether this is its transcript.
	if rec.Cursor != "" && (!again || !rec.GoneAt.IsZero()) {
		cursor, err := sessionfeed.ParseCursor(rec.Cursor)
		if err != nil {
			return nil, false, err //nolint:wrapcheck // the caller names the session
		}
		res, err = p.source.Read(ctx, c, &cursor)
		if err != nil && !errors.Is(err, sessionfeed.ErrShort) {
			return nil, false, err //nolint:wrapcheck // the caller names the session
		}
		onward = err == nil && res != nil && !res.Replaced
		if err == nil && !again {
			return res, onward, nil
		}
	}
	res, err = p.source.Read(ctx, c, nil)
	return res, onward, err //nolint:wrapcheck // the caller names the session
}

// take adds what was read of conv. Lines that are there already, from an
// earlier read of the same text or copied from another conversation, are not
// added again.
func (p *pass) take(conv string, res *sessionfeed.Result, onward bool) {
	rec := p.convs[conv]
	goneAt := rec.GoneAt
	if !goneAt.IsZero() && !rec.Another && p.isBack(conv, rec, res, onward) {
		goneAt = time.Time{}
	}
	for _, e := range res.Entries {
		if e.At.After(p.readTo) {
			p.readTo = e.At
		}
	}
	upgraded := p.taken(conv, res)
	lines := Filter(res.Entries, p.now.Since)
	begun := rec.Begun && onward && p.readSince.IsZero() // false when read from its start
	if !begun {
		lines = p.judgeFirst(conv, res.Entries, lines)
		begun = slices.ContainsFunc(res.Entries, func(e sessionfeed.Entry) bool { return !beforeFirstPrompt(e.Kind) })
	}
	for _, l := range lines {
		l.Conv = conv
		if !upgraded[l.EntryID] && !p.has(l) && !p.wasQueued(l) {
			if l.At.IsZero() {
				l.At = p.start
			}
			p.lines, p.added = append(p.lines, l), append(p.added, l)
		}
	}
	current := conv == p.now.Current
	p.convs[conv] = db.OwnerConversation{
		Cursor: sessionfeed.Cursor{Conv: conv, Offset: res.Offset, Mark: res.Mark}.String(),
		ReadAt: p.start, Complete: !current || !p.now.Working, Current: current, GoneAt: goneAt, Another: !goneAt.IsZero(),
		Begun: begun,
	}
}

// firstPrompt is the id of the entry that may be the prompt the session was
// started with by somebody else, "" = none: the one that opens the session's
// first conversation, of which entries is the start or what came after a read
// that found no turn, under the owner's name. A
// conversation after a /clear has none, and neither has a restart that goes on in
// the same one. theirs: it is that prompt, by the hash the start kept.
func (p *pass) firstPrompt(conv string, entries []sessionfeed.Entry) (id string, theirs bool) {
	if !p.now.StartedForHim {
		return "", false
	}
	seen, known := p.firstSeen[conv]
	for other, at := range p.firstSeen {
		if other != conv && (!known || !at.After(seen)) {
			return "", false
		}
	}
	for _, e := range entries {
		if beforeFirstPrompt(e.Kind) {
			continue
		}
		if e.Kind != sessionfeed.KindOwner {
			return "", false // a prompt known to be another's, or a turn that it began
		}
		// One that waits in the queue has another id once it is taken: it
		// stays in doubt.
		return e.ID, e.HasPromptHash(p.now.StartPromptHash) && !sessionfeed.IsQueuedID(e.ID)
	}
	return "", false
}

// beforeFirstPrompt reports a kind that may come before a conversation's first
// prompt; any other is that prompt or comes after it.
func beforeFirstPrompt(k sessionfeed.Kind) bool {
	return k == sessionfeed.KindBrief || k == sessionfeed.KindEvent || k == sessionfeed.KindSeparator
}

// judgeFirst is lines, those of entries (see firstPrompt), without the prompt
// somebody else started the session with. A first line that is not known to be
// that prompt may be words the owner typed first: it is never dropped, only put
// behind sessionfeed.DoubtMark.
func (p *pass) judgeFirst(conv string, entries []sessionfeed.Entry, lines []db.OwnerLine) []db.OwnerLine {
	id, theirs := p.firstPrompt(conv, entries)
	if id == "" {
		return lines
	}
	if theirs {
		return slices.DeleteFunc(lines, func(l db.OwnerLine) bool { return l.EntryID == id })
	}
	for i := range lines {
		if lines[i].EntryID == id && !strings.HasPrefix(lines[i].Text, sessionfeed.DoubtMark) {
			lines[i].Text = sessionfeed.DoubtMark + lines[i].Text
		}
	}
	return lines
}

// taken puts right the saved lines that waited in the agent's queue when they
// were read and that the agent took since: one that is the owner's loses its
// doubt and keeps its place and time, one that is not goes. The ids are those of
// the entries that are saved with this.
func (p *pass) taken(conv string, res *sessionfeed.Result) map[string]bool {
	ids := map[string]bool{}
	for _, t := range res.Taken {
		queued := Filter([]sessionfeed.Entry{t.Queued}, time.Time{})
		if len(queued) == 0 {
			continue
		}
		for i := len(p.lines) - 1; i >= 0; i-- { // one he put back and typed again is there twice: the newest was taken
			l := p.lines[i]
			if l.Conv != conv || !isQueued(l) || l.Text != queued[0].Text {
				continue
			}
			text := ""
			if e := slices.IndexFunc(res.Entries, func(e sessionfeed.Entry) bool { return t.ID != "" && e.ID == t.ID }); e >= 0 {
				if own := Filter(res.Entries[e:e+1], time.Time{}); len(own) > 0 {
					text, ids[t.ID] = own[0].Text, true
				}
			}
			p.fix(i, text)
			break
		}
	}
	return ids
}

// wasQueued puts right the saved line that is l, read anew from the start after
// it had waited in the queue.
func (p *pass) wasQueued(l db.OwnerLine) bool {
	i := slices.IndexFunc(p.lines, func(o db.OwnerLine) bool {
		return o.Conv == l.Conv && isQueued(o) && o.At.Equal(l.At) && o.Text == sessionfeed.DoubtMark+l.Text
	})
	if i < 0 {
		return false
	}
	p.fix(i, l.Text)
	return true
}

// fix gives line i the text, or removes it when that is "".
func (p *pass) fix(i int, text string) {
	l := p.lines[i]
	l.Text = text
	p.fixed = append(p.fixed, l)
	p.lines = slices.Clone(p.lines)
	if text == "" {
		p.lines = slices.Delete(p.lines, i, i+1)
		return
	}
	p.lines[i] = l
}

// isQueued reports a line that was read while it waited in the agent's queue,
// and of which nobody knows yet whose it is.
func isQueued(l db.OwnerLine) bool {
	return sessionfeed.IsQueuedID(l.EntryID) && strings.HasPrefix(l.Text, sessionfeed.DoubtMark)
}

// Same reports whether a and b are one line: the same text at the same time, or
// one entry, whose text changes when the agent takes it from its queue.
func Same(a, b db.OwnerLine) bool {
	return a.At.Equal(b.At) && (a.Text == b.Text || (a.Conv == b.Conv && a.EntryID == b.EntryID))
}

// isBack reports whether what was read of conv, which was lost, proves that
// its transcript is back, and not a new one the agent began in its place: the
// cursor of the last read fits it, or it has every line that was saved. With
// neither, an entry from before the loss was found does: a new one begins
// after it.
func (p *pass) isBack(conv string, rec db.OwnerConversation, res *sessionfeed.Result, onward bool) bool {
	if onward {
		return true
	}
	there := p.judgeFirst(conv, res.Entries, Filter(res.Entries, time.Time{}))
	saved := false
	for _, l := range p.lines {
		if l.Conv != conv || isQueued(l) {
			continue
		}
		saved = true
		if !slices.ContainsFunc(there, func(o db.OwnerLine) bool {
			return o.Text == l.Text && (o.At.IsZero() || o.At.Equal(l.At))
		}) {
			return false
		}
	}
	if saved {
		return true
	}
	return rec.Cursor == "" && slices.ContainsFunc(res.Entries, func(e sessionfeed.Entry) bool {
		return !e.At.IsZero() && e.At.Before(rec.GoneAt)
	})
}

// has reports whether l is there already: the same text at the same time, or
// for a line with no time the same entry. One in doubt is there also as the
// owner's: a first prompt that was read on from an empty start (firstPrompt).
func (p *pass) has(l db.OwnerLine) bool {
	return slices.ContainsFunc(p.lines, func(o db.OwnerLine) bool {
		if o.Text != l.Text && sessionfeed.DoubtMark+o.Text != l.Text {
			return false
		}
		if !l.At.IsZero() {
			return o.At.Equal(l.At)
		}
		// The store tells two texts of one entry id apart with "#2".
		return o.Conv == l.Conv && (o.EntryID == l.EntryID || strings.HasPrefix(o.EntryID, l.EntryID+"#"))
	})
}

// missing judges conv, whose transcript is not there; the first rule that
// fits wins.
func (p *pass) missing(conv string) error {
	rec, known := p.convs[conv]
	current := conv == p.now.Current
	told := !rec.GoneAt.IsZero() && !rec.ReadAt.After(rec.GoneAt) // and no other transcript was read there since
	// A turn reported since may be in it if it is the current conversation, or
	// was at the last look. With no time of a report nobody knows.
	mayHold := current || rec.Current
	complete := rec.Complete && !p.passedOver(conv, rec) && (!mayHold || (!p.now.StateAt.IsZero() && !reportedAfter(p.now.StateAt, rec.ReadAt)))
	switch {
	case !p.ran:
		return nil
	case current && p.now.Working:
		return fmt.Errorf("the transcript of the running conversation: %w", fs.ErrNotExist)
	case told && !p.passedOver(conv, rec) && !(mayHold && reportedAfter(p.now.StateAt, rec.GoneAt)): // once is enough
		return nil
	case !told && complete:
		rec.ReadAt, rec.Current = p.start, current
	case !known && p.neverStarted(current, p.firstSeen[conv]):
		return nil // no record: nothing is known of it, and its first turn is read from the start
	default:
		at := p.start
		// The next conversation began after the last turn this one can have had.
		if next := p.firstSeen[p.now.Current]; told && !current && next.After(rec.GoneAt) && next.Before(at) {
			at = next
		}
		rec.GoneAt, rec.Complete, rec.Current = at, false, current
	}
	p.convs[conv] = rec
	return nil
}

// passedOver reports whether conv may have lines that the reads before passed
// over, from before the hand-over they went by.
func (p *pass) passedOver(conv string, rec db.OwnerConversation) bool {
	return !p.readSince.IsZero() && rec.Cursor != "" && p.firstSeen[conv].Before(p.readSince)
}

// neverStarted reports that a conversation nothing was read of had no turn: it
// came after the first save, and every turn since was read. The start of a
// conversation wipes the row's report of the turn before it, so it counts as
// a report; for the conversation that began with it, it says that there was no
// turn yet.
func (p *pass) neverStarted(current bool, firstSeen time.Time) bool {
	if p.firstSaved.IsZero() || !firstSeen.After(p.firstSaved) || p.now.StateAt.IsZero() {
		return false
	}
	begun := current && !p.now.Reported && !firstSeen.Before(p.now.StateAt.Truncate(time.Second))
	return begun || !reportedAfter(p.now.StateAt, p.savedAt)
}

// maxLineEnd is how much of each end of a line longer than both is kept: the
// two together stay over the 40,000 characters a review before a merge takes,
// so that review still goes to the owner.
const maxLineEnd = 20_001

// cutMark stands where the middle of a line was cut out.
const cutMark = "… [cut] …"

// Filter picks the owner's lines written since the hand-over (since) out of
// entries, in their order, with secrets redacted. What another session,
// Watchtower, the app or the harness wrote is not the owner's
// (sessionfeed.TypedByOthers, OwnerWords), and a record that may hold both is
// kept behind sessionfeed.DoubtMark; what the owner sends from the phone
// is, though Watchtower types it. since counts from the start of its second, as
// a transcript may hold whole seconds. A line whose time could not be read
// counts too, with a zero At: that sorts first and compares as older than any
// approval, so the caller must give it the time of the read that first saw it
// before it saves or compares the line (the store keeps the first time).
func Filter(entries []sessionfeed.Entry, since time.Time) []db.OwnerLine {
	since = since.Truncate(time.Second)
	var out []db.OwnerLine
	for _, e := range entries {
		if e.Kind != sessionfeed.KindOwner || sessionfeed.TypedByOthers(e.Text) || (!e.At.IsZero() && e.At.Before(since)) {
			continue
		}
		e.Text = instructions.StripWholeAppStartPrompts(e.Text) // before OwnerWords, whose mark would hide a prompt's start
		text := sessionfeed.OwnerWords(e)
		if text == "" {
			continue
		}
		out = append(out, db.OwnerLine{Conv: e.Conversation, EntryID: e.ID, At: e.At, Text: cutMiddle(watchman.Redact(text))})
	}
	return out
}

const (
	newestLines = 10
	newestRunes = 4000
)

// Newest is the lines a model is shown: the newest 10 that fit in 4,000
// characters, oldest first. One longer than that keeps its two ends, where its
// last words are.
func Newest(lines []db.OwnerLine) []db.OwnerLine {
	lines = lines[max(0, len(lines)-newestLines):]
	from, left := len(lines), newestRunes
	out := slices.Clone(lines)
	for i := len(out) - 1; i >= 0; i-- {
		size := len([]rune(out[i].Text))
		if size > newestRunes {
			out[i].Text, size = cutTo(out[i].Text, newestRunes/2), newestRunes
		}
		if size > left {
			break
		}
		from, left = i, left-size
	}
	return out[from:]
}

// cutMiddle keeps the first and the last maxLineEnd characters of a line
// longer than both together.
func cutMiddle(s string) string { return cutTo(s, maxLineEnd) }

// cutTo keeps the first and the last end characters of a text longer than
// both together.
func cutTo(s string, end int) string {
	r := []rune(s)
	if len(r) <= 2*end {
		return s
	}
	return string(r[:end]) + cutMark + string(r[len(r)-end:])
}
