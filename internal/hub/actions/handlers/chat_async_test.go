package handlers

import (
	"context"
	"runtime"
	"testing"
)

// TestChatAsync_WaitChatNextToWorkFromIdle: WaitChat may wait while work
// starts from idle again, as a Tune child's reader does when it wakes the
// waiting messages. Under -race a counter that forbids that order (a
// sync.WaitGroup: an Add from zero next to a Wait) fails here. Nothing tells
// the test that the waiter waits or that the held work is counted out, so it
// yields and repeats; a round that misses the order passes for any counter.
func TestChatAsync_WaitChatNextToWorkFromIdle(t *testing.T) {
	h := &Handlers{}
	yield := func() {
		for range 20 {
			runtime.Gosched()
		}
	}
	for range 200 {
		release, returning := make(chan struct{}), make(chan struct{})
		if !h.chatAsync("held", func(context.Context) { <-release; close(returning) }) {
			t.Fatal("the held work did not start")
		}
		waited := make(chan struct{})
		go func() { h.WaitChat(); close(waited) }()
		yield() // the waiter waits for the held work
		close(release)
		<-returning
		yield() // the held work is counted out: idle
		ran := make(chan struct{})
		if !h.chatAsync("from idle", func(context.Context) { close(ran) }) {
			t.Fatal("the work from idle did not start")
		}
		<-waited
		<-ran
		h.WaitChat()
	}
}
