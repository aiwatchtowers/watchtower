package hub

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	aohlink "watchtower/internal/aoh/link"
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

		done, err := rel.LeaveHub(r.dir)
		if done || err != nil {
			t.Fatalf("first LeaveHub: done %v, %v", done, err)
		}
		eventually(t, "the hub to stop and its phone to go", func() bool {
			d, err := rel.LeaveHub(r.dir)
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

// TestAOHUnlinkFinishesWithNoHubAttached: the AOH's removal reaches its end
// with no hub attached — a daemon restarted after the hub_off step wrote
// the switch "0" (hub.Resolve then starts no hub), or Mobile off when the
// removal was asked (switch "0", never written, or "1" with a hub that
// never started). LeaveHub turns the switch off on the sidecar itself and
// unlinks the linked phone and refuses the waiting one, so the Unlinker
// goes on through the sign-in revocation to the drop.
func TestAOHUnlinkFinishesWithNoHubAttached(t *testing.T) {
	for _, enabled := range []string{"0", "", "1", "no sidecar"} {
		t.Run("switch "+enabled, func(t *testing.T) {
			var dir string
			if enabled == "no sidecar" {
				dir = shortDir(t)
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			} else {
				dir = offPhoneDir(t, enabled)
			}
			st := aohlink.State{Version: 1, WorkspaceLinkID: "link-1", Role: aohlink.RoleAOH,
				Primary: aohlink.HostKeys{HubID: "hub-mac"}, AOH: aohlink.HostKeys{HubID: "hub-aoh"},
				PrimaryRelayAuthKey: make(ed25519.PublicKey, ed25519.PublicKeySize)}
			buf, err := json.Marshal(st)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, aohlink.StateFileName), buf, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := aohlink.RequestUnlink(t.Context(), dir, false, time.Now()); err != nil {
				t.Fatal(err)
			}

			rel := &AOHRelay{} // restarted: no hub attached
			revoked := 0
			u := &aohlink.Unlinker{HubDir: dir,
				HubOff: func() (bool, error) { return rel.LeaveHub(dir) },
				Revoke: func(context.Context) error { revoked++; return nil }}
			done, err := u.Tick(t.Context(), aohlink.UnlinkFacts{})
			if err != nil || !done {
				t.Fatalf("the removal did not finish: done %v, %v (progress %+v)", done, err, u.Progress())
			}
			if revoked != 1 {
				t.Fatalf("sign-ins revoked %d times, want 1", revoked)
			}
			if _, linked, err := aohlink.Load(dir); err != nil || linked {
				t.Fatalf("aoh.json left: linked %v, %v", linked, err)
			}
			if enabled == "no sidecar" {
				if _, err := os.Stat(filepath.Join(dir, state.FileName)); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("a sidecar was created: %v", err)
				}
				return
			}
			if v, _ := readMeta(t, dir, state.MetaEnabled); v != "0" {
				t.Fatalf("switch %q after the removal, want 0", v)
			}
			hs, err := state.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = hs.Close() }()
			if linked, waiting := offPhonesLeft(t, hs); linked != 0 || waiting != 0 {
				t.Fatalf("after the removal: %d linked, %d waiting", linked, waiting)
			}
		})
	}
}

// With no hub attached, LeaveHub writes the sidecar only under hub.lock,
// taken without waiting: while another writer holds it (a CLI `hub enable`
// writing directly) it is not done and leaves the sidecar untouched, and
// the next tick, the lock free, finishes.
func TestAOHLeaveStoppedHubWaitsForTheHubLock(t *testing.T) {
	dir := offPhoneDir(t, "1")
	held, err := state.AcquireLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	rel := &AOHRelay{}
	done, err := rel.LeaveHub(dir)
	if err != nil || done {
		t.Fatalf("lock held: done %v, %v; want not done", done, err)
	}
	if v, _ := readMeta(t, dir, state.MetaEnabled); v != "1" {
		t.Fatalf("switch %q while the lock was held, want 1 (untouched)", v)
	}
	hs, err := state.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	linked, waiting := offPhonesLeft(t, hs)
	_ = hs.Close()
	if linked == 0 && waiting == 0 {
		t.Fatal("phones unlinked while the lock was held")
	}

	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
	if done, err := rel.LeaveHub(dir); err != nil || !done {
		t.Fatalf("lock free: done %v, %v; want done", done, err)
	}
	if v, _ := readMeta(t, dir, state.MetaEnabled); v != "0" {
		t.Fatalf("switch %q after the removal, want 0", v)
	}
}
