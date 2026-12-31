package slices

import "time"

// feedReads tells whether a session_chat record is published as its source
// holds it, without its payload or the slice state. The source nudges
// PublishSoon after every payload it stores that differs from the one before,
// so a record a cycle handled is current while changes has not moved since
// that cycle began to read the kind. Publisher.mu guards it.
type feedReads struct {
	// changes counts what may have made a published record stale: a
	// PublishSoon of the kind, and a pause (a transport switch may be in it).
	changes uint64
	// published is record id → changes as the cycle that last handled the
	// record began to read the kind. Memory only: after a restart nothing
	// is current until a cycle handled it.
	published map[string]uint64
	// noted is the latest NoteRead of each record that was not current, since
	// the last cycle began to read the kind.
	noted map[string]notedRead
}

// notedRead is a NoteRead that came while a cycle held the record.
type notedRead struct {
	readAt, at time.Time
	changes    uint64
}

// NoteRead hands the latency recorder a source's own re-read of session_chat
// record id that began at readAt and found the bytes the source already held.
// It closes a wait only when those bytes are published on the active
// transport; no cycle runs for it then. Otherwise their save is still to come
// (the publisher is paused, a save failed, or a cycle is under way): a cycle
// that already read the kind takes the re-read up as it ends (feedHandled), a
// later one reads the source, and so this read's time, again.
//
// The recorder's mutex orders it with a cycle that stamps the same record: the
// first of them closes the wait, the other finds none. It takes Publisher.mu
// for the look-up only, never cycleMu, so a long cycle does not hold the
// source's goroutine.
func (p *Publisher) NoteRead(kind Kind, id string, readAt time.Time) {
	if p.c.Latency == nil || id == "" || kind != KindSessionChat {
		return
	}
	p.mu.Lock()
	now := p.clock() // under the lock: a save that landed first is never stamped later than this
	seen, ok := p.feed.published[id]
	current := ok && seen == p.feed.changes
	if !current {
		if p.feed.noted == nil {
			p.feed.noted = map[string]notedRead{}
		}
		p.feed.noted[id] = notedRead{readAt: readAt, at: now, changes: p.feed.changes}
	}
	p.mu.Unlock()
	if current {
		// Outside p.mu: the switcher's Kind() takes a lock it also holds across sidecar writes.
		p.c.Latency.Handled(string(p.transportKind()), string(kind), id, readAt, now, false)
	}
}

// startFeedRead notes that a cycle is about to read pr's kind: what the source
// changed until now is in that read, and the re-reads noted before it are in
// its items' read times.
func (p *Publisher) startFeedRead(pr *prepared) {
	if p.c.Latency == nil || pr.kind != KindSessionChat {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	pr.feedChanges = p.feed.changes
	p.feed.noted = nil
}

// feedHandled notes pr's handled records as published and hands the recorder
// the re-reads that saw the same bytes while the cycle had them. It runs after
// the cycle's own stamps, so a wait its save shows is closed by the save.
func (p *Publisher) feedHandled(pr *prepared) {
	if pr.kind != KindSessionChat {
		return
	}
	reads := map[string]notedRead{}
	p.mu.Lock()
	// Rebuilt from what this cycle handled: a record that is gone, or that it
	// did not publish, is not current.
	p.feed.published = make(map[string]uint64, len(pr.handled))
	for _, h := range pr.handled {
		p.feed.published[h.id] = pr.feedChanges
		if n, ok := p.feed.noted[h.id]; ok && n.changes == pr.feedChanges {
			reads[h.id] = n
			delete(p.feed.noted, h.id)
		}
	}
	p.mu.Unlock()
	for _, h := range pr.handled {
		n, ok := reads[h.id]
		if !ok {
			continue
		}
		done := h.doneAt // the later of the two: the record out, and seen unchanged
		if n.at.After(done) {
			done = n.at
		}
		p.c.Latency.Handled(string(h.transport), string(pr.kind), h.id, n.readAt, done, false)
	}
}
