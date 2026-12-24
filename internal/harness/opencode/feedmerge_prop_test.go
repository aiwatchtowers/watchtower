package opencode

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/sessionfeed"
)

// mergeCase is one true chat seen through a log and an export that each miss
// a part of it.
type mergeCase struct {
	before, after []string // log lines before the export ended, and later
	export        []string
}

// randomCase: prompts are logged when they are sent, often in the middle of
// an answer, and stand in the export where they were delivered. Each source
// loses records of its own; a prompt may have another id in the export.
func randomCase(r *rand.Rand) mergeCase {
	short := []string{"yes", "go on", "ok"}
	word := func(n int) string {
		if r.IntN(3) > 0 {
			return short[r.IntN(len(short))]
		}
		return fmt.Sprint("text ", n)
	}
	type message struct {
		id, exportID string
		sent, start  int64
		user, open   bool
		texts        []string
		ends         []int64
	}
	var chat []message
	now := int64(20)
	tick := func() int64 {
		now += r.Int64N(3)
		if r.IntN(8) == 0 {
			now += 90
		}
		return now
	}
	for i := range 3 + r.IntN(8) {
		m := message{id: fmt.Sprintf("msg_%d", i), user: i == 0 || r.IntN(2) == 0, start: tick()}
		m.exportID = m.id
		if m.user {
			if r.IntN(4) == 0 {
				m.exportID = fmt.Sprintf("msg_x%d", i)
			}
			m.texts, m.sent = []string{word(i)}, m.start
			if r.IntN(2) == 0 {
				m.sent = max(16, m.start-r.Int64N(12)) // queued
			}
		} else {
			for n := range 1 + r.IntN(3) {
				m.texts, m.ends = append(m.texts, word(10*i+n)), append(m.ends, tick())
			}
		}
		chat = append(chat, m)
	}
	if last := &chat[len(chat)-1]; !last.user {
		last.open = r.IntN(2) == 0
	}

	type line struct {
		at   int64
		body string
	}
	var lines []line
	lossy := r.IntN(4) // some logs are whole
	for _, m := range chat {
		if m.user {
			lines = append(lines, line{m.sent, typed(m.sent, m.id, m.texts[0])})
			continue
		}
		lines = append(lines, line{m.start, step(m.start, m.id)})
		for n, text := range m.texts {
			lines = append(lines, line{m.ends[n], strings.Replace(said(m.ends[n], m.id, text), `"ordinal":0`, fmt.Sprintf(`"ordinal":%d`, n), 1)})
		}
	}
	slices.SortStableFunc(lines, func(a, b line) int { return int(a.at - b.at) })
	var c mergeCase
	cut := now + 1
	if r.IntN(2) == 0 {
		cut = 16 + r.Int64N(now-14)
	}
	var late []string
	for _, l := range lines {
		switch {
		case r.IntN(8) < lossy:
			if r.IntN(4) == 0 { // written by a newer OpenCode
				l.body = strings.Replace(l.body, `"version":1`, `"version":99`, 1)
				if l.at > cut {
					c.after = append(c.after, l.body)
				} else {
					c.before = append(c.before, l.body)
				}
			}
		case l.at > cut:
			c.after = append(c.after, l.body)
		case r.IntN(10) == 0: // read only after the export
			late = append(late, l.body)
		default:
			c.before = append(c.before, l.body)
		}
	}
	c.after = append(late, c.after...)
	for _, m := range chat {
		if m.start > cut {
			break
		}
		if r.IntN(10) == 0 {
			continue // the export leaves it out
		}
		stamp := func(at int64) int64 { return 1_797_275_000_000 + at*1000 }
		if m.user {
			c.export = append(c.export, strings.Replace(exportTyped(m.exportID, m.texts[0]), "1797275000000", fmt.Sprint(stamp(m.start)), 1))
			continue
		}
		var items []string
		for n, text := range m.texts {
			switch {
			case m.ends[n] > cut:
			case r.IntN(12) == 0:
				items = append(items, `{"type":"text","body":"changed"}`)
			default:
				items = append(items, fmt.Sprintf(`{"type":"text","text":%q,"time":{"created":%d}}`, text, stamp(m.ends[n])))
			}
		}
		done := `,"completed":1`
		if m.open || m.ends[len(m.ends)-1] > cut {
			done = ""
		}
		content := "[" + strings.Join(items, ",") + "]"
		if r.IntN(12) == 0 {
			content = `"changed"`
		}
		c.export = append(c.export, fmt.Sprintf(`{"id":%q,"type":"assistant","time":{"created":%d%s},"content":%s}`, m.exportID, stamp(m.start), done, content))
	}
	return c
}

func logged(t *testing.T, m *mapper, lines []string) {
	t.Helper()
	for _, s := range lines {
		var l logLine
		require.NoError(t, json.Unmarshal([]byte(s), &l))
		m.event(l)
	}
}

func ids(es []sessionfeed.Entry) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.ID
	}
	return out
}

// only is ids without those keep refuses.
func only(ids []string, keep func(string) bool) []string {
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !keep(id) })
}

// mayStandFor is the rule for one prompt under two ids, said the slow way:
// a, of the log before the export ended, and x, of the export, are the only
// pair of their text within a minute, no answer both sources have stands on
// different sides of them, and none came between x and a.
func mayStandFor(exp, log *mapper, a, x sessionfeed.Entry) bool {
	pair := func(a, x sessionfeed.Entry) bool {
		return a.Kind == sessionfeed.KindOwner && a.Kind == x.Kind && a.Text == x.Text && a.At.Sub(x.At).Abs() <= time.Minute
	}
	n := 0
	for _, b := range log.entries[:log.known] {
		if _, shared := exp.idx[b.ID]; !shared && pair(b, x) {
			n++
		}
	}
	for _, y := range exp.entries {
		if i, logged := log.idx[y.ID]; (!logged || i >= log.known) && pair(a, y) {
			n++
		}
	}
	if n != 2 || !pair(a, x) || log.idx[a.ID] >= log.known {
		return false
	}
	for i, s := range log.entries[:log.known] {
		if j, shared := exp.idx[s.ID]; shared && s.Kind == sessionfeed.KindAgent && (i < log.idx[a.ID]) != (j < exp.idx[x.ID]) {
			return false
		}
	}
	// Nor was a sent after an answer to x.
	return !slices.ContainsFunc(log.entries[:log.idx[a.ID]], func(e sessionfeed.Entry) bool {
		return e.Kind == sessionfeed.KindAgent && e.At.After(x.At)
	}) && !slices.ContainsFunc(exp.entries[exp.idx[x.ID]:], func(e sessionfeed.Entry) bool {
		return e.Kind == sessionfeed.KindAgent && e.At.Before(a.At)
	})
}

// checkMerge: paired are the ids of prompts that have been shown as one; they
// keep that place whatever is logged later.
func checkMerge(t *testing.T, exp, log *mapper, got []sessionfeed.Entry, paired map[string]bool) {
	t.Helper()
	at := map[string]int{}
	for i, e := range got {
		require.NotContains(t, at, e.ID, "an id twice")
		at[e.ID] = i
	}
	want := map[string]bool{}
	for _, e := range log.entries {
		if _, newer := log.touched[e.ID]; e.ID == feedConv+formatSuffix && !newer {
			require.NotContains(t, at, e.ID, "the export has read it")
			continue
		}
		want[e.ID] = true
	}
	place := map[string]string{} // an export's id: the one it is shown under
	for _, x := range exp.entries {
		place[x.ID] = x.ID
		if _, ok := at[x.ID]; ok {
			continue
		}
		i := slices.IndexFunc(log.entries, func(a sessionfeed.Entry) bool {
			_, shared := exp.idx[a.ID]
			return !shared && mayStandFor(exp, log, a, x)
		})
		require.GreaterOrEqual(t, i, 0, "the export has %s %q", x.ID, x.Text)
		place[x.ID] = log.entries[i].ID
	}
	stands := map[string]bool{}
	for x, id := range place {
		want[id], stands[id] = true, true
		if x != id {
			paired[id], paired[x] = true, true
		}
	}
	require.ElementsMatch(t, slices.Collect(maps.Keys(want)), ids(got), "all of both, and nothing else")
	last := -1
	for _, x := range exp.entries {
		require.Greater(t, at[place[x.ID]], last, "the export's order")
		last = at[place[x.ID]]
	}
	alone := func(id string) bool { return want[id] && !stands[id] && !paired[id] }
	require.Equal(t, only(ids(log.entries), alone), only(ids(got), alone), "the log's order")
	// What the export alone has from before an entry stands above it.
	for i, e := range got {
		if !alone(e.ID) {
			continue
		}
		next := slices.IndexFunc(got[i:], func(x sessionfeed.Entry) bool { return exp.has(x.ID) || paired[x.ID] })
		if next < 0 || log.knew(got[i+next].ID) || paired[got[i+next].ID] {
			continue
		}
		x := exp.entries[exp.idx[got[i+next].ID]]
		require.True(t, x.At.After(e.At), "%s is above the older %s", e.ID, x.ID)
	}
	// What the log has after an entry of both stands after it.
	after := -1
	for _, e := range log.entries {
		if alone(e.ID) {
			require.Greater(t, at[e.ID], after, "%s is above what came before it", e.ID)
		}
		if want[e.ID] {
			after = max(after, at[e.ID])
		}
	}
}

// Whatever two sources of one chat miss, their merge loses nothing, shows
// nothing twice, keeps both orders and never moves what it has placed.
func TestOpenCodeFeedMergeProperties(t *testing.T) {
	var twins, alone, open int
	for seed := range uint64(4000) {
		c := randomCase(rand.New(rand.NewPCG(seed, 3395)))
		if !t.Run(fmt.Sprint(seed), func(t *testing.T) {
			defer func() {
				if t.Failed() {
					t.Logf("log\n%s\nexport\n%s\nlater\n%s", strings.Join(c.before, "\n"), strings.Join(c.export, "\n"), strings.Join(c.after, "\n"))
				}
			}()
			exp, log := newMapper(feedConv), newMapper(feedConv)
			require.NoError(t, decodeMessages(json.NewDecoder(strings.NewReader("["+strings.Join(c.export, ",")+"]")), exp))
			logged(t, log, c.before)
			log.exportEnded()
			readable := slices.Clone(exp.entries)
			exp.settle(log)
			for _, e := range readable {
				if _, kept := exp.idx[e.ID]; !kept {
					open++
					_, changing := exp.flux[e.ID]
					_, named := log.said[exp.open]
					require.True(t, changing && named, "%s is no text being written", e.ID)
				}
			}
			got := merge(exp, log)
			paired := map[string]bool{}
			checkMerge(t, exp, log, got.entries, paired)
			require.Equal(t, got, merge(exp, log), "the same input")
			for _, x := range exp.entries {
				if !slices.Contains(ids(got.entries), x.ID) {
					twins++
				}
			}
			alone += len(got.entries) - len(exp.entries)

			again := newMapper(feedConv)
			for _, e := range got.entries {
				again.put(e)
			}
			require.Equal(t, got.entries, merge(again, log).entries, "merged again")

			placed := ids(got.entries)
			for _, line := range c.after {
				logged(t, log, []string{line})
				next := merge(exp, log).entries
				checkMerge(t, exp, log, next, paired)
				now := ids(next)
				require.Equal(t, only(placed, func(id string) bool { return slices.Contains(now, id) }),
					only(now, func(id string) bool { return slices.Contains(placed, id) }), "a line moved an entry")
				placed = now
			}
		}) {
			return
		}
	}
	require.Greater(t, twins, 50, "the seeds pair prompts")
	require.Greater(t, alone, 1000, "and leave the log entries of its own")
	require.Greater(t, open, 50, "and stop in the middle of answers")
}
