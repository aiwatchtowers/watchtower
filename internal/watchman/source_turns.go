package watchman

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/instructions"
	"watchtower/internal/logredact"
	"watchtower/internal/sessionfeed"
)

const (
	// turnTextLimit caps a turn's situation and words (runes).
	turnTextLimit = 2048
	// turnReadGrace is how long after its last activity a session whose feed
	// cannot be read still stops the newer pass (it may be live and the read
	// error passing), and one read in part is tried again at every run;
	// after it the session is skipped.
	turnReadGrace = 24 * time.Hour
	// turnBackfillDone is the lo mark once the backfill has nothing older.
	turnBackfillDone = "end"
)

// TurnSource reads the owner's own messages in the workbench's agent
// sessions: each owner entry of a session feed is a precedent whose
// situation is the agent text just before it. Ask answers and Watchtower
// lines are other feed kinds and never count. App-typed start prompts are
// removed (instructions.StripAppStartPrompts); a message with nothing else,
// one holding a fenced block (a paste), and an owner line with no agent text
// before it are skipped. The words are the owner's text, redacted and
// clipped. The category is left "" for the runner's labeller. Sessions an
// automation started are left out (as the asks source leaves out their
// asks): the owner did not start them. A session read only in part
// (instructions.ErrPartialFeed) teaches nothing: a missing agent text would
// pair the owner's words with the wrong situation. A source serves one
// learning run.
func TurnSource(read instructions.FeedReader) Source {
	return turnSource{read: read, now: time.Now, partial: map[int64]bool{}}
}

type turnSource struct {
	read instructions.FeedReader
	now  func() time.Time
	// partial are the sessions this run found read only in part: it does not
	// ask for them again. Nil remembers none.
	partial map[int64]bool
}

func (turnSource) Name() string { return "turn" }

// turnPos addresses an owner entry: session id, then entry index in its feed.
// key is its entry id ("#<index>" for an entry with none a cursor can hold):
// the same entries can come back at other indexes, in a feed its harness
// rebuilt or after an update that shows fewer of them. Only a mark that names
// no entry has no key: its idx is 0 or less, or it was written by a version
// that kept the index alone.
type turnPos struct {
	sid int64
	idx int
	key string
}

func (p turnPos) String() string {
	s := fmt.Sprintf("%d:%d", p.sid, p.idx)
	if p.key != "" {
		s += ":" + p.key
	}
	return s
}

// turnFeed is one session's owner turns.
type turnFeed struct {
	items   []turnItem
	at      map[string][]int // key -> indexes, ascending: an id can repeat
	partial bool
}

// index is where p's entry is now, or gone when the feed no longer has it or
// p is an old mark with the index alone, which may have moved. Of entries
// with one id it is p's own index, else the nearest before it, else the first.
func (f turnFeed) index(p turnPos, gone int) int {
	if p.key == "" {
		if p.idx > 0 {
			return gone
		}
		return p.idx
	}
	is := f.at[p.key]
	if len(is) == 0 {
		return gone
	}
	n, found := slices.BinarySearch(is, p.idx)
	if !found && n > 0 {
		n--
	}
	return is[n]
}

// last is the feed's last owner turn, or the place before its first entry.
func (f turnFeed) last(sid int64) turnPos {
	if len(f.items) == 0 {
		return turnPos{sid: sid, idx: -1}
	}
	return f.items[len(f.items)-1].pos
}

type turnItem struct {
	pos turnPos
	p   db.WatchmanPrecedent
}

// Next returns the turns at cursor (turnsAt) the learner does not know yet. A
// session read again offers its learned and refused turns once more: they keep
// what they have and cost no labelling. So a batch can be empty while the
// cursor moves.
func (s turnSource) Next(ctx context.Context, d *db.DB, workbenchID int64, cursor string, limit int) ([]db.WatchmanPrecedent, string, bool, error) {
	offered, next, done, err := s.turnsAt(ctx, d, workbenchID, cursor, limit)
	if err != nil || len(offered) == 0 {
		return offered, next, done, err
	}
	keys := make([]string, len(offered))
	for i, p := range offered {
		keys[i] = p.SourceKey
	}
	known, err := d.WatchmanKnownKeys(workbenchID, s.Name(), keys)
	if err != nil {
		return nil, "", false, fmt.Errorf("watchman turn source: %w", err)
	}
	return slices.DeleteFunc(offered, func(p db.WatchmanPrecedent) bool { return known[p.SourceKey] }), next, done, nil
}

// turnsAt returns owner turns newer than the cursor's hi mark first (oldest of
// them first, so hi moves without gaps), then older than its lo mark,
// newest first. The cursor is "<hi sid>:<hi idx>|<lo sid>:<lo idx>"; the lo
// mark is "end" (turnBackfillDone) once the backfill has drained, so a done
// source reads only the sessions at or after hi — and the older sessions it
// tracks: a third part "|<sid>:<idx>,…" marks, per session below hi still
// active within turnReadGrace, the last turn read, so a new owner turn in an
// older session that is still running is read too (a session idle past the
// grace leaves the list once read to its end). A mark of a turn is
// "<sid>:<idx>:<entry id>", and the id counts: after it nothing is skipped or
// read twice when the indexes moved, and when the id is gone, or an older
// version wrote none, the session is read again (a turn is stored once, by its
// entry id).
// A turn that turns up before the marked entry later is not read.
//
// A session read in part never stops the others and never holds learning
// up, and its mark never moves: it stays marked and is read again at the next
// run until it is idle past turnReadGrace, then it is given up as an
// unreadable one is. Given up, it is still read once a run while it is the
// workbench's newest session with turns or marks.
func (s turnSource) turnsAt(ctx context.Context, d *db.DB, workbenchID int64, cursor string, limit int) ([]db.WatchmanPrecedent, string, bool, error) {
	hi, lo, loDone, has, marks, err := parseTurnCursor(cursor)
	if err != nil {
		return nil, "", false, err
	}
	if limit <= 0 {
		return nil, cursor, false, nil
	}
	sessions, err := ownerSessions(d, workbenchID)
	if err != nil {
		return nil, "", false, err
	}
	recent := func(rs db.RecentWorkbenchSession) bool { return s.now().Sub(rs.LastActiveAt) < turnReadGrace }

	type feedResult struct {
		feed turnFeed
		err  error
	}
	cache := map[int64]feedResult{}
	feedOf := func(rs db.RecentWorkbenchSession) (turnFeed, error) {
		r, ok := cache[rs.ID]
		if !ok {
			r.feed, r.err = s.turnsOf(rs)
			cache[rs.ID] = r
		}
		return r.feed, r.err
	}
	var out []db.WatchmanPrecedent
	next := func() string { return formatTurnCursor(hi, lo, loDone, marks) }

	if has {
		listed := map[int64]db.RecentWorkbenchSession{}
		for _, rs := range sessions {
			listed[rs.ID] = rs
			mark, tracked := marks[rs.ID]
			switch {
			case rs.ID == hi.sid:
				mark = hi
			case rs.ID > hi.sid:
				mark = turnPos{sid: rs.ID, idx: -1}
			case !tracked:
				continue
			}
			if err := ctx.Err(); err != nil {
				return nil, "", false, err
			}
			feed, err := feedOf(rs)
			if ctx.Err() != nil {
				return nil, "", false, ctx.Err() // the run ended in the read: it says nothing of the transcript
			}
			if err != nil {
				// A session that may still be live can hold turns newer than
				// its mark: stop rather than move past them. A session idle
				// past the grace is skipped so it cannot stall the source.
				if recent(rs) {
					return nil, "", false, err
				}
				log.Printf("watchman: turns: skipping session %d: %v", rs.ID, err)
				delete(marks, rs.ID)
				continue
			}
			if feed.partial {
				switch {
				case recent(rs):
					if rs.ID > hi.sid {
						marks[rs.ID] = mark // hi may move past it
					}
				case rs.ID > hi.sid:
					marks[hi.sid], hi = hi, mark // given up: it is not read for ever
				}
				continue
			}
			from := feed.index(mark, -1)
			for _, it := range feed.items {
				if it.pos.idx <= from {
					continue
				}
				out = append(out, it.p)
				switch {
				case rs.ID < hi.sid:
					marks[rs.ID] = it.pos
				default:
					if rs.ID > hi.sid {
						marks[hi.sid] = hi // the session hi leaves keeps its own mark
					}
					hi = it.pos
				}
				if len(out) == limit {
					return out, next(), false, nil
				}
			}
		}
		// Read to the end: an older session idle past the grace, or gone,
		// leaves the list.
		maps.DeleteFunc(marks, func(sid int64, _ turnPos) bool {
			rs, ok := listed[sid]
			return !ok || !recent(rs)
		})
		if loDone {
			return out, next(), true, nil
		}
	}
	var givenUp int64 // the newest session read in part and idle past the grace
	for i := len(sessions) - 1; i >= 0; i-- {
		rs := sessions[i]
		if has && rs.ID > lo.sid {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, "", false, err
		}
		feed, err := feedOf(rs)
		if ctx.Err() != nil {
			return nil, "", false, ctx.Err() // as above: the session is read by the next run
		}
		if err != nil {
			// An older transcript that cannot be read is skipped so the
			// backfill does not stall on it.
			log.Printf("watchman: turns: skipping session %d: %v", rs.ID, err)
			continue
		}
		_, tracked := marks[rs.ID]
		if feed.partial {
			switch {
			case !recent(rs):
				givenUp = max(givenUp, rs.ID)
			case has:
				hi, lo = leaveToNewerPass(marks, hi, lo, rs.ID)
			}
			continue
		}
		items := feed.items
		if has && rs.ID < hi.sid && !tracked && recent(rs) {
			// Still running: its later turns come after what is read here.
			marks[rs.ID] = feed.last(rs.ID)
		}
		before := math.MaxInt
		if has && rs.ID == lo.sid {
			before = feed.index(lo, math.MaxInt)
		}
		for j := len(items) - 1; j >= 0; j-- {
			it := items[j]
			if it.pos.idx >= before {
				continue
			}
			if !has {
				hi, has = it.pos, true
			}
			out, lo = append(out, it.p), it.pos
			if len(out) == limit {
				return out, next(), false, nil
			}
		}
	}
	if !has && givenUp == 0 {
		return out, "", true, nil
	}
	if !has {
		// No turn to mark, but sessions to leave alone from now on.
		hi = turnPos{sid: givenUp, idx: -1}
		markSessionsBelow(marks, sessions, givenUp, recent)
	}
	loDone = true
	return out, next(), true, nil
}

// leaveToNewerPass marks session sid, which the backfill found read only in
// part and still recent, as not read yet where the newer pass would miss it.
// It returns the hi and lo marks after that.
func leaveToNewerPass(marks map[int64]turnPos, hi, lo turnPos, sid int64) (newHi, newLo turnPos) {
	unread := turnPos{sid: sid, idx: -1}
	_, tracked := marks[sid]
	switch {
	case sid == lo.sid:
		// Its older turns are still to come: the newer pass reads all
		// of it, and the backfill goes on below it.
		if sid == hi.sid {
			hi = unread
		} else {
			marks[sid] = unread
		}
		lo = turnPos{sid: sid}
	case sid < hi.sid && !tracked:
		marks[sid] = unread
	}
	return hi, lo
}

// ownerSessions are the workbench's sessions the owner started, in id order.
func ownerSessions(d *db.DB, workbenchID int64) ([]db.RecentWorkbenchSession, error) {
	all, err := d.ListWorkbenchTerminalSessionsSince(time.Time{})
	if err != nil {
		return nil, fmt.Errorf("watchman turns of workbench %d: %w", workbenchID, err)
	}
	var sessions []db.RecentWorkbenchSession
	for _, rs := range all {
		if rs.WorkbenchID == workbenchID && !rs.ByAutomation {
			sessions = append(sessions, rs)
		}
	}
	sort.Slice(sessions, func(i, j int) bool { return sessions[i].ID < sessions[j].ID })
	return sessions, nil
}

// markSessionsBelow marks every recent session below sid as not read yet.
func markSessionsBelow(marks map[int64]turnPos, sessions []db.RecentWorkbenchSession, sid int64, recent func(db.RecentWorkbenchSession) bool) {
	for _, rs := range sessions {
		if rs.ID < sid && recent(rs) {
			marks[rs.ID] = turnPos{sid: rs.ID, idx: -1}
		}
	}
}

// formatTurnCursor is the cursor Next describes.
func formatTurnCursor(hi, lo turnPos, loDone bool, marks map[int64]turnPos) string {
	c := hi.String() + "|" + lo.String()
	if loDone {
		c = hi.String() + "|" + turnBackfillDone
	}
	return c + formatTurnMarks(marks, hi.sid)
}

// formatTurnMarks is the cursor's third part for the tracked sessions below
// hi ("" when none), in id order.
func formatTurnMarks(marks map[int64]turnPos, hiSID int64) string {
	var sids []int64
	for sid := range marks {
		if sid < hiSID {
			sids = append(sids, sid)
		}
	}
	if len(sids) == 0 {
		return ""
	}
	sort.Slice(sids, func(i, j int) bool { return sids[i] < sids[j] })
	parts := make([]string, len(sids))
	for i, sid := range sids {
		parts[i] = marks[sid].String()
	}
	return "|" + strings.Join(parts, ",")
}

// turnsOf reads one session's owner turns. A missing transcript reads as
// no entries (sessionfeed); any other read error is returned with its text
// as a fingerprint only (it may name a transcript file, FILES-01).
func (s turnSource) turnsOf(rs db.RecentWorkbenchSession) (turnFeed, error) {
	if s.partial[rs.ID] {
		return turnFeed{partial: true}, nil
	}
	entries, err := s.read(rs)
	if errors.Is(err, instructions.ErrPartialFeed) {
		log.Printf("watchman: turns: session %d could be read only in part, nothing learned from it", rs.ID)
		if s.partial != nil {
			s.partial[rs.ID] = true
		}
		return turnFeed{partial: true}, nil
	}
	if err != nil {
		return turnFeed{}, logredact.Errorf("watchman turns of session %d: %s", rs.ID, logredact.Text(err.Error()))
	}
	at := map[string][]int{}
	var items []turnItem
	agentText, conv := "", ""
	for i, e := range entries {
		pos := turnPos{sid: rs.ID, idx: i, key: e.ID}
		if e.ID == "" || strings.ContainsAny(e.ID, "|,") {
			pos.key = "#" + strconv.Itoa(i)
		}
		at[pos.key] = append(at[pos.key], i)
		if e.Conversation != conv {
			agentText, conv = "", e.Conversation
		}
		if e.Kind == sessionfeed.KindSeparator {
			agentText = ""
			continue
		}
		if e.Kind == sessionfeed.KindAgent {
			agentText = strings.TrimSpace(e.Text)
			continue
		}
		if e.Kind != sessionfeed.KindOwner || agentText == "" {
			continue // ask answers, Watchtower lines, briefs, markers; an owner line with no agent text before it answers nothing
		}
		// App-typed start prompts and pasted blocks are not the owner's words.
		words := instructions.StripAppStartPrompts(e.Text)
		if words == "" || strings.Contains(words, "```") {
			continue
		}
		key := e.ID
		if key == "" {
			key = "#" + strconv.Itoa(i)
		}
		items = append(items, turnItem{pos: pos, p: db.WatchmanPrecedent{
			WorkbenchID: rs.WorkbenchID,
			Source:      "turn",
			SourceKey:   strconv.FormatInt(rs.ID, 10) + ":" + key,
			Situation:   Clip(Redact(agentText), turnTextLimit),
			OwnerWords:  Clip(Redact(words), turnTextLimit),
			DecidedAt:   e.At,
			Weight:      1,
		}})
	}
	return turnFeed{items: items, at: at}, nil
}

func parseTurnCursor(c string) (hi, lo turnPos, loDone, has bool, marks map[int64]turnPos, err error) {
	marks = map[int64]turnPos{}
	if c == "" {
		return hi, lo, false, false, marks, nil
	}
	parts := strings.Split(c, "|")
	if len(parts) < 2 || len(parts) > 3 {
		return hi, lo, false, false, nil, fmt.Errorf("watchman turn cursor %q: want <hi>|<lo>[|<marks>]", c)
	}
	if hi, err = parseTurnPos(parts[0]); err != nil {
		return hi, lo, false, false, nil, fmt.Errorf("watchman turn cursor %q: %w", c, err)
	}
	if len(parts) == 3 {
		for _, m := range strings.Split(parts[2], ",") {
			pos, err := parseTurnPos(m)
			if err != nil {
				return hi, lo, false, false, nil, fmt.Errorf("watchman turn cursor %q: %w", c, err)
			}
			marks[pos.sid] = pos
		}
	}
	if parts[1] == turnBackfillDone {
		return hi, lo, true, true, marks, nil
	}
	if lo, err = parseTurnPos(parts[1]); err != nil {
		return hi, lo, false, false, nil, fmt.Errorf("watchman turn cursor %q: %w", c, err)
	}
	return hi, lo, false, true, marks, nil
}

func parseTurnPos(s string) (turnPos, error) {
	a, b, ok := strings.Cut(s, ":")
	if !ok {
		return turnPos{}, fmt.Errorf("mark %q is not <session>:<index>", s)
	}
	sid, err := strconv.ParseInt(a, 10, 64)
	if err != nil {
		return turnPos{}, fmt.Errorf("mark %q: %w", s, err)
	}
	b, key, _ := strings.Cut(b, ":")
	idx, err := strconv.Atoi(b)
	if err != nil {
		return turnPos{}, fmt.Errorf("mark %q: %w", s, err)
	}
	return turnPos{sid: sid, idx: idx, key: key}, nil
}
