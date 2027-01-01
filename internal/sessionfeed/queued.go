package sessionfeed

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/peerorigin"
)

// A line typed while Claude Code's agent is in a turn is first only a
// queue-operation record: "enqueue" with its text and time. When the agent takes
// it, a queued_command attachment (mid-turn, beside a "remove") or, after a
// "dequeue", a user record follows with the same text; "popAll" puts the queue
// back into the input box. The forms were checked on transcripts of Claude Code;
// an enqueue names no sender, so until it is taken it may also be another
// session's.

// queuedID opens the id of a queued line's entry; the offset of its record
// follows.
const queuedID = "Q"

// IsQueuedID reports whether id is that of a line that was read while it waited
// in the agent's queue.
func IsQueuedID(id string) bool { return strings.HasPrefix(id, queuedID) }

// Taken is a line the agent took from its queue.
type Taken struct {
	// Queued is the line as a read gave it while it waited.
	Queued Entry
	// ID is the entry of Result.Entries it is now; "" = it is surely not the
	// owner's.
	ID string
}

type queueOp int

const (
	queueAdd queueOp = iota
	queueTake
	queueClear
)

// queueEvent is one step of a queued line. entry is where a taken one stands in
// Result.Entries, -1 when it is surely not the owner's.
type queueEvent struct {
	op    queueOp
	id    string
	at    time.Time
	text  string
	entry int
}

// noteQueue notes what rec does to the agent's queue; the entries from first on
// are rec's.
func (st *state) noteQueue(rec record, at time.Time, first int) {
	if st.sidechain || rec.IsSidechain {
		return
	}
	switch rec.Type {
	case "assistant":
		st.drained = false
	case "queue-operation":
		var op string
		var said *string
		unread := json.Unmarshal(rec.Operation, &op) != nil
		if err := json.Unmarshal(rec.Content, &said); unread || (op == "enqueue" && (err != nil || said == nil)) {
			st.res.PassOver(st.start, nil) // an unknown form: passedEntries reads what it can
			return
		}
		text := ""
		if said != nil {
			text = *said
		}
		switch text = strings.TrimSpace(text); {
		case op == "dequeue":
			st.drained = true
		case op == "popAll":
			st.res.queue = append(st.res.queue, queueEvent{op: queueClear})
		case op == "enqueue" && text != "" && !isNotice(text):
			st.res.queue = append(st.res.queue, queueEvent{op: queueAdd, id: queuedID + strconv.FormatInt(st.start, 10), at: at, text: text})
		}
	case "attachment", "user":
		text, others, ok := st.takenText(rec)
		if !ok {
			return
		}
		ev := queueEvent{op: queueTake, text: text, entry: -1}
		if len(st.res.Entries) == first+1 && st.res.Entries[first].Kind == KindOwner {
			ev.entry = first
			if strings.HasPrefix(text, "<command-name>") { // queued as it was typed
				ev.text = st.res.Entries[first].Text
			}
		} else if !others {
			return // whose it is stays unknown, and so does the line that waits
		}
		st.res.queue = append(st.res.queue, ev)
	}
}

// takenText is the text of a record that may be a line from the queue, as it
// was queued. others: its origin proves that the owner did not type it.
func (st *state) takenText(rec record) (text string, others, ok bool) {
	content, origin, mode := rec.Message.Content, rec.Origin, ""
	if rec.Type == "attachment" {
		var att struct {
			Type   string          `json:"type"`
			Mode   json.RawMessage `json:"commandMode"`
			Origin json.RawMessage `json:"origin"`
			Prompt json.RawMessage `json:"prompt"`
		}
		if json.Unmarshal(rec.Attachment, &att) != nil || att.Type != "queued_command" {
			return "", false, false
		}
		content, origin = att.Prompt, att.Origin
		_ = json.Unmarshal(att.Mode, &mode) // another form is an unknown mode
	} else if !st.drained {
		return "", false, false
	}
	c, _, ok := decodeUserContent(content)
	text = strings.Join(c.texts, "\n")
	if ok && rec.Type == "user" && peerorigin.IsPeer(origin) {
		text, ok = peerorigin.Unwrap(origin, text)
	}
	var from struct {
		Kind string `json:"kind"`
	}
	_ = json.Unmarshal(origin, &from) // another form is an unknown origin
	others = peerorigin.IsPeer(origin) || mode == taskOrigin || from.Kind == taskOrigin || from.Kind == "coordinator"
	text = strings.TrimSpace(text)
	return text, others, ok && text != ""
}

// taskOrigin is the origin's kind and the command mode of a task's notice.
const taskOrigin = "task-notification"

// queuedEntry is a line that waits in the queue, or was put back from there, as
// an owner entry; false when it is surely not his. OwnerWords puts DoubtMark
// before it, as nothing in its record tells who sent it.
func queuedEntry(ev queueEvent) (Entry, bool) {
	e, ok := ClassifyUserText(ev.id, ev.text)
	if !ok || e.Kind != KindOwner || crossSessionPattern.MatchString(ev.text) {
		return Entry{}, false
	}
	e.At, e.harnessContent = ev.at, true
	return e, OwnerWords(e) != "" // the envelope of another session's line has none
}

// readQueue adds an owner entry for each queued line that was not taken, also
// one the owner put back. A taken one keeps its own entry, with the time it was
// typed at; one that was queued before the cursor is in r.Taken.
func (r *Result) readQueue() {
	var left, waiting []queueEvent
	for _, ev := range r.queue {
		switch ev.op {
		case queueAdd:
			waiting = append(waiting, ev)
		case queueClear:
			left, waiting = append(left, waiting...), nil
		case queueTake:
			r.take(ev, &waiting)
		}
	}
	for _, ev := range append(left, waiting...) {
		if e, ok := queuedEntry(ev); ok {
			r.Entries = append(r.Entries, e)
		}
	}
}

// take matches a taken line with the first of waiting that has its text.
func (r *Result) take(ev queueEvent, waiting *[]queueEvent) {
	for i, w := range *waiting {
		if w.text != ev.text {
			continue
		}
		if ev.entry >= 0 && !w.at.IsZero() {
			r.Entries[ev.entry].At = w.at
		}
		*waiting = append((*waiting)[:i:i], (*waiting)[i+1:]...)
		return
	}
	if queued, ok := queuedEntry(ev); ok {
		t := Taken{Queued: queued}
		if ev.entry >= 0 {
			t.ID = r.Entries[ev.entry].ID
		}
		r.Taken = append(r.Taken, t)
	}
}
