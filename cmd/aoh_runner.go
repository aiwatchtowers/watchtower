package cmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"watchtower/internal/aoh/accounts"
	"watchtower/internal/aoh/actions"
	aohconfig "watchtower/internal/aoh/config"
	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/link"
	aohmemory "watchtower/internal/aoh/memory"
	"watchtower/internal/aoh/oauth"
	"watchtower/internal/aoh/purge"
	"watchtower/internal/aoh/seed"
	"watchtower/internal/automations"
	"watchtower/internal/config"
	"watchtower/internal/daemon"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/hub"
	"watchtower/internal/hub/transport"
)

// The always-on hub's host runner in the daemon (AOH Task 16,
// internal/aoh/host): one per linked hub dir, started at the first gate
// check that finds a finished link with no lease set (the daemon's start,
// or later when `aoh accept` / `aoh link` finishes one), never twice.
//
// Single instance: the daemon holds its workspace's sync.lock, but the hub
// dir is the machine's (or WATCHTOWER_HUB_DIR's), not the workspace's, so
// two daemons of two workspaces could share one; the runner takes the
// exclusive flock aohRunnerLockName in the hub dir and keeps it while it
// runs. The second daemon's start finds it taken, logs it once and retries
// after aohRunnerRetry, so it takes over once the first one exits (its
// flock goes with its process).
//
// Writers: the runner writes aoh-runner.json, the held-status file and the
// zone; this file writes only the journal's triggers and stale-marker
// cleanup at start, under the same flock, before any apply or pack.
//
// Failure paths: a link that cannot be opened, a key ring with no current
// key, a trigger install or a marker cleanup that fails, or a config
// host.New refuses, start no runner: the gate keeps every gated phase off
// (no lease set: fail closed), logged, retried after aohRunnerRetry. The
// daemon's ctx ending stops the runner (its held file then says not held)
// and releases the flock. A link removed while the runner runs leaves it
// running until the daemon restarts; the gate turns off with the link, so
// it gates nothing meanwhile.

// aohRunnerLockName is the runner's flock in the hub dir.
const aohRunnerLockName = "aoh-runner.lock"

// aohRunnerRetry is how long a failed runner start waits before the next.
const aohRunnerRetry = time.Minute

// aohRelay lends the daemon's running hub's relay transport to the runner
// (startGoHub sets it as Options.AOHRelay). One per process.
var aohRelay = &hub.AOHRelay{}

// newAOHRunner builds a host.Host; tests replace it.
var newAOHRunner = host.New

// The runner is the daemon's lease source and, through these optional
// methods, the gate of its lease purges (daemon.askLeaseGate); a
// signature drift would hold them for good, so it fails the build.
var _ interface {
	StampsSince(time.Time) bool
	UnmappedStampSources() []string
	RefreshStamps(context.Context) error
	ShipThrough(context.Context, []db.JournalRow, int64) error // the barrier before an automation's External effect (Task 20)
} = (*host.Host)(nil)

// newAOHRunnerStarter is the starter of dir's runner for daemon d.
func newAOHRunnerStarter(ctx context.Context, d *daemon.Daemon, database *sql.DB, dir string, logger *log.Logger) *aohRunnerStarter {
	return &aohRunnerStarter{ctx: ctx, d: d, db: database, dir: dir, logger: logger, done: make(chan struct{})}
}

// aohHostGrants is T24's grant list for the runner's applied record.
type aohHostGrants struct{ db *sql.DB }

func (g aohHostGrants) Grants(ctx context.Context) ([]journal.HostAccount, []journal.HostConnection, error) {
	return oauth.HostGrants(ctx, g.db)
}

// aohOAuthTicker runs T24's sign-in flows (oauth.Host) on every runner
// tick. Its zone keeps a cursor into the peer zone; a new relay transport
// (the hub restarted its relay) starts a new one.
type aohOAuthTicker struct {
	build func(oauth.Zone) *oauth.Host
	zone  string
	keys  oauth.Keys

	t transport.Transport
	h *oauth.Host
}

func (o *aohOAuthTicker) Tick(ctx context.Context, t transport.Transport) error {
	if o.h == nil || t != o.t {
		o.t = t
		o.h = o.build(&oauth.TransportZone{T: t, Zone: o.zone, Keys: o.keys})
	}
	return o.h.Tick(ctx)
}

// tickers is the runner's host-local work: the `config` record (T22) on
// both roles, the primary publishing and the AOH applying; the sign-in
// flows on the always-on host only (T24: only the AOH writes oauth/<n>; a
// Mac ticking them would answer the AOH's flows itself); and the memory
// vault copy (T23): the primary's Shipper, the always-on host's Applier
// (also c.Mem, its ack in applied/<aoh>). Each runs when the daemon gave
// the starter what it needs (tests may not).
func (s *aohRunnerStarter) tickers(c *host.Config, role string, ks oauth.Keys) []host.Ticker {
	var out []host.Ticker
	if s.settings != nil {
		if t := s.settings(role, c.Zone, ks); t != nil {
			out = append(out, t)
		}
	}
	if s.oauth != nil && role == link.RoleAOH {
		out = append(out, &aohOAuthTicker{build: s.oauth, zone: c.Zone, keys: ks})
	}
	if s.vault == "" {
		return out
	}
	logf := s.logger.Printf
	if role == link.RoleAOH {
		a := &aohmemory.Applier{Zone: c.Zone, Self: c.Self, Keys: ks, HubDir: s.dir, Vault: s.vault, DB: s.memDB, Logf: logf}
		c.Mem = a
		return append(out, a)
	}
	return append(out, &aohmemory.Shipper{Zone: c.Zone, Peer: c.Peer, Keys: ks, HubDir: s.dir, Vault: s.vault, Logf: logf})
}

// seeder builds the runner's seed and reseed (Task 17) over the tickers
// already in c: the primary produces the first seed and plans its full
// vault copy through its memory Shipper, and holds every ship until its
// config record is in the zone when it publishes one; the always-on host
// asks its first seed and opens its gate once the snapshot, the config
// record and the vault copy (c.Mem) applied.
func (s *aohRunnerStarter) seeder(c *host.Config, role string) (*seed.Seeder, error) {
	sc := seed.Config{DB: c.DB, Role: c.Role, Self: c.Self, Peer: c.Peer, BaselineID: c.BaselineID}
	if role == link.RoleAOH {
		sc.FirstSeed = true
		sc.Mem = c.Mem
		if s.settings != nil {
			hub := c.HubDir
			sc.ConfigApplied = func() (bool, error) { return aohconfig.Applied(hub) }
		}
	} else {
		for _, t := range c.Tickers {
			switch t := t.(type) {
			case *aohmemory.Shipper:
				sc.Vault = t
			case *aohconfig.Publisher:
				sc.ConfigFirst = true
			}
		}
	}
	return seed.New(s.ctx, sc)
}

// statusFacts is the status block's host facts.
func (s *aohRunnerStarter) statusFacts() aohStatusFacts {
	if s.facts != nil {
		return *s.facts
	}
	return aohDaemonFacts(s.ctx, s.db, s.aohRouting, s.logger)
}

// useRouting makes the status block follow the daemon's published routing
// generation (set once the daemon built it; until then, and without it,
// the config's provider).
func (s *aohRunnerStarter) useRouting(r *daemonRouting) {
	if s != nil && r != nil {
		s.routing.Store(r)
	}
}

// aohRouting is the daemon's providers (primary, fallback "" when off)
// and the primary's configured CLI path, all from one
// routing generation (the config's at start before the first publish), so
// a reload between two reads never pairs one generation's provider with
// another's CLI.
func (s *aohRunnerStarter) aohRouting() (primary, fallback, cliPath string) {
	ai, agentPath := s.cfgAI, s.cfgAgentPath
	if r := s.routing.Load(); r != nil {
		if g := r.current.Load(); g != nil {
			ai, agentPath = g.cfg.AI, g.cfg.AgentPath
		}
	}
	if ai.Fallback.Enabled {
		fallback = ai.Fallback.Provider
	}
	id := ai.Provider
	if id == "" {
		id = config.DefaultAIProvider
	}
	if agentPath != nil {
		cliPath = agentPath(id)
	}
	return ai.Provider, fallback, cliPath
}

// aohRunnerStarter starts the runner once, lazily (daemon.SetLinkedHook).
type aohRunnerStarter struct {
	ctx    context.Context
	d      *daemon.Daemon
	db     *sql.DB
	dir    string
	logger *log.Logger
	// workspace is the daemon's workspace (host.Config.Workspace).
	workspace string
	// workspaceDir is that workspace's folder: on the AOH its personal
	// recipe folder is host.Config.RecipeDir. "": no recipe folder.
	workspaceDir string
	// oauth builds the sign-in flows' host over a zone (aohOAuthHost for
	// the daemon's workspace); nil: no sign-in flows run.
	oauth func(oauth.Zone) *oauth.Host
	// cfgAI is the config's AI routing at start; routing, once set, is the
	// daemon's reloadable one (aohRouting).
	cfgAI config.AIConfig
	// cfgAgentPath is the start config's AgentPath (aohRouting); nil: none.
	cfgAgentPath func(id string) string
	routing      atomic.Pointer[daemonRouting]
	// facts replaces the status block's host facts (tests); nil: the
	// daemon's (aohDaemonFacts).
	facts *aohStatusFacts
	// vault is the daemon's workspace memory vault and memDB its database
	// (the Applier reindexes it); "": no vault copy runs.
	vault string
	memDB *db.DB
	// settings builds the `config` record ticker for the role
	// (aohSettings); nil: the settings are not carried.
	settings func(role, zone string, ks oauth.Keys) host.Ticker

	// revoke revokes this host's sign-ins when the AOH is removed
	// (aohRevokeGrants); nil: none.
	revoke func(ctx context.Context) error

	busy    atomic.Bool // a start in flight
	started atomic.Bool // a runner runs
	// done is closed once a runner stopped with the daemon's ctx and let
	// the flock go (a runner ended by an unlink leaves it open).
	done chan struct{}

	mu      sync.Mutex
	nextTry time.Time // no start before
	lastErr string    // the last failure logged (logged once per change)
}

// linked is the daemon's linked hook: it starts the runner on its own
// goroutine, at most one start at a time, never once one runs.
func (s *aohRunnerStarter) linked() {
	if s.started.Load() || s.ctx.Err() != nil || !s.busy.CompareAndSwap(false, true) {
		return
	}
	s.mu.Lock()
	wait := time.Now().Before(s.nextTry)
	s.mu.Unlock()
	if wait {
		s.busy.Store(false)
		return
	}
	go func() {
		defer s.busy.Store(false)
		err := s.start()
		if err == nil {
			return
		}
		s.mu.Lock()
		s.nextTry = time.Now().Add(aohRunnerRetry)
		changed := err.Error() != s.lastErr
		s.lastErr = err.Error()
		s.mu.Unlock()
		if changed {
			s.logger.Printf("aoh: the host runner did not start (retry in %s): %v", aohRunnerRetry, err)
		}
	}()
}

// errRunnerLocked: another daemon runs this hub dir's runner.
var errRunnerLocked = errors.New("another daemon runs this hub dir's host runner")

// start takes the flock, prepares the journal, builds the runner, sets it
// as the daemon's writer lease and runs it until the daemon's ctx ends.
func (s *aohRunnerStarter) start() (err error) {
	if s.workspace == "" {
		return errors.New("no workspace name for the runner to bind to")
	}
	unlock, ok, err := fsutil.TryLockFile(filepath.Join(s.dir, aohRunnerLockName))
	if err != nil {
		return fmt.Errorf("runner lock: %w", err)
	}
	if !ok {
		return errRunnerLocked
	}
	defer func() {
		if err != nil {
			unlock()
		}
	}()
	st, ks, err := link.Open(s.dir)
	if err != nil {
		return fmt.Errorf("link: %w", err)
	}
	key, ok := ks.Current()
	if !ok {
		return errors.New("link: the key ring holds no current workspace key")
	}
	c := host.FromLink(host.Config{
		DB:          s.db,
		HubDir:      s.dir,
		Keys:        ks,
		Relay:       s.relay,
		Grants:      aohHostGrants{s.db},
		Accounts:    accounts.Mapper{},
		AccountKeys: accounts.Keys{WorkspaceKey: key, Ring: ks},
		Version:     Version,
		Format:      journal.Format,
		Workspace:   s.workspace,
	}, st)
	// Task 34's key keeper runs before the lease is read: a key it
	// receives or rotates this tick opens the lease and is the one every
	// ticker seals with.
	keeper := &link.Keeper{HubDir: s.dir, State: st, Keys: ks, Hub: aohRelay, Logf: s.logger.Printf}
	c.KeyIntake = keeper
	// Task 35: a requested removal is carried out after every tick.
	c.Unlink = s.unlinker(st.Role, keeper)
	c.Tickers = append(c.Tickers, s.tickers(&c, st.Role, ks)...)
	// Either role carries its purges to the relay and handles the peer's
	// (Task 19): an offline step converts them whatever the relay does, a
	// ticker works the queue, a cleaner handles the purge records.
	pg := purge.New(purge.Config{DB: s.db, Keys: ks, Zone: c.Zone, Self: c.Self})
	c.Offline = append(c.Offline, pg)
	c.Tickers = append(c.Tickers, pg)
	c.Cleaners = append(c.Cleaners, pg)
	// T18's owner actions: sent in any role, applied while held, finished
	// and cleaned on the sender.
	acts := &actions.Runner{DB: s.db, Self: c.Self, Zone: c.Zone, Keys: ks}
	c.Tickers = append(c.Tickers, acts)
	c.Appliers = append(c.Appliers, acts)
	c.Cleaners = append(c.Cleaners, acts)
	sw := &aohStatusWriter{dir: s.dir, link: st, version: Version, facts: s.statusFacts(), logger: s.logger}
	c.Report, c.AfterTick = sw.reportNow, func(snap host.Snapshot) { sw.afterTick(s.ctx, snap) }
	if c.Seeder, err = s.seeder(&c, st.Role); err != nil {
		return fmt.Errorf("seed: %w", err)
	}
	if c.RecipeDir, err = s.recipeDir(c.Role); err != nil {
		return err
	}
	// Before the triggers: a database of another workspace gets none, so
	// it never collects journal rows no runner of its own would ship.
	if err := host.CheckWorkspace(c.HubDir, c.Zone, s.workspace); err != nil {
		return err
	}
	if _, err := journal.InstallTriggers(s.ctx, s.db, c.Role); err != nil {
		return fmt.Errorf("journal triggers: %w", err)
	}
	if n, err := journal.ClearStaleMarker(s.ctx, s.db); err != nil {
		return fmt.Errorf("journal marker: %w", err)
	} else if n > 0 {
		s.logger.Printf("aoh: cleared %d stale apply marker(s) at runner start", n)
	}
	h, err := newAOHRunner(c)
	if err != nil {
		return fmt.Errorf("runner: %w", err)
	}
	aohRelay.OnPhonesChanged(h.Kick) // a phone paired or unlinked: the keeper acts now
	s.started.Store(true)
	s.d.SetWriterLease(h)
	s.logger.Printf("aoh: the host runner started (role %s)", st.Role)
	go func() {
		err := h.Run(s.ctx) // returns when the daemon's ctx ends or the link was removed
		aohRelay.OnPhonesChanged(nil)
		if errors.Is(err, host.ErrUnlinked) && s.ctx.Err() == nil {
			// Task 35: the link is gone; the gate runs the phases as
			// unlinked, and a later link starts a new runner (which
			// closes done when the daemon stops).
			// The flock goes first: a start let in by started=false
			// must find it free, not fail and wait aohRunnerRetry.
			for _, k := range c.Tickers {
				if u, ok := k.(interface{ Unlinked() }); ok { // the config applier
					u.Unlinked()
				}
			}
			s.d.SetWriterLease(nil)
			unlock()
			s.started.Store(false)
			s.logger.Printf("aoh: the always-on link was removed; the host runner stopped")
			return
		}
		unlock()
		close(s.done)
	}()
	return nil
}

// recipeDir is host.Config.RecipeDir for role: on the AOH the canonical
// personal recipe folder (the path the indexer keys its rows by, so an
// applied owner recipe is the row its file indexes into); "" on the
// primary, whose owner recipes come from its own files only.
func (s *aohRunnerStarter) recipeDir(role journal.Role) (string, error) {
	if role != journal.RoleAOH || s.workspaceDir == "" {
		return "", nil
	}
	dir, err := automations.CanonicalDir(automations.PersonalDir(s.workspaceDir))
	if err != nil {
		return "", fmt.Errorf("recipe folder: %w", err)
	}
	return dir, nil
}
