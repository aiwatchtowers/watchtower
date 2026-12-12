package hub

import (
	"context"
	"errors"
	"testing"
)

// #2720: the phone start's title runs on the hub's tracked background with
// a deadline, gets the session and brief, and the hub's close cancels a call
// still running before it waits for it. No title function = no naming.
func TestNameSessionRunsOnTheBackgroundAndCloseCancelsIt(t *testing.T) {
	if (&wiring{}).nameSession(nil) != nil {
		t.Fatal("no title function must name nothing")
	}
	w := &wiring{}
	w.titles, w.cancelTitles = context.WithCancel(context.Background())
	type call struct {
		session int64
		brief   string
	}
	calls := make(chan call, 1)
	ended := make(chan error, 1)
	name := w.nameSession(func(ctx context.Context, session int64, brief string) error {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("the title call has no deadline")
		}
		calls <- call{session, brief}
		<-ctx.Done()
		ended <- ctx.Err()
		return ctx.Err()
	})

	name(42, "Add a dark mode toggle")
	if got := <-calls; got != (call{42, "Add a dark mode toggle"}) {
		t.Fatalf("title called with %+v", got)
	}
	w.close() // returns only once the call ended (stopBackground waits)
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the call ended with %v, want cancelled by the close", err)
		}
	default:
		t.Fatal("close returned while the title call still ran")
	}
	// After the close nothing new runs (spawn refuses: nothing to wait for).
	name(43, "Later")
	w.bg.Wait()
	select {
	case got := <-calls:
		t.Fatalf("a title ran after the close: %+v", got)
	default:
	}
}
