package sources

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"watchtower/internal/agentlog"
	"watchtower/internal/db"
	"watchtower/internal/hub/actions/handlers"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/wire"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
)

// The session_chat payload's caps (SessionChatPayload, FEED-05).
const (
	MaxChatEntries = 300
	MaxChatText    = 4000
	MaxChatBytes   = 600_000
	maxChatLabel   = 200
	// ChatTailEntries is the cold open's first payload: the newest entries
	// the phone draws first, before the full MaxChatEntries.
	ChatTailEntries = 40
)

// phoneFeedKinds are the FEED-02 kinds a session_chat payload carries
// (SessionFeedEntry.phoneKinds): no tool calls, thinking, events or kinds a
// newer reader adds.
var phoneFeedKinds = []sessionfeed.Kind{
	sessionfeed.KindOwner, sessionfeed.KindAgent, sessionfeed.KindAskAnswer, sessionfeed.KindWatchtower,
	sessionfeed.KindBrief, sessionfeed.KindSubagent, sessionfeed.KindSeparator,
}

// ChatTiming is the session chat runner's cadence (SessionChatRunner.Timing;
// the watch length is handlers.ChatWatchLength).
type ChatTiming struct {
	// Every is the regular run of a live session.
	Every time.Duration
	// Timeout bounds one feed read.
	Timeout time.Duration
	// Wake is how often the loop looks for due watches.
	Wake time.Duration
	// MinGap is the least time between the start of a run's last read and
	// a read a Kick asks for (zero: no floor).
	MinGap time.Duration
}

// StandardChatTiming is SessionChatRunner.Timing.standard.
var StandardChatTiming = ChatTiming{Every: 3 * time.Second, Timeout: 30 * time.Second, Wake: 2 * time.Second, MinGap: 750 * time.Millisecond}

// ChatFetch reads a session's whole feed (toolUseID "") or one subagent's.
type ChatFetch func(ctx context.Context, sessionID int64, toolUseID string) ([]sessionfeed.Entry, error)

// SessionChatOptions wires the session_chat source. Timing zero is
// StandardChatTiming; Fetch nil reads the feed in-process with
// sessionfeed.ReadSession (what `workbench session-feed --json` prints)
// under Dirs (zero = ~/.claude/projects and the Codex home); Liveness nil is
// nothing live; Active nil is always (the hub's linked-phone gate); OnChange
// (nil = none) is called after a run stored a payload that differs from the
// previous one — the hub nudges the publisher's fast lane with it; Now nil
// is time.Now and must be the clock the session_chat_request handler stamps
// the watches with. Live reads a live session's activity for the main chat's
// payload (nil: sessionagent.ReadSessionLive in-process under Dirs).
type SessionChatOptions struct {
	Timing   ChatTiming
	Fetch    ChatFetch
	Live     func(ctx context.Context, sessionID int64) (*sessionfeed.Live, error)
	Dirs     sessionfeed.Dirs
	Liveness func() Liveness
	Active   func() bool
	OnChange func()
	Now      func() time.Time
}

// SessionChatSource is the `session_chat` slice (FEED-05), record
// `session_chat-<session id>` or, for a subagent's feed,
// `session_chat-<session id>-<agent id>`: the capped chat of a workbench
// session the phone watches (handlers.ChatWatches, opened by
// session_chat_request for 5 minutes). Per watch it reads the feed once
// when the watch opens, every 3 s while the session is live, and once more
// after it stopped being live; a finished session runs once per watch. The
// first read of a new watch whose feed is longer than ChatTailEntries stores
// the newest ChatTailEntries first and keeps the full payload, encoded from
// the same parse, for the next pass (tail first, one read).
//
// The payloads live in this source's memory only: never in watchtower.db
// (FEED-01) nor the hub sidecar, sealed only when the publisher pushes them.
// A watch that expires loses its payload (the publisher deletes the record);
// with no linked phone every watch and payload is dropped for good, and so
// when Run returns. A failed, undecodable or hung read keeps the last
// payload. Wire shape: the Kit mirror WatchtowerKit.SessionChat.
type SessionChatSource struct {
	w    handlers.ChatWatches
	d    *db.DB
	o    SessionChatOptions
	mu   sync.Mutex
	runs map[chatKey]*chatRun
	// generation is bumped when everything is dropped: a read that began
	// under another generation stores nothing.
	generation int
	// wake ends the loop's wait for its next tick (a phone request).
	wake chan struct{}
	// encode is encodeChatPayload (a test seam).
	encode func(feed []sessionfeed.Entry, sessionID int64, agentID string, live bool, act *chatActivity, limit int) ([]byte, error)
}

// chatKey is one watched feed.
type chatKey struct {
	session          int64
	agent, toolUseID string
}

// id is the record id: "<session>" or "<session>-<agent>".
func (k chatKey) id() string {
	if k.agent == "" {
		return strconv.FormatInt(k.session, 10)
	}
	return strconv.FormatInt(k.session, 10) + "-" + k.agent
}

type chatRun struct {
	last       time.Time
	payload    []byte
	storedLive bool
	// storedAt is when payload was stored. tail is set while payload is a
	// cold open's tail; full is the full payload of the same read, held
	// until a pass stores it or a newer payload replaces the tail.
	// tailOffered: Items handed the tail to the publisher; tailSaved: the
	// publisher's save acknowledged it, so the full payload may follow at
	// once (before that it waits for the save or the next tick, so the
	// phone gets the small tail first).
	storedAt    time.Time
	tail        bool
	full        []byte
	tailOffered bool
	tailSaved   bool
	// watchAt is the ReceivedAt of the watch the run belongs to: another
	// watch of the same key (the old one expired, a new request opened one)
	// is another run.
	watchAt time.Time
	// open is the watch's one timing line, pending until the publisher
	// saved or confirmed the first payload, or the run ends (nil: logged,
	// or none owed).
	open *chatOpen
	// activityFailed: a Live read of this watch failed and was logged (once
	// per watch).
	activityFailed bool
	// kicked: the session changed since the last read began (Kick); the
	// run is due MinGap after that read's start (readStart), whatever Every
	// says. last, the pass that took the run, alone drives Every.
	kicked    bool
	readStart time.Time
}

// chatOpen is the numbers of one watch's open, logged once (chatOpenLine).
// The line's builder is the one place a field is added.
type chatOpen struct {
	requestAgeMS int64
	readMS       int64
	entries      int
	// payloadBytes and storedAt are the watch's first stored payload (zero
	// until a read stored one; the tail on a cut cold open).
	payloadBytes int
	storedAt     time.Time
	// tailCut: the first payload was a tail; fullBytes is the size of the
	// same read's full payload (0 when it failed to encode). fullPending is
	// set while that encode runs: a save meanwhile is kept in saved and
	// savedAt, and the line is logged once the size is known.
	tailCut     bool
	fullBytes   int
	fullPending bool
	saved       string
	savedAt     time.Time
	// offered is set when Items handed a payload to the publisher, so only
	// a save of this watch's payload closes the line; offeredBytes,
	// offeredAt (its store time) and offeredTail are that payload, taken at
	// the publisher's last Items, which the save that follows is of.
	offered      bool
	offeredBytes int
	offeredAt    time.Time
	offeredTail  bool
	// lastOpen is the phone's previous open, sent with the request that
	// opened this watch.
	lastOpen *handlers.ChatOpenTiming
}

// How a watch's payload ended up on the relay, the line's saved= value.
const (
	chatSavedOK        = "ok"        // the publisher saved it (stored_to_saved_ms follows)
	chatSavedUnchanged = "unchanged" // it was already published, nothing written
	chatSavedNone      = "none"      // the watch ended before either
)

// chatOpenLine is the `session chat open` log line: numbers and enums only,
// never entry text or a title. A watch that never read says read=none.
// payload_bytes and stored_to_saved_ms describe the payload the publisher
// last took (the first stored one when it took none): on a cut cold open
// first=tail|full says which, and full_bytes is the cold read's full
// payload. savedAt is the save's time (saved=ok only). The phone's previous
// open follows as last_open_* when its request sent one.
func chatOpenLine(o chatOpen, saved string, savedAt time.Time) string {
	line := fmt.Sprintf("hub slices: session chat open: request_age_ms=%d", o.requestAgeMS)
	if o.storedAt.IsZero() {
		return line + " read=none saved=" + saved + o.lastOpen.Fields()
	}
	size, storedAt, first := o.payloadBytes, o.storedAt, "tail"
	if o.offered {
		size, storedAt = o.offeredBytes, o.offeredAt
		if !o.offeredTail {
			first = "full"
		}
	}
	line += fmt.Sprintf(" read_ms=%d entries=%d payload_bytes=%d saved=%s", o.readMS, o.entries, size, saved)
	if saved == chatSavedOK {
		line += fmt.Sprintf(" stored_to_saved_ms=%d", max(savedAt.Sub(storedAt).Milliseconds(), 0))
	}
	if o.tailCut {
		line += fmt.Sprintf(" first=%s full_bytes=%d", first, o.fullBytes)
	}
	return line + o.lastOpen.Fields()
}

// SessionChat builds the session_chat source over the phone's watches.
func SessionChat(w handlers.ChatWatches, d *db.DB, o SessionChatOptions) *SessionChatSource {
	if o.Timing == (ChatTiming{}) {
		o.Timing = StandardChatTiming
	}
	if o.Liveness == nil {
		o.Liveness = func() Liveness { return Liveness{} }
	}
	if o.Active == nil {
		o.Active = func() bool { return true }
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	s := &SessionChatSource{w: w, d: d, o: o, runs: map[chatKey]*chatRun{}, wake: make(chan struct{}, 1), encode: encodeChatPayload}
	dirs := o.Dirs
	if (o.Fetch == nil || o.Live == nil) && dirs == (sessionfeed.Dirs{}) {
		dirs = defaultFeedDirs()
	}
	if s.o.Fetch == nil {
		s.o.Fetch = func(ctx context.Context, id int64, toolUseID string) ([]sessionfeed.Entry, error) {
			return sessionagent.ReadSession(ctx, d, id, toolUseID, dirs)
		}
	}
	if s.o.Live == nil {
		s.o.Live = func(ctx context.Context, id int64) (*sessionfeed.Live, error) {
			return sessionagent.ReadSessionLive(ctx, d, id, dirs, o.Now())
		}
	}
	return s
}

// defaultFeedDirs is the CLI's transcript dirs: ~/.claude/projects (never
// CLAUDE_CONFIG_DIR) and $CODEX_HOME when absolute, else ~/.codex.
func defaultFeedDirs() sessionfeed.Dirs {
	dirs := sessionfeed.Dirs{ClaudeProjects: filepath.Join(agentlog.DefaultClaudeDir(), "projects")}
	if dir := os.Getenv("CODEX_HOME"); filepath.IsAbs(dir) {
		dirs.CodexHome = dir
	} else if home, err := os.UserHomeDir(); err == nil {
		dirs.CodexHome = filepath.Join(home, ".codex")
	}
	return dirs
}

// Kind is "session_chat".
func (s *SessionChatSource) Kind() hubslices.Kind { return hubslices.KindSessionChat }

// Items is the watched feeds that have a payload. With no linked phone it
// drops every watch and payload and publishes nothing, so a phone that
// links later never sees an old chat.
func (s *SessionChatSource) Items(context.Context) ([]hubslices.Item, error) {
	if !s.o.Active() {
		s.dropAll()
		return nil, nil
	}
	var ended []string
	defer logLines(&ended) // after the unlock below
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ended = s.syncLocked()
	var items []hubslices.Item
	for k, r := range s.runs {
		if r.payload != nil {
			// A save already kept for the line (see Saved) pairs with the
			// offer it followed: a later cycle does not replace that offer.
			if o := r.open; o != nil && !o.storedAt.IsZero() && o.saved == "" {
				o.offered, o.offeredBytes, o.offeredAt, o.offeredTail = true, len(r.payload), r.storedAt, r.tail
			}
			r.tailOffered = r.tailOffered || r.tail
			// The publisher owns (and clears) what Items returns.
			items = append(items, hubslices.Item{ID: k.id(), Payload: bytes.Clone(r.payload)})
		}
	}
	slices.SortFunc(items, func(a, b hubslices.Item) int { return cmp.Compare(a.ID, b.ID) })
	return items, nil
}

// Run is the runner's loop until ctx ends; on return every watch and
// payload is dropped (nothing transcript-derived outlives the hub).
func (s *SessionChatSource) Run(ctx context.Context) error {
	defer s.dropAll()
	t := time.NewTicker(s.o.Timing.Wake)
	defer t.Stop()
	for {
		if s.o.Active() {
			s.RunDue(ctx)
			// A run that became takeable during the pass (its floor ended
			// while other feeds were read, or its full payload was just
			// stored under a kick) gets a pass at once: the wake that
			// started this pass was consumed.
			if s.passAgain() {
				notify(s.wake)
			}
		} else {
			s.dropAll()
		}
		// A run held back only by its MinGap floor — kicked, or due by
		// Every — is read when the floor ends, not on the next tick.
		var gap <-chan time.Time
		var gt *time.Timer
		if d, ok := s.kickWait(); ok {
			gt = time.NewTimer(d)
			gap = gt.C
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		case <-s.wake:
		case <-gap:
		}
		if gt != nil {
			gt.Stop()
		}
	}
}

// Kick asks for a read of every watched feed of the session as soon as
// MinGap has passed since its last read began (its state changed, or a line
// the phone sent was applied). A session with no run is ignored: a watch
// not yet synced reads on its open anyway. Safe from any goroutine; it
// takes only s.mu, which no holder keeps across a read. Only a run newly
// kicked wakes the loop: a run already kicked has its gap timer armed
// (kickWait) or its read pending.
func (s *SessionChatSource) Kick(sessionID int64) {
	s.mu.Lock()
	woke := false
	for k, r := range s.runs {
		if k.session == sessionID && !r.kicked {
			r.kicked, woke = true, true
		}
	}
	s.mu.Unlock()
	if woke {
		notify(s.wake)
	}
}

// kickWait is how long until the earliest run held back only by the MinGap
// floor — kicked, or due by Every — may read; false when none waits on it.
// Only a floor still running counts, so the wait is never zero for a run
// takeDue would not take; a run already takeable gets its pass through
// passAgain. A run holding a full payload waits for its release (takeDue),
// which a save or the tick brings.
func (s *SessionChatSource) kickWait() (time.Duration, bool) {
	now := s.o.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	var wait time.Duration
	found := false
	for _, r := range s.runs {
		floor := s.o.Timing.MinGap - now.Sub(r.readStart)
		due := r.kicked || !r.last.IsZero() && now.Sub(r.last) >= s.o.Timing.Every
		if r.full != nil || floor <= 0 || !due {
			continue
		}
		d := floor
		if !found || d < wait {
			wait, found = d, true
		}
	}
	return wait, found
}

// RequestWatches is the watches the session_chat_request handler opens:
// each Watch also wakes the loop, so the pass that reads a new watch starts
// at once instead of on the next tick (runners on request). A pass in
// flight finishes first and one more follows; a burst of requests costs at
// most that one pass, which reads only what is due (Every per watch).
func (s *SessionChatSource) RequestWatches() handlers.ChatWatches {
	return wakingWatches{ChatWatches: s.w, s: s, wake: s.wake}
}

type wakingWatches struct {
	handlers.ChatWatches
	s    *SessionChatSource
	wake chan struct{}
}

func (w wakingWatches) Watch(cw handlers.ChatWatch) {
	w.ChatWatches.Watch(cw)
	// The watch's run exists from its request on, so a watch that ends
	// before the first pass still logs its open line.
	w.s.syncRequest(cw)
	notify(w.wake)
}

// RunDue is one pass: the due watches, one after the other. A ctx that ends
// during the pass stops it before its next read and the read in flight
// stores nothing. It returns the record ids whose read was started.
func (s *SessionChatSource) RunDue(ctx context.Context) []string {
	gen, due := s.takeDue()
	var attempted []string
	for _, d := range due {
		if ctx.Err() != nil || !s.isCurrent(gen) {
			break
		}
		if d.full == nil {
			attempted = append(attempted, d.key.id())
		}
		s.run(ctx, d, gen)
	}
	return attempted
}

// isCurrent: nothing was dropped since the pass of generation gen began.
func (s *SessionChatSource) isCurrent(gen int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.generation == gen
}

// activeKeys is the open watches.
func (s *SessionChatSource) activeKeys() map[chatKey]handlers.ChatWatch {
	out := map[chatKey]handlers.ChatWatch{}
	for _, w := range s.w.Active(s.o.Now()) {
		out[chatKey{session: w.SessionID, agent: w.AgentID, toolUseID: w.ToolUseID}] = w
	}
	return out
}

// prune drops the runs of watches no longer open, or of another watch of
// the same key (see chatRun.watchAt), and returns the open lines of those
// that never closed theirs; s.mu held.
func (s *SessionChatSource) prune(active map[chatKey]handlers.ChatWatch) []string {
	var ended []string
	for k, r := range s.runs {
		w, ok := active[k]
		if ok && (w.ReceivedAt.IsZero() || r.watchAt.IsZero() || r.watchAt.Equal(w.ReceivedAt)) {
			continue
		}
		if r.open != nil {
			saved, at := chatSavedNone, time.Time{}
			if r.open.saved != "" {
				saved, at = r.open.saved, r.open.savedAt
			}
			ended = append(ended, chatOpenLine(*r.open, saved, at))
		}
		delete(s.runs, k)
	}
	return ended
}

// syncLocked takes the registry's open watches and makes the runs match:
// those of ended watches (or of another watch of the same key) go, the open
// lines they still owed returned for logging after s.mu is released; a run
// is created for each watch that has none. s.mu held, and the snapshot is
// taken under it: a pass that read the registry before locking could prune
// the run another pass installed meanwhile. Lock order is s.mu, then the
// registry's own lock; the registry never calls back into the source while
// holding it (Watch only returns, the source's sync follows).
func (s *SessionChatSource) syncLocked() (map[chatKey]handlers.ChatWatch, []string) {
	active := s.activeKeys()
	ended := s.prune(active)
	for k, w := range active {
		if _, ok := s.runs[k]; ok {
			continue
		}
		r := &chatRun{watchAt: w.ReceivedAt, open: &chatOpen{lastOpen: w.LastOpen}}
		if !w.RequestedAt.IsZero() && !w.ReceivedAt.IsZero() {
			r.open.requestAgeMS = max(w.ReceivedAt.Sub(w.RequestedAt).Milliseconds(), 0)
		}
		s.runs[k] = r
	}
	return active, ended
}

// syncRequest is syncLocked after the request cw (it holds nothing). The
// phone's last_open rides on the open line of the watch cw opened; a repeat
// inside a live watch has no line of its own, so its last_open gets one.
func (s *SessionChatSource) syncRequest(cw handlers.ChatWatch) {
	var ended []string
	defer logLines(&ended)
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ended = s.syncLocked()
	if cw.LastOpen == nil {
		return
	}
	k := chatKey{session: cw.SessionID, agent: cw.AgentID, toolUseID: cw.ToolUseID}
	if r, ok := s.runs[k]; !ok || !r.watchAt.Equal(cw.ReceivedAt) {
		ended = append(ended, handlers.LastOpenLine+cw.LastOpen.Fields())
	}
}

// logLines logs what a pass collected under s.mu, once it is released.
func logLines(lines *[]string) {
	for _, l := range *lines {
		log.Print(l)
	}
}

// dueRun is a feed to read and the watch (its ReceivedAt) it is read for;
// full is set instead when the pass only stores the full payload a cold
// open's tail left (no read).
type dueRun struct {
	key     chatKey
	watchAt time.Time
	full    []byte
}

// takeDue drops the runs of expired watches and stamps the due ones as
// attempted now, by session then agent id. A run holding a full payload
// after its tail is due with it once the publisher saved the tail, or a
// Wake after the tail was stored (the save never came): an earlier pass —
// a tick, another chat's wake — leaves it, so the phone gets the small tail
// first. The run keeps it until a store commits it, so a pass cut before
// the store leaves it for the next; its read cadence (last) stays the tail
// read's, and a kick waits until it is stored. A kicked run is due once
// MinGap has passed since its last read began, finished session or not.
// MinGap is a floor for every read of a run, the regular one too: a pass
// late behind a slow feed does not read a feed again sooner than MinGap
// after its last read began. run stamps readStart and clears the kick when
// the read really starts (a pass reads its feeds one after the other), so a
// kick that lands before that start is covered by it and one that lands
// during it reads once more. Every still counts from last, the pass's
// stamp: a slow read of another feed in the same pass does not stretch this
// one's cadence. Which runs it takes is takeable's rule.
func (s *SessionChatSource) takeDue() (int, []dueRun) {
	live := s.o.Liveness().Runs
	now := s.o.Now()
	var ended []string
	defer logLines(&ended)
	s.mu.Lock()
	defer s.mu.Unlock()
	var active map[chatKey]handlers.ChatWatch
	active, ended = s.syncLocked()
	var due []dueRun
	for k := range active {
		r := s.runs[k]
		_, isLive := live[k.session]
		switch {
		case !s.takeable(r, now, isLive):
		case r.full != nil:
			due = append(due, dueRun{key: k, watchAt: r.watchAt, full: r.full})
		default:
			r.last, r.kicked = now, false
			due = append(due, dueRun{key: k, watchAt: r.watchAt})
		}
	}
	slices.SortFunc(due, func(a, b dueRun) int {
		return cmp.Or(cmp.Compare(a.key.session, b.key.session), cmp.Compare(a.key.agent, b.key.agent))
	})
	return s.generation, due
}

// takeable is takeDue's rule for one run of an open watch at now; s.mu
// held. A run holding a full payload is taken (to store it, no read) once
// the publisher saved its tail or a Wake passed since the tail was stored.
// Any other run waits out the MinGap floor from its last read's start, then
// is taken when kicked, on its first pass, or once Every passed since the
// pass that last took it — unless it is a finished session whose non-live
// payload is already stored.
func (s *SessionChatSource) takeable(r *chatRun, now time.Time, isLive bool) bool {
	if r.full != nil {
		return r.tailSaved || now.Sub(r.storedAt) >= s.o.Timing.Wake
	}
	if now.Sub(r.readStart) < s.o.Timing.MinGap {
		return false // the floor: no read sooner than MinGap after the last began
	}
	return r.last.IsZero() || r.kicked || now.Sub(r.last) >= s.o.Timing.Every && (isLive || r.payload == nil || r.storedLive)
}

// passAgain reports whether the next takeDue would take a run now, after a
// pass: one whose floor ended or whose full payload became storable while
// the pass read other feeds. It syncs with the registry first, as takeDue
// does, so an ended watch is pruned rather than counted. It cannot spin:
// takeDue takes every run it counts, and a taken run is held again — by
// the floor from its read's start, by last for Every, by the stored full
// payload being gone.
func (s *SessionChatSource) passAgain() bool {
	live := s.o.Liveness().Runs
	now := s.o.Now()
	var ended []string
	defer logLines(&ended)
	s.mu.Lock()
	defer s.mu.Unlock()
	var active map[chatKey]handlers.ChatWatch
	active, ended = s.syncLocked()
	for k := range active {
		_, isLive := live[k.session]
		if s.takeable(s.runs[k], now, isLive) {
			return true
		}
	}
	return false
}

// run reads one feed and stores its payload, unless the watch expired, the
// source was dropped or ctx ended meanwhile. A run handed a full payload
// stores it without a read. The main chat of a live session also reads its
// activity after the entries, within the same Timeout; the full payload
// carries it, the tail never, and a cold open's tail is stored before the
// activity read so it never waits on it. A failed read keeps the entries
// but drops the activity (dropActivity).
func (s *SessionChatSource) run(ctx context.Context, d dueRun, gen int) {
	if d.full != nil {
		s.store(d, gen, chatStore{payload: d.full, held: true})
		return
	}
	k := d.key
	readAt := s.o.Now()
	s.startRead(d, gen, readAt)
	rctx, cancel := context.WithTimeout(ctx, s.o.Timing.Timeout)
	defer cancel()
	entries, err := bounded(rctx, s.o.Timing.Timeout, func(ctx context.Context) ([]sessionfeed.Entry, error) {
		return s.o.Fetch(ctx, k.session, k.toolUseID)
	})
	if ctx.Err() != nil {
		return
	}
	switch {
	case errors.Is(err, errRunTimedOut):
		log.Printf("hub slices: session chat of session %d timed out; keeping the last payload", k.session)
		s.openFailed(d, gen, "timeout")
		s.dropActivity(d, gen)
		return
	case err != nil:
		log.Printf("hub slices: session chat of session %d failed (%s); keeping the last payload", k.session, errClass(err))
		s.openFailed(d, gen, errClass(err))
		s.dropActivity(d, gen)
		return
	}
	_, live := s.o.Liveness().Runs[k.session]
	withActivity := live && k.agent == ""
	// read_ms is the time until the stored payload's reads are done: the
	// entries for a tail, the entries and the activity otherwise.
	st := chatStore{live: live, readMS: max(s.o.Now().Sub(readAt).Milliseconds(), 0), entries: len(entries)}
	if s.isCold(d) && phoneEntryCount(entries) > ChatTailEntries {
		tail, err := s.encode(entries, k.session, k.agent, live, nil, ChatTailEntries)
		if err == nil {
			st.payload, st.tail = tail, true
			if s.store(d, gen, st) {
				var act *chatActivity
				if withActivity {
					act = s.readActivity(ctx, rctx, d)
				}
				s.holdFull(d, gen, entries, live, act)
				return
			}
			// The run got a payload meanwhile (or its watch ended): the
			// full payload goes as a warm read's would.
		} else {
			log.Printf("hub slices: encoding the session chat tail of session %d failed; storing the full payload", k.session)
		}
	}
	var act *chatActivity
	if withActivity {
		act = s.readActivity(ctx, rctx, d)
		if ctx.Err() != nil {
			return
		}
		st.readMS = max(s.o.Now().Sub(readAt).Milliseconds(), 0)
	}
	payload, err := s.encode(entries, k.session, k.agent, live, act, MaxChatEntries)
	if err != nil {
		log.Printf("hub slices: encoding the session chat of session %d failed", k.session)
		return
	}
	st.payload, st.tail = payload, false
	s.store(d, gen, st)
}

// startRead stamps d's run with the start of its read: the kick's MinGap
// counts from it, and the read covers every kick before it. Every keeps
// counting from the pass's stamp (last).
func (s *SessionChatSource) startRead(d dueRun, gen int, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.runs[d.key]; ok && s.generation == gen && r.watchAt.Equal(d.watchAt) {
		r.readStart, r.kicked = at, false
	}
}

// dropActivity, after a failed read, takes the activity out of d's stored
// payload: the entries stay byte for byte (FEED-05), an activity the hub can
// no longer read goes. Only the activity key is removed from the encoded
// bytes (the run keeps no parsed entries); a payload without one is left, so
// a run of failures publishes once. A held full payload never meets a failed
// read: a run holding one is not read until it stores it (takeDue), and
// passes run one at a time.
func (s *SessionChatSource) dropActivity(d dueRun, gen int) {
	s.mu.Lock()
	var payload []byte
	live := false
	if r, ok := s.runs[d.key]; ok && s.generation == gen && r.watchAt.Equal(d.watchAt) {
		payload, live = r.payload, r.storedLive
	}
	s.mu.Unlock()
	if stripped, ok := withoutActivity(payload); ok {
		s.store(d, gen, chatStore{payload: stripped, live: live, replaces: payload})
	}
}

// withoutActivity is payload without its activity key, re-encoded as
// wire.Marshal did (sorted keys, numbers verbatim, so every other byte
// stays); false when payload has none or does not decode. The raw match
// skips the decode for a payload with no activity: inside a JSON string a
// quote is escaped, so `"activity":` unescaped can only be a key.
func withoutActivity(payload []byte) ([]byte, bool) {
	if !bytes.Contains(payload, []byte(`"activity":`)) {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	var m map[string]any
	if dec.Decode(&m) != nil {
		return nil, false
	}
	if _, ok := m["activity"]; !ok {
		return nil, false
	}
	delete(m, "activity")
	out, err := wire.Marshal(m)
	if err != nil {
		return nil, false
	}
	return out, true
}

// readActivity is d's main chat activity read under rctx (the entry read's
// deadline). A failed read is nil — the payload goes without activity, never
// with an old one — logged with its class once per watch.
func (s *SessionChatSource) readActivity(ctx, rctx context.Context, d dueRun) *chatActivity {
	l, err := bounded(rctx, s.o.Timing.Timeout, func(ctx context.Context) (*sessionfeed.Live, error) {
		return s.o.Live(ctx, d.key.session)
	})
	if err == nil {
		return activityOf(l)
	}
	if ctx.Err() != nil {
		return nil
	}
	class := errClass(err)
	if errors.Is(err, errRunTimedOut) {
		class = "timeout"
	}
	s.mu.Lock()
	r, ok := s.runs[d.key]
	first := ok && r.watchAt.Equal(d.watchAt) && !r.activityFailed
	if first {
		r.activityFailed = true
	}
	s.mu.Unlock()
	if first {
		log.Printf("hub slices: session chat activity of session %d failed (%s); sending the chat without it", d.key.session, class)
	}
	return nil
}

// holdFull encodes the full payload of the read whose tail was just stored
// and holds it on the run for the next pass, which stores it with no read.
// A full payload that fails to encode leaves the tail until the next run.
func (s *SessionChatSource) holdFull(d dueRun, gen int, entries []sessionfeed.Entry, live bool, act *chatActivity) {
	full, err := s.encode(entries, d.key.session, d.key.agent, live, act, MaxChatEntries)
	if err != nil {
		log.Printf("hub slices: encoding the full session chat of session %d failed; keeping its tail", d.key.session)
	}
	var line string
	attached := false
	s.mu.Lock()
	r, ok := s.runs[d.key]
	if ok && s.generation == gen && r.watchAt.Equal(d.watchAt) {
		if o := r.open; o != nil && o.fullPending {
			o.fullPending, o.fullBytes = false, len(full)
			if o.saved != "" { // the tail's save came first: close the line now
				line = chatOpenLine(*o, o.saved, o.savedAt)
				r.open = nil
			}
		}
		// Only over the tail it belongs to: a newer store replaced it
		// meanwhile.
		if err == nil && r.tail {
			r.full = full
			attached = r.tailSaved
		}
	}
	s.mu.Unlock()
	if line != "" {
		log.Print(line)
	}
	if attached {
		// The tail's save came before its full payload: nothing else
		// wakes the loop for it.
		notify(s.wake)
	}
}

// chatStore is what one pass stores for a run: a read's payload (tail set
// for a cold open's tail), or a held full payload (no read: the open
// line's read numbers and the stored liveness stay the tail read's).
type chatStore struct {
	payload []byte
	tail    bool
	held    bool
	live    bool
	readMS  int64
	entries int
	// replaces: store only over these bytes (dropActivity's stripped copy
	// must not replace a newer payload).
	replaces []byte
}

// isCold: d's run has no payload yet (the first read of a new watch).
func (s *SessionChatSource) isCold(d dueRun) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[d.key]
	return ok && r.watchAt.Equal(d.watchAt) && r.payload == nil
}

// store keeps st for d's run when the run, the registry's watch and the
// generation are still the ones the pass began with: another watch of the
// key took the run over meanwhile, even one whose run is not synced yet.
// A tail is stored only on a run with no payload; a held full payload only
// over its own tail, which it then no longer holds; any other payload
// replaces a tail and drops what it held (the newer read wins). A changed
// payload nudges the publisher. It reports whether st was stored.
func (s *SessionChatSource) store(d dueRun, gen int, st chatStore) bool {
	k := d.key
	s.mu.Lock()
	r, ok := s.runs[k]
	w, watched := s.activeKeys()[k]
	stored := ok && watched && w.ReceivedAt.Equal(d.watchAt) && s.generation == gen && r.watchAt.Equal(d.watchAt) &&
		(!st.tail || r.payload == nil) && (!st.held || r.tail && r.full != nil) &&
		(st.replaces == nil || bytes.Equal(r.payload, st.replaces))
	changed := stored && !bytes.Equal(r.payload, st.payload)
	if stored {
		now := s.o.Now()
		r.payload, r.tail, r.full, r.tailOffered, r.tailSaved = st.payload, st.tail, nil, false, false
		if changed {
			// An unchanged re-read keeps the time the bytes became ready.
			r.storedAt = now
		}
		if !st.held {
			r.storedLive = st.live
		}
		if o := r.open; o != nil && o.storedAt.IsZero() {
			o.readMS, o.entries, o.payloadBytes, o.storedAt = st.readMS, st.entries, len(st.payload), now
			o.tailCut, o.fullPending = st.tail, st.tail
		}
	}
	s.mu.Unlock()
	if changed && s.o.OnChange != nil {
		s.o.OnChange()
	}
	return stored
}

// openFailed logs the open line of a watch whose first read failed, once:
// read_failed with the error class only, and the watch owes no more.
func (s *SessionChatSource) openFailed(d dueRun, gen int, class string) {
	s.mu.Lock()
	r, ok := s.runs[d.key]
	owed := ok && s.generation == gen && r.watchAt.Equal(d.watchAt) && r.open != nil && r.open.storedAt.IsZero()
	var o chatOpen
	if owed {
		o = *r.open
		r.open = nil
	}
	s.mu.Unlock()
	if owed {
		log.Printf("hub slices: session chat open: request_age_ms=%d read_failed=%s%s", o.requestAgeMS, class, o.lastOpen.Fields())
	}
}

// Saved is the publisher's acknowledgement of a record (slices.Config.
// OnSaved): saved, or unchanged since its last save. The first one after
// Items handed a watch's payload to the publisher closes the watch's open
// line; an earlier one (a save in flight when another watch of the key
// ended) and other kinds and records are ignored.
func (s *SessionChatSource) Saved(kind hubslices.Kind, id string, at time.Time, unchanged bool) {
	if kind != hubslices.KindSessionChat {
		return
	}
	s.mu.Lock()
	var o chatOpen
	owed, held := false, false
	for k, r := range s.runs {
		if k.id() != id {
			continue
		}
		if r.tail && r.tailOffered {
			r.tailSaved = true
		}
		held = held || r.full != nil && r.tailSaved
		if ro := r.open; ro != nil && ro.offered && ro.saved == "" {
			if ro.fullPending {
				// holdFull logs it once the full payload's size is known.
				ro.saved, ro.savedAt = chatSavedOK, at
				if unchanged {
					ro.saved = chatSavedUnchanged
				}
				break
			}
			o, owed = *r.open, true
			r.open = nil
			break
		}
	}
	s.mu.Unlock()
	if held {
		// The tail is out: the next pass stores the full payload now, not
		// on the next tick.
		notify(s.wake)
	}
	if !owed {
		return
	}
	if unchanged {
		log.Print(chatOpenLine(o, chatSavedUnchanged, time.Time{}))
		return
	}
	log.Print(chatOpenLine(o, chatSavedOK, at))
}

// dropAll forgets every watch and payload (no phone linked, or the hub
// stopped), logging the open lines still owed as prune does.
func (s *SessionChatSource) dropAll() {
	var ended []string
	defer logLines(&ended) // after the unlock below
	s.mu.Lock()
	defer s.mu.Unlock()
	// Lock order s.mu, then the registry (syncLocked): a pass between the
	// registry's drop and s.mu could sync a run the drop already ended.
	s.w.DropAll()
	ended = s.prune(nil)
	s.generation++
}

type chatSubagent struct {
	AgentID     string `json:"agent_id"`
	ToolUseID   string `json:"tool_use_id"`
	Type        string `json:"type"`
	Description string `json:"description"`
	Status      string `json:"status"`
}

type chatEntry struct {
	ID          string        `json:"id"`
	Kind        string        `json:"kind"`
	At          *wire.Time    `json:"at,omitempty"`
	Text        string        `json:"text"`
	TextClipped *bool         `json:"text_clipped,omitempty"`
	AskID       *int64        `json:"ask_id,omitempty"`
	Title       *string       `json:"title,omitempty"`
	Via         *string       `json:"via,omitempty"`
	Subagent    *chatSubagent `json:"subagent,omitempty"`
}

// chatAction is one tool call of the activity line: sessionfeed.LiveAction
// without its id, more count or detail.
type chatAction struct {
	Tool        string     `json:"tool"`
	Summary     string     `json:"summary"`
	StartedAt   *wire.Time `json:"started_at,omitempty"`
	CompletedAt *wire.Time `json:"completed_at,omitempty"`
}

// chatActivity is the main chat's activity line: what the agent is doing
// (current) or did last (latest) and when its turn began. Only these go out
// of sessionfeed.Live — never observed_at, steps or agents — so the payload
// still carries no clock and an unchanged chat encodes to the same bytes.
type chatActivity struct {
	TurnActive bool        `json:"turn_active"`
	TurnAt     *wire.Time  `json:"turn_at,omitempty"`
	Current    *chatAction `json:"current,omitempty"`
	Latest     *chatAction `json:"latest,omitempty"`
}

// activityOf is l on the wire, summaries clipped at 200 like labels; nil for
// no l. latest is the turn's last completed action even once the turn ended
// (LiveOf's Latest is nil then; LastCompleted keeps it).
func activityOf(l *sessionfeed.Live) *chatActivity {
	if l == nil {
		return nil
	}
	latest := l.Latest
	if latest == nil {
		latest = l.LastCompleted()
	}
	return &chatActivity{TurnActive: l.TurnActive, TurnAt: wireTimeOf(l.TurnAt), Current: actionOf(l.Current), Latest: actionOf(latest)}
}

func actionOf(a *sessionfeed.LiveAction) *chatAction {
	if a == nil {
		return nil
	}
	summary, _ := clipText(a.Summary, maxChatLabel)
	return &chatAction{Tool: a.Tool, Summary: summary, StartedAt: wireTimeOf(a.StartedAt), CompletedAt: wireTimeOf(a.CompletedAt)}
}

// wireTimeOf is t on the wire (unix seconds, as an entry's at), nil when
// zero.
func wireTimeOf(t time.Time) *wire.Time {
	if t.IsZero() {
		return nil
	}
	return &wire.Time{Time: t}
}

type chatPayload struct {
	SessionID   int64   `json:"session_id"`
	AgentID     *string `json:"agent_id,omitempty"`
	Live        bool    `json:"live"`
	EntriesMore int     `json:"entries_more"`
	// Activity is the main chat's activity line, on a live session's full
	// payload only (absent: unknown).
	Activity *chatActivity `json:"activity,omitempty"`
	// Partial marks a cold open's tail: the full payload of the same read
	// follows (absent on the full payload and on a chat short enough to
	// need no tail).
	Partial bool        `json:"partial,omitempty"`
	Entries []chatEntry `json:"entries"`
}

// encodeChat is SessionChatPayload.encode: the FEED-02 kinds only, cut to
// the newest MaxChatEntries (oldest first), texts clipped at MaxChatText and
// labels at 200, then trimmed from the oldest end until the encoded size
// fits MaxChatBytes; everything dropped but the other kinds is counted in
// entries_more. The payload carries no clock, so an unchanged feed encodes
// to the same bytes.
func encodeChat(feed []sessionfeed.Entry, sessionID int64, agentID string, live bool) ([]byte, error) {
	return encodeChatCut(feed, sessionID, agentID, live, MaxChatEntries)
}

// phoneEntryCount is how many of feed's entries a payload may carry.
func phoneEntryCount(feed []sessionfeed.Entry) int {
	n := 0
	for _, e := range feed {
		if slices.Contains(phoneFeedKinds, e.Kind) {
			n++
		}
	}
	return n
}

// encodeChatCut is encodeChat cut to the newest limit entries (a cold
// open's tail: ChatTailEntries; entries_more counts the cut, and a cut
// below MaxChatEntries is marked partial).
func encodeChatCut(feed []sessionfeed.Entry, sessionID int64, agentID string, live bool, limit int) ([]byte, error) {
	return encodeChatPayload(feed, sessionID, agentID, live, nil, limit)
}

// encodeChatPayload is encodeChatCut with the activity line act (nil: none),
// measured in the envelope.
func encodeChatPayload(feed []sessionfeed.Entry, sessionID int64, agentID string, live bool, act *chatActivity, limit int) ([]byte, error) {
	known := make([]sessionfeed.Entry, 0, len(feed))
	for _, e := range feed {
		if slices.Contains(phoneFeedKinds, e.Kind) {
			known = append(known, e)
		}
	}
	more := max(len(known)-limit, 0)
	partial := limit < MaxChatEntries && more > 0
	tail := known[more:]
	entries := make([]chatEntry, len(tail))
	sizes := make([]int, len(tail))
	for i, e := range tail {
		entries[i] = chatEntryOf(e)
		b, err := wire.Marshal(entries[i])
		if err != nil {
			return nil, err
		}
		sizes[i] = len(b)
	}
	var agent *string
	if agentID != "" {
		agent = &agentID
	}
	envelope, err := wire.Marshal(chatPayload{
		SessionID: sessionID, AgentID: agent, Live: live, EntriesMore: len(known), Activity: act, Partial: partial, Entries: []chatEntry{},
	})
	if err != nil {
		return nil, err
	}
	// The envelope is measured with the largest entries_more it can carry.
	kept := len(entries)
	total := len(envelope) + max(0, kept-1)
	for _, n := range sizes {
		total += n
	}
	dropped := 0
	for total > MaxChatBytes && kept > 0 {
		total -= sizes[dropped]
		if kept > 1 {
			total-- // its comma
		}
		dropped++
		kept--
	}
	return wire.Marshal(chatPayload{
		SessionID: sessionID, AgentID: agent, Live: live,
		EntriesMore: more + dropped, Activity: act, Partial: partial, Entries: entries[dropped:],
	})
}

func chatEntryOf(e sessionfeed.Entry) chatEntry {
	text, clipped := clipText(e.Text, MaxChatText)
	out := chatEntry{ID: e.ID, Kind: string(e.Kind), Text: text, TextClipped: clipped}
	if !e.At.IsZero() {
		out.At = &wire.Time{Time: e.At}
	}
	if e.AskID != 0 {
		out.AskID = int64Ptr(e.AskID)
	}
	if e.Title != "" {
		title, _ := clipText(e.Title, maxChatLabel)
		out.Title = &title
	}
	if e.Via != "" {
		via := e.Via
		out.Via = &via
	}
	if sub := e.Subagent; sub != nil {
		desc, _ := clipText(sub.Description, maxChatLabel)
		out.Subagent = &chatSubagent{
			AgentID: sub.AgentID, ToolUseID: sub.ToolUseID, Type: sub.Type, Description: desc, Status: sub.Status,
		}
	}
	return out
}
