package hub

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"path/filepath"
	"testing"

	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
)

// TestAOHUnlinkWithHubStopped (hub side): the removal's signature, relay
// connection and the AOH's hub off all work with the hub running and with
// it off. The stopped connection is the stored identity's own, kept while
// the hub is off and dropped once it runs; LeaveHub turns the switch off,
// then says done once the hub stopped and its phone was unlinked.
func TestAOHUnlinkWithHubStopped(t *testing.T) {
	bubble(t, func(t *testing.T) {
		rel := &AOHRelay{}
		if _, err := rel.Stopped(t.Context()); err == nil {
			t.Fatal("a stopped connection before Run")
		}
		var dialKey ed25519.PrivateKey // the key the last dial got
		r := startRelayOnly(t, true, nil, false, func(o *Options) {
			o.AOHRelay = rel
			inner := o.newTransport
			o.newTransport = func(ctx context.Context, id identity.Identity, st *state.Store, zones []string) (transport.Transport, error) {
				dialKey = id.RelayAuth
				return inner(ctx, id, st, zones)
			}
		})
		r.pairAndRun()
		id, err := identity.FileStore{Path: filepath.Join(r.dir, identity.FileName)}.Load()
		if err != nil {
			t.Fatal(err)
		}
		pub := id.RelayAuth.Public().(ed25519.PublicKey)
		id.Zero()
		msg := []byte("removed")
		sig, err := rel.SignRelayAuth(msg)
		if err != nil || !ed25519.Verify(pub, msg, sig) {
			t.Fatalf("running hub's signature: %v", err)
		}

		done, err := rel.LeaveHub()
		if done || err != nil {
			t.Fatalf("first LeaveHub: done %v, %v", done, err)
		}
		eventually(t, "the hub to stop and its phone to go", func() bool {
			d, err := rel.LeaveHub()
			return d && err == nil
		})
		if tr, _ := rel.Get(); tr != nil {
			t.Fatal("the hub still runs")
		}
		sig, err = rel.SignRelayAuth(msg)
		if err != nil || !ed25519.Verify(pub, msg, sig) {
			t.Fatalf("stopped hub's signature: %v", err)
		}
		dials := r.dials.Load()
		st, err := rel.Stopped(t.Context())
		if err != nil || st != transport.Transport(r.ct) {
			t.Fatalf("stopped connection: %v, %v", st, err)
		}
		if again, _ := rel.Stopped(t.Context()); again != st || r.dials.Load() != dials+1 {
			t.Fatal("the stopped connection was not kept")
		}
		// The kept connection signs its requests with the key it was given:
		// Stopped wipes its own copy, never the connection's.
		if len(dialKey) == 0 || !bytes.Equal(dialKey.Public().(ed25519.PublicKey), pub) {
			t.Fatal("the stopped connection's relay key was wiped")
		}
		if err := r.stop(); err != nil {
			t.Fatal(err)
		}
		rel.mu.Lock()
		left := rel.stopped
		rel.mu.Unlock()
		if left != nil {
			t.Fatal("Run returned and the stopped connection stayed")
		}
	})
}
