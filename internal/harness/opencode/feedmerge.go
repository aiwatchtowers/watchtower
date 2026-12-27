package opencode

import (
	"encoding/json"
	"hash/fnv"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/sessionfeed"
)

// The chat of a log with an export beside it. Neither replaces the other: the
// export has what the log lost, the log has what the export has not yet (a
// queued prompt) or not in a shape the mapper can read.

// view is a chat of both sources.
type view struct {
	entries []sessionfeed.Entry
	// digest names what the export has over the log, 0 when that is nothing;
	// behind: the log has not the export's last entry under its id.
	digest int64
	behind bool
}

// merge is exp's entries in their order, with log's own in between. An entry
// is known by its id alone. One only the log has stands after every entry the
// log has before it, and after what the export alone has from before its time,
// but a text never below a later one of its answer. Of an entry in both the
// export's copy stands, unless a line read after the export gave the log's.
//
// What the log says after the export moves nothing: an entry of the export
// counts as one the log lost, for the places, even when it is logged later.
func merge(exp, log *mapper) view {
	if exp == nil {
		return view{entries: byOrdinal(slices.Clone(log.entries))}
	}
	out, same := slices.Clone(exp.entries), make([]bool, len(exp.entries))
	// passed: the export's entry is older than e, which the log has before it
	// or without it. The first is a line logged late: by its time in the log it
	// is the older one.
	passed := func(x, e sessionfeed.Entry) bool {
		if log.knew(x.ID) {
			return log.entries[log.idx[x.ID]].At.Before(e.At)
		}
		return !x.At.After(e.At)
	}
	between, at := map[int][]sessionfeed.Entry{}, 0
	for _, e := range log.entries {
		_, newer := log.touched[e.ID]
		if i, shared := exp.idx[e.ID]; shared {
			if same[i] = newer || sameEntry(e, out[i]); newer {
				if !out[i].At.IsZero() {
					e.At = out[i].At
				}
				out[i] = e
			}
			// A prompt stands in the export where it was delivered, so i may
			// be above at.
			at = max(at, i+1)
			continue
		}
		for at < len(out) && passed(out[at], e) {
			at++
		}
		// The export has read what the log could not say before it: that
		// notice only holds its place, so that a new one moves nothing.
		if e.ID != log.conv+formatSuffix || newer {
			between[at] = append(between[at], e)
		}
	}
	v := view{behind: len(out) > 0 && !log.has(out[len(out)-1].ID)}
	sum, extra := fnv.New64a(), false
	enc := json.NewEncoder(sum)
	for i, e := range out {
		if !same[i] {
			extra = true
			_ = enc.Encode(timeless(e)) // a hash takes every write
		}
		v.entries = append(append(v.entries, between[i]...), e)
	}
	v.entries = byOrdinal(append(v.entries, between[len(out)]...))
	if extra {
		v.digest = max(1, int64(sum.Sum64()&math.MaxInt64))
	}
	return v
}

// textOf takes a textID apart.
func textOf(id string) (answer string, ordinal int, ok bool) {
	answer, n, _ := strings.Cut(id, ":")
	ordinal, err := strconv.Atoi(n)
	return answer, ordinal, err == nil && answer+":" != markerPrefix
}

// byOrdinal moves a text that stands below a later one of its answer up to it.
func byOrdinal(es []sessionfeed.Entry) []sessionfeed.Entry {
	highest := map[string]int{}
	for i, e := range es {
		answer, ordinal, ok := textOf(e.ID)
		if !ok {
			continue
		}
		if top, seen := highest[answer]; !seen || ordinal > top {
			highest[answer] = ordinal
			continue
		}
		to := slices.IndexFunc(es, func(x sessionfeed.Entry) bool {
			of, n, isText := textOf(x.ID)
			return isText && of == answer && n > ordinal
		})
		copy(es[to+1:i+1], es[to:i])
		es[to] = e
	}
	return es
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
// not read is lost, and counted, only when the log has no copy.
func (m *mapper) settle(log *mapper) (lost int) {
	if _, named := log.said[m.open]; named {
		kept := m.entries[:0:0]
		for _, e := range m.entries {
			if _, changing := m.flux[e.ID]; changing {
				i, ok := log.idx[e.ID]
				if !ok {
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
	return lost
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
