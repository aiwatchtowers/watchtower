package hub

import (
	"context"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"watchtower/internal/aoh/link"
	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/state"
	"watchtower/internal/policy/policytest"
)

// aohRig is a running relay hub (the primary) and an AOH host on the
// same fake relay, linked through the hub's control socket.
type aohRig struct {
	*rig
	aoh    link.Host
	aohDir string
	codes  chan string
	sases  chan string
}

func startAOHRig(t *testing.T) *aohRig {
	t.Helper()
	policytest.Set(t, nil)
	dir := shortDir(t)
	setMeta(t, dir, state.MetaEnabled, "1")
	ph := linkPhoneDirectly(t, dir)
	r := &aohRig{rig: newBubbleRig(t, dir), codes: make(chan string, 1), sases: make(chan string, 4)}
	pv := r.fake.AsPhone(ph.Device().RelayDeviceID)
	drainFake(t, pv.Events())
	r.start(r.options())
	r.waitState(StateRunning, "")
	id, err := identity.New()
	if err != nil {
		t.Fatal(err)
	}
	r.aoh = link.Host{Identity: id, RelayID: identity.RelayDeviceID(id.RelayAuth.Public().(ed25519.PublicKey))}
	r.aohDir = filepath.Join(t.TempDir(), ".hub")
	return r
}

func drainFake[T any](t *testing.T, ch <-chan T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		for {
			select {
			case <-ch:
			case <-ctx.Done():
				return
			}
		}
	}()
}

// runAOH runs the AOH side's link; its error arrives on the channel.
func (r *aohRig) runAOH(ctx context.Context, yes bool) <-chan error {
	v := r.fake.As(r.aoh.RelayID)
	drainFake(r.t, v.Events())
	l := &link.Link{HubDir: r.aohDir, Self: r.aoh, Relay: v, Poll: 20 * time.Millisecond,
		ShowCode: func(code string, _ time.Time) { r.codes <- code },
		Confirm: func(_ context.Context, sas string) (bool, error) {
			r.sases <- sas
			return yes, nil
		},
	}
	done := make(chan error, 1)
	go func() {
		_, err := l.Run(ctx)
		done <- err
	}()
	return done
}

func nextAnswer(t *testing.T, c *ControlClient) ControlAnswer {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(20 * time.Second))
	a, err := c.Next()
	if err != nil {
		t.Fatalf("control: %v", err)
	}
	return a
}

// TestAOHLinkAcceptOverControl: aoh_accept on the hub links it as the
// primary: the hub shows the SAS the AOH shows, takes the owner's
// aoh_confirm, and ends with aoh_done ok; both hosts then hold the link.
func TestAOHLinkAcceptOverControl(t *testing.T) {
	r := startAOHRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	aohDone := r.runAOH(ctx, true)
	code := <-r.codes
	c := r.dial()
	defer func() { _ = c.Close() }()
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
	if got := <-r.sases; got != a.Code {
		t.Fatalf("the hosts show different codes: %s vs %s", a.Code, got)
	}
	if err := c.Send(ControlRequest{Op: OpAOHConfirm, Confirm: true, Code: a.Code}); err != nil {
		t.Fatal(err)
	}
	for {
		a = nextAnswer(t, c)
		if a.Event == EventAOHDone {
			break
		}
		if a.Op != OpAOHConfirm || !a.OK {
			t.Fatalf("unexpected answer %+v", a)
		}
	}
	if !a.OK || a.Error != "" {
		t.Fatalf("done: %+v", a)
	}
	if err := <-aohDone; err != nil {
		t.Fatalf("AOH: %v", err)
	}
	pst, _, err := link.Open(r.dir)
	if err != nil || pst.Role != link.RolePrimary {
		t.Fatalf("primary: %+v, %v", pst, err)
	}
	ast, _, err := link.Open(r.aohDir)
	if err != nil || ast.WorkspaceLinkID != pst.WorkspaceLinkID {
		t.Fatalf("AOH: %+v, %v", ast, err)
	}
}

// TestAOHLinkControlCloseCancels: the terminal closing mid-link (at the SAS
// prompt) ends the hub's run, which writes no link; the AOH hears the end.
func TestAOHLinkControlCloseCancels(t *testing.T) {
	r := startAOHRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	aohDone := r.runAOH(ctx, true)
	code := <-r.codes
	c := r.dial()
	if err := c.Send(ControlRequest{Op: OpAOHAccept, Code: code}); err != nil {
		t.Fatal(err)
	}
	if a := nextAnswer(t, c); !a.OK {
		t.Fatalf("accept: %+v", a)
	}
	if a := nextAnswer(t, c); a.Event != EventAOHSAS {
		t.Fatalf("want the SAS, got %+v", a)
	}
	_ = c.Close()
	// The hub's run ends with the connection and writes its refusal: the
	// AOH's prompt ends with ErrRefused on its own (its context stays).
	select {
	case err := <-aohDone:
		if !errors.Is(err, link.ErrRefused) {
			t.Fatalf("the AOH: %v, want ErrRefused", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the AOH still waits for a primary whose terminal closed")
	}
	if _, err := os.Stat(filepath.Join(r.dir, link.StateFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("aoh.json after a cancelled link: %v", err)
	}
}

// TestAOHLinkControlBadCode: a garbled code ends at once with bad_code and
// the link's text, never the code.
func TestAOHLinkControlBadCode(t *testing.T) {
	r := startAOHRig(t)
	c := r.dial()
	defer func() { _ = c.Close() }()
	if err := c.Send(ControlRequest{Op: OpAOHAccept, Code: "not-a-code"}); err != nil {
		t.Fatal(err)
	}
	if a := nextAnswer(t, c); !a.OK {
		t.Fatalf("accept: %+v", a)
	}
	a := nextAnswer(t, c)
	if a.Event != EventAOHDone || a.Error != AOHErrBadCode || a.Reason == "" {
		t.Fatalf("want bad_code, got %+v", a)
	}
}
