package opencode

import (
	"time"

	"watchtower/internal/sessionfeed"
)

// What the process keeps of the chats it read: their entries, so that a
// poll maps only new lines. In memory only, and no longer than they are
// read: a chat goes idleDrop after its last read by a timer of its own, when
// its reader says that it is done (sessionfeed.Dropper) and, the one idle
// longest first, while more than maxHeld bytes are kept. A read after that
// starts over.

const (
	// idleDrop is well under handlers.ChatWatchLength, the longest a phone's
	// watch keeps a chat.
	idleDrop = time.Minute
	maxHeld  = 64 << 20
	// entryBytes is an entry without its text, roughly.
	entryBytes = 512
	maxBehind  = 4096
)

// held is what the reader keeps of a chat or of a subagent's between reads.
type held struct {
	size, tick int64
	drop       func() // forgets it; r.mu is held
	stop       func() // its idle timer
}

func after(d time.Duration, f func()) func() {
	t := time.AfterFunc(d, f)
	return func() { t.Stop() }
}

// hold keeps h from the end of a read on. r.mu is held.
func (r *reader) hold(h *held, size int64, drop func()) {
	r.take(h)
	r.tick++
	tick := r.tick
	h.size, h.tick, h.drop = size, tick, drop
	r.held[h] = struct{}{}
	h.stop = r.after(idleDrop, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if _, ok := r.held[h]; ok && h.tick == tick {
			r.release(h)
		}
	})
	for {
		total, oldest := int64(0), (*held)(nil)
		for o := range r.held {
			if total += o.size; oldest == nil || o.tick < oldest.tick {
				oldest = o
			}
		}
		if total <= r.maxHeld {
			return
		}
		r.release(oldest)
	}
}

// take is hold's end: a read uses h. r.mu is held.
func (r *reader) take(h *held) {
	if _, ok := r.held[h]; ok {
		delete(r.held, h)
		h.stop()
	}
}

func (r *reader) release(h *held) {
	r.take(h)
	h.drop()
}

// dropConversation forgets c's chat, or its subagent's whose marker is id. A
// read that runs ends for its callers and is not kept.
func (r *reader) dropConversation(c sessionfeed.Conversation, id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if id == "" {
		key := chatKey(c, c.AgentSessionID)
		if ch := r.chats[key]; ch != nil {
			r.take(&ch.held)
			delete(r.chats, key)
		}
		return
	}
	if child, ok := childOf(id); ok {
		key := chatKey(c, child)
		if k := r.kids[key]; k != nil {
			r.take(&k.held)
			delete(r.kids, key)
		}
	}
}

func (r *reader) dropAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for h := range r.held {
		r.take(h)
	}
	clear(r.chats)
	clear(r.kids)
}

// noteBehind remembers whether key's log misses something. r.mu is held.
func (r *reader) noteBehind(key string, behind bool) {
	if !behind {
		delete(r.behind, key)
		return
	}
	if len(r.behind) >= maxBehind {
		clear(r.behind) // a first read of them is then the log's alone again
	}
	r.behind[key] = struct{}{}
}

// size is roughly what m's text takes.
func (m *mapper) size() int64 {
	if m == nil {
		return 0
	}
	n := sizeOf(m.entries) + int64(64*(len(m.said)+len(m.done)))
	for _, c := range m.calls {
		n += entryBytes + int64(len(c.input))
	}
	return n
}

func sizeOf(entries []sessionfeed.Entry) int64 {
	n := int64(0)
	for _, e := range entries {
		n += entryBytes + int64(len(e.Text)+len(e.Title))
		if e.Task != nil {
			n += int64(len(e.Task.Result))
		}
	}
	return n
}
