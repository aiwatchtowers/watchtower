package sources

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"watchtower/internal/sessionfeed"
)

// dropRig is a chat rig whose source records what it tells the readers to
// drop: "<session>/<tool use id>", or "all".
func dropRig(t *testing.T, fetch ChatFetch) (*chatRig, *SessionChatSource, func() []string) {
	r := newChatRig(t)
	s := r.source(fetch, ChatTiming{})
	var dropped []string
	add := func(what string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		dropped = append(dropped, what)
	}
	s.o.Drop = func(id int64, toolUseID string) { add(itoa(int(id)) + "/" + toolUseID) }
	s.o.DropAll = func() { add("all") }
	return r, s, func() []string {
		r.mu.Lock()
		defer r.mu.Unlock()
		out := dropped
		dropped = nil
		slices.Sort(out)
		return out
	}
}

func wantDrops(t *testing.T, when string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s: dropped %q, want %q", when, got, want)
	}
}

// What a harness's reader holds of a chat goes when the chat's payload does.
func TestSessionChatReadersDropWithThePayload(t *testing.T) {
	ctx := context.Background()
	for name, notice := range map[string]func(s *SessionChatSource){
		"the publisher's cycle": func(s *SessionChatSource) { _, _ = s.Items(ctx) },
		"a pass":                func(s *SessionChatSource) { s.RunDue(ctx) },
		"the loop's wait":       func(s *SessionChatSource) { s.nextPass() },
	} {
		t.Run("the watch ends, seen by "+name, func(t *testing.T) {
			r, s, drops := dropRig(t, nil)
			r.watch(7, "", "")
			r.watch(7, "a1b2", "toolu_01a")
			s.RunDue(ctx)
			notice(s)
			wantDrops(t, "watched", drops())
			r.clock.advance(301 * time.Second)
			notice(s)
			wantDrops(t, "ended", drops(), "7/", "7/toolu_01a")
			notice(s)
			wantDrops(t, "once", drops())
		})
	}
	t.Run("a request after the watch ended keeps the chat", func(t *testing.T) {
		r, s, drops := dropRig(t, nil)
		r.watch(7, "", "")
		s.RunDue(ctx)
		r.clock.advance(301 * time.Second)
		r.watch(7, "", "")
		s.RunDue(ctx)
		wantDrops(t, "watched anew", drops())
	})
	t.Run("the last phone is unlinked", func(t *testing.T) {
		r, s, drops := dropRig(t, nil)
		r.watch(7, "", "")
		s.RunDue(ctx)
		r.active = false
		chatItems(t, s)
		wantDrops(t, "unlinked", drops(), "all")
		chatItems(t, s)
		wantDrops(t, "nothing is left to drop", drops())
	})
	t.Run("the hub stops", func(t *testing.T) {
		r, s, drops := dropRig(t, nil)
		r.watch(7, "", "")
		s.RunDue(ctx)
		stopped, cancel := context.WithCancel(ctx)
		cancel()
		_ = s.Run(stopped)
		if got := drops(); !slices.Contains(got, "all") {
			t.Fatalf("dropped %q", got)
		}
	})
	t.Run("the watch ends during a read", func(t *testing.T) {
		var r *chatRig
		var s *SessionChatSource
		var drops func() []string
		r, s, drops = dropRig(t, func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
			r.clock.advance(301 * time.Second)
			chatItems(t, s) // the drop comes first, the read's end after it
			wantDrops(t, "ended", drops(), "7/")
			return []sessionfeed.Entry{feedEntry(0, "hi")}, nil
		})
		r.watch(7, "", "")
		s.RunDue(ctx)
		wantDrops(t, "after the read", drops(), "7/")
	})
}

// The source reads through sessionagent unless told otherwise, and then it
// drops there too.
func TestSessionChatDefaultReaderIsDropped(t *testing.T) {
	r := newChatRig(t)
	s := SessionChat(r.watches, nil, SessionChatOptions{Now: r.clock.Now})
	if reflect.ValueOf(s.o.DropAll).Pointer() != reflect.ValueOf(sessionfeed.DropAll).Pointer() {
		t.Fatal("the default reader's chats outlive the last phone")
	}
	f := newFeedFixture(t)
	s = SessionChat(r.watches, f.d, SessionChatOptions{Env: f.env, Now: r.clock.Now})
	r.watch(f.session, "", "")
	s.RunDue(context.Background())
	r.clock.advance(301 * time.Second)
	if got := chatItems(t, s); len(got) != 0 {
		t.Fatalf("an ended watch publishes %v", got)
	}
}
