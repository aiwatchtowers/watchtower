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
	// behind: the export goes on after the last entry the log has.
	digest int64
	behind bool
}

// merge is exp's entries in their order, with log's own in between: each after
// the entry it follows in the log and after what the export alone has from
// before it. Of an entry in both the export's copy stands, unless a line read
// after the export gave the log's.
func merge(exp, log *mapper) view {
	if exp == nil {
		return view{entries: log.entries}
	}
	twins := twinsOf(exp, log)
	out := make([]sessionfeed.Entry, len(exp.entries))
	copy(out, exp.entries)
	inLog, same := make([]bool, len(out)), make([]bool, len(out))
	for i, e := range out {
		_, inLog[i] = log.idx[e.ID]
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
		case shared || twin:
			same[i] = twin || newer || sameEntry(e, out[i])
			if twin || newer {
				if !out[i].At.IsZero() {
					e.At = out[i].At
				}
				out[i] = e
			}
			at = i + 1
		case e.ID == log.conv+formatSuffix && !newer:
			// The export has read what the log could not say.
		default:
			for at < len(out) && !inLog[at] && !out[at].At.After(e.At) {
				at++
			}
			between[at] = append(between[at], e)
		}
	}
	v := view{behind: len(out) > 0 && !inLog[len(out)-1]}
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
		v.digest = max(1, int64(sum.Sum64()&math.MaxInt64)) //nolint:gosec // 63 bits
	}
	return v
}

// twinsOf pairs a prompt of the log the export has not under its id with one
// of the same kind and text only the export has, sent within twinWithin: the
// same turn under two ids. Each stands for one other. It is keyed by the
// log's id.
func twinsOf(exp, log *mapper) map[string]int {
	type words struct {
		kind sessionfeed.Kind
		text string
	}
	prompt := func(e sessionfeed.Entry) bool {
		return e.Kind != sessionfeed.KindEvent && e.Text != "" && !strings.Contains(e.ID, ":")
	}
	var only map[words][]int
	twins := map[string]int{}
	for _, e := range log.entries {
		if _, ok := exp.idx[e.ID]; ok || !prompt(e) {
			continue
		}
		if only == nil {
			only = map[words][]int{}
			for i, x := range exp.entries {
				if _, ok := log.idx[x.ID]; !ok && prompt(x) {
					only[words{x.Kind, x.Text}] = append(only[words{x.Kind, x.Text}], i)
				}
			}
		}
		k := words{e.Kind, e.Text}
		for n, i := range only[k] {
			if exp.entries[i].At.Sub(e.At).Abs() <= twinWithin {
				twins[e.ID] = i
				only[k] = append(only[k][:n:n], only[k][n+1:]...)
				break
			}
		}
	}
	return twins
}

// settle ends an export's read against the log: an answer still being written
// is left to a log that saw it begin, and what the export could not read is
// lost only when the log has no copy. midway reports the first, lost counts
// the second.
func (m *mapper) settle(log *mapper) (midway bool, lost int) {
	if _, named := log.said[m.open]; named {
		kept := m.entries[:0:0]
		for _, e := range m.entries {
			if _, flux := m.touched[e.ID]; flux {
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
	m.touched = nil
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
