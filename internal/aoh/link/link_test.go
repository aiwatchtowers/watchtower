package link

import (
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
)

const testPoll = 2 * time.Millisecond

// testHost is one hub of a test: its identity, its relay view and its hub dir.
type testHost struct {
	self  Host
	relay Relay
	view  *memfake.Fake
	dir   string
}

func newHost(t *testing.T, f *memfake.Fake) testHost {
	t.Helper()
	id, err := identity.New()
	if err != nil {
		t.Fatal(err)
	}
	relayID := identity.RelayDeviceID(id.RelayAuth.Public().(ed25519.PublicKey))
	v := f.As(relayID)
	drain(t, v)
	return testHost{self: Host{Identity: id, RelayID: relayID}, relay: v, view: v, dir: filepath.Join(t.TempDir(), ".hub")}
}

// drain reads a view's events until the test ends (memfake's rule).
func drain(t *testing.T, v *memfake.Fake) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		for {
			select {
			case <-v.Events():
			case <-ctx.Done():
				return
			}
		}
	}()
}

// testPhone is a phone linked to the primary: its device id, agreement key
// and relay view.
type testPhone struct {
	phone Phone
	kx    *ecdh.PrivateKey
	view  *memfake.Fake
}

func newPhone(t *testing.T, f *memfake.Fake, relayID string) testPhone {
	t.Helper()
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	kx, _ := ecdh.X25519().GenerateKey(rand.Reader)
	v := f.AsPhone(relayID)
	drain(t, v)
	return testPhone{phone: Phone{DeviceID: secure.DeviceID(pub).String(), RelayID: relayID, AgreementKey: kx.PublicKey().Bytes()}, kx: kx, view: v}
}

// run is one link attempt: the AOH's Link and the primary's Accept, each
// confirming with yes unless told otherwise; codeFn may change the code the
// primary is given.
type run struct {
	aohSAS, primSAS   string
	aohState, prState State
	aohErr, prErr     error
	noKey             []PhoneSkip
}

type runOpts struct {
	aohYes, primYes bool
	code            func(string) string
	phones          []Phone
	hook            func(step string) error
	aohCtx          context.Context
	afterCode       func()
	onLinked        func(context.Context, State) error
	// aohConfirm and primConfirm, when set, stand in for aohYes/primYes.
	aohConfirm, primConfirm func(context.Context, string) (bool, error)
	// afterAccept runs once the primary's run returned.
	afterAccept func()
}

func linkOnce(t *testing.T, aoh, prim testHost, o runOpts) run {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	aohCtx := ctx
	if o.aohCtx != nil {
		aohCtx = o.aohCtx
	}
	codes := make(chan string, 1)
	var r run
	var mu sync.Mutex
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		l := &Link{HubDir: aoh.dir, Self: aoh.self, Relay: aoh.relay, Poll: testPoll,
			ShowCode: func(code string, _ time.Time) { codes <- code },
			Confirm: func(ctx context.Context, sas string) (bool, error) {
				mu.Lock()
				r.aohSAS = sas
				mu.Unlock()
				if o.aohConfirm != nil {
					return o.aohConfirm(ctx, sas)
				}
				return o.aohYes, nil
			},
			OnLinked: o.onLinked,
		}
		st, err := l.Run(aohCtx)
		mu.Lock()
		r.aohState, r.aohErr = st, err
		mu.Unlock()
		if err != nil {
			close(codes)
		}
	}()
	code, ok := <-codes
	if ok {
		if o.afterCode != nil {
			o.afterCode()
		}
		if o.code != nil {
			code = o.code(code)
		}
		a := &Accept{HubDir: prim.dir, Self: prim.self, Relay: prim.relay, Code: code, Poll: testPoll, AckWait: 2 * time.Second,
			Phones: func() ([]Phone, error) { return o.phones, nil },
			Confirm: func(ctx context.Context, sas string) (bool, error) {
				mu.Lock()
				r.primSAS = sas
				mu.Unlock()
				if o.primConfirm != nil {
					return o.primConfirm(ctx, sas)
				}
				return o.primYes, nil
			},
			hook: o.hook,
		}
		res, err := a.Run(ctx)
		mu.Lock()
		r.prState, r.prErr, r.noKey = res.State, err, res.NoKey
		mu.Unlock()
		if o.afterAccept != nil {
			o.afterAccept()
		}
		if err != nil {
			// The AOH may wait for an invite that never comes; give it a
			// moment to read a refusal first.
			time.AfterFunc(500*time.Millisecond, cancel)
		}
	}
	wg.Wait()
	return r
}

func yes() runOpts { return runOpts{aohYes: true, primYes: true} }

// assertLinked checks both sides hold aoh.json and the same workspace key,
// and that the AOH is a host member of the workspace's peer zone.
func assertLinked(t *testing.T, aoh, prim testHost, r run) peer.WorkspaceKey {
	t.Helper()
	if r.aohErr != nil || r.prErr != nil {
		t.Fatalf("link failed: aoh %v, primary %v", r.aohErr, r.prErr)
	}
	if r.aohSAS == "" || r.aohSAS != r.primSAS || len(r.aohSAS) != 4 {
		t.Fatalf("SAS %q vs %q", r.aohSAS, r.primSAS)
	}
	for _, h := range []testHost{aoh, prim} {
		fi, err := os.Stat(filepath.Join(h.dir, StateFileName))
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("aoh.json: %v %v", fi, err)
		}
	}
	as, ok, err := Load(aoh.dir)
	if err != nil || !ok || as.Role != RoleAOH {
		t.Fatalf("aoh state %+v %v %v", as, ok, err)
	}
	ps, ok, err := Load(prim.dir)
	if err != nil || !ok || ps.Role != RolePrimary || ps.Linking != "" {
		t.Fatalf("primary state %+v %v %v", ps, ok, err)
	}
	if as.WorkspaceLinkID == "" || as.WorkspaceLinkID != ps.WorkspaceLinkID {
		t.Fatalf("link ids %q %q", as.WorkspaceLinkID, ps.WorkspaceLinkID)
	}
	wantRA := prim.self.Identity.RelayAuth.Public().(ed25519.PublicKey)
	if !as.PrimaryRelayAuthKey.Equal(wantRA) || !ps.PrimaryRelayAuthKey.Equal(wantRA) {
		t.Fatal("the primary's RelayAuth key is not pinned")
	}
	if as.AOH.RelayID != aoh.self.RelayID || as.Primary.RelayID != prim.self.RelayID || ps.AOH.HubID != as.AOH.HubID {
		t.Fatalf("host ids: %+v / %+v", as, ps)
	}
	pk, err := peer.OpenKeyStore(prim.dir)
	if err != nil {
		t.Fatal(err)
	}
	ak, err := peer.OpenKeyStore(aoh.dir)
	if err != nil {
		t.Fatal(err)
	}
	want, ok1 := pk.Current()
	got, ok2 := ak.Current()
	if !ok1 || !ok2 || got.ID != want.ID || got.Epoch != want.Epoch || got.Secret != want.Secret {
		t.Fatal("the AOH does not hold the primary's workspace key")
	}
	// The AOH is a host member: it writes into the zone.
	zone := transport.PeerZone(as.WorkspaceLinkID)
	rec, err := peer.SealRecord(got, zone, "probe", []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := aoh.relay.Save(t.Context(), []transport.SaveItem{{Record: rec}}); err != nil {
		t.Fatalf("the AOH cannot write the peer zone: %v", err)
	}
	return want
}

func TestAOHLinkHandshake(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh, prim := newHost(t, f), newHost(t, f)
	var seeded State
	o := yes()
	o.onLinked = func(_ context.Context, st State) error { seeded = st; return nil }
	r := linkOnce(t, aoh, prim, o)
	assertLinked(t, aoh, prim, r)
	if seeded.WorkspaceLinkID != r.aohState.WorkspaceLinkID {
		t.Fatal("the seed hook did not run with the link")
	}
	// The rendezvous zone is gone: the only peer zone left is the link's.
	if _, err := prim.relay.Changes(t.Context(), transport.PeerZone(r.prState.WorkspaceLinkID), 0); err != nil {
		t.Fatalf("primary reads its zone: %v", err)
	}
}

func TestAOHLinkSendsKeyboxToLinkedPhones(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh, prim := newHost(t, f), newHost(t, f)
	p1, p2 := newPhone(t, f, "phone-relay-1"), newPhone(t, f, "phone-relay-2")
	unknown := Phone{DeviceID: p1.phone.DeviceID, RelayID: "phone-not-on-relay", AgreementKey: p1.phone.AgreementKey}
	o := yes()
	o.phones = []Phone{p1.phone, p2.phone, unknown}
	r := linkOnce(t, aoh, prim, o)
	key := assertLinked(t, aoh, prim, r)
	zone := transport.PeerZone(r.prState.WorkspaceLinkID)
	primHub := secure.DeviceID(prim.self.Identity.Signing.Public().(ed25519.PublicKey))
	for _, p := range []testPhone{p1, p2} {
		b, err := p.view.Changes(t.Context(), zone, 0)
		if err != nil {
			t.Fatalf("phone reads the peer zone: %v", err)
		}
		name := peer.KeyboxName(p.phone.DeviceID, key.Epoch)
		var found bool
		for _, s := range b.Changed {
			if s.Name != name {
				continue
			}
			member, _ := secure.ParseID(p.phone.DeviceID)
			_, plain, err := secure.OpenPeerKeybox(name, s.Envelope, p.kx, primHub, member, prim.self.Identity.Signing.Public().(ed25519.PublicKey))
			if err != nil {
				t.Fatal(err)
			}
			k, err := peer.DecodeKeyPayload(plain)
			if err != nil || k.Secret != key.Secret || k.Epoch != key.Epoch {
				t.Fatalf("phone keybox key: %v", err)
			}
			found = true
		}
		if !found {
			t.Fatalf("no keybox %s for a linked phone", name)
		}
	}
}

func TestAOHLinkWrongCodeRefused(t *testing.T) {
	t.Run("declined SAS", func(t *testing.T) {
		f := memfake.New(transport.KindRelay, nil)
		aoh, prim := newHost(t, f), newHost(t, f)
		o := yes()
		o.primYes = false
		r := linkOnce(t, aoh, prim, o)
		if !errors.Is(r.prErr, ErrRefused) || !errors.Is(r.aohErr, ErrRefused) {
			t.Fatalf("errors: aoh %v, primary %v", r.aohErr, r.prErr)
		}
		assertNotLinked(t, aoh, prim)
	})
	t.Run("code of another AOH", func(t *testing.T) {
		// The code carries the AOH's hub id; an AOH answering with other
		// keys (a man in the middle) is refused before any SAS.
		f := memfake.New(transport.KindRelay, nil)
		aoh, prim := newHost(t, f), newHost(t, f)
		o := yes()
		o.code = func(c string) string {
			lc, err := parseCode(c)
			if err != nil {
				t.Fatal(err)
			}
			lc.aohHub[0] ^= 1
			return lc.encode()
		}
		r := linkOnce(t, aoh, prim, o)
		if !errors.Is(r.prErr, ErrRefused) || r.primSAS != "" {
			t.Fatalf("primary %v, sas %q", r.prErr, r.primSAS)
		}
		assertNotLinked(t, aoh, prim)
	})
	t.Run("tampered nonce", func(t *testing.T) {
		f := memfake.New(transport.KindRelay, nil)
		aoh, prim := newHost(t, f), newHost(t, f)
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		o := yes()
		o.aohCtx = ctx
		o.code = func(c string) string {
			lc, err := parseCode(c)
			if err != nil {
				t.Fatal(err)
			}
			lc.nonce[0] ^= 1
			return lc.encode()
		}
		r := linkOnce(t, aoh, prim, o)
		if r.prErr == nil || r.aohErr == nil {
			t.Fatalf("errors: aoh %v, primary %v", r.aohErr, r.prErr)
		}
		assertNotLinked(t, aoh, prim)
	})
	t.Run("garbage", func(t *testing.T) {
		a := &Accept{Code: "not a code"}
		if _, err := a.Run(t.Context()); !errors.Is(err, ErrBadCode) {
			t.Fatalf("garbage code: %v", err)
		}
	})
}

func assertNotLinked(t *testing.T, hosts ...testHost) {
	t.Helper()
	for _, h := range hosts {
		if _, err := os.Stat(filepath.Join(h.dir, StateFileName)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("aoh.json exists after a refused link: %v", err)
		}
		if _, ok, err := Load(h.dir); ok || err != nil {
			t.Fatalf("Load: %v %v", ok, err)
		}
	}
}

func TestAOHLinkCrashBeforeConfirmLeavesNoLink(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	start := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	f.SetRelayNow(start)
	aoh, prim := newHost(t, f), newHost(t, f)

	// The AOH host closes at its SAS prompt, while the primary waits on
	// its confirmation: the AOH's confirm is never written.
	aohCtx, aohCancel := context.WithCancel(t.Context())
	o := yes()
	o.aohCtx = aohCtx
	var stale string
	o.code = func(c string) string { stale = c; return c }
	r := linkWithAOHConfirm(t, aoh, prim, o, func(context.Context, string) (bool, error) {
		aohCancel()
		return false, context.Canceled
	})
	if r.aohErr == nil || r.prErr == nil {
		t.Fatalf("errors: aoh %v, primary %v", r.aohErr, r.prErr)
	}
	assertNotLinked(t, aoh, prim)
	if ks, err := peer.OpenKeyStore(aoh.dir); err != nil {
		t.Fatal(err)
	} else if _, ok := ks.Current(); ok {
		t.Fatal("the AOH holds a workspace key without a link")
	}

	// The stale code is dead: its rendezvous zone was removed and its
	// invite is spent or expired.
	f.SetRelayNow(start.Add(16 * time.Minute))
	a := &Accept{HubDir: prim.dir, Self: prim.self, Relay: prim.relay, Code: stale, Poll: testPoll,
		Confirm: func(context.Context, string) (bool, error) { return true, nil }}
	if _, err := a.Run(t.Context()); !errors.Is(err, ErrCodeUnusable) {
		t.Fatalf("stale code: %v", err)
	}

	// A re-run starts over with a fresh code and links.
	r = linkOnce(t, aoh, prim, yes())
	assertLinked(t, aoh, prim, r)
}

// linkWithAOHConfirm is linkOnce with the AOH's confirm callback replaced.
func linkWithAOHConfirm(t *testing.T, aoh, prim testHost, o runOpts, confirm func(context.Context, string) (bool, error)) run {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	codes := make(chan string, 1)
	var r run
	done := make(chan struct{})
	go func() {
		defer close(done)
		l := &Link{HubDir: aoh.dir, Self: aoh.self, Relay: aoh.relay, Poll: testPoll,
			ShowCode: func(code string, _ time.Time) { codes <- code }, Confirm: confirm}
		r.aohState, r.aohErr = l.Run(o.aohCtx)
	}()
	code := <-codes
	if o.code != nil {
		code = o.code(code)
	}
	pctx, pcancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer pcancel()
	a := &Accept{HubDir: prim.dir, Self: prim.self, Relay: prim.relay, Code: code, Poll: testPoll,
		Confirm: func(context.Context, string) (bool, error) { return o.primYes, nil }}
	res, err := a.Run(pctx)
	r.prState, r.prErr = res.State, err
	<-done
	return r
}

func TestAOHLinkPrimaryCrashBeforeKeyboxesReRuns(t *testing.T) {
	for _, step := range []string{stepZone, stepKeyboxes} {
		t.Run(step, func(t *testing.T) {
			f := memfake.New(transport.KindRelay, nil)
			aoh, prim := newHost(t, f), newHost(t, f)
			phone := newPhone(t, f, "phone-relay-1")
			crash := errors.New("primary crashed")
			o := yes()
			o.phones = []Phone{phone.phone}
			o.hook = func(s string) error {
				if s == step {
					return crash
				}
				return nil
			}
			r := linkOnce(t, aoh, prim, o)
			if !errors.Is(r.prErr, crash) || r.aohErr == nil {
				t.Fatalf("errors: aoh %v, primary %v", r.aohErr, r.prErr)
			}
			// The AOH holds no link; the primary's link is marked unfinished.
			assertNotLinked(t, aoh)
			ps, ok, err := Load(prim.dir)
			if err != nil || !ok || ps.Linking == "" {
				t.Fatalf("primary state after the crash: %+v %v %v", ps, ok, err)
			}
			firstID := ps.WorkspaceLinkID

			o.hook = nil
			r = linkOnce(t, aoh, prim, o)
			key := assertLinked(t, aoh, prim, r)
			if r.prState.WorkspaceLinkID != firstID {
				t.Fatal("the re-run made a second workspace link")
			}
			ks, _ := peer.OpenKeyStore(prim.dir)
			if n := len(ks.Epochs()); n != 1 || key.Epoch != 1 {
				t.Fatalf("the re-run rotated the key: %d epochs, current %d", n, key.Epoch)
			}
			// Linking again with everything in place is a no-op re-send.
			r = linkOnce(t, aoh, prim, o)
			if !errors.Is(r.aohErr, ErrAlreadyLinked) {
				t.Fatalf("a linked AOH ran the link again: %v", r.aohErr)
			}
		})
	}
}

func TestAOHLinkRestartLoadsLink(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh, prim := newHost(t, f), newHost(t, f)
	r := linkOnce(t, aoh, prim, yes())
	key := assertLinked(t, aoh, prim, r)
	for _, h := range []testHost{aoh, prim} {
		st, ks, err := Open(h.dir)
		if err != nil {
			t.Fatal(err)
		}
		if st.WorkspaceLinkID != r.aohState.WorkspaceLinkID {
			t.Fatal("restart read another link")
		}
		got, ok := ks.Key(key.Epoch)
		if !ok || got.Secret != key.Secret {
			t.Fatal("restart did not load the key ring")
		}
	}
	if _, _, err := Open(t.TempDir()); !errors.Is(err, ErrNotLinked) {
		t.Fatalf("an unlinked hub dir: %v", err)
	}
	// A primary whose link did not finish is not linked yet.
	ps, _, _ := Load(prim.dir)
	ps.Linking = stepKeyboxes
	if err := save(prim.dir, ps); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Open(prim.dir); !errors.Is(err, ErrNotLinked) {
		t.Fatalf("an unfinished primary link: %v", err)
	}
}

func TestAOHLinkStateFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".hub")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, StateFileName)
	if err := os.WriteFile(path, []byte(`{"version":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load(dir); err == nil {
		t.Fatal("a world-readable aoh.json loaded")
	}
	if err := os.WriteFile(path, []byte(`{"version":99}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "version") {
		t.Fatalf("an unknown version loaded: %v", err)
	}
}

func TestAOHLinkSecondRunBusy(t *testing.T) {
	f := memfake.New(transport.KindRelay, nil)
	aoh := newHost(t, f)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	shown := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		l := &Link{HubDir: aoh.dir, Self: aoh.self, Relay: aoh.relay, Poll: testPoll,
			ShowCode: func(string, time.Time) { close(shown) },
			Confirm:  func(context.Context, string) (bool, error) { return true, nil }}
		_, err := l.Run(ctx)
		done <- err
	}()
	<-shown
	l2 := &Link{HubDir: aoh.dir, Self: aoh.self, Relay: aoh.relay, Poll: testPoll,
		ShowCode: func(string, time.Time) {}, Confirm: func(context.Context, string) (bool, error) { return true, nil }}
	if _, err := l2.Run(t.Context()); !errors.Is(err, ErrBusy) {
		t.Fatalf("a second link on the same host: %v", err)
	}
	cancel()
	<-done
}
