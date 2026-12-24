package opencode

import (
	"encoding/json"
	"hash/fnv"
	"math"
	"reflect"
	"strings"
	"time"

	"watchtower/internal/sessionfeed"
)

// The chat of a log with an export beside it. Neither replaces the other: the
// export has what the log lost, the log has what the export has not yet (a
// queued prompt) or not in a shape the mapper can read.

// twinWithin is how far apart the log's time of a prompt and the export's may
// be when only their text says that they are one.
const twinWithin = time.Minute

// view is a chat of both sources.
type view struct {
	entries []sessionfeed.Entry
	// digest names what the export has over the log, 0 when that is nothing;
	// behind: the log has not the export's last entry under its id.
	digest int64
	behind bool
}

// merge is exp's entries in their order, with log's own in between. An entry
// only the log has stands after every entry the log has before it, and after
// what the export alone has from before its time. Of an entry in both the
// export's copy stands, unless a line read after the export gave the log's.
//
// What the log says after the export moves nothing: an entry of the export
// counts as one the log lost, for the places, even when it is logged later.
func merge(exp, log *mapper) view {
	if exp == nil {
		return view{entries: log.entries}
	}
	twins := twinsOf(exp, log)
	out := make([]sessionfeed.Entry, len(exp.entries))
	copy(out, exp.entries)
	inLog, same := make([]bool, len(out)), make([]bool, len(out))
	for i, e := range out {
		inLog[i] = log.knew(e.ID)
	}
	for _, i := range twins {
		inLog[i] = true
	}
	between, at := map[int][]sessionfeed.Entry{}, 0
	for _, e := range log.entries {
		i, shared := exp.idx[e.ID]
		twin := false
		if !shared {
			i, twin = twins[e.ID]
		}
		_, newer := log.touched[e.ID]
		switch {
		case twin && log.has(exp.entries[i].ID):
			// Its other id was logged after all: they are two prompts.
			between[i] = append(between[i], e)
			at = max(at, i+1)
		case shared || twin:
			same[i] = twin || newer || sameEntry(e, out[i])
			if twin || newer {
				if !out[i].At.IsZero() {
					e.At = out[i].At
				}
				out[i] = e
			}
			// A prompt is logged when it is sent and stands in the export
			// where it was delivered, so i may be above at.
			at = max(at, i+1)
		default:
			for at < len(out) && !inLog[at] && !out[at].At.After(e.At) {
				at++
			}
			// The export has read what the log could not say before it: that
			// notice only holds its place, so that a new one moves nothing.
			if e.ID != log.conv+formatSuffix || newer {
				between[at] = append(between[at], e)
			}
		}
	}
	v := view{behind: len(out) > 0 && !log.has(exp.entries[len(out)-1].ID)}
	sum, extra := fnv.New64a(), false
	enc := json.NewEncoder(sum)
	for i, e := range out {
		if !same[i] {
			extra = true
			_ = enc.Encode(timeless(e)) // a hash takes every write
		}
		v.entries = append(append(v.entries, between[i]...), e)
	}
	v.entries = append(v.entries, between[len(out)]...)
	if extra {
		v.digest = max(1, int64(sum.Sum64()&math.MaxInt64))
	}
	return v
}

// twinsOf pairs a prompt of the log the export has not under its id with the
// same turn under the export's id, keyed by the log's. Only their words say
// that they are one, so nothing else may: the same kind and text within
// twinWithin, no second candidate on either side, no answer both sources have
// that stands between them, no answer of either from after the one and before
// the other was sent, and a log entry no newer than the export. In doubt both are shown: a prompt shown twice is better than one lost.
func twinsOf(exp, log *mapper) map[string]int {
	type words struct {
		kind sessionfeed.Kind
		text string
	}
	prompt := func(e sessionfeed.Entry) bool {
		return e.Kind != sessionfeed.KindEvent && e.Text != "" && !strings.Contains(e.ID, ":")
	}
	mine := map[words][]int{} // the log's alone, by its order
	for i, e := range log.entries[:log.known] {
		if !exp.has(e.ID) && prompt(e) {
			mine[words{e.Kind, e.Text}] = append(mine[words{e.Kind, e.Text}], i)
		}
	}
	if len(mine) == 0 {
		return nil
	}
	theirs := map[int][]int{} // the export's candidates of an entry of mine
	rivals := map[int]int{}   // how many of mine an entry of the export fits
	for i, x := range exp.entries {
		if log.knew(x.ID) || !prompt(x) {
			continue
		}
		for _, n := range mine[words{x.Kind, x.Text}] {
			if x.At.Sub(log.entries[n].At).Abs() <= twinWithin {
				theirs[n] = append(theirs[n], i)
				rivals[i]++
			}
		}
	}
	if len(theirs) == 0 {
		return nil
	}
	// answered[n] is the time of the last answer the log has before its entry
	// n, next[i] that of the first the export has from its entry i on.
	answered, next := make([]time.Time, log.known+1), make([]time.Time, len(exp.entries)+1)
	for n, e := range log.entries[:log.known] {
		answered[n+1] = answered[n]
		if e.Kind == sessionfeed.KindAgent && e.At.After(answered[n]) {
			answered[n+1] = e.At
		}
	}
	for i := len(exp.entries) - 1; i >= 0; i-- {
		next[i] = next[i+1]
		if e := exp.entries[i]; e.Kind == sessionfeed.KindAgent && !e.At.IsZero() && (next[i].IsZero() || e.At.Before(next[i])) {
			next[i] = e.At
		}
	}
	// The log's prompt was sent after an answer to the export's.
	later := func(n, i int) bool {
		return answered[n].After(exp.entries[i].At) || !next[i].IsZero() && next[i].Before(log.entries[n].At)
	}
	// after[n] is the place in the export of the last answer both have from
	// before the log's entry n, before[n] that of the first from n on.
	after, before := make([]int, log.known+1), make([]int, log.known+1)
	after[0], before[log.known] = -1, len(exp.entries)
	answer := func(n int) (int, bool) {
		i, ok := exp.idx[log.entries[n].ID]
		return i, ok && log.entries[n].Kind == sessionfeed.KindAgent
	}
	for n := range log.known {
		after[n+1] = after[n]
		if i, ok := answer(n); ok {
			after[n+1] = max(after[n], i)
		}
	}
	for n := log.known - 1; n >= 0; n-- {
		before[n] = before[n+1]
		if i, ok := answer(n); ok {
			before[n] = min(before[n+1], i)
		}
	}
	twins := map[string]int{}
	for n, is := range theirs {
		if i := is[0]; len(is) == 1 && rivals[i] == 1 && after[n] < i && i < before[n] && !later(n, i) {
			twins[log.entries[n].ID] = i
		}
	}
	return twins
}

func (m *mapper) has(id string) bool {
	_, ok := m.idx[id]
	return ok
}

// knew reports that m had the entry when the last export ended.
func (m *mapper) knew(id string) bool {
	i, ok := m.idx[id]
	return ok && i < m.known
}

// exportEnded starts what the log says after an export: the counts and
// changes from here on are newer than it.
func (m *mapper) exportEnded() {
	m.known, m.skipped, m.unknown, m.touched = len(m.entries), 0, map[string]int{}, map[string]struct{}{}
}

// settle ends an export's read against the log: what is still being written
// of an answer is left to a log that saw it begin, and what the export could
// not read is lost only when the log has no copy. midway reports the first,
// lost counts the second.
func (m *mapper) settle(log *mapper) (midway bool, lost int) {
	if _, named := log.said[m.open]; named {
		kept := m.entries[:0:0]
		for _, e := range m.entries {
			if _, changing := m.flux[e.ID]; changing {
				i, ok := log.idx[e.ID]
				if !ok {
					midway = true
					continue
				}
				e = log.entries[i]
			}
			kept = append(kept, e)
		}
		m.entries = kept
		clear(m.idx)
		for i, e := range kept {
			m.idx[e.ID] = i
		}
	}
	for _, ids := range m.lost {
		for _, id := range ids {
			if _, ok := log.idx[id]; !ok && !log.said[id] {
				lost++
				break
			}
		}
	}
	return midway, lost
}

// sameEntry reports that a and b show the same.
func sameEntry(a, b sessionfeed.Entry) bool {
	return reflect.DeepEqual(timeless(a), timeless(b))
}

// timeless is e without its times: the two sources take them from other
// events.
func timeless(e sessionfeed.Entry) sessionfeed.Entry {
	e.At = time.Time{}
	if e.Subagent != nil {
		ref := *e.Subagent
		ref.StartedAt = time.Time{}
		e.Subagent = &ref
	}
	return e
}
