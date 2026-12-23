package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"watchtower/internal/aoh/actions"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/lease"
	"watchtower/internal/aoh/link"
	"watchtower/internal/aoh/oauth"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/aoh/purge"
	"watchtower/internal/automations"
	"watchtower/internal/config"
	"watchtower/internal/daemon"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/harness/claude"
	"watchtower/internal/hub"
	"watchtower/internal/hub/transport"
)

// thisBootID is the boot id host.ReadHeld compares with, read as the host
// package reads it (sysctl on macOS, /proc on Linux).
func thisBootID(t *testing.T) string {
	t.Helper()
	switch runtime.GOOS {
	case "darwin":
		out, err := exec.CommandContext(t.Context(), "sysctl", "-n", "kern.bootsessionuuid").Output()
		require.NoError(t, err)
		return strings.TrimSpace(string(out))
	case "linux":
		raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
		require.NoError(t, err)
		return strings.TrimSpace(string(raw))
	}
	t.Skipf("no boot id on %s", runtime.GOOS)
	return ""
}

// writeHeldFile writes the runner's held-status file into dir.
func writeHeldFile(t *testing.T, dir string, held bool, bootID string, until time.Duration) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"held": held, "epoch": 3, "boot_id": bootID, "until_boot_ns": int64(until)})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, host.HeldFileName), raw, 0o600))
}

// TestAOHHostHoldsLeaseReadsHeldFile: the CLI's lease answer is the
// runner's held-status file in the hub dir — held, this boot, deadline
// ahead on the boot clock — and a linked host's gated verb is refused on
// any doubt (no file, not held, past deadline, another boot), allowed only
// while it says held.
func TestAOHHostHoldsLeaseReadsHeldFile(t *testing.T) {
	boot := thisBootID(t)
	now, err := lease.BootClock()
	require.NoError(t, err)
	cases := []struct {
		name  string
		write func(t *testing.T, dir string)
		want  bool
	}{
		{"no file", func(*testing.T, string) {}, false},
		{"held, this boot, ahead", func(t *testing.T, dir string) { writeHeldFile(t, dir, true, boot, now+time.Hour) }, true},
		{"not held (hub off)", func(t *testing.T, dir string) { writeHeldFile(t, dir, false, boot, now+time.Hour) }, false},
		{"deadline passed", func(t *testing.T, dir string) { writeHeldFile(t, dir, true, boot, now-time.Second) }, false},
		{"another boot", func(t *testing.T, dir string) { writeHeldFile(t, dir, true, "other-boot", now+time.Hour) }, false},
		{"damaged", func(t *testing.T, dir string) {
			require.NoError(t, os.WriteFile(filepath.Join(dir, host.HeldFileName), []byte("{"), 0o600))
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := aohHubDir(t, "")
			t.Setenv(hub.EnvHubDir, dir)
			c.write(t, dir)
			assert.Equal(t, c.want, aohHostHoldsLease())
			if c.want {
				assert.NoError(t, aohWriterRefusal())
			} else {
				assert.ErrorIs(t, aohWriterRefusal(), errAOHWriting)
			}
		})
	}
}

// runnerFixture is a linked hub dir, a migrated database and a daemon whose
// gate reads the link, with the runner's config captured at build.
type runnerFixture struct {
	dir string
	db  *db.DB
	d   *daemon.Daemon
	mu  sync.Mutex
	cfg []host.Config
	// ticked gets the runner's report (Config.Report, read on the runner
	// goroutine) after each real AfterTick (the status writer is that
	// goroutine's alone).
	ticked chan *journal.HostStatus
}

func newRunnerFixture(t *testing.T) *runnerFixture {
	t.Helper()
	f := &runnerFixture{dir: aohHubDir(t, ""), db: db.OpenTestDB(t), ticked: make(chan *journal.HostStatus, 1)}
	f.d = daemon.New(&config.Config{})
	f.d.SetLogger(log.New(io.Discard, "", 0))
	f.d.UseWorkspaceLink(f.dir)
	orig := newAOHRunner
	newAOHRunner = func(c host.Config) (*host.Host, error) {
		f.mu.Lock()
		f.cfg = append(f.cfg, c)
		f.mu.Unlock()
		if after := c.AfterTick; after != nil {
			c.AfterTick = func(snap host.Snapshot) {
				after(snap)
				var rep *journal.HostStatus
				if c.Report != nil {
					rep = c.Report()
				}
				select {
				case f.ticked <- rep:
				default:
				}
			}
		}
		return host.New(c)
	}
	t.Cleanup(func() { newAOHRunner = orig })
	return f
}

func (f *runnerFixture) starter(ctx context.Context) *aohRunnerStarter {
	s := newAOHRunnerStarter(ctx, f.d, f.db.DB, f.dir, log.New(io.Discard, "", 0))
	s.workspace = "ws-a"
	// The status block's host facts stay off this machine's HOME and keys.
	s.facts = &aohStatusFacts{
		name: func() string { return "mac-1" }, kind: func() string { return hub.AOHKindMac },
		llmRoute: func(bool) string { return hub.AOHLLMRoutePlan }, llmReason: func() string { return "" },
		backgroundAI: func() string { return "on" },
		stalled:      func(context.Context) ([]string, error) { return nil, nil },
		now:          time.Now,
	}
	return s
}

// TestAOHRunnerStartsOnceAndStops: on a linked hub dir the runner starts
// from the gate's linked hook: the journal triggers are installed, the
// runner is built from the link (role, the account mapper and key, this
// build's version and format, T24's grant list; no sign-in flows on the Mac) and set as the daemon's
// lease; a second hook call starts nothing. A second daemon of the same hub
// dir is refused by the runner flock. When the daemon's ctx ends the
// runner stops, its held file says not held, and the flock is free.
func TestAOHRunnerStartsOnceAndStops(t *testing.T) {
	f := newRunnerFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := f.starter(ctx)
	s.oauth = func(oauth.Zone) *oauth.Host { return &oauth.Host{} }
	s.workspaceDir = t.TempDir()
	require.NoError(t, s.start())
	t.Cleanup(func() { cancel(); <-s.done })
	s.linked() // started: a no-op
	s.linked()

	f.mu.Lock()
	require.Len(t, f.cfg, 1, "one runner")
	c := f.cfg[0]
	f.mu.Unlock()
	assert.Equal(t, journal.RolePrimary, c.Role)
	assert.Equal(t, "hub-mac", c.Self)
	assert.Equal(t, "hub-aoh", c.Peer)
	assert.Equal(t, Version, c.Version)
	assert.Equal(t, journal.Format, c.Format)
	assert.Equal(t, "ws-a", c.Workspace)
	assert.IsType(t, aohHostGrants{}, c.Grants, "the applied record lists this host's grants")
	require.Len(t, c.Tickers, 2, "the Mac never ticks the AOH's sign-in flows, only the purges and the owner actions")
	assertKeeper(t, c)
	assert.IsType(t, &purge.Purger{}, c.Tickers[0], "its first ticker carries the purges to the relay")
	assert.Contains(t, c.Cleaners, c.Tickers[0], "and handles the peer's purge records")
	assert.Equal(t, []host.OfflineStep{c.Tickers[0].(*purge.Purger)}, c.Offline, "and converts its purges whatever the relay does")
	assertOwnerActions(t, c)
	assert.Empty(t, c.RecipeDir, "the primary's owner recipes come from its own files")
	assert.Nil(t, c.Clock, "the production clock check")
	tr, admitted := c.Relay()
	assert.Nil(t, tr, "no hub runs in this process: no relay")
	assert.False(t, admitted)

	// The status block is wired: the runner's first tick writes it for this
	// link through AfterTick (waited for, never called from here: the
	// writer is the runner goroutine's alone).
	require.NotNil(t, c.AfterTick)
	require.NotNil(t, c.Report)
	var rep *journal.HostStatus
	select {
	case rep = <-f.ticked:
	case <-time.After(30 * time.Second):
		t.Fatal("the runner never ticked")
	}
	require.NotNil(t, rep, "the runner's report is the status writer's")
	assert.Equal(t, "mac-1", rep.Name, "the peer gets this host's facts")
	block, ok, err := hub.ReadLinkedAOHStatus(f.dir)
	require.NoError(t, err)
	require.True(t, ok, "AfterTick wrote the block")
	assert.Equal(t, link.RolePrimary, block.Role)
	assert.Equal(t, "link-1", block.WorkspaceLinkID)

	var triggers int
	require.NoError(t, f.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'trigger'`).Scan(&triggers))
	assert.Positive(t, triggers, "the journal triggers are installed")

	other := f.starter(ctx)
	assert.ErrorIs(t, other.start(), errRunnerLocked, "a second daemon of the hub dir runs no second runner")

	probe := f.d.AutomationsWriter()
	require.NotNil(t, probe)
	assert.False(t, probe(), "the runner is the lease: no relay, not held")

	cancel()
	<-s.done
	assert.False(t, host.ReadHeld(f.dir, "ws-a"))
	raw, err := os.ReadFile(filepath.Join(f.dir, host.HeldFileName))
	require.NoError(t, err)
	assert.Contains(t, string(raw), host.ReasonHubOff)
	unlock, ok, err := fsutil.TryLockFile(filepath.Join(f.dir, aohRunnerLockName))
	require.NoError(t, err)
	require.True(t, ok, "the flock is free once the runner stopped")
	unlock()
}

// TestAOHRunnerStartFailsClosed: a link whose key ring is gone (the link
// cannot be opened) starts no runner and sets no lease (every gated phase stays off);
// the flock is let go for the retry, which comes after aohRunnerRetry, not
// at the next gate check.
func TestAOHRunnerStartFailsClosed(t *testing.T) {
	f := newRunnerFixture(t)
	require.NoError(t, os.Remove(filepath.Join(f.dir, peer.KeyRingFileName)))
	s := f.starter(t.Context())
	err := s.start()
	require.Error(t, err)
	assert.False(t, s.started.Load())
	f.mu.Lock()
	assert.Empty(t, f.cfg)
	f.mu.Unlock()
	unlock, ok, lerr := fsutil.TryLockFile(filepath.Join(f.dir, aohRunnerLockName))
	require.NoError(t, lerr)
	require.True(t, ok, "a failed start lets the flock go")
	unlock()
}

// TestAOHRunnerStartsWhenLinkAppears: a daemon started with no link (the
// gate off, no runner) starts its runner from the gate's linked hook once
// `aoh accept` finishes a link under it; the runner becomes the lease the
// gate asks. Before the link the hook never fires.
func TestAOHRunnerStartsWhenLinkAppears(t *testing.T) {
	f := newRunnerFixture(t)
	aside := filepath.Join(t.TempDir(), "aoh.json")
	require.NoError(t, os.Rename(filepath.Join(f.dir, link.StateFileName), aside))
	built := make(chan struct{})
	inner := newAOHRunner
	newAOHRunner = func(c host.Config) (*host.Host, error) {
		defer close(built)
		return inner(c)
	}
	ctx, cancel := context.WithCancel(t.Context())
	s := f.starter(ctx)
	t.Cleanup(func() {
		cancel()
		if s.started.Load() {
			<-s.done
		}
	})
	d := daemon.New(&config.Config{})
	d.SetLogger(log.New(io.Discard, "", 0))
	s.d = d
	d.SetLinkedHook(s.linked)
	d.UseWorkspaceLink(f.dir)
	probe := d.AutomationsWriter()
	require.NotNil(t, probe)
	assert.True(t, probe(), "unlinked: the gate is off")
	assert.False(t, s.started.Load() || s.busy.Load(), "no link: no runner start")

	require.NoError(t, os.Rename(aside, filepath.Join(f.dir, link.StateFileName)))
	assert.False(t, probe(), "linked, no lease yet: closed")
	<-built
	cancel()
	<-s.done
	assert.True(t, s.started.Load(), "the runner started from the hook")
}

// TestAOHRunnerRefusesAnotherWorkspace: once the hub dir's link is bound
// to one workspace, a daemon of another workspace of the same data root
// starts no runner (it would journal and apply into the wrong database),
// installs no journal triggers in its database and lets the flock go; a
// daemon without a workspace name starts none either.
func TestAOHRunnerRefusesAnotherWorkspace(t *testing.T) {
	f := newRunnerFixture(t)
	st, _, err := link.Open(f.dir)
	require.NoError(t, err)
	raw, err := json.Marshal(map[string]string{"zone": transport.PeerZone(st.WorkspaceLinkID), "workspace": "ws-a"})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, host.BindFileName), raw, 0o600))

	none := f.starter(t.Context())
	none.workspace = ""
	require.Error(t, none.start(), "no workspace: nothing to bind, no runner")

	b := f.starter(t.Context())
	b.workspace = "ws-b"
	require.ErrorIs(t, b.start(), host.ErrOtherWorkspace)
	assert.False(t, b.started.Load())
	var triggers int
	require.NoError(t, f.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'trigger' AND sql LIKE '%handback_log%'`).Scan(&triggers))
	assert.Zero(t, triggers, "no journal triggers in the other workspace's database")
	unlock, ok, err := fsutil.TryLockFile(filepath.Join(f.dir, aohRunnerLockName))
	require.NoError(t, err)
	require.True(t, ok, "a refused start lets the flock go")
	unlock()
}

// TestAOHDaemonWorkspaceWinsOverFlagAndConfig: inside a daemon the held
// check asks about the workspace the daemon opened, not --workspace or a
// config changed since.
func TestAOHDaemonWorkspaceWinsOverFlagAndConfig(t *testing.T) {
	oldD, oldF := aohDaemonWorkspace, flagWorkspace
	t.Cleanup(func() { aohDaemonWorkspace, flagWorkspace = oldD, oldF })
	flagWorkspace = "ws-flag"
	aohDaemonWorkspace = ""
	assert.Equal(t, "ws-flag", aohWorkspace())
	aohDaemonWorkspace = "ws-daemon"
	assert.Equal(t, "ws-daemon", aohWorkspace())
}

// TestAOHRunnerTicksSignInOnlyOnTheAOH: on the always-on host the runner
// ticks T24's sign-in flows over the runner's zone, and applies owner
// recipes at their files in its canonical recipe folder (Task 21); the
// primary's case of both is in TestAOHRunnerStartsOnceAndStops.
func TestAOHRunnerTicksSignInOnlyOnTheAOH(t *testing.T) {
	f := newRunnerFixture(t)
	st, ok, err := link.Load(f.dir)
	require.NoError(t, err)
	require.True(t, ok)
	st.Role = link.RoleAOH
	buf, err := json.Marshal(st)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, link.StateFileName), buf, 0o600))

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := f.starter(ctx)
	s.oauth = func(oauth.Zone) *oauth.Host { return &oauth.Host{} }
	s.workspaceDir = t.TempDir()
	require.NoError(t, s.start())
	t.Cleanup(func() { cancel(); <-s.done })

	f.mu.Lock()
	require.Len(t, f.cfg, 1)
	c := f.cfg[0]
	f.mu.Unlock()
	want, err := automations.CanonicalDir(automations.PersonalDir(s.workspaceDir))
	require.NoError(t, err)
	assert.Equal(t, want, c.RecipeDir, "the AOH inserts owner recipes at their files in its recipe folder")
	require.Len(t, c.Tickers, 3, "the AOH ticks the sign-in flows, the purges and the owner actions")
	assertKeeper(t, c)
	o, ok := c.Tickers[0].(*aohOAuthTicker)
	require.True(t, ok)
	assert.Equal(t, c.Zone, o.zone)
	assert.IsType(t, &purge.Purger{}, c.Tickers[1])
	assert.Equal(t, []host.OfflineStep{c.Tickers[1].(*purge.Purger)}, c.Offline)
	assertOwnerActions(t, c)
}

// assertKeeper: every role runs Task 34's key keeper before the lease is
// read, over the runner's key ring and the hub's phones, logging to the
// runner's log.
func assertKeeper(t *testing.T, c host.Config) {
	t.Helper()
	k, ok := c.KeyIntake.(*link.Keeper)
	require.True(t, ok, "the key keeper is the key intake")
	assert.Equal(t, c.Keys, k.Keys)
	assert.Equal(t, c.HubDir, k.HubDir)
	assert.Same(t, aohRelay, k.Hub)
	assert.NotNil(t, k.Logf, "the runner's logger")
}

// assertOwnerActions: every role sends, applies (while held) and finishes
// the owner actions of T18 with one runner on the host's zone.
func assertOwnerActions(t *testing.T, c host.Config) {
	t.Helper()
	r, ok := c.Tickers[len(c.Tickers)-1].(*actions.Runner)
	require.True(t, ok, "the owner actions tick last")
	assert.Equal(t, []host.Applier{r}, c.Appliers)
	assert.Contains(t, c.Cleaners, host.Cleaner(r))
	assert.Equal(t, c.Self, r.Self)
	assert.Equal(t, c.Zone, r.Zone)
}

type stubTransport struct{ transport.Transport }

type deadZone struct{ oauth.Zone }

func (deadZone) Records(context.Context) ([]oauth.Entry, time.Time, error) {
	return nil, time.Time{}, errors.New("relay down")
}

// TestAOHOAuthTickerKeepsZoneUntilTransportChanges: the ticker builds the
// sign-in host once over the hub's transport and keeps it (and its zone's
// cursor) across ticks; a new transport (the hub restarted its relay)
// builds a new one. A failed step is returned, not swallowed.
func TestAOHOAuthTickerKeepsZoneUntilTransportChanges(t *testing.T) {
	var zones []*oauth.TransportZone
	o := &aohOAuthTicker{zone: "peer/ws", build: func(z oauth.Zone) *oauth.Host {
		zones = append(zones, z.(*oauth.TransportZone))
		return &oauth.Host{Zone: deadZone{}}
	}}
	t1, t2 := &stubTransport{}, &stubTransport{}
	require.Error(t, o.Tick(t.Context(), t1))
	require.Error(t, o.Tick(t.Context(), t1))
	require.Len(t, zones, 1, "same transport: same zone")
	require.Error(t, o.Tick(t.Context(), t2))
	require.Len(t, zones, 2, "a new transport: a new zone")
	assert.Same(t, t1, zones[0].T)
	assert.Same(t, t2, zones[1].T)
	assert.Equal(t, "peer/ws", zones[1].Zone)
}

// TestAOHStatusProviderFollowsRoutingReload: the status block's provider
// is the config's until the daemon's routing is set, then the published
// generation's, so a reload from claude to codex shows at the next tick.
func TestAOHStatusProviderFollowsRoutingReload(t *testing.T) {
	s := &aohRunnerStarter{cfgClaudePath: "/start/claude"}
	s.cfgAI.Provider = "claude"
	s.cfgAI.Fallback = config.AIFallbackConfig{Enabled: false, Provider: "codex"}
	p, fb, cp := s.aohRouting()
	assert.Equal(t, "claude", p)
	assert.Equal(t, "/start/claude", cp, "before a publish: the config's claude")
	assert.Empty(t, fb, "fallback off: no fallback")
	r := &daemonRouting{}
	gen := func(p string, fb bool) *routingGeneration {
		c := &config.Config{}
		c.AI.Provider = p
		c.AI.Fallback = config.AIFallbackConfig{Enabled: fb, Provider: "claude"}
		c.ClaudePath = "/" + p + "/claude"
		return &routingGeneration{cfg: c}
	}
	r.current.Store(gen("claude", false))
	s.useRouting(r)
	p, _, _ = s.aohRouting()
	assert.Equal(t, "claude", p)
	r.current.Store(gen("codex", true))
	p, fb, _ = s.aohRouting()
	assert.Equal(t, "codex", p, "a reload shows")
	assert.Equal(t, "claude", fb)
	p, _, cp = s.aohRouting()
	assert.Equal(t, []string{"codex", "/codex/claude"}, []string{p, cp}, "provider and claude from one generation")
	var none *aohRunnerStarter
	none.useRouting(r) // no hub dir: no starter, no panic
}

// TestAOHRouteProbeOneRoutingPerTick: the tick's reason is for the
// providers its route read, even if the routing changes in between
// (codex verify round 3 #4).
func TestAOHRouteProbeOneRoutingPerTick(t *testing.T) {
	calls := 0
	routing := func() (string, string, string) {
		calls++
		if calls == 1 {
			return "ollama", "", ""
		}
		return "codex", "", ""
	}
	p := &aohRouteProbe{routing: routing, logger: log.New(io.Discard, "", 0)}
	p.now(true)
	_ = p.reason()
	assert.Equal(t, "ollama", p.primary, "reason keeps the route's routing")
	assert.Equal(t, 1, calls)
}

// waitCLIAuth waits for c's current refresh to finish.
func waitCLIAuth(t *testing.T, c *aohCLIAuth) {
	t.Helper()
	c.mu.Lock()
	done := c.done
	c.mu.Unlock()
	require.NotNil(t, done, "no refresh started")
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("refresh did not finish")
	}
}

// TestAOHCLIAuthCache: the first get starts one ask and returns ""; gets
// while it runs start no second one; the answer is used until the TTL
// ends, then asked again; a failed ask keeps the last answer and is logged
// once per class; a missing CLI reads none.
func TestAOHCLIAuthCache(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	var mu sync.Mutex
	answer, fail := hub.AOHLLMRoutePlan, error(nil)
	started := make(chan string, 8)
	release := make(chan struct{})
	var logs strings.Builder
	c := newAOHCLIAuth(context.Background(), func(_ context.Context, path string) (string, error) {
		started <- path
		<-release
		mu.Lock()
		defer mu.Unlock()
		return answer, fail
	}, func() time.Time { mu.Lock(); defer mu.Unlock(); return now }, log.New(&logs, "", 0))
	advance := func(d time.Duration, a string, f error) {
		mu.Lock()
		defer mu.Unlock()
		now, answer, fail = now.Add(d), a, f
	}

	assert.Empty(t, c.get("/bin/claude"), "no answer before the first ask")
	assert.Equal(t, "/bin/claude", <-started)
	assert.Empty(t, c.get("/bin/claude"), "still asking")
	select {
	case p := <-started:
		t.Fatalf("a second ask started while one runs (%s)", p)
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	waitCLIAuth(t, c)
	assert.Equal(t, hub.AOHLLMRoutePlan, c.get("/bin/claude"))

	advance(aohCLIAuthTTL-time.Second, hub.AOHLLMRouteNone, nil)
	assert.Equal(t, hub.AOHLLMRoutePlan, c.get("/bin/claude"), "inside the TTL: cached")
	assert.Empty(t, started, "no ask inside the TTL")

	advance(time.Second, hub.AOHLLMRouteNone, nil)
	c.get("/bin/claude")
	waitCLIAuth(t, c)
	assert.Equal(t, hub.AOHLLMRouteNone, c.get("/bin/claude"), "the TTL ended: asked again")

	advance(aohCLIAuthTTL, "", context.DeadlineExceeded)
	c.get("/bin/claude")
	waitCLIAuth(t, c)
	assert.Equal(t, hub.AOHLLMRouteNone, c.get("/bin/claude"), "a failed ask keeps the last answer")
	advance(aohCLIAuthTTL, "", context.DeadlineExceeded)
	c.get("/bin/claude")
	waitCLIAuth(t, c)
	assert.Equal(t, 1, strings.Count(logs.String(), "(timeout)"), "one log line per failure class: %s", logs.String())

	stopping, stop := context.WithCancel(context.Background())
	stopped := newAOHCLIAuth(stopping, func(ctx context.Context, _ string) (string, error) {
		stop()
		return "", ctx.Err()
	}, time.Now, log.New(&logs, "", 0))
	before := logs.Len()
	stopped.get("/bin/claude")
	waitCLIAuth(t, stopped)
	assert.Equal(t, before, logs.Len(), "a daemon stop mid-ask is not logged as a failure")

	_, missing := claude.AuthRoute(context.Background(), filepath.Join(t.TempDir(), "claude"), nil)
	advance(aohCLIAuthTTL, hub.AOHLLMRoutePlan, missing)
	c.get("/bin/claude")
	waitCLIAuth(t, c)
	assert.Equal(t, hub.AOHLLMRouteNone, c.get("/bin/claude"), "a CLI that is gone reads none")
}

// TestAOHCLIAuthPathChange: a new claude path drops the old answer at once
// (not known until the new one answers), and an ask for the old path that
// ends later is discarded.
func TestAOHCLIAuthPathChange(t *testing.T) {
	gates := map[string]chan struct{}{"/old": make(chan struct{}), "/new": make(chan struct{})}
	answers := map[string]string{"/old": hub.AOHLLMRoutePlan, "/new": hub.AOHLLMRouteKey}
	c := newAOHCLIAuth(context.Background(), func(_ context.Context, path string) (string, error) {
		<-gates[path]
		return answers[path], nil
	}, time.Now, nil)

	c.get("/old")
	close(gates["/old"])
	waitCLIAuth(t, c)
	assert.Equal(t, hub.AOHLLMRoutePlan, c.get("/old"))

	gates["/old"] = make(chan struct{})
	c.mu.Lock()
	c.at = time.Time{} // stale: the next get asks /old again
	c.mu.Unlock()
	c.get("/old")
	c.mu.Lock()
	oldDone := c.done
	c.mu.Unlock()
	assert.Empty(t, c.get("/new"), "the old path's answer is dropped at once")
	close(gates["/old"])
	<-oldDone
	assert.Empty(t, c.get("/new"), "the old path's late answer is discarded")
	close(gates["/new"])
	waitCLIAuth(t, c)
	assert.Equal(t, hub.AOHLLMRouteKey, c.get("/new"))
}

// TestAOHRouteProbeAsksClaudeOnly: the probe asks claude's CLI only for a
// claude routing on the always-on host, with the daemon's claude path; on
// the primary (aoh false) nothing is asked; a codex routing never asks.
func TestAOHRouteProbeAsksClaudeOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("CODEX_HOME", "")
	var asked []string
	cli := newAOHCLIAuth(context.Background(), func(_ context.Context, path string) (string, error) {
		asked = append(asked, path)
		return hub.AOHLLMRoutePlan, nil
	}, time.Now, nil)
	provider := "codex"
	p := &aohRouteProbe{routing: func() (string, string, string) { return provider, "", "/opt/claude" }, logger: log.New(io.Discard, "", 0),
		cli: cli}
	assert.Equal(t, hub.AOHLLMRouteNone, p.now(true))
	provider = "claude"
	assert.Empty(t, p.now(false), "the primary shows the peer's route")
	assert.Equal(t, "claude", p.primary, "the primary still follows the routing for its reasons")
	assert.Empty(t, asked, "nothing asked for codex or on the primary")

	assert.Empty(t, p.now(true), "not known before the first answer")
	waitCLIAuth(t, cli)
	assert.Equal(t, hub.AOHLLMRoutePlan, p.now(true), "claude's own answer")
	assert.Equal(t, []string{"/opt/claude"}, asked)
}

// TestAOHDaemonFactsWiresClaudeAuth: the daemon's facts ask the CLI the
// daemon wires (aohClaudeAuthAsk) with the daemon's claude path, so a
// claude host on a plan reads plan without a call (standby included).
func TestAOHDaemonFactsWiresClaudeAuth(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ANTHROPIC_API_KEY", "")
	var mu sync.Mutex
	var asked []string
	prev := aohClaudeAuthAsk
	aohClaudeAuthAsk = func(_ context.Context, path string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, path)
		return hub.AOHLLMRoutePlan, nil
	}
	t.Cleanup(func() { aohClaudeAuthAsk = prev })
	facts := aohDaemonFacts(context.Background(), nil, func() (string, string, string) { return "claude", "", "/opt/claude" },
		log.New(io.Discard, "", 0))
	deadline := time.Now().Add(5 * time.Second)
	for facts.llmRoute(true) != hub.AOHLLMRoutePlan {
		if time.Now().After(deadline) {
			t.Fatal("the wired ask never answered")
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{"/opt/claude"}, asked)
}

// TestAOHClaudeAuthRouteLookupBounded: a login shell that hangs while the
// claude PATH or binary is looked up does not hold the ask past its
// context: the ask ends with ctx's error, so the cache's refresh ends and
// a later one can run.
func TestAOHClaudeAuthRouteLookupBounded(t *testing.T) {
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	ask := func(l *aohClaudeLookup) error {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, err := l.ask(ctx, "")
		return err
	}
	stuckPATH := newAOHClaudeLookup(func() string { <-hang; return "" }, func(string) string { return "" })
	require.ErrorIs(t, ask(stuckPATH), context.DeadlineExceeded, "PATH lookup")
	require.ErrorIs(t, ask(stuckPATH), context.DeadlineExceeded, "a later ask ends too")
	stuckFind := newAOHClaudeLookup(func() string { return "/usr/bin" }, func(string) string { <-hang; return "" })
	require.ErrorIs(t, ask(stuckFind), context.DeadlineExceeded, "binary lookup")

	// A configured claude that is there skips the stuck default discovery:
	// the ask reaches the CLI (a stub answering plan).
	bin := filepath.Join(t.TempDir(), "claude")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\necho '{\"loggedIn\":true,\"authMethod\":\"claude.ai\"}'\n"), 0o755))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	got, err := stuckFind.ask(ctx, bin)
	require.NoError(t, err)
	assert.Equal(t, hub.AOHLLMRoutePlan, got)
}
