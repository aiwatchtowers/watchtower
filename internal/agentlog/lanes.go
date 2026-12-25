package agentlog

import (
	"sort"

	"watchtower/internal/agentlogdb"
)

// laneBook is what one read of a transcript knows of its lanes' baselines.
type laneBook struct {
	lanes     map[string]*laneParts // session uuid → this file's lane baseline parts
	laneOrder []string
	fromStart bool // read from offset 0: the lanes' starts are in this read
	// stored is ParseOptions.LaneBaseline.
	stored func(sid string) (called bool, parts map[string]int64, err error)
	// priorErr: what an earlier read stored could not be read (LaneBaseline,
	// PriorSkills). The parse fails, the file is retried next scan.
	priorErr error
}

// laneParts are the bytes per part a lane's context held before its first
// API call; closed once that call is seen. stored marks a lane whose first
// call an earlier read already stored: nothing of it is emitted.
type laneParts struct {
	order  []string
	bytes  map[string]int64
	closed bool
	stored bool
}

func (b *laneBook) newLane(sid string, l *laneParts) *laneParts {
	if l.bytes == nil {
		l.bytes = map[string]int64{}
	}
	b.lanes[sid] = l
	b.laneOrder = append(b.laneOrder, sid)
	return l
}

// addPart adds n bytes to part of the session's lane in this file, until the
// lane's first API call, and reports whether it did. In a read that does not
// start at offset 0 the lane continues from the stored bytes (LaneBaseline)
// unless its first call is already stored; without LaneBaseline such a read
// tracks nothing.
func (b *laneBook) addPart(sid, part string, n int64) bool {
	if sid == "" {
		return false
	}
	l := b.lanes[sid]
	if l == nil {
		l = b.newLane(sid, b.openLane(sid))
	}
	if l.closed {
		return false
	}
	if _, ok := l.bytes[part]; !ok {
		l.order = append(l.order, part)
	}
	l.bytes[part] += n
	return true
}

// baselineCall says whether a new call of the session is its lane's first:
// the lane is open in this read, or it is first seen at this call in a read
// from offset 0.
func (b *laneBook) baselineCall(sid string) bool {
	if l := b.lanes[sid]; l != nil {
		return !l.closed
	}
	return b.fromStart
}

// openLane is the state of a lane first seen in this read: empty from
// offset 0, else what LaneBaseline says is stored.
func (b *laneBook) openLane(sid string) *laneParts {
	if b.fromStart {
		return &laneParts{}
	}
	if b.stored == nil {
		return &laneParts{closed: true, stored: true}
	}
	called, parts, err := b.stored(sid)
	if err != nil {
		if b.priorErr == nil {
			b.priorErr = err
		}
		return &laneParts{closed: true, stored: true}
	}
	if called {
		return &laneParts{closed: true, stored: true}
	}
	l := &laneParts{bytes: parts}
	for part := range parts {
		l.order = append(l.order, part)
	}
	sort.Strings(l.order)
	return l
}

// closeLane ends the lane's baseline at its first API call in this read. A
// lane with no baseline record before that call in this read needs no
// lookup: whatever is stored for it is already complete.
func (b *laneBook) closeLane(sid string) {
	if sid == "" {
		return
	}
	if l := b.lanes[sid]; l != nil {
		l.closed = true
		return
	}
	b.newLane(sid, &laneParts{closed: true, stored: !b.fromStart})
}

// contextParts are the parts of every lane: the whole baseline of a lane
// whose first API call is in this read, the bytes so far of one still before
// it (the stored row grows by MAX on the next read). A lane whose first call
// an earlier read stored has none. The lane is the file's agent id ("" for
// the main transcript).
func (b *laneBook) contextParts(agentID string) []agentlogdb.AgentContextPart {
	var out []agentlogdb.AgentContextPart
	for _, sid := range b.laneOrder {
		l := b.lanes[sid]
		if l.stored {
			continue
		}
		for _, part := range l.order {
			out = append(out, agentlogdb.AgentContextPart{SessionUUID: sid,
				AgentID: agentID, Part: part, Bytes: l.bytes[part]})
		}
	}
	return out
}
