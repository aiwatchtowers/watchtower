package hub

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"watchtower/internal/aoh/link"
	"watchtower/internal/hub/hubtest"
	"watchtower/internal/hub/state"
)

// acceptToSAS starts aoh_accept for the AOH's code and returns the client at
// the hub's SAS line.
func (r *aohRig) acceptToSAS(t *testing.T, code string) (*ControlClient, string) {
	t.Helper()
	c := r.dial()
	t.Cleanup(func() { _ = c.Close() })
	if err := c.Send(ControlRequest{Op: OpAOHAccept, Code: code}); err != nil {
		t.Fatal(err)
	}
	if a := nextAnswer(t, c); !a.OK || a.Op != OpAOHAccept {
		t.Fatalf("accept: %+v", a)
	}
	a := nextAnswer(t, c)
	if a.Event != EventAOHSAS || a.Code == "" {
		t.Fatalf("want the SAS, got %+v", a)
	}
	return c, a.Code
}

// aohConfirmAnswer sends aoh_confirm and returns its answer (events before it
// are failures: none is due while the owner has not answered).
func aohConfirmAnswer(t *testing.T, c *ControlClient, r ControlRequest) ControlAnswer {
	t.Helper()
	r.Op = OpAOHConfirm
	if err := c.Send(r); err != nil {
		t.Fatal(err)
	}
	for {
		a := nextAnswer(t, c)
		if a.Op == OpAOHConfirm && a.Event == "" {
			return a
		}
		if a.Event == EventAOHDone {
			t.Fatalf("the link ended before the confirm's answer: %+v", a)
		}
	}
}

// aohWaitDone reads to aoh_done.
func aohWaitDone(t *testing.T, c *ControlClient) ControlAnswer {
	t.Helper()
	for {
		if a := nextAnswer(t, c); a.Event == EventAOHDone {
			return a
		}
	}
}

// TestAOHConfirmBoundToTheShownSAS: aoh_confirm carries the SAS the owner
// was shown. A yes without it, or with another one, is refused and the
// prompt stays; a second answer is refused; a confirm with no prompt shown
// is refused.
func TestAOHConfirmBoundToTheShownSAS(t *testing.T) {
	r := startAOHRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	// A connection with no link running.
	idle := r.dial()
	defer func() { _ = idle.Close() }()
	if a := aohConfirmAnswer(t, idle, ControlRequest{Confirm: true, Code: "1234"}); a.Error != ErrClassNoRequest {
		t.Fatalf("confirm with no link: %+v", a)
	}

	aohDone := r.runAOH(ctx, true)
	c, sas := r.acceptToSAS(t, <-r.codes)
	if a := aohConfirmAnswer(t, c, ControlRequest{Confirm: true}); a.Error != ErrClassNoCode {
		t.Fatalf("a yes without the code: %+v", a)
	}
	other := "0000"
	if sas == other {
		other = "1111"
	}
	if a := aohConfirmAnswer(t, c, ControlRequest{Confirm: true, Code: other}); a.Error != ErrClassCodeChanged {
		t.Fatalf("a yes for another code: %+v", a)
	}
	if a := aohConfirmAnswer(t, c, ControlRequest{Confirm: true, Code: sas}); !a.OK {
		t.Fatalf("the yes: %+v", a)
	}
	if a := aohConfirmAnswer(t, c, ControlRequest{Confirm: false, Code: sas}); a.Error != AOHErrAnswered {
		t.Fatalf("a second answer: %+v", a)
	}
	if a := aohWaitDone(t, c); !a.OK {
		t.Fatalf("done: %+v", a)
	}
	if err := <-aohDone; err != nil {
		t.Fatalf("AOH: %v", err)
	}
}

// TestAOHConfirmBeforeTheSAS: an aoh_confirm on a running link whose SAS is
// not shown yet is refused no_request (it cannot answer a code the owner
// never saw).
func TestAOHConfirmBeforeTheSAS(t *testing.T) {
	r := startAOHRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// The AOH's run never gets past showing its code (ShowCode blocks until
	// the test ends), so the hub joins and waits for an answer that never
	// comes: no SAS exists when the confirm arrives. A ShowCode that returned
	// let a fast host answer, see its own Confirm say no and end the link
	// before the confirm reached the hub (seen on linux/arm64 CI).
	l := &link.Link{HubDir: r.aohDir, Self: r.aoh, Relay: r.fake.As(r.aoh.RelayID), Poll: time.Hour,
		ShowCode: func(code string, _ time.Time) { r.codes <- code; <-ctx.Done() },
		Confirm:  func(context.Context, string) (bool, error) { return false, nil }}
	drainFake(t, r.fake.As(r.aoh.RelayID).Events())
	go func() { _, _ = l.Run(ctx) }()
	c := r.dial()
	defer func() { _ = c.Close() }()
	if err := c.Send(ControlRequest{Op: OpAOHAccept, Code: <-r.codes}); err != nil {
		t.Fatal(err)
	}
	if a := nextAnswer(t, c); !a.OK {
		t.Fatalf("accept: %+v", a)
	}
	if a := aohConfirmAnswer(t, c, ControlRequest{Confirm: true, Code: "1234"}); a.Error != ErrClassNoRequest {
		t.Fatalf("a confirm before the SAS: %+v", a)
	}
}

// TestAOHLinkControlNoKeyPhones: aoh_done names the linked phones that got
// no keybox, with the reason.
func TestAOHLinkControlNoKeyPhones(t *testing.T) {
	r := startAOHRig(t)
	// A second phone the relay does not know.
	p, err := hubtest.New(hubtest.Config{})
	if err != nil {
		t.Fatal(err)
	}
	st, err := state.Open(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WithTx(context.Background(), func(tx *sql.Tx) error { return state.LinkDevice(tx, p.Device()) }); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	aohDone := r.runAOH(ctx, true)
	c, sas := r.acceptToSAS(t, <-r.codes)
	if a := aohConfirmAnswer(t, c, ControlRequest{Confirm: true, Code: sas}); !a.OK {
		t.Fatalf("the yes: %+v", a)
	}
	a := aohWaitDone(t, c)
	if !a.OK || len(a.NoKey) != 1 || a.NoKey[0].DeviceID != p.Device().ID || a.NoKey[0].Reason != link.SkipNotOnRelay || a.NoKey[0].Name != "Test Phone" {
		t.Fatalf("done: %+v", a)
	}
	if err := <-aohDone; err != nil {
		t.Fatalf("AOH: %v", err)
	}
}

// TestAOHLinkControlResumeNothing: aoh_accept with no code resumes; with no
// unfinished link it ends no_link_to_resume.
func TestAOHLinkControlResumeNothing(t *testing.T) {
	r := startAOHRig(t)
	c := r.dial()
	defer func() { _ = c.Close() }()
	if err := c.Send(ControlRequest{Op: OpAOHAccept}); err != nil {
		t.Fatal(err)
	}
	if a := nextAnswer(t, c); !a.OK {
		t.Fatalf("accept: %+v", a)
	}
	if a := aohWaitDone(t, c); a.Error != AOHErrNoLinkToResume {
		t.Fatalf("done: %+v", a)
	}
}

// TestAOHLinkLoadedAtHubStart: a hub start reads the workspace link: a
// linked host's role and key ring, and an unreadable aoh.json as an error
// the gated work (Task 12) treats as linked-but-unknown (fail closed).
func TestAOHLinkLoadedAtHubStart(t *testing.T) {
	r := startAOHRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	aohDone := r.runAOH(ctx, true)
	c, sas := r.acceptToSAS(t, <-r.codes)
	if a := aohConfirmAnswer(t, c, ControlRequest{Confirm: true, Code: sas}); !a.OK {
		t.Fatalf("the yes: %+v", a)
	}
	if a := aohWaitDone(t, c); !a.OK {
		t.Fatalf("done: %+v", a)
	}
	if err := <-aohDone; err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}

	restart := func() *hubRuntime {
		t.Helper()
		got := make(chan *hubRuntime, 1)
		o := r.options()
		o.started = func(h *hubRuntime) {
			select {
			case got <- h:
			default:
			}
		}
		r.start(o)
		select {
		case h := <-got:
			return h
		case <-time.After(20 * time.Second):
			t.Fatal("the hub did not start")
			return nil
		}
	}
	h := restart()
	if h.aohLink.err != nil || h.aohLink.st == nil || h.aohLink.st.Role != link.RolePrimary || h.aohLink.keys == nil {
		t.Fatalf("a linked primary's start: %+v", h.aohLink)
	}
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.dir, link.StateFileName), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	h = restart()
	if h.aohLink.err == nil || h.aohLink.st != nil {
		t.Fatalf("a corrupt aoh.json at start: %+v", h.aohLink)
	}
}
