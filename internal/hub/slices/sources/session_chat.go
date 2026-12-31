package sources

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/harness"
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
	// Timeout bounds one feed read, and a whole keep-warm round.
	Timeout time.Duration
	// Wake is how often the loop looks for due watches.
	Wake time.Duration
	// MinGap is the least time between the start of a run's last read and
	// a read a Kick asks for (zero: no floor).
	MinGap time.Duration
	// Warm is how long after a keep-warm round ends the loop starts the
	// next one over the feeds it has cached (zero: none).
	Warm time.Duration
}

// StandardChatTiming is SessionChatRunner.Timing.standard.
var StandardChatTiming = ChatTiming{Every: 3 * time.Second, Timeout: 30 * time.Second, Wake: 2 * time.Second, MinGap: 750 * time.Millisecond, Warm: time.Minute}

// ChatFetch reads a session's whole feed (toolUseID "") or one subagent's.
type ChatFetch func(ctx context.Context, sessionID int64, toolUseID string) ([]sessionfeed.Entry, error)

// SessionChatOptions wires the session_chat source. Timing zero is
// StandardChatTiming; Fetch nil reads in-process what
// sessionagent.ReadSession returns (what `workbench session-feed --json`
// prints), a main feed through a sessionagent.FeedCache of this source and a
// subagent's read whole, under each harness's home in Env (zero = every
// module's own default: ~/.claude, never CLAUDE_CONFIG_DIR, and the Codex
// home); Liveness nil is nothing live; Active nil is always (the hub's
// linked-phone gate); OnChange (nil = none) is called after a run stored a
// payload that differs from the previous one — the hub nudges the
// publisher's fast lane with it; Now nil is time.Now and must be the clock
// the session_chat_request handler stamps the watches with. Drop ends a
// feed's stay in the memory of its harness's reader and DropAll every
// feed's, where this source drops their payloads (nil:
// sessionagent.DropSession and sessionfeed.DropAll; none with a Fetch that
// is not the default). Live reads a live session's activity for the main
// chat's payload (nil: sessionagent.ReadSessionLive in-process under Env).
// OnRead (nil = none) is called once per read whose payload was stored,
// after the store (a cold open with a tail: after its full payload), outside
// the source's mutex: id is the record id, readAt when that read began,
// changed whether the stored payload differs from the previous one. A failed
// read does not call it. A cold open whose full payload fails to encode
// after its tail was stored gets no call; the next read gets its own.
type SessionChatOptions struct {
	Timing   ChatTiming
	Fetch    ChatFetch
	Live     func(ctx context.Context, sessionID int64) (*sessionfeed.Live, error)
	Drop     func(sessionID int64, toolUseID string)
	DropAll  func()
	Env      harness.Env
	Liveness func() Liveness
	Active   func() bool
	OnChange func()
	OnRead   func(id string, readAt time.Time, changed bool)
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
// With the default Fetch the parsed main feeds live there too (cache), past
// their watches' end: the loop reads them on every Timing.Warm (startKeepWarm),
// which stores and publishes no payload, and dropAll empties them.
// A harness's reader that keeps chats of its own (sessionfeed.Dropper) is
// told to drop them at the same moments.
// A watch that expires loses its payload (the publisher deletes the record);
// with no linked phone every watch and payload is dropped for good, and so
// when Run returns. A failed, undecodable or hung read keeps the last
// payload. Wire shape: the Kit mirror WatchtowerKit.SessionChat.
type SessionChatSource struct {
	w handlers.ChatWatches
	d *db.DB
	o SessionChatOptions
	// cache holds the parsed main feeds the default Fetch read, in memory
	// only; nil with any other Fetch.
	cache *sessionagent.FeedCache
	mu    sync.Mutex
	runs  map[chatKey]*chatRun
	// gone is the feeds of pruned runs their readers may still hold
	// (dropEnded).
	gone []chatKey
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
	// readAt is when the read behind payload began (Item.ReadAt).
	readAt time.Time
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
	e := o.Env
	if s.o.Fetch == nil {
		s.cache = sessionagent.NewFeedCache(o.Now)
		s.o.Fetch = func(ctx context.Context, id int64, toolUseID string) ([]sessionfeed.Entry, error) {
			if toolUseID == "" {
				return s.cache.Read(ctx, d, id, e)
			}
			return sessionagent.ReadSession(ctx, d, id, toolUseID, e)
		}
		if s.o.Drop == nil {
			s.o.Drop = func(id int64, toolUseID string) {
				sessionagent.DropSession(context.Background(), d, id, toolUseID, e)
			}
		}
		if s.o.DropAll == nil {
			s.o.DropAll = sessionfeed.DropAll
		}
	}
	if s.o.Drop == nil {
		s.o.Drop = func(int64, string) {}
	}
	if s.o.DropAll == nil {
		s.o.DropAll = func() {}
	}
	if s.o.Live == nil {
		s.o.Live = func(ctx context.Context, id int64) (*sessionfeed.Live, error) {
			return sessionagent.ReadSessionLive(ctx, d, id, e, o.Now())
		}
	}
	return s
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
	defer s.dropEnded()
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
			items = append(items, hubslices.Item{ID: k.id(), Payload: bytes.Clone(r.payload), ReadAt: r.readAt})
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
	var round *warmRound // the keep-warm round that has not returned
	var warmed time.Time // when the loop saw the last one return
	woken := false       // a wake started this iteration
	for {
		// The passes run beside the round: told here, since the pass below
		// takes what waiting would have shown it.
		if round != nil && (woken || s.waiting()) {
			round.yield.Store(true)
		}
		woken = false
		var gap <-chan time.Time
		var gt *time.Timer
		if s.o.Active() {
			s.RunDue(ctx)
			// One clock read decides both: a run that became takeable
			// during the pass (its floor ended while other feeds were read,
			// or its full payload was stored under a kick) gets a pass at
			// once, since the wake that started this one was consumed; a
			// run held back only by its floor is read when the floor ends,
			// not on the next tick.
			again, d, timed := s.nextPass()
			if again {
				notify(s.wake)
			}
			if timed {
				gt = time.NewTimer(d)
				gap = gt.C
			}
			// No round starts while a wake or a due run waits: it would stop
			// before its first read. A round that did start counts as this
			// minute's one even when it read nothing (an empty cache, every
			// held session busy or failing): its return wakes the loop, and
			// nothing else would keep the next one from starting at once.
			if s.cache != nil && round == nil && s.o.Timing.Warm > 0 && s.o.Now().Sub(warmed) >= s.o.Timing.Warm && !s.waiting() {
				round = s.startKeepWarm(ctx)
			}
		} else {
			s.dropAll()
		}
		var returned <-chan struct{}
		if round != nil {
			returned = round.returned
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		case <-s.wake:
			woken = true
		case <-returned:
			round, warmed = nil, s.o.Now()
		case <-gap:
		}
		if gt != nil {
			gt.Stop()
		}
	}
}

// warmRound is one keep-warm round.
type warmRound struct {
	returned chan struct{} // closed when its last read returned, given up on or not
	yield    atomic.Bool   // the loop has a pass to make: the round ends after the read in flight
}

// startKeepWarm starts a round that reads on the cached feeds, so that the
// next open of one parses little. It moves the cache alone: no payload,
// OnChange or OnRead.
//
// The loop goes on beside the round, so a request waits for none of its
// reads, but for an open of the very session the round is reading: that one
// waits for the session's lock in the cache, at worst its own Timeout when
// the round's read hangs; the feeds a serial pass takes after that one wait
// behind it, as behind any hung read. The round's ctx ends after Timeout. A
// read that has not returned even then may sit in a system call or wait for
// the database, where another round would only queue behind it: the loop
// starts none until it returns.
func (s *SessionChatSource) startKeepWarm(ctx context.Context) *warmRound {
	r := &warmRound{returned: make(chan struct{})}
	stop := func() bool { return r.yield.Load() || s.waiting() }
	go func() {
		_, err := bounded(ctx, s.o.Timing.Timeout, func(ctx context.Context) (int, error) {
			defer close(r.returned)
			return s.cache.KeepWarm(ctx, s.d, s.o.Env, stop), nil
		})
		if errors.Is(err, errRunTimedOut) {
			log.Printf("hub slices: session chat keep-warm timed out; the next round starts after it returns")
		}
	}()
	return r
}

// waiting reports that a keep-warm round is not to read on: a wake is
// pending, no phone is linked, or a run of an open watch is takeable now. The
// round asks it with a session's lock held, so it only looks: a watch that
// has no run yet counts as takeable, and syncing the runs is left to the
// loop's passes.
func (s *SessionChatSource) waiting() bool {
	if len(s.wake) > 0 || !s.o.Active() {
		return true
	}
	live := s.o.Liveness().Runs
	now := s.o.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, w := range s.activeKeys() {
		r := s.runs[k]
		if r == nil || !r.watchAt.Equal(w.ReceivedAt) {
			return true
		}
		if _, isLive := live[k.session]; s.takeable(r, now, isLive) {
			return true
		}
	}
	return false
}

// Kick asks for a read of every watched feed of the session as soon as
// MinGap has passed since its last read began (its state changed, or a line
// the phone sent was applied). A session with no run is ignored: a watch
// not yet synced reads on its open anyway. Safe from any goroutine; it
// takes only s.mu, which no holder keeps across a read. Only a run newly
// kicked wakes the loop: a run already kicked has its gap timer armed
// (nextPass) or its read pending.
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

// RequestWatches is the watches the session_chat_request handler opens:
// each Watch also wakes the loop, so the pass that reads a new watch starts
// at once instead of on the next tick (runners on request). A pass in
// flight reads the new watch's feed next (RunDue) and one more pass follows;
// a burst of requests costs at most that one pass, which reads only what is
// due (Every per watch).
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

// RunDue is one pass: the due watches, one after the other, in dueGroup's
// order. After each of them takeJoined looks again: a full payload that
// became storable is stored next, then a feed requested meanwhile is read, so
// a new request waits for the read in flight and not for the rest of the
// queue. A ctx that ends during the pass stops it before its next read and
// the read in flight stores nothing; a drop stops it the same way. It returns
// the record ids whose read was started.
func (s *SessionChatSource) RunDue(ctx context.Context) []string {
	gen, queue := s.takeDue()
	var attempted []string
	turned := map[chatKey]bool{} // the feeds that had their turn in this pass
	for len(queue) > 0 && ctx.Err() == nil && s.isCurrent(gen) {
		d := queue[0]
		turned[d.key] = true
		if d.full == nil {
			attempted = append(attempted, d.key.id())
		}
		s.run(ctx, d, gen)
		queue = s.takeJoined(gen, queue[1:], turned)
	}
	return attempted
}

// takeJoined is what the pass of generation gen still has to do, looked at
// after each turn: the held full payloads storable now (a tail saved during
// the read just done), then the feeds requested since the last look, stamped
// as takeDue stamps, then what is left of queue. So a later batch of joiners
// goes ahead of an earlier batch's unread ones. A feed joins a pass once: one
// that had its turn waits for the next pass even when another watch of it
// opened meanwhile, so requests cannot keep a pass from its queue. A queued
// read whose watch is no longer the open one goes: it could store nothing.
// The look is one hold of s.mu: a request that lands after it (while
// dropEnded runs) is seen after the next turn, or by the pass its wake starts.
func (s *SessionChatSource) takeJoined(gen int, queue []dueRun, turned map[chatKey]bool) []dueRun {
	now := s.o.Now()
	var ended []string
	defer logLines(&ended)
	defer s.dropEnded()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.generation != gen {
		return nil // dropped: a watch open now belongs to the next pass
	}
	var active map[chatKey]handlers.ChatWatch
	active, ended = s.syncLocked()
	var next []dueRun
	for k := range active {
		r := s.runs[k]
		group := r.dueGroup()
		if group == dueHeld && s.takeable(r, now, false) || group == dueNew && !turned[k] {
			next = append(next, r.take(k, now))
		}
	}
	sortDue(next)
	for _, d := range queue {
		// Held payloads were all taken again above. After the sync a run is
		// its key's open watch's.
		if r := s.runs[d.key]; d.full == nil && r != nil && r.watchAt.Equal(d.watchAt) {
			next = append(next, d)
		}
	}
	return next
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
		// The same rule as store's: a run whose watchAt is not the open
		// watch's ReceivedAt could never store again, so it goes.
		if ok && r.watchAt.Equal(w.ReceivedAt) {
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
		s.gone = append(s.gone, k)
	}
	return ended
}

// dropEnded ends the stay of the ended watches' feeds in their readers'
// memory. Called with s.mu released: it looks the sessions up.
func (s *SessionChatSource) dropEnded() {
	s.mu.Lock()
	gone := slices.DeleteFunc(s.gone, func(k chatKey) bool { return s.runs[k] != nil }) // watched again
	s.gone = nil
	s.mu.Unlock()
	for _, k := range gone {
		s.o.Drop(k.session, k.toolUseID)
	}
}

// dropUnwatched is dropEnded for a read whose watch ended while it ran.
func (s *SessionChatSource) dropUnwatched(k chatKey) {
	s.mu.Lock()
	watched := s.runs[k] != nil
	s.mu.Unlock()
	if !watched {
		s.o.Drop(k.session, k.toolUseID)
	}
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
	defer s.dropEnded()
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
	group   dueGroup
}

// dueGroup is a due run's place in a pass; inside a group the order is
// session then agent id.
type dueGroup int

const (
	dueHeld  dueGroup = iota // a held full payload: a store, no read
	dueNew                   // no pass took it yet: a new request
	dueRetry                 // taken before, still no payload: its first read failed
	dueAgain                 // has a payload
)

// dueGroup is the run's group now; s.mu held.
func (r *chatRun) dueGroup() dueGroup {
	switch {
	case r.full != nil:
		return dueHeld
	case r.last.IsZero():
		return dueNew
	case r.payload == nil:
		return dueRetry
	default:
		return dueAgain
	}
}

// take is the run k's turn in the pass that takes it at now. A read is stamped
// as attempted; a held full payload is not (its cadence stays the tail
// read's). s.mu held.
func (r *chatRun) take(k chatKey, now time.Time) dueRun {
	d := dueRun{key: k, watchAt: r.watchAt, full: r.full, group: r.dueGroup()}
	if d.full == nil {
		r.last, r.kicked = now, false
	}
	return d
}

// takeDue drops the runs of expired watches and stamps the due ones as
// attempted now, in dueGroup's order. A run holding a full payload after its
// tail is due with it once the publisher saved the tail, or a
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
	defer s.dropEnded()
	s.mu.Lock()
	defer s.mu.Unlock()
	var active map[chatKey]handlers.ChatWatch
	active, ended = s.syncLocked()
	var due []dueRun
	for k := range active {
		r := s.runs[k]
		if _, isLive := live[k.session]; s.takeable(r, now, isLive) {
			due = append(due, r.take(k, now))
		}
	}
	sortDue(due)
	return s.generation, due
}

// sortDue orders runs by group, then session, then agent id.
func sortDue(due []dueRun) {
	slices.SortFunc(due, func(a, b dueRun) int {
		return cmp.Or(cmp.Compare(a.group, b.group), cmp.Compare(a.key.session, b.key.session), cmp.Compare(a.key.agent, b.key.agent))
	})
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

// nextPass is what the loop does after a pass, decided from one clock
// read: again when the next takeDue would take a run now (its floor ended
// or its full payload became storable while the pass read other feeds),
// and otherwise the wait until the earliest run held back only by its
// MinGap floor — one that will be takeable the moment the floor ends — may
// be read (timed false when none). It syncs with the registry first, as
// takeDue does, so an ended watch is pruned rather than counted.
//
// again cannot spin while MinGap > 0: takeDue takes every run it counts,
// and a taken run is held again — a read run by its floor from the read's
// start, a released full payload by being gone. With MinGap <= 0 nothing
// holds a just-read run (Every may be zero too), so again stays false and
// the loop keeps its once-per-wake cadence; the wait is positive only, so
// the timer never fires at once either.
func (s *SessionChatSource) nextPass() (again bool, wait time.Duration, timed bool) {
	live := s.o.Liveness().Runs
	now := s.o.Now()
	var ended []string
	defer logLines(&ended)
	defer s.dropEnded()
	s.mu.Lock()
	defer s.mu.Unlock()
	var active map[chatKey]handlers.ChatWatch
	active, ended = s.syncLocked()
	for k := range active {
		r := s.runs[k]
		_, isLive := live[k.session]
		if s.takeable(r, now, isLive) {
			again = true
			continue
		}
		floor := s.o.Timing.MinGap - now.Sub(r.readStart)
		if r.full != nil || floor <= 0 || !s.takeable(r, now.Add(floor), isLive) {
			continue
		}
		if !timed || floor < wait {
			wait, timed = floor, true
		}
	}
	return again && s.o.Timing.MinGap > 0, wait, timed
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
	defer s.dropUnwatched(k)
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
	st := chatStore{readAt: readAt, live: live, readMS: max(s.o.Now().Sub(readAt).Milliseconds(), 0), entries: len(entries)}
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
// and holds it on the run. It is stored with no read once the publisher saved
// the tail or a Wake passed since the tail was stored (takeable): after any
// turn of this pass, or by a later one.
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
// line's read numbers, the stored liveness and the read's start stay the
// tail read's).
type chatStore struct {
	payload []byte
	tail    bool
	held    bool
	readAt  time.Time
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
// payload nudges the publisher. A stored read's payload, unless it is a tail,
// ends that read: OnRead. It reports whether st was stored.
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
		// A held full payload and a stripped copy (replaces) are no new read.
		if !st.held && st.replaces == nil {
			r.readAt = st.readAt
		}
		if !st.held {
			r.storedLive = st.live
		}
		if o := r.open; o != nil && o.storedAt.IsZero() {
			o.readMS, o.entries, o.payloadBytes, o.storedAt = st.readMS, st.entries, len(st.payload), now
			o.tailCut, o.fullPending = st.tail, st.tail
		}
	}
	readDone := stored && !st.tail && st.replaces == nil
	var readAt time.Time
	if readDone {
		readAt = r.readAt
	}
	s.mu.Unlock()
	if changed && s.o.OnChange != nil {
		s.o.OnChange()
	}
	if readDone && s.o.OnRead != nil {
		s.o.OnRead(k.id(), readAt, changed)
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
// stopped), logging the open lines still owed as prune does, and every cached
// feed. The cache outlives its watches, so it is emptied also when there is
// no watch left; a read in flight then stores nothing in it.
func (s *SessionChatSource) dropAll() {
	var ended []string
	held := false
	defer logLines(&ended) // after the unlock below
	defer func() {
		if s.cache != nil {
			s.cache.DropAll()
		}
		if held {
			s.o.DropAll()
		}
	}()
	s.mu.Lock()
	defer s.mu.Unlock()
	held = len(s.runs) > 0 || len(s.gone) > 0
	// Lock order s.mu, then the registry (syncLocked): a pass between the
	// registry's drop and s.mu could sync a run the drop already ended.
	s.w.DropAll()
	ended = s.prune(nil)
	s.gone = nil // DropAll has them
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
