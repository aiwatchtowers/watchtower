package hub

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionstart"
)

// listingPort is a session port whose host list is the fake lister's.
type listingPort struct {
	handlers.SessionPort
	*fakeLister
}

func recordingCleanup(got *handlers.CloseRequest) func(context.Context, handlers.CloseRequest) (handlers.CloseResult, error) {
	return func(_ context.Context, r handlers.CloseRequest) (handlers.CloseResult, error) {
		*got = r
		return handlers.CloseResult{Summary: "done"}, nil
	}
}

func TestCloseWithRuns_NilCleanupIsNil(t *testing.T) {
	if closeWithRuns(nil, livePort{session: 1}) != nil {
		t.Fatal("a hub with no cleanup registers session_close")
	}
}

// Live and LiveNow are the host's list at the time of each read.
func TestCloseWithRuns_FillsLiveFromTheHost(t *testing.T) {
	l := &fakeLister{}
	l.answer(map[int64]time.Time{4: {}, 9: {}}, nil)
	var got handlers.CloseRequest
	run := closeWithRuns(recordingCleanup(&got), listingPort{livePort{session: 4}, l})

	res, err := run(context.Background(), handlers.CloseRequest{WorkbenchID: 2, SessionID: 7})
	if err != nil || res.Summary != "done" {
		t.Fatalf("res %+v err %v", res, err)
	}
	slices.Sort(got.Live)
	if got.WorkbenchID != 2 || got.SessionID != 7 || !slices.Equal(got.Live, []int64{4, 9}) {
		t.Fatalf("request %+v", got)
	}
	l.answer(map[int64]time.Time{7: {}}, nil)
	now, err := got.LiveNow(context.Background())
	if err != nil || !slices.Equal(now, []int64{7}) {
		t.Fatalf("LiveNow = %v, %v; want the host's list now", now, err)
	}
}

// A host that does not answer runs nothing; any other list failure fails
// the close before the cleanup runs.
func TestCloseWithRuns_HostErrors(t *testing.T) {
	l := &fakeLister{}
	l.answer(nil, fmt.Errorf("%w: %w", sessionstart.ErrHostNotRunning, syscall.ECONNREFUSED))
	var got handlers.CloseRequest
	run := closeWithRuns(recordingCleanup(&got), listingPort{livePort{}, l})
	if _, err := run(context.Background(), handlers.CloseRequest{SessionID: 7}); err != nil || len(got.Live) != 0 {
		t.Fatalf("no host: err %v live %v", err, got.Live)
	}

	boom := errors.New("socket read failed")
	l.answer(nil, boom)
	got = handlers.CloseRequest{}
	_, err := run(context.Background(), handlers.CloseRequest{SessionID: 8})
	if !errors.Is(err, boom) || got.SessionID != 0 {
		t.Fatalf("err %v, cleanup ran with %+v", err, got)
	}
}

// A port that cannot list (no session host) runs nothing.
func TestCloseWithRuns_PortWithoutAListRunsNothing(t *testing.T) {
	var got handlers.CloseRequest
	run := closeWithRuns(recordingCleanup(&got), struct{ handlers.SessionPort }{livePort{session: 3}})
	if _, err := run(context.Background(), handlers.CloseRequest{SessionID: 3}); err != nil || len(got.Live) != 0 {
		t.Fatalf("err %v live %v", err, got.Live)
	}
	if now, err := got.LiveNow(context.Background()); err != nil || len(now) != 0 {
		t.Fatalf("LiveNow %v %v", now, err)
	}
}

// stallingLister is a host list that answers only when its context ends.
type stallingLister struct{}

func (stallingLister) RunsWithPrompts(ctx context.Context) (map[int64]time.Time, map[int64]bool, error) {
	<-ctx.Done()
	return nil, nil, ctx.Err()
}

// A host list that stalls fails the close at its bound, before the cleanup.
func TestCloseWithRuns_StalledHostFailsAtItsBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var got handlers.CloseRequest
		run := closeWithRuns(recordingCleanup(&got), struct {
			handlers.SessionPort
			stallingLister
		}{livePort{}, stallingLister{}})
		start := time.Now()

		_, err := run(context.Background(), handlers.CloseRequest{SessionID: 5})

		if !errors.Is(err, context.DeadlineExceeded) || got.SessionID != 0 {
			t.Fatalf("err %v, cleanup ran with %+v", err, got)
		}
		if waited := time.Since(start); waited != closeListTimeout {
			t.Fatalf("gave up after %v, want %v", waited, closeListTimeout)
		}
	})
}
