package link

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
)

// finishAOH runs aoh link on a pending AOH: joined, OnLinked, done.
func finishAOH(t *testing.T, aoh testHost) State {
	t.Helper()
	l := &Link{HubDir: aoh.dir, Self: aoh.self, Relay: aoh.relay, Poll: testPoll,
		ShowCode: func(string, time.Time) { t.Error("a code was shown") }}
	st, err := l.Run(t.Context())
	if err != nil {
		t.Fatalf("AOH finish: %v", err)
	}
	return st
}

// assertStillLinkedTo: the primary's link to the AOH that finished is done,
// with no rotation and its zone kept.
func assertStillLinkedTo(t *testing.T, prim testHost, st1 State) {
	t.Helper()
	ps, _, err := Load(prim.dir)
	if err != nil {
		t.Fatal(err)
	}
	if ps.Linking != "" || ps.AOH.HubID != st1.AOH.HubID || ps.WorkspaceLinkID != st1.WorkspaceLinkID || len(ps.RetiredLinks) != 0 {
		t.Fatalf("primary state %+v", ps)
	}
	if n := epochs(t, prim); n != 1 {
		t.Fatalf("%d epochs: the finished AOH's key was rotated away", n)
	}
	if _, err := prim.relay.Changes(t.Context(), transport.PeerZone(st1.WorkspaceLinkID), 0); err != nil {
		t.Fatalf("the finished AOH's zone: %v", err)
	}
}

// TestAOHLinkStartOverRefusedWhenOldAOHFinished: an AOH that finished its
// side (aoh link --no-pair wrote joined) while the primary waited is not
// stranded by a code from another AOH: the primary finishes that link and
// refuses the new code.
func TestAOHLinkStartOverRefusedWhenOldAOHFinished(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh1, aoh2, prim := newHost(t, f), newHost(t, f), newHost(t, f)
	pendingAOH(t, aoh1, prim)
	st1 := finishAOH(t, aoh1)
	b2 := startAOH(t, aoh2, nil)
	a := accept(prim, b2.code)
	// Refused before the handshake: the owner is not asked to compare a
	// code that will not be used.
	a.Confirm = func(context.Context, string) (bool, error) { t.Error("the new code was compared"); return false, nil }
	if _, err := a.Run(t.Context()); !errors.Is(err, ErrLinkedElsewhere) {
		t.Fatalf("a code from another AOH after the first finished: %v", err)
	}
	assertStillLinkedTo(t, prim, st1)
}

// TestAOHLinkStartOverRefusedWhenOldAOHFinishesDuringHandshake: the same
// when the old AOH finishes while the owner compares the new code.
func TestAOHLinkStartOverRefusedWhenOldAOHFinishesDuringHandshake(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh1, aoh2, prim := newHost(t, f), newHost(t, f), newHost(t, f)
	pendingAOH(t, aoh1, prim)
	b2 := startAOH(t, aoh2, nil)
	a := accept(prim, b2.code)
	var st1 State
	a.Confirm = func(context.Context, string) (bool, error) { st1 = finishAOH(t, aoh1); return true, nil }
	if _, err := a.Run(t.Context()); !errors.Is(err, ErrLinkedElsewhere) {
		t.Fatalf("a code from another AOH while the first finished: %v", err)
	}
	assertStillLinkedTo(t, prim, st1)
	// AOH2 confirmed and waits for its invite: the primary's refusal ends
	// its run at once, not at the run timeout with its link lock held.
	select {
	case <-b2.done:
	case <-time.After(3 * time.Second):
		t.Fatal("AOH2 still waits for an invite after the refusal")
	}
	if !errors.Is(b2.err, ErrRefused) {
		t.Fatalf("AOH2: %v", b2.err)
	}
}

// TestAOHLinkJoinedLabelV3: the signed joined message changed shape (the
// epoch), so its label moved on.
func TestAOHLinkJoinedLabelV3(t *testing.T) {
	if m := joinedMessage("w", "a", []byte{1}, 1); !bytes.HasPrefix(m, []byte("wt/aoh/link/joined/v3|")) {
		t.Fatalf("joined message %q", m)
	}
}
