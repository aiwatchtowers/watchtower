package watchman

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"watchtower/internal/db"
	_ "watchtower/internal/harness/opencode" // its feed can come back rebuilt
	"watchtower/internal/instructions"
	"watchtower/internal/sessionfeed"
)

// turnRig is a workbench whose sessions' feeds, or the lack of one, a test sets.
type turnRig struct {
	t       *testing.T
	d       *db.DB
	wb      int64
	now     time.Time
	feeds   map[int64][]sessionfeed.Entry
	partial map[int64]bool
	reads   map[int64]int
	cursor  string
}

func newTurnRig(t *testing.T) *turnRig {
	d := openWatchmanDB(t)
	return &turnRig{t: t, d: d, wb: addWorkbench(t, d, t.TempDir()), now: turnT0.Add(48 * time.Hour),
		feeds: map[int64][]sessionfeed.Entry{}, partial: map[int64]bool{}, reads: map[int64]int{}}
}

func (r *turnRig) session(kind, agentID string, idle time.Duration, feed ...sessionfeed.Entry) int64 {
	r.t.Helper()
	id, err := r.d.CreateTerminalSession(context.Background(), db.NewTerminalSession{
		WorkbenchID: r.wb, Kind: kind, Title: "s", FolderPath: r.t.TempDir(), AgentSessionID: agentID,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	setLastActive(r.t, r.d, id, r.now.Add(-idle))
	r.feeds[id] = feed
	return id
}

// run is one learning run: Next until it is done, limit turns at a time. It
// returns the source keys, less the session's row id.
func (r *turnRig) run(limit int) []string {
	r.t.Helper()
	src := TurnSource(func(s db.RecentWorkbenchSession) ([]sessionfeed.Entry, error) {
		r.reads[s.ID]++
		if r.partial[s.ID] {
			return r.feeds[s.ID], fmt.Errorf("session %d: %w", s.ID, instructions.ErrPartialFeed)
		}
		return r.feeds[s.ID], nil
	}).(turnSource)
	src.now = func() time.Time { return r.now }
	var keys []string
	for range 50 {
		ps, next, done, err := src.Next(context.Background(), r.d, r.wb, r.cursor, limit)
		if err != nil {
			r.t.Fatal(err)
		}
		if !done && len(ps) == 0 && next == r.cursor {
			r.t.Fatalf("no progress at %q", next)
		}
		r.cursor = next
		for _, p := range ps {
			_, key, _ := strings.Cut(p.SourceKey, ":")
			keys = append(keys, key)
		}
		if done {
			return keys
		}
	}
	r.t.Fatal("the source never ends")
	return nil
}

func (r *turnRig) want(when string, got []string, want ...string) {
	r.t.Helper()
	if !slices.Equal(got, want) {
		r.t.Fatalf("%s: learned %q, want %q (cursor %q)", when, got, want, r.cursor)
	}
}

// exchange is an agent text and the owner's answer to it, with id.
func exchange(id string, minute int) []sessionfeed.Entry {
	return []sessionfeed.Entry{entry("a_"+id, sessionfeed.KindAgent, "ok?", minute), entry(id, sessionfeed.KindOwner, "words "+id, minute+1)}
}

// A session read in part teaches nothing and keeps its mark; the others go
// on, before it and after it; read whole again, it gives every turn once.
func TestTurnSource_PartialSessionWaitsAlone(t *testing.T) {
	r := newTurnRig(t)
	r.session("claude", "a1", time.Hour, exchange("u1", 0)...)
	p := r.session("opencode", "ses_1", time.Hour, exchange("u2", 2)...)
	r.session("claude", "a3", time.Hour, exchange("u3", 4)...)
	r.partial[p] = true
	r.want("the backfill", r.run(1), "u3", "u1")
	if r.reads[p] != 1 {
		t.Fatalf("read %d times in one run", r.reads[p])
	}
	r.session("claude", "a4", time.Hour, exchange("u4", 6)...)
	r.want("the newer pass", r.run(1), "u4")
	r.partial[p] = false
	r.want("whole again", r.run(1), "u2")
	r.feeds[p] = append(r.feeds[p], exchange("u5", 8)...)
	r.partial[p] = true
	r.want("partial after a mark", r.run(1))
	r.partial[p] = false
	r.want("and whole again", r.run(1), "u5")
	r.want("nothing is read twice", r.run(1))
}

// The newest session read in part: a session after it moves the high mark
// past it, and it is not lost.
func TestTurnSource_PartialNewestSessionIsNotPassed(t *testing.T) {
	r := newTurnRig(t)
	r.session("claude", "a1", time.Hour, exchange("u1", 0)...)
	r.want("first", r.run(5), "u1")
	p := r.session("opencode", "ses_1", time.Hour, exchange("u2", 2)...)
	r.partial[p] = true
	r.want("partial", r.run(5))
	r.session("claude", "a3", time.Hour, exchange("u3", 4)...)
	r.want("one after it", r.run(5), "u3")
	r.partial[p] = false
	r.want("whole again", r.run(5), "u2")
}

// A session that turns partial while the backfill is inside it keeps the
// turns that were still to come.
func TestTurnSource_PartialInsideTheBackfill(t *testing.T) {
	for _, newest := range []bool{true, false} {
		t.Run(fmt.Sprintf("newest=%v", newest), func(t *testing.T) {
			r := newTurnRig(t)
			r.session("claude", "a1", time.Hour, exchange("u1", 0)...)
			p := r.session("opencode", "ses_1", time.Hour, append(exchange("u2", 2), exchange("u3", 4)...)...)
			first := []string{"u3"}
			if !newest {
				r.session("claude", "a3", time.Hour, exchange("u4", 6)...)
				first = []string{"u4", "u3"}
			}
			src := TurnSource(func(s db.RecentWorkbenchSession) ([]sessionfeed.Entry, error) { return r.feeds[s.ID], nil })
			ps, next, done, err := src.Next(context.Background(), r.d, r.wb, "", len(first))
			if err != nil || done || len(ps) != len(first) {
				t.Fatalf("%+v done=%v err=%v", ps, done, err)
			}
			r.cursor = next
			r.partial[p] = true
			r.want("partial", r.run(5), "u1")
			r.partial[p] = false
			r.want("whole again", r.run(5), "u2", "u3")
			r.want("at rest", r.run(5))
		})
	}
}

// Idle past the grace it is given up as an unreadable session is: learning
// goes on without it, and a later run does not read it for ever.
func TestTurnSource_PartialForeverIsGivenUp(t *testing.T) {
	r := newTurnRig(t)
	var old []int64
	for i := range 3 {
		id := r.session("opencode", fmt.Sprintf("ses_%d", i), 2*turnReadGrace, exchange(fmt.Sprintf("p%d", i), i)...)
		old, r.partial[id] = append(old, id), true
	}
	r.want("nothing but partial sessions", r.run(5))
	clear(r.reads)
	r.want("the next run", r.run(5))
	if want := map[int64]int{old[2]: 1}; !maps.Equal(r.reads, want) {
		t.Fatalf("read %v, want the newest once: %v", r.reads, want)
	}
	r.session("claude", "a1", time.Hour, exchange("u1", 10)...)
	r.want("a newer session", r.run(5), "u1")
	clear(r.reads)
	r.want("at rest", r.run(5))
	for _, id := range old {
		if r.reads[id] != 0 {
			t.Fatalf("a session given up is still read: %v", r.reads)
		}
	}

	// One tracked while it ran leaves the marks when its grace ends.
	p := r.session("opencode", "ses_9", time.Hour, exchange("p9", 12)...)
	r.partial[p] = true
	r.session("claude", "a2", time.Hour, exchange("u2", 14)...)
	r.want("tracked", r.run(5), "u2")
	if !strings.Contains(r.cursor, fmt.Sprintf(",%d:-1", p)) && !strings.Contains(r.cursor, fmt.Sprintf("|%d:-1", p)) {
		t.Fatalf("cursor %q does not track session %d", r.cursor, p)
	}
	r.now = r.now.Add(2 * turnReadGrace)
	r.want("its grace ended", r.run(5))
	if strings.Count(r.cursor, "|") != 1 {
		t.Fatalf("cursor %q still tracks a session", r.cursor)
	}

	// The same for those newer than every turn learned.
	var newer []int64
	for i := range 2 {
		id := r.session("opencode", fmt.Sprintf("ses_n%d", i), time.Hour, exchange(fmt.Sprintf("n%d", i), 20+i)...)
		newer, r.partial[id] = append(newer, id), true
	}
	r.want("newer and running", r.run(5))
	r.now = r.now.Add(2 * turnReadGrace)
	r.want("newer and idle", r.run(5))
	clear(r.reads)
	r.want("the run after", r.run(5))
	if want := map[int64]int{newer[1]: 1}; !maps.Equal(r.reads, want) {
		t.Fatalf("read %v, want the newest once: %v", r.reads, want)
	}
}

// A feed that came back rebuilt has its entries at other indexes: the marks
// follow the entry's id, so no turn is skipped and none is read twice.
func TestTurnSource_RebuiltFeedMovesTheIndexes(t *testing.T) {
	note := func(n int) (es []sessionfeed.Entry) {
		for i := range n {
			es = append(es, entry(fmt.Sprintf("n%d", i), sessionfeed.KindEvent, "note", 0))
		}
		return es
	}
	feed := func(notes int, ids ...string) []sessionfeed.Entry {
		es := note(notes)
		for i, id := range ids {
			es = append(es, exchange(id, 2*i)...)
		}
		return es
	}
	for name, notes := range map[string][2]int{"longer": {0, 6}, "shorter": {6, 0}} {
		for _, hiSession := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s newest=%v", name, hiSession), func(t *testing.T) {
				r := newTurnRig(t)
				p := r.session("opencode", "ses_1", time.Hour, feed(notes[0], "u1", "u2")...)
				if hiSession {
					r.want("first", r.run(5), "u2", "u1")
				} else {
					r.session("claude", "a2", time.Hour, exchange("u9", 20)...)
					r.want("first", r.run(5), "u9", "u2", "u1")
				}
				r.feeds[p] = feed(notes[1], "u1", "u2")
				r.want("rebuilt", r.run(5))
				r.feeds[p] = feed(notes[0], "u1", "u2", "u3")
				r.want("rebuilt with a new turn", r.run(5), "u3")
				r.feeds[p] = feed(notes[1], "u4", "u5")
				r.want("the marked entry is gone", r.run(5), "u4", "u5")
				r.want("at rest", r.run(5))
			})
		}
		t.Run(name+" during the backfill", func(t *testing.T) {
			r := newTurnRig(t)
			p := r.session("opencode", "ses_1", time.Hour, feed(notes[0], "u1", "u2", "u3")...)
			src := TurnSource(func(s db.RecentWorkbenchSession) ([]sessionfeed.Entry, error) { return r.feeds[s.ID], nil })
			ps, next, _, err := src.Next(context.Background(), r.d, r.wb, "", 1)
			if err != nil || len(ps) != 1 {
				t.Fatalf("%+v %v", ps, err)
			}
			r.cursor = next
			r.feeds[p] = feed(notes[1], "u1", "u2", "u3", "u4")
			r.want("rebuilt", r.run(5), "u4", "u2", "u1")
		})
	}
}

// A mark names its entry for every harness.
func TestTurnSource_CursorNamesEntries(t *testing.T) {
	r := newTurnRig(t)
	c := r.session("claude", "a1", time.Hour, exchange("u1", 0)...)
	r.run(5)
	if want := fmt.Sprintf("%d:1:u1|end", c); r.cursor != want {
		t.Fatalf("cursor %q, want %q", r.cursor, want)
	}
	o := r.session("opencode", "ses_1", time.Hour, exchange("u2", 2)...)
	r.run(5)
	if want := fmt.Sprintf("%d:1:u2|end|%d:1:u1", o, c); r.cursor != want {
		t.Fatalf("cursor %q, want %q", r.cursor, want)
	}
}

// A cursor of a version that kept the index alone: the feed now shows fewer
// entries, so the index says nothing and the session is read again. The marks
// written then name their entries, so the run after that reads nothing.
func TestTurnSource_OldMarkWithoutAnEntryReadsTheSessionAgain(t *testing.T) {
	for _, limit := range []int{1, 2, 50} {
		t.Run(fmt.Sprintf("limit %d", limit), func(t *testing.T) {
			r := newTurnRig(t)
			older := r.session("claude", "a1", time.Hour, append(exchange("u1", 0), exchange("u2", 2)...)...)
			newer := r.session("claude", "a2", time.Hour, append(exchange("u3", 4), exchange("u4", 6)...)...)
			r.cursor = fmt.Sprintf("%d:9|end|%d:9", newer, older)
			r.want("after the update", r.run(limit), "u1", "u2", "u3", "u4")
			r.want("at rest", r.run(limit))

			r.cursor = fmt.Sprintf("%d:9|%d:9", newer, older)
			r.run(limit)
			r.want("at rest after the backfill", r.run(limit))
		})
	}
}

// Two entries with one id, and entries with no id a cursor can hold: each
// turn is read once and every run ends.
func TestTurnSource_RepeatedAndUnusableIDs(t *testing.T) {
	for _, id := range []string{"same", "", "a|b,c"} {
		for _, limit := range []int{1, 2, 50} {
			t.Run(fmt.Sprintf("id %q limit %d", id, limit), func(t *testing.T) {
				r := newTurnRig(t)
				s := r.session("claude", "a1", time.Hour, exchange("u0", 0)...)
				r.want("first", r.run(limit), "u0")
				r.feeds[s] = slices.Concat(exchange("u0", 0), exchange(id, 2), exchange("u1", 4), exchange(id, 6))
				if got := r.run(limit); len(got) != 3 {
					t.Fatalf("learned %q, want 3 turns", got)
				}
				r.want("at rest", r.run(limit))
			})
		}
	}
}

// A session read again (an old mark) labels only the turns the learner does
// not know: a learned one keeps its category, a refused one is not counted
// again.
func TestTurnSource_ReadAgainLabelsOnlyNewTurns(t *testing.T) {
	r := newTurnRig(t)
	s := r.session("claude", "a1", time.Hour, append(exchange("u1", 0), exchange("u2", 2)...)...)
	src := TurnSource(func(rs db.RecentWorkbenchSession) ([]sessionfeed.Entry, error) { return r.feeds[rs.ID], nil }).(turnSource)
	src.now = func() time.Time { return r.now }
	learn := func(l *fakeLabeler) LearnStats {
		t.Helper()
		st, err := Learn(context.Background(), r.d, r.wb, LearnOptions{Sources: []Source{src}, Labeler: l, BatchSize: 1, Now: src.now})
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	// The first turn offered (the newest) is learned, the other one refused.
	first := &fakeLabeler{reply: func(_ int, items []LabelItem) ([]Label, error) {
		if strings.Contains(items[0].Choice, "u2") {
			return repeatLabels("tests", wmBool(true), wmBool(false), len(items)), nil
		}
		return repeatLabels("no such category", nil, nil, len(items)), nil
	}}
	if st := learn(first); st.Written != 1 || st.Unlabelled != 1 {
		t.Fatalf("first: %+v", st)
	}

	tx, err := r.d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := r.d.SetWatchmanCursor(tx, r.wb, "turn", fmt.Sprintf("%d:9|end", s)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	r.feeds[s] = append(r.feeds[s], exchange("u3", 4)...)
	again := &fakeLabeler{label: "finish"}
	if st := learn(again); st.Written != 1 || st.Unlabelled != 0 {
		t.Fatalf("read again: %+v", st)
	}
	if len(again.got) != 1 || !strings.Contains(again.got[0].Choice, "u3") {
		t.Fatalf("labelled %+v, want the new turn alone", again.got)
	}
}
