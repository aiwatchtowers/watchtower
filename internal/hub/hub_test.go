package hub

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/hub/hubtest"
	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/link"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	"watchtower/internal/hub/wire"
	"watchtower/internal/logcanary"
	"watchtower/internal/policy/policytest"
)

// shortDir is a fresh hub dir with a short path: a unix socket path is
// capped near 104 bytes, which a t.TempDir path can pass on macOS.
func shortDir(t *testing.T) string {
	t.Helper()
	base, err := os.MkdirTemp("/tmp", "hubt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	return filepath.Join(base, "h")
}

// recorder keeps every status a Run reports.
type recorder struct {
	mu      sync.Mutex
	all     []Status
	changed chan struct{} // closed and replaced by every report
}

func (r *recorder) report(s Status) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.all = append(r.all, s)
	if r.changed != nil {
		close(r.changed)
	}
	r.changed = make(chan struct{})
}

func (r *recorder) last() Status {
	s, _ := r.lastAndChanged()
	return s
}

// lastAndChanged is the last status and a channel closed by the next report.
func (r *recorder) lastAndChanged() (Status, <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.changed == nil {
		r.changed = make(chan struct{})
	}
	if len(r.all) == 0 {
		return Status{}, r.changed
	}
	return r.all[len(r.all)-1], r.changed
}

// eventually polls cond until it holds. Run in a synctest bubble, the
// polling sleeps are the bubble's: the clock moves only when every goroutine
// waits. A cond that never holds is bounded by go test -timeout.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	_ = what // names the wait for a reader of the test
	for !cond() {
		time.Sleep(10 * time.Millisecond)
	}
}

// pairStep sends r (pair or confirm) on c and reads until r's answer and
// each of events came, in whatever order, returning the events by kind. The
// hub writes the answer from serveConn and the pairing events from the
// stream's own goroutine, so the answer may come before, between or after
// the events. Reading only up to an event can leave the answer unwritten on
// the pipe once the test stops reading: queued on the connection's write
// lock it is not durably blocked, so synctest.Wait never returns; on the
// pipe it times out when the bubble's clock passes the write deadline, and
// the hub drops the client (#1751).
func pairStep(t *testing.T, c *ControlClient, r ControlRequest, events ...string) map[string]ControlAnswer {
	t.Helper()
	if err := c.Send(r); err != nil {
		t.Fatal(err)
	}
	got := map[string]ControlAnswer{}
	answered := false
	for !answered || len(got) < len(events) {
		a, err := c.Next()
		if err != nil {
			t.Fatalf("%s: waiting for its answer and %v: %v", r.Op, events, err)
		}
		if a.Error != "" {
			t.Fatalf("%s: %+v", r.Op, a)
		}
		switch {
		case a.Event == "" && a.Op == r.Op:
			answered = true
		case slices.Contains(events, a.Event):
			got[a.Event] = a
		}
	}
	return got
}

// bubble runs f in a synctest bubble: every timer, ticker and sleep in it
// is on the bubble's clock, which moves only once every goroutine in it
// waits, so no wait depends on the machine's load.
func bubble(t *testing.T, f func(t *testing.T)) {
	synctest.Test(t, f)
}

// rig is one Run under test.
type rig struct {
	t      *testing.T
	dir    string
	fake   *memfake.Fake
	rec    *recorder
	ctl    *memControl  // nil = the real control socket
	http   *http.Client // the relay transport's HTTP (nil = its own)
	opens  atomic.Int32
	dials  atomic.Int32
	cancel context.CancelFunc
	done   chan error
}

// options are a test Run's options over the fake: short cadences, every
// store open and transport build counted.
func (r *rig) options() Options {
	o := Options{
		Dir: r.dir,
		newTransport: func(context.Context, identity.Identity, *state.Store, []string) (transport.Transport, error) {
			r.dials.Add(1)
			return r.fake, nil
		},
		openStore: func(dir string) (*state.Store, error) {
			r.opens.Add(1)
			return state.Open(dir)
		},
		report:     r.rec.report,
		checkEvery: 50 * time.Millisecond,
		passEvery:  200 * time.Millisecond,
		lockRetry:  50 * time.Millisecond,
	}
	if r.ctl != nil {
		r.ctl.configure(&o)
	}
	o.httpClient = r.http
	return o
}

func newRig(t *testing.T, dir string) *rig {
	t.Helper()
	return &rig{t: t, dir: dir, fake: memfake.New(transport.KindRelay, nil), rec: &recorder{}}
}

// newBubbleRig is newRig for a test in a bubble: the control socket is
// in memory (dial reaches it).
func newBubbleRig(t *testing.T, dir string) *rig {
	t.Helper()
	r := newRig(t, dir)
	r.ctl = newMemControl()
	return r
}

// dial connects a control client: in memory for a bubble rig, else over the
// socket once it is served.
func (r *rig) dial() *ControlClient {
	r.t.Helper()
	if r.ctl != nil {
		return r.ctl.dial()
	}
	eventually(r.t, "the control socket", func() bool {
		_, err := os.Stat(filepath.Join(r.dir, SocketName))
		return err == nil
	})
	c, err := Dial(r.dir)
	if err != nil {
		r.t.Fatal(err)
	}
	return c
}

// start runs o in the background until the test ends.
func (r *rig) start(o Options) {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel, r.done = cancel, make(chan error, 1)
	go func() { r.done <- Run(ctx, o) }()
	r.t.Cleanup(func() { _ = r.stop() })
}

// stop cancels the Run and waits for it.
func (r *rig) stop() error {
	r.t.Helper()
	if r.cancel == nil {
		return nil
	}
	r.cancel()
	r.cancel = nil
	return <-r.done
}

// waitState waits for a report of state/reason as the last one.
func (r *rig) waitState(state, reason string) {
	r.t.Helper()
	for {
		s, changed := r.rec.lastAndChanged()
		if s.State == state && s.Reason == reason {
			return
		}
		<-changed
	}
}

// setMeta writes hub_meta values with no hub running.
func setMeta(t *testing.T, dir string, kv ...string) {
	t.Helper()
	st, err := state.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	for i := 0; i+1 < len(kv); i += 2 {
		if err := st.SetMeta(kv[i], kv[i+1]); err != nil {
			t.Fatal(err)
		}
	}
}

func readMeta(t *testing.T, dir, key string) (string, bool) {
	t.Helper()
	st, err := state.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	v, ok, err := st.Meta(key)
	if err != nil {
		t.Fatal(err)
	}
	return v, ok
}

// linkPhoneDirectly writes a linked phone's row with no hub running.
func linkPhoneDirectly(t *testing.T, dir string) *hubtest.Phone {
	t.Helper()
	p, err := hubtest.New(hubtest.Config{})
	if err != nil {
		t.Fatal(err)
	}
	st, err := state.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.WithTx(context.Background(), func(tx *sql.Tx) error { return state.LinkDevice(tx, p.Device()) }); err != nil {
		t.Fatal(err)
	}
	return p
}

func liveRecords(t *testing.T, f *memfake.Fake, zone string) []string {
	t.Helper()
	var names []string
	var since uint64
	for {
		b, err := f.Changes(context.Background(), zone, since)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range b.Changed {
			names = append(names, r.Name)
		}
		if !b.More {
			return names
		}
		since = b.NewSeq
	}
}

func noEntries(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the hub dir was created (stat: %v)", err)
	}
}

func TestSecondHubRefusedWhileLocked(t *testing.T) {
	bubble(t, func(t *testing.T) {
		policytest.Set(t, nil)
		dir := shortDir(t)
		setMeta(t, dir, state.MetaEnabled, "1")
		first := newBubbleRig(t, dir)
		first.start(first.options())
		first.waitState(StateRunning, "")

		second := newBubbleRig(t, dir)
		second.fake = first.fake
		second.start(second.options())
		second.waitState(StateStarting, ReasonLocked)
		time.Sleep(200 * time.Millisecond) // a few lock retries on the bubble's clock
		synctest.Wait()
		if n := second.opens.Load(); n != 0 {
			t.Fatalf("the second hub opened the sidecar %d times while the first held the lock", n)
		}
		if s, err := ReadStatus(dir); err != nil || s.State != StateRunning {
			t.Fatalf("the waiting hub overwrote the running hub's status: %+v, %v", s, err)
		}

		if err := first.stop(); err != nil {
			t.Fatal(err)
		}
		second.waitState(StateRunning, "")
		if n := second.opens.Load(); n != 1 {
			t.Fatalf("second hub opened the sidecar %d times", n)
		}
	})
}

func TestHubStartWaitsForACLIHoldingTheLock(t *testing.T) {
	policytest.Set(t, nil)
	t.Run("within the retry window", func(t *testing.T) {
		bubble(t, func(t *testing.T) {
			dir := shortDir(t)
			setMeta(t, dir, state.MetaEnabled, "1")
			lock, err := state.AcquireLock(dir)
			if err != nil {
				t.Fatal(err)
			}
			r := newBubbleRig(t, dir)
			o := r.options()
			o.lockRetry = 0 // the production 1 s
			r.start(o)
			r.waitState(StateStarting, ReasonLocked)
			if s, _ := ReadStatus(dir); s.State != StateStarting || s.Reason != ReasonLocked {
				t.Fatalf("status while a CLI holds the lock: %+v", s)
			}
			time.Sleep(2500 * time.Millisecond)
			synctest.Wait()
			if r.opens.Load() != 0 {
				t.Fatal("the sidecar was opened while the CLI held the lock")
			}
			released := time.Now()
			if err := lock.Release(); err != nil {
				t.Fatal(err)
			}
			r.waitState(StateRunning, "")
			// Retries at +1 s, +2 s, +3 s on the bubble's clock: released at
			// +2.5 s, the hub starts at the +3 s retry, never later.
			if d := time.Since(released); d != 500*time.Millisecond {
				t.Fatalf("the hub started %s after the lock was released, want the next 1 s retry (500ms)", d)
			}
		})
	})
	t.Run("past the window it retries per cycle", func(t *testing.T) {
		bubble(t, func(t *testing.T) {
			dir := shortDir(t)
			setMeta(t, dir, state.MetaEnabled, "1")
			lock, err := state.AcquireLock(dir)
			if err != nil {
				t.Fatal(err)
			}
			r := newBubbleRig(t, dir)
			tick := make(chan struct{})
			o := r.options()
			o.lockRetry, o.lockWindow, o.CycleTick = 20*time.Millisecond, 100*time.Millisecond, tick
			r.start(o)
			r.waitState(StateStarting, ReasonLocked)
			time.Sleep(200 * time.Millisecond) // past the window
			if err := lock.Release(); err != nil {
				t.Fatal(err)
			}
			time.Sleep(300 * time.Millisecond)
			synctest.Wait()
			if r.opens.Load() != 0 {
				t.Fatal("the hub retried the lock past its window without a daemon cycle")
			}
			tick <- struct{}{}
			r.waitState(StateRunning, "")
		})
	})
}

func TestHubRefusesWithoutMatchingTestWorkspace(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hub")
	t.Setenv(EnvHubDir, dir)
	t.Setenv(EnvRelayOrigin, "https://relay.example.com")
	for _, c := range []struct{ name, env, active string }{
		{"unset", "", "hubtest-a"},
		{"another workspace", "hubtest-b", "hubtest-a"},
		{"a live name, even when named", "acme", "acme"},
		{"a prefixed name that is not the active one", "hubtest-a", "acme"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv(EnvTestWorkspace, c.env)
			_, ok, err := FromEnv(&config.Config{ActiveWorkspace: c.active}, nil)
			if ok || !errors.Is(err, ErrNotTestWorkspace) || Refusal(err) != ReasonNotTestWorkspace {
				t.Fatalf("FromEnv: ok=%v err=%v", ok, err)
			}
			noEntries(t, dir)
		})
	}
	t.Setenv(EnvTestWorkspace, "hubtest-a")
	o, ok, err := FromEnv(&config.Config{ActiveWorkspace: "hubtest-a"}, nil)
	if !ok || err != nil || o.Dir != dir || o.RelayOrigin != "https://relay.example.com" ||
		o.RecordingsDir != filepath.Join(dir, "recordings") {
		t.Fatalf("FromEnv in the test workspace: %+v ok=%v err=%v", o, ok, err)
	}
	noEntries(t, dir)
	t.Setenv(EnvHubDir, "")
	if _, ok, err := FromEnv(&config.Config{ActiveWorkspace: "hubtest-a"}, nil); ok || err != nil {
		t.Fatalf("no hub dir: ok=%v err=%v", ok, err)
	}
}

func TestDevFlagRefusesSwiftHubDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(EnvRelayOrigin, "https://relay.example.com")
	t.Setenv(EnvTestWorkspace, "hubtest-a")
	cfg := &config.Config{ActiveWorkspace: "hubtest-a"}
	support, err := config.AppSupportDir()
	if err != nil {
		t.Fatal(err)
	}
	swift := filepath.Join(support, "MobileHub")
	for _, dir := range []string{swift, filepath.Join(swift, "go"), swift + "/./x/.."} {
		t.Setenv(EnvHubDir, dir)
		if _, ok, err := FromEnv(cfg, nil); ok || !errors.Is(err, ErrSwiftHubDir) {
			t.Fatalf("FromEnv(%s): ok=%v err=%v", dir, ok, err)
		}
		if err := Run(context.Background(), Options{Dir: dir}); !errors.Is(err, ErrSwiftHubDir) {
			t.Fatalf("Run(%s): %v", dir, err)
		}
		noEntries(t, swift)
	}
	t.Setenv(EnvHubDir, "relative/hub")
	if _, ok, err := FromEnv(cfg, nil); ok || !errors.Is(err, ErrDirNotAbsolute) {
		t.Fatalf("relative dir: ok=%v err=%v", ok, err)
	}
	// A sibling of MobileHub is not the Swift hub's dir.
	t.Setenv(EnvHubDir, filepath.Join(support, "MobileHubGo"))
	if _, ok, err := FromEnv(cfg, nil); !ok || err != nil {
		t.Fatalf("sibling dir: ok=%v err=%v", ok, err)
	}
}

func TestHubOffWithoutRelayOrigin(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hub")
	t.Setenv(EnvHubDir, dir)
	t.Setenv(EnvTestWorkspace, "hubtest-a")
	cfg := &config.Config{ActiveWorkspace: "hubtest-a"}
	for _, origin := range []string{"", "relay.example.com", "ftp://relay.example.com", "https://"} {
		t.Setenv(EnvRelayOrigin, origin)
		if _, ok, err := FromEnv(cfg, nil); ok || !errors.Is(err, ErrNoRelayOrigin) {
			t.Fatalf("origin %q: ok=%v err=%v", origin, ok, err)
		}
		noEntries(t, dir)
	}
}

// TestPolicy03_OffStopsHubKeepsSetting is the Go twin of
// MobileHubPolicyTests.testOffStopsHubKeepsSetting: MobileSync = off stops
// the running hub and deletes what it published, and the owner's switch is
// left as it was; turning it on is refused while off.
func TestPolicy03_OffStopsHubKeepsSetting(t *testing.T) {
	bubble(t, func(t *testing.T) {
		policytest.Set(t, map[string]any{"MobileSync": "allowed"})
		dir := shortDir(t)
		setMeta(t, dir, state.MetaEnabled, "1")
		linkPhoneDirectly(t, dir)
		r := newBubbleRig(t, dir)
		r.start(r.options())
		r.waitState(StateRunning, "")
		s, err := ReadStatus(dir)
		if err != nil {
			t.Fatal(err)
		}
		data := transport.DataZone(s.RelayDeviceID)
		eventually(t, "the heartbeat published", func() bool {
			return slices.Contains(liveRecords(t, r.fake, data), "heartbeat")
		})

		policytest.Set(t, map[string]any{"MobileSync": "off"})
		r.waitState(StateOff, ReasonPolicyOff)
		if got := liveRecords(t, r.fake, data); len(got) != 0 {
			t.Fatalf("the data zone still holds %v after the policy turned off", got)
		}
		c := r.dial()
		a, err := c.Do(ControlRequest{Op: OpEnable})
		_ = c.Close()
		if err != nil || a.OK || a.Error != ErrClassPolicyOff {
			t.Fatalf("enable under off: %+v, %v", a, err)
		}
		if err := r.stop(); err != nil {
			t.Fatal(err)
		}
		if v, _ := readMeta(t, dir, state.MetaEnabled); v != "1" {
			t.Fatalf("the owner's switch was rewritten to %q", v)
		}
		st, err := state.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.Close() }()
		for _, k := range []string{"heartbeat", "device_grant"} {
			if h, err := st.SliceHashes(k); err != nil || len(h) != 0 {
				t.Fatalf("slice state of %s kept after the wipe: %v %v", k, h, err)
			}
		}
		// The policy's off is not the owner's (ask #956): the phones stay linked.
		if devices, err := st.Devices(); err != nil || len(devices) != 1 {
			t.Fatalf("the policy's off unlinked the phone: %v %v", devices, err)
		}
	})
}

// TestPolicy03_LooseningDoesNotStartHubWhenSettingOff is the Go twin of
// MobileHubPolicyTests.testLooseningDoesNotStartHubWhenSettingOff:
// loosening the policy with the owner's switch off starts nothing, wipes
// nothing and leaves the switch off.
func TestPolicy03_LooseningDoesNotStartHubWhenSettingOff(t *testing.T) {
	bubble(t, func(t *testing.T) {
		policytest.Set(t, map[string]any{"MobileSync": "off"})
		dir := shortDir(t)
		r := newBubbleRig(t, dir)
		r.start(r.options())
		r.waitState(StateOff, ReasonPolicyOff)
		policytest.Set(t, map[string]any{"MobileSync": "allowed"})
		r.waitState(StateOff, ReasonDisabled)
		time.Sleep(200 * time.Millisecond)
		synctest.Wait()
		if n := r.dials.Load(); n != 0 {
			t.Fatalf("a transport was built %d times", n)
		}
		if err := r.stop(); err != nil {
			t.Fatal(err)
		}
		if v, ok := readMeta(t, dir, state.MetaEnabled); ok && v == "1" {
			t.Fatal("loosening turned the owner's switch on")
		}
		if _, err := os.Stat(filepath.Join(dir, identity.FileName)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("a hub identity was created for a hub that never started")
		}
	})
}

func TestSidecarUnreadableKeepsHubOffAndSaysSo(t *testing.T) {
	policytest.Set(t, nil)
	dir := shortDir(t)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, state.FileName), bytes.Repeat([]byte("not a database "), 512), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newRig(t, dir)
	o := r.options()
	err := Run(context.Background(), o)
	if !errors.Is(err, ErrSidecarUnreadable) || Refusal(err) != ReasonSidecarUnreadable {
		t.Fatalf("Run: %v", err)
	}
	s, err := ReadStatus(dir)
	if err != nil || s.State != StateOff || s.Reason != ReasonSidecarUnreadable {
		t.Fatalf("status: %+v, %v", s, err)
	}
	if r.dials.Load() != 0 {
		t.Fatal("a transport was built over an unreadable sidecar")
	}
	lock, err := state.AcquireLock(dir)
	if err != nil {
		t.Fatalf("the lock is still held: %v", err)
	}
	_ = lock.Release()
}

func TestRunReleasesLockOnCancel(t *testing.T) {
	policytest.Set(t, nil)
	dir := shortDir(t)
	setMeta(t, dir, state.MetaEnabled, "1")
	r := newRig(t, dir)
	r.start(r.options())
	r.waitState(StateRunning, "")
	if _, err := state.AcquireLock(dir); !errors.Is(err, state.ErrLocked) {
		t.Fatalf("the lock is not held while running: %v", err)
	}
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	lock, err := state.AcquireLock(dir)
	if err != nil {
		t.Fatalf("the lock was not released: %v", err)
	}
	_ = lock.Release()
	if _, err := os.Stat(filepath.Join(dir, SocketName)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("the control socket is left behind")
	}
	if s, err := ReadStatus(dir); err != nil || s.State != StateOff {
		t.Fatalf("status after cancel: %+v, %v", s, err)
	}
}

// TestControlSocketIsPrivateAndChecksPeer: the real socket is 0600 and the
// owner's own client, checked by its real peer credentials, is answered.
func TestControlSocketIsPrivateAndChecksPeer(t *testing.T) {
	policytest.Set(t, nil)
	dir := shortDir(t)
	r := newRig(t, dir)
	r.start(r.options())
	r.waitState(StateOff, ReasonDisabled)
	c := r.dial()
	defer func() { _ = c.Close() }()
	fi, err := os.Stat(filepath.Join(dir, SocketName))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Type() != fs.ModeSocket || fi.Mode().Perm() != 0o600 {
		t.Fatalf("control socket mode %v", fi.Mode())
	}
	a, err := c.Do(ControlRequest{Op: OpEnable})
	if err != nil || !a.OK || a.Enabled == nil || !*a.Enabled {
		t.Fatalf("enable: %+v, %v", a, err)
	}
	r.waitState(StateRunning, "")
}

// TestControlSocketRefusesAnotherUser: a client whose peer is another user
// is closed unanswered and its request never applied; the owner's next
// client is answered.
func TestControlSocketRefusesAnotherUser(t *testing.T) {
	bubble(t, func(t *testing.T) {
		policytest.Set(t, nil)
		dir := shortDir(t)
		r := newBubbleRig(t, dir)
		var foreign atomic.Bool
		o := r.options()
		o.peerUID = func(net.Conn) (int, error) {
			if foreign.Load() {
				return os.Getuid() + 1, nil
			}
			return os.Getuid(), nil
		}
		r.start(o)
		r.waitState(StateOff, ReasonDisabled)

		foreign.Store(true)
		c := r.dial()
		if a, err := c.Do(ControlRequest{Op: OpEnable}); err == nil {
			t.Fatalf("a client of another user was answered: %+v", a)
		}
		_ = c.Close()
		synctest.Wait() // everything the hub would do with it is done
		if s := r.rec.last(); s.State != StateOff || s.Reason != ReasonDisabled {
			t.Fatalf("a foreign client's request was applied: %+v", s)
		}

		foreign.Store(false)
		c = r.dial()
		defer func() { _ = c.Close() }()
		a, err := c.Do(ControlRequest{Op: OpEnable})
		if err != nil || !a.OK || a.Enabled == nil || !*a.Enabled {
			t.Fatalf("enable: %+v, %v", a, err)
		}
		r.waitState(StateRunning, "")
	})
}

// TestControlSocketClosesWhenPeerCredentialsFail: a connection whose peer
// credentials cannot be read is closed before any request is read, never
// trusted.
func TestControlSocketClosesWhenPeerCredentialsFail(t *testing.T) {
	bubble(t, func(t *testing.T) {
		policytest.Set(t, nil)
		dir := shortDir(t)
		r := newBubbleRig(t, dir)
		var failing atomic.Bool
		failing.Store(true)
		o := r.options()
		o.peerUID = func(net.Conn) (int, error) {
			if failing.Load() {
				return os.Getuid(), errors.New("peer credentials unreadable")
			}
			return os.Getuid(), nil
		}
		r.start(o)
		r.waitState(StateOff, ReasonDisabled)

		c := r.dial()
		if a, err := c.Do(ControlRequest{Op: OpEnable}); err == nil {
			t.Fatalf("a client with unreadable credentials was answered: %+v", a)
		}
		_ = c.Close()
		synctest.Wait()
		if s := r.rec.last(); s.State != StateOff || s.Reason != ReasonDisabled {
			t.Fatalf("an untrusted client's request was applied: %+v", s)
		}

		failing.Store(false)
		c = r.dial()
		defer func() { _ = c.Close() }()
		if a, err := c.Do(ControlRequest{Op: OpEnable}); err != nil || !a.OK {
			t.Fatalf("enable once the credentials read: %+v, %v", a, err)
		}
		r.waitState(StateRunning, "")
	})
}

// targetSource is a stand-in for a Plan 1b slice outside workbench_only.
type targetSource struct{}

func (targetSource) Kind() hubslices.Kind { return "target" }
func (targetSource) Items(context.Context) ([]hubslices.Item, error) {
	return []hubslices.Item{{ID: "T1", Payload: []byte(`{"id":"T1"}`)}}, nil
}

// TestWorkbenchOnlyRetriesAFailedDelete: when the switch to workbench_only
// fails to delete a kind it no longer allows, the running hub deletes it on
// a later housekeeping pass instead of forgetting it.
func TestWorkbenchOnlyRetriesAFailedDelete(t *testing.T) {
	bubble(t, func(t *testing.T) {
		policytest.Set(t, map[string]any{"MobileSync": "allowed"})
		dir := shortDir(t)
		setMeta(t, dir, state.MetaEnabled, "1")
		linkPhoneDirectly(t, dir)
		r := newBubbleRig(t, dir)
		o := r.options()
		o.Sources = func(*state.Store) []hubslices.Source { return []hubslices.Source{targetSource{}} }
		r.start(o)
		r.waitState(StateRunning, "")
		s, err := ReadStatus(dir)
		if err != nil {
			t.Fatal(err)
		}
		data := transport.DataZone(s.RelayDeviceID)
		count := func() int { return len(liveRecords(t, r.fake, data)) }
		eventually(t, "the target published", func() bool { return count() >= 3 }) // grant, heartbeat, target
		published := count()

		r.fake.FailNext("delete", transport.ErrUnavailable)
		policytest.Set(t, map[string]any{"MobileSync": "workbench_only"})
		eventually(t, "the target deleted on a retry", func() bool { return count() == published-1 })
		st, err := state.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.Close() }()
		if h, err := st.SliceHashes("target"); err != nil || len(h) != 0 {
			t.Fatalf("the target's slice state is kept: %v %v", h, err)
		}
	})
}

// refusingWatcher is the memfake with the relay's WatchZone, refusing each
// zone's first subscription as the relay does while no phone holds the hub
// in a slot.
type refusingWatcher struct {
	*memfake.Fake
	mu      sync.Mutex
	refused map[string]bool
	watched map[string]int
}

func (w *refusingWatcher) WatchZone(_ context.Context, zone string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.refused[zone] {
		w.refused[zone] = true
		return transport.ErrForbidden
	}
	w.watched[zone]++
	return nil
}

func (w *refusingWatcher) count(zone string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.watched[zone]
}

// refusingRig runs a hub with a linked phone on the refusing watcher, with
// a fast link upkeep; it returns the data zone and the phone's mailbox.
func refusingRig(t *testing.T) (*rig, *refusingWatcher, string, string) {
	t.Helper()
	policytest.Set(t, nil)
	dir := shortDir(t)
	setMeta(t, dir, state.MetaEnabled, "1")
	phone := linkPhoneDirectly(t, dir)
	r := newBubbleRig(t, dir)
	w := &refusingWatcher{Fake: r.fake, refused: map[string]bool{}, watched: map[string]int{}}
	o := r.options()
	o.newTransport = func(context.Context, identity.Identity, *state.Store, []string) (transport.Transport, error) {
		return w, nil
	}
	o.linkEvery = 50 * time.Millisecond
	r.start(o)
	r.waitState(StateRunning, "")
	s, err := ReadStatus(dir)
	if err != nil {
		t.Fatal(err)
	}
	return r, w, transport.DataZone(s.RelayDeviceID), transport.MailboxZone(s.RelayDeviceID, phone.RelayDeviceID())
}

// TestRefusedZoneSubscriptionRetriedByLinkUpkeep: on a transport that
// subscribes zones itself (the hosted relay) the hub starts without
// counting any zone as subscribed — the relay refuses a hub not in a slot
// yet, and a start must still get PAIRING_OPENED — and the link upkeep
// subscribes each zone (data zone and mailbox), retrying a refused one,
// then never again.
func TestRefusedZoneSubscriptionRetriedByLinkUpkeep(t *testing.T) {
	bubble(t, func(t *testing.T) {
		_, w, data, mailbox := refusingRig(t)
		eventually(t, "both zones subscribed after their refusal", func() bool {
			return w.count(data) == 1 && w.count(mailbox) == 1
		})
		time.Sleep(300 * time.Millisecond) // several more upkeeps
		synctest.Wait()
		if w.count(data) != 1 || w.count(mailbox) != 1 {
			t.Fatalf("subscribed data %d, mailbox %d times", w.count(data), w.count(mailbox))
		}
	})
}

// TestDroppedZoneResubscribedAndStatusRecovers: a zone the relay dropped
// (a zone error event, as after a refused resubscribe) is subscribed again
// by the link upkeep, and a status left at relay_unreachable by a
// transport failure recovers once the subscription takes.
func TestDroppedZoneResubscribedAndStatusRecovers(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r, w, data, _ := refusingRig(t)
		eventually(t, "the data zone subscribed", func() bool { return w.count(data) == 1 })
		r.fake.SendEvent(transport.Event{Err: transport.ErrUnavailable})
		r.waitState(StateRunning, ReasonRelayUnreachable)
		r.fake.SendEvent(transport.Event{Zone: data, Err: transport.ErrForbidden})
		eventually(t, "the dropped data zone subscribed again", func() bool { return w.count(data) == 2 })
		r.waitState(StateRunning, "")
	})
}

// TestStartFailureHasItsOwnReason: a start step that is not a sidecar read
// (here an identity file with loose permissions) reads starting/start_failed,
// never sidecar_unreadable.
func TestStartFailureHasItsOwnReason(t *testing.T) {
	bubble(t, func(t *testing.T) {
		policytest.Set(t, nil)
		dir := shortDir(t)
		setMeta(t, dir, state.MetaEnabled, "1")
		if err := os.WriteFile(filepath.Join(dir, identity.FileName), make([]byte, 136), 0o644); err != nil {
			t.Fatal(err)
		}
		r := newBubbleRig(t, dir)
		r.start(r.options())
		r.waitState(StateStarting, ReasonStartFailed)
		if r.dials.Load() != 0 {
			t.Fatal("a transport was built without an identity")
		}
	})
}

// TestControlSocketDropsAStalledClient: an event stream (here a
// desktop_watch, which hears every pairing step) that stops reading is
// dropped (write deadline or full queue) and never holds back a pairing
// stream, which gets every event of its codes. In a bubble over in-memory pipes:
// a pipe has no buffer, so the stalled stream blocks on its first write and
// the write deadline is the bubble's.
func TestControlSocketDropsAStalledClient(t *testing.T) {
	bubble(t, func(t *testing.T) {
		policytest.Set(t, nil)
		dir := shortDir(t)
		setMeta(t, dir, state.MetaEnabled, "1")
		r := newBubbleRig(t, dir)
		o := r.options()
		o.writeTimeout, o.pairQueue = 200*time.Millisecond, 8
		r.start(o)
		r.waitState(StateRunning, "")

		// A desktop_watch stream hears every pairing step of every stream (a
		// pairing stream hears only its own code's), through the same queue
		// and drop as a pairing stream.
		stalled := r.dial()
		defer func() { _ = stalled.Close() }()
		if err := stalled.Send(ControlRequest{Op: OpDesktopWatch}); err != nil {
			t.Fatal(err)
		}

		good := r.dial()
		defer func() { _ = good.Close() }()
		const n = 120
		qrs := make(chan struct{}, n+1)
		answers := make(chan ControlAnswer, 1)
		go func() {
			for {
				a, err := good.Next()
				if err != nil {
					close(answers)
					return
				}
				switch {
				case a.Event == link.EventQR:
					qrs <- struct{}{}
				case a.Op != "":
					answers <- a
				}
			}
		}()
		// The reading client paces the sends: the next pair goes out only once
		// it has read the previous qr event; the stalled watch gets a pair
		// step for each qr and waiting and must overflow its queue of 8.
		for i := range n {
			if err := good.Send(ControlRequest{Op: OpPair}); err != nil {
				t.Fatal(err)
			}
			if a, ok := <-answers; !ok || !a.OK {
				t.Fatalf("pair %d: %+v (open %v)", i, a, ok)
			}
			<-qrs
		}

		// The stalled stream was closed: draining it ends in EOF, not a
		// timeout (a deadline on the bubble's clock, which only a hub that
		// never dropped it would reach).
		_ = stalled.c.SetReadDeadline(time.Now().Add(10 * time.Second))
		buf := make([]byte, 64<<10)
		for {
			_, err := stalled.c.Read(buf)
			if err == nil {
				continue
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				t.Fatal("the stalled client was never dropped")
			}
			break
		}
	})
}

// TestEndToEndOverMemfake links a hubtest phone through the control socket
// and a pairing slot, sends probe a1..a2 and gets applied echoes, and reads
// its device_grant from the data zone with ordered_actions 1 — every record
// on the fake sealed (no plaintext marker in any frame).
func TestEndToEndOverMemfake(t *testing.T) {
	bubble(t, func(t *testing.T) {
		runEndToEnd(t, "", nil)
	})
}

// TestFILES01_HubLogsNoNamesCodesOrKeys: the whole flow — a renamed hub
// (restarted for the name), a pairing, a link and two actions — logs no
// name, no link code or URL and no four-digit code.
func TestFILES01_HubLogsNoNamesCodesOrKeys(t *testing.T) {
	bubble(t, func(t *testing.T) {
		sink := logcanary.Capture(t)
		e := runEndToEnd(t, logcanary.Text("hub.name"), nil)
		sink.AssertClean(t)
		for what, v := range map[string]string{"link URL": e.url, "link nonce": e.nonce, "phone name": "Test Phone"} {
			if strings.Contains(sink.String(), v) {
				t.Errorf("the %s reached the log", what)
			}
		}
		// The four-digit code is matched as a whole token only: as a substring it
		// also turns up by chance inside a logged UUID's hex run.
		if regexp.MustCompile(`(^|[^0-9A-Za-z])` + regexp.QuoteMeta(e.code) + `($|[^0-9A-Za-z])`).MatchString(sink.String()) {
			t.Error("the code reached the log")
		}
	})
}

// endToEnd is what a run showed the owner and the phone, and the linked
// phone and running hub for a test that goes on.
type endToEnd struct {
	url, nonce, code string
	phone            *hubtest.Phone
	rig              *rig
	dir              string
}

// runEndToEnd is TestEndToEndOverMemfake; a non-empty name renames the hub
// first (the hub restarts for it) and must reach the link code; configure
// (nil = none) adjusts the hub's options.
func runEndToEnd(t *testing.T, name string, configure func(*Options)) endToEnd {
	t.Helper()
	return runEndToEndAfter(t, name, configure, func() {})
}

// runFirstLink is runEndToEnd for a test of the first load; it needs a bubble.
// The publisher looks at the link state once as it starts, and a phone paired
// before that look would not count as newly linked (#3549), so the hub's
// goroutines all reach their waits before the pairing.
func runFirstLink(t *testing.T, configure func(*Options)) endToEnd {
	t.Helper()
	return runEndToEndAfter(t, "", configure, synctest.Wait)
}

// runEndToEndAfter is runEndToEnd with beforePairing called on the running hub.
func runEndToEndAfter(t *testing.T, name string, configure func(*Options), beforePairing func()) endToEnd {
	t.Helper()
	policytest.Set(t, nil)
	dir := shortDir(t)
	r := newBubbleRig(t, dir)
	o := r.options()
	if configure != nil {
		configure(&o)
	}
	r.start(o)
	r.waitState(StateOff, ReasonDisabled)
	c := r.dial()
	defer func() { _ = c.Close() }()
	if a, err := c.Do(ControlRequest{Op: OpEnable}); err != nil || !a.OK {
		t.Fatalf("enable: %+v, %v", a, err)
	}
	r.waitState(StateRunning, "")
	if name != "" {
		if a, err := c.Do(ControlRequest{Op: OpName, Name: name}); err != nil || !a.OK || a.Name != name {
			t.Fatalf("name: %+v, %v", a, err)
		}
		time.Sleep(200 * time.Millisecond) // the restart for the new name
		r.waitState(StateRunning, "")
	}
	status, err := ReadStatus(dir)
	if err != nil {
		t.Fatal(err)
	}
	if status.Impl != "go" || status.Transport != "relay" || status.HubID == "" || status.RelayDeviceID == "" {
		t.Fatalf("status: %+v", status)
	}

	beforePairing()
	lp, qr, sas, phone := pairOverMemfake(t, r, c, status.RelayDeviceID)
	if name != "" && lp.MacName != name {
		t.Fatal("the link code does not carry the hub's new name")
	}

	for want := uint64(1); want <= 2; want++ {
		seq, err := phone.Act("probe")
		if err != nil {
			t.Fatal(err)
		}
		if seq != want {
			t.Fatalf("action_seq %d, want %d", seq, want)
		}
	}
	eventually(t, "applied echoes for a1..a2", func() bool {
		if _, err := phone.Sync(); err != nil {
			t.Fatal(err)
		}
		return phone.Echoes[1].Status == wire.StatusApplied && phone.Echoes[2].Status == wire.StatusApplied
	})

	data := transport.DataZone(status.RelayDeviceID)
	eventually(t, "the device_grant in the data zone", func() bool {
		kb, ok, err := phone.ReadKeybox(data)
		if err != nil {
			t.Fatal(err)
		}
		return ok && kb.Grant.Linked && kb.Grant.OrderedActions != nil && *kb.Grant.OrderedActions == 1 &&
			slices.Equal(kb.Grant.Transports, []string{wire.TransportRelay})
	})
	eventually(t, "one phone in the status", func() bool {
		s, err := ReadStatus(dir)
		return err == nil && s.Phones == 1
	})

	for i, f := range r.fake.Frames() {
		for _, marker := range []string{"Test Phone", "iPhone18,1", `"device_grant"`, `"probe"`} {
			if bytes.Contains(f, []byte(marker)) {
				t.Fatalf("frame %d carries %q in the clear", i, marker)
			}
		}
	}
	return endToEnd{url: qr.URL, nonce: lp.Nonce, code: sas.Code, phone: phone, rig: r, dir: dir}
}

// pairOverMemfake pairs a new emulated phone with the running hub through
// the control socket c (pair, hello, SAS, confirm) until its keys are in the
// pair zone.
func pairOverMemfake(t *testing.T, r *rig, c *ControlClient, relayDeviceID string) (wire.LinkPayload, ControlAnswer, ControlAnswer, *hubtest.Phone) {
	t.Helper()
	next := func(event string) ControlAnswer {
		t.Helper()
		for {
			a, err := c.Next()
			if err != nil {
				t.Fatalf("waiting for %s: %v", event, err)
			}
			if a.Error != "" {
				t.Fatalf("waiting for %s: %+v", event, a)
			}
			if a.Event == event {
				return a
			}
		}
	}
	qr := pairStep(t, c, ControlRequest{Op: OpPair}, link.EventQR, link.EventWaiting)[link.EventQR]
	lp, err := wire.ParseLinkURL(qr.URL)
	if err != nil {
		t.Fatal(err)
	}
	if lp.RelayDeviceID != relayDeviceID || !slices.Equal(lp.Transports, []string{wire.TransportRelay}) {
		t.Fatalf("link code relay identity: %+v", lp)
	}
	phone, err := hubtest.FromLink(lp, r.fake, nil)
	if err != nil {
		t.Fatal(err)
	}
	pair := transport.PairZone("slot1")
	if err := phone.Hello(pair); err != nil {
		t.Fatal(err)
	}
	r.fake.SendEvent(transport.Event{Control: &transport.Control{Kind: transport.PairingOpened, Detail: "slot1"}})
	sas := next(link.EventSAS)
	if sas.DeviceID != phone.ID().String() {
		t.Fatalf("sas for %s, want %s", sas.DeviceID, phone.ID())
	}
	var awaiting wire.Keybox
	eventually(t, "the awaiting keybox in the pair zone", func() bool {
		kb, ok, err := phone.ReadKeybox(pair)
		if err != nil {
			t.Fatal(err)
		}
		awaiting = kb
		return ok && kb.Grant.ConfirmNonce != nil
	})
	code, err := phone.SAS(*awaiting.Grant.ConfirmNonce)
	if err != nil {
		t.Fatal(err)
	}
	if code != sas.Code {
		t.Fatal("the phone's code differs from the hub's")
	}
	confirm := ControlRequest{Op: OpConfirm, Device: phone.ID().String(), Confirm: true}
	if linked := pairStep(t, c, confirm, link.EventLinked)[link.EventLinked]; linked.DeviceID != phone.ID().String() {
		t.Fatalf("linked: %+v", linked)
	}
	eventually(t, "the keys in the pair zone", func() bool {
		kb, ok, err := phone.ReadKeybox(pair)
		if err != nil {
			t.Fatal(err)
		}
		return ok && kb.Keys != nil
	})
	return lp, qr, sas, phone
}

// queueingWatcher is the memfake with the relay's WatchZone: confirmed
// (nil) until queued is set, then queued for the next connect
// (transport.ErrWatchQueued), as the relay client answers while
// disconnected. Its events carry only errors and controls: a relay that is
// down delivers no zone write (each would say it is reachable).
type queueingWatcher struct {
	*memfake.Fake
	queued atomic.Bool
	mu     sync.Mutex
	calls  map[string]int
	events chan transport.Event
}

func newQueueingWatcher(t *testing.T, f *memfake.Fake) *queueingWatcher {
	w := &queueingWatcher{Fake: f, calls: map[string]int{}, events: make(chan transport.Event)}
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			select {
			case <-done:
				return
			case ev := <-f.Events():
				if ev.Err == nil && ev.Control == nil {
					continue
				}
				select {
				case w.events <- ev:
				case <-done:
					return
				}
			}
		}
	}()
	return w
}

func (w *queueingWatcher) Events() <-chan transport.Event { return w.events }

func (w *queueingWatcher) WatchZone(_ context.Context, zone string) error {
	w.mu.Lock()
	w.calls[zone]++
	w.mu.Unlock()
	if w.queued.Load() {
		return transport.ErrWatchQueued
	}
	return nil
}

func (w *queueingWatcher) count(zone string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.calls[zone]
}

// TestQueuedResubscribeKeepsTheHubUnreachable: while the relay is down, a
// dropped zone's resubscription only queues (the client subscribes it on
// its next connect): the zone counts as watched — no retries — but the
// status stays relay_unreachable until an event or a confirmed
// subscription says otherwise.
func TestQueuedResubscribeKeepsTheHubUnreachable(t *testing.T) {
	bubble(t, func(t *testing.T) {
		policytest.Set(t, nil)
		dir := shortDir(t)
		setMeta(t, dir, state.MetaEnabled, "1")
		linkPhoneDirectly(t, dir)
		r := newBubbleRig(t, dir)
		w := newQueueingWatcher(t, r.fake)
		o := r.options()
		o.newTransport = func(context.Context, identity.Identity, *state.Store, []string) (transport.Transport, error) {
			return w, nil
		}
		o.linkEvery = 50 * time.Millisecond
		r.start(o)
		r.waitState(StateRunning, "")
		s, err := ReadStatus(dir)
		if err != nil {
			t.Fatal(err)
		}
		data := transport.DataZone(s.RelayDeviceID)
		eventually(t, "the data zone subscribed", func() bool { return w.count(data) == 1 })
		w.queued.Store(true)
		r.fake.SendEvent(transport.Event{Err: transport.ErrUnavailable})
		r.waitState(StateRunning, ReasonRelayUnreachable)
		r.fake.SendEvent(transport.Event{Zone: data, Err: transport.ErrForbidden})
		eventually(t, "the dropped data zone subscribed again", func() bool { return w.count(data) == 2 })
		time.Sleep(300 * time.Millisecond) // several more upkeeps
		synctest.Wait()
		if n := w.count(data); n != 2 {
			t.Fatalf("a queued subscription was retried: %d calls", n)
		}
		if st := r.rec.last(); st.Reason != ReasonRelayUnreachable {
			t.Fatalf("status %s/%s after a queued resubscription, want relay_unreachable", st.State, st.Reason)
		}
	})
}
