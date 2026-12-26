package link

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
)

// bgAOH is an AOH run in the background: its code once shown, and its end.
type bgAOH struct {
	code   string
	cancel context.CancelFunc
	done   chan struct{}
	st     State
	err    error
}

func startAOH(t *testing.T, aoh testHost, l *Link) *bgAOH {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	b := &bgAOH{cancel: cancel, done: make(chan struct{})}
	codes := make(chan string, 1)
	if l == nil {
		l = &Link{Confirm: func(context.Context, string) (bool, error) { return true, nil }}
	}
	l.HubDir, l.Self, l.Relay, l.Poll = aoh.dir, aoh.self, aoh.relay, testPoll
	l.ShowCode = func(c string, _ time.Time) { codes <- c }
	go func() {
		defer close(b.done)
		b.st, b.err = l.Run(ctx)
		close(codes)
	}()
	b.code = <-codes
	t.Cleanup(func() { cancel(); <-b.done })
	return b
}

func (b *bgAOH) wait(t *testing.T) {
	t.Helper()
	select {
	case <-b.done:
	case <-time.After(15 * time.Second):
		t.Fatal("the AOH run did not end")
	}
}

func (b *bgAOH) kill() { b.cancel(); <-b.done }

func accept(prim testHost, code string) *Accept {
	return &Accept{HubDir: prim.dir, Self: prim.self, Relay: prim.relay, Code: code, Poll: testPoll, AckWait: 5 * time.Second,
		Confirm: func(context.Context, string) (bool, error) { return true, nil }}
}

func crashAt(step string, before func()) (func(string) error, error) {
	crash := errors.New("primary crashed at " + step)
	return func(s string) error {
		if s != step {
			return nil
		}
		if before != nil {
			before()
		}
		return crash
	}, crash
}

// checkLinked is assertLinked for runs made outside linkOnce.
func checkLinked(t *testing.T, aoh, prim testHost, b *bgAOH, res Result, err error) peer.WorkspaceKey {
	t.Helper()
	b.wait(t)
	return assertLinked(t, aoh, prim, run{aohSAS: "0000", primSAS: "0000", aohState: b.st, prState: res.State, aohErr: b.err, prErr: err})
}

// TestAOHLinkPrimaryCrashResumes: the primary dies at each step after the
// confirmations, the AOH run going on; aoh accept with no code finishes the
// same link from aoh.json, and the AOH links.
func TestAOHLinkPrimaryCrashResumes(t *testing.T) {
	for _, step := range []string{stepZone, stepKeyboxes, stepDelivered} {
		t.Run(step, func(t *testing.T) {
			f := memfake.New(transport.KindRelay, nil)
			aoh, prim := newHost(t, f), newHost(t, f)
			b := startAOH(t, aoh, nil)
			a := accept(prim, b.code)
			var crash error
			a.hook, crash = crashAt(step, nil)
			if _, err := a.Run(t.Context()); !errors.Is(err, crash) {
				t.Fatalf("first run: %v", err)
			}
			ps, _, _ := Load(prim.dir)
			if ps.Linking == "" {
				t.Fatal("a crashed primary recorded a finished link")
			}
			res, err := accept(prim, "").Run(t.Context())
			if err != nil {
				t.Fatalf("resume: %v", err)
			}
			if res.WorkspaceLinkID != ps.WorkspaceLinkID {
				t.Fatal("the resume made another workspace link")
			}
			checkLinked(t, aoh, prim, b, res, err)
			// Resuming a finished link has nothing to do.
			if _, err := accept(prim, "").Run(t.Context()); !errors.Is(err, ErrNoLinkToResume) {
				t.Fatalf("resume after the link: %v", err)
			}
		})
	}
}

// TestAOHLinkPrimaryWaitsForTheAOHsAck: the primary does not call the link
// done before the AOH said it holds the key. The AOH dies after writing
// aoh.json and before its joined record; the primary says it waits, and
// finishes once a re-run of aoh link on the AOH writes the record.
func TestAOHLinkPrimaryWaitsForTheAOHsAck(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh, prim := newHost(t, f), newHost(t, f)
	crash := errors.New("AOH crashed")
	b := startAOH(t, aoh, &Link{Confirm: func(context.Context, string) (bool, error) { return true, nil },
		hook: func(s string) error {
			if s == stepSaved {
				return crash
			}
			return nil
		}})
	a := accept(prim, b.code)
	a.AckWait = 300 * time.Millisecond
	if _, err := a.Run(t.Context()); !errors.Is(err, ErrWaitingForAOH) {
		t.Fatalf("primary without the AOH's ack: %v", err)
	}
	b.wait(t)
	if !errors.Is(b.err, crash) {
		t.Fatalf("aoh: %v", b.err)
	}
	if ps, _, _ := Load(prim.dir); ps.Linking != stepAck {
		t.Fatalf("primary step %q", ps.Linking)
	}
	if _, _, err := Open(prim.dir); !errors.Is(err, ErrNotLinked) {
		t.Fatalf("an unacknowledged link opens: %v", err)
	}
	// aoh link again on the AOH: its pending step (joined) runs, no code.
	l := &Link{HubDir: aoh.dir, Self: aoh.self, Relay: aoh.relay, Poll: testPoll, ShowCode: func(string, time.Time) { t.Error("a code was shown") }}
	if _, err := l.Run(t.Context()); err != nil {
		t.Fatalf("aoh link on an AOH with joined pending: %v", err)
	}
	res, err := accept(prim, "").Run(t.Context())
	if err != nil || res.Linking != "" {
		t.Fatalf("resume after the ack: %+v %v", res.State, err)
	}
}

// TestAOHLinkDeadAOHStartsOver: an AOH that dies for good after the
// confirmations does not lock the primary out of linking another: the old
// zone is deleted, the key rotated when a keybox was out, and the new AOH
// links in a new zone.
func TestAOHLinkDeadAOHStartsOver(t *testing.T) {
	for _, tc := range []struct {
		step   string
		epochs int
	}{{stepZone, 1}, {stepDelivered, 2}} {
		t.Run(tc.step, func(t *testing.T) {
			f := memfake.New(transport.KindRelay, nil)
			aoh1, aoh2, prim := newHost(t, f), newHost(t, f), newHost(t, f)
			// AOH1 stops before joined: a joined of a finished AOH would
			// refuse the start-over.
			b1 := startAOH(t, aoh1, &Link{Confirm: okConfirm, hook: stopAt(stepSaved, errors.New("AOH1 died"))})
			a := accept(prim, b1.code)
			var crash error
			a.hook, crash = crashAt(tc.step, b1.kill)
			if _, err := a.Run(t.Context()); !errors.Is(err, crash) {
				t.Fatalf("first run: %v", err)
			}
			old, _, _ := Load(prim.dir)

			b2 := startAOH(t, aoh2, nil)
			res, err := accept(prim, b2.code).Run(t.Context())
			key := checkLinked(t, aoh2, prim, b2, res, err)
			if res.WorkspaceLinkID == old.WorkspaceLinkID {
				t.Fatal("the new AOH got the dead one's zone")
			}
			if _, err := prim.relay.Changes(t.Context(), transport.PeerZone(old.WorkspaceLinkID), 0); !errors.Is(err, transport.ErrZoneForbidden) {
				t.Fatalf("the dead AOH's zone is still there: %v", err)
			}
			ks, _ := peer.OpenKeyStore(prim.dir)
			if n := len(ks.Epochs()); n != tc.epochs || key.Epoch != uint32(tc.epochs) {
				t.Fatalf("%d epochs, current %d; want %d", n, key.Epoch, tc.epochs)
			}
		})
	}
}

// TestAOHLinkPhoneUnlinkedDuringSetup: a phone listed at the start but
// unlinked before its keybox is written gets neither the reader role nor a
// keybox; one unlinked right after it became a reader loses the role again.
func TestAOHLinkPhoneUnlinkedDuringSetup(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh, prim := newHost(t, f), newHost(t, f)
	kept, late, early := newPhone(t, f, "phone-relay-1"), newPhone(t, f, "phone-relay-2"), newPhone(t, f, "phone-relay-3")
	var lateChecks atomic.Int32
	b := startAOH(t, aoh, nil)
	a := accept(prim, b.code)
	a.Phones = func() ([]Phone, error) { return []Phone{kept.phone, late.phone, early.phone}, nil }
	a.PhoneLinked = func(id string) (bool, error) {
		switch id {
		case early.phone.DeviceID:
			return false, nil
		case late.phone.DeviceID:
			return lateChecks.Add(1) == 1, nil
		}
		return true, nil
	}
	res, err := a.Run(t.Context())
	key := checkLinked(t, aoh, prim, b, res, err)
	zone := transport.PeerZone(res.WorkspaceLinkID)
	if _, err := kept.view.Changes(t.Context(), zone, 0); err != nil {
		t.Fatalf("the linked phone: %v", err)
	}
	for _, p := range []testPhone{late, early} {
		if _, err := p.view.Changes(t.Context(), zone, 0); !errors.Is(err, transport.ErrZoneForbidden) {
			t.Fatalf("an unlinked phone reads the zone: %v", err)
		}
	}
	bt, _ := prim.relay.Changes(t.Context(), zone, 0)
	for _, st := range bt.Changed {
		for _, p := range []testPhone{late, early} {
			if st.Name == peer.KeyboxName(p.phone.DeviceID, key.Epoch) {
				t.Fatal("an unlinked phone got a keybox")
			}
		}
	}
	want := []PhoneSkip{{DeviceID: late.phone.DeviceID, Reason: SkipUnlinked}, {DeviceID: early.phone.DeviceID, Reason: SkipUnlinked}}
	if !sameSkips(res.NoKey, want) {
		t.Fatalf("no key: %+v", res.NoKey)
	}
}

func sameSkips(got, want []PhoneSkip) bool {
	key := func(p PhoneSkip) string { return p.DeviceID + "|" + p.Reason }
	g, w := make([]string, 0, len(got)), make([]string, 0, len(want))
	for _, p := range got {
		g = append(g, key(p))
	}
	for _, p := range want {
		w = append(w, key(p))
	}
	slices.Sort(g)
	slices.Sort(w)
	return slices.Equal(g, w)
}

// TestAOHLinkNoKeyPhonesNamed: the result names every linked phone left
// without a keybox, and why.
func TestAOHLinkNoKeyPhonesNamed(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh, prim := newHost(t, f), newHost(t, f)
	p1 := newPhone(t, f, "phone-relay-1")
	ck := newPhone(t, f, "phone-relay-ck").phone
	ck.RelayID = "" // linked over CloudKit only
	ck.Name = "Phone B"
	unknown := newPhone(t, f, "phone-relay-x").phone
	unknown.RelayID = "phone-not-on-relay"
	o := yes()
	o.phones = []Phone{p1.phone, ck, unknown}
	r := linkOnce(t, aoh, prim, o)
	assertLinked(t, aoh, prim, r)
	want := []PhoneSkip{{DeviceID: ck.DeviceID, Reason: SkipNeedsRelay}, {DeviceID: unknown.DeviceID, Reason: SkipNotOnRelay}}
	if !sameSkips(r.noKey, want) {
		t.Fatalf("no key: %+v", r.noKey)
	}
	for _, p := range r.noKey {
		if p.DeviceID == ck.DeviceID && p.Name != "Phone B" {
			t.Fatalf("the phone's name is not passed on: %+v", p)
		}
	}
}

// TestAOHLinkDeclineEndsTheOtherPrompt: a no on one host ends the other
// host's open prompt (its ctx is cancelled) and its run, lock released,
// without waiting for its owner.
func TestAOHLinkDeclineEndsTheOtherPrompt(t *testing.T) {
	for _, aohSaysNo := range []bool{true, false} {
		name := "primary prompt ends"
		if !aohSaysNo {
			name = "AOH prompt ends"
		}
		t.Run(name, func(t *testing.T) {
			f := memfake.New(transport.KindRelay, nil)
			aoh, prim := newHost(t, f), newHost(t, f)
			var mu sync.Mutex
			var endedByCancel bool
			opened := make(chan struct{})
			waiting := func(ctx context.Context, _ string) (bool, error) {
				close(opened)
				select {
				case <-ctx.Done():
					mu.Lock()
					endedByCancel = true
					mu.Unlock()
					return false, ctx.Err()
				case <-time.After(3 * time.Second):
					return false, nil
				}
			}
			// The no comes once the other prompt is open, as an owner's would.
			no := func(context.Context, string) (bool, error) {
				select {
				case <-opened:
				case <-time.After(2 * time.Second):
				}
				return false, nil
			}
			o := runOpts{aohConfirm: waiting, primConfirm: no}
			waiter := aoh
			if aohSaysNo {
				o = runOpts{aohConfirm: no, primConfirm: waiting}
				waiter = prim
			}
			start := time.Now()
			r := linkOnce(t, aoh, prim, o)
			if !errors.Is(r.aohErr, ErrRefused) || !errors.Is(r.prErr, ErrRefused) {
				t.Fatalf("aoh %v, primary %v", r.aohErr, r.prErr)
			}
			mu.Lock()
			defer mu.Unlock()
			if !endedByCancel || time.Since(start) > 2*time.Second {
				t.Fatalf("the open prompt waited for its owner (%v)", time.Since(start))
			}
			unlock, err := lock(t.Context(), waiter.dir)
			if err != nil {
				t.Fatalf("the waiting host's lock: %v", err)
			}
			unlock()
			assertNotLinked(t, aoh, prim)
		})
	}
}

// TestAOHLinkRendezvousRemoved: the rendezvous zone is gone after a link
// and after a refusal; a code whose AOH run ended is unusable at once,
// with its invite still unexpired and unspent.
func TestAOHLinkRendezvousRemoved(t *testing.T) {
	gone := func(t *testing.T, aoh testHost, code string) {
		t.Helper()
		c, err := parseCode(code)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := aoh.relay.Changes(t.Context(), transport.PeerZone(c.rendezvous), 0); !errors.Is(err, transport.ErrZoneForbidden) {
			t.Fatalf("the rendezvous is still there: %v", err)
		}
	}
	for _, primYes := range []bool{true, false} {
		f := memfake.New(transport.KindRelay, nil)
		aoh, prim := newHost(t, f), newHost(t, f)
		var code string
		o := yes()
		o.primYes = primYes
		o.code = func(c string) string { code = c; return c }
		linkOnce(t, aoh, prim, o)
		gone(t, aoh, code)
	}

	f := memfake.New(transport.KindRelay, nil)
	f.SetRelayNow(time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)) // never advanced
	aoh, prim := newHost(t, f), newHost(t, f)
	b := startAOH(t, aoh, nil)
	b.kill()
	gone(t, aoh, b.code)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if _, err := accept(prim, b.code).Run(ctx); !errors.Is(err, ErrCodeUnusable) {
		t.Fatalf("the code of an ended AOH run: %v", err)
	}
}

// TestAOHLinkLockErrors: only a lock another run holds is ErrBusy; a lock
// that cannot be taken at all says why.
func TestAOHLinkLockErrors(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".hub")
	if err := os.MkdirAll(filepath.Join(dir, lockFileName), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := lock(t.Context(), dir)
	if err == nil || errors.Is(err, ErrBusy) {
		t.Fatalf("a lock path that is a directory: %v", err)
	}
}

// TestAOHLinkCodeUnusableNamesTheCommand: the message tells the owner what
// to run on the always-on host for a new code.
func TestAOHLinkCodeUnusableNamesTheCommand(t *testing.T) {
	if !strings.Contains(ErrCodeUnusable.Error(), "aoh link --no-pair") {
		t.Fatalf("ErrCodeUnusable = %q, want it to name aoh link --no-pair", ErrCodeUnusable)
	}
}
