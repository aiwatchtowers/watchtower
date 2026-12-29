// Package hub is the Go hub's runtime (Go hub spec §4, §7.3): it joins the
// sidecar (state), the hub identity and keyring, a transport, linking (link),
// the action processor (actions) and the slice publisher (slices) into one
// running hub inside the watchtower daemon, and serves the local control
// socket the `watchtower hub …` CLI writes through.
//
// The daemon starts a hub only through Resolve. Its test mode (phase 1,
// spec §14 row 1) is FromEnv: WATCHTOWER_HUB_DIR (absolute, never the Swift
// hub's MobileHub dir), WATCHTOWER_RELAY_ORIGIN, and
// WATCHTOWER_HUB_TEST_WORKSPACE naming the daemon's own active workspace,
// which must be a hubtest-* one. Its live mode runs in DefaultDir: on a
// headless host relay-only (phase 2, spec §7.3); on a desktop host (phase 3,
// desktop.go) on CloudKit and the relay behind the switcher, and never
// beside the Swift hub's state (§12.1): Run holds it off, without the lock
// or a sidecar, until the adoption finished.
//
// One hub per state dir: Run holds <dir>/hub.lock from before it opens the
// sidecar until it returns, so a second Run (or a CLI writing directly)
// never opens the sidecar for writing meanwhile. While it holds the lock Run
// serves <dir>/hub.sock and keeps the hub on or off as hub_meta.enabled and
// the managed MobileSync policy say (POLICY-03: off stops the hub and deletes
// what it published from the data zone, never the owner's setting;
// loosening never starts a hub the owner left off).
//
// E2E: everything that leaves the hub is a secure.Record from the Sealer
// (the transports refuse anything else); the identity is zeroed when the
// hub stops. Log lines carry ids, counts and classes only (FILES-01).
package hub

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"watchtower/internal/askanswer"
	"watchtower/internal/chatengine"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/hub/hostkind"
	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/link"
	"watchtower/internal/hub/platform"
	"watchtower/internal/hub/slices"
	"watchtower/internal/hub/slices/sources"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/switcher"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/cloudkit"
	"watchtower/internal/hub/transport/relay"
	"watchtower/internal/macload"
	"watchtower/internal/notify"
	"watchtower/internal/policy"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionstart"
	"watchtower/internal/tools"
	"watchtower/internal/tower"
	"watchtower/internal/watchmangoal"
)

// The phase-1 environment.
const (
	EnvHubDir        = "WATCHTOWER_HUB_DIR"
	EnvRelayOrigin   = "WATCHTOWER_RELAY_ORIGIN"
	EnvTestWorkspace = "WATCHTOWER_HUB_TEST_WORKSPACE"
	// TestWorkspacePrefix starts every workspace a phase-1 hub may run in;
	// a live workspace is never named so.
	TestWorkspacePrefix = "hubtest-"
)

// Lock retry (a CLI write holds the lock for milliseconds).
const (
	lockRetry  = time.Second
	lockWindow = 30 * time.Second
	// checkEvery: how often Run re-reads the policy and the switch on its
	// own (a control request or a daemon cycle wakes it sooner).
	checkEvery = 5 * time.Second
	// controlWriteTimeout: one control-socket line must go out within it,
	// or the client is dropped.
	controlWriteTimeout = 5 * time.Second
	// startBackoffMax caps the wait between failed hub starts.
	startBackoffMax = time.Minute
	// wipeRetry spaces a desktop host's stopped policy wipes.
	wipeRetry = time.Minute
)

// Why the hub does not start.
var (
	ErrDirNotAbsolute    = errors.New("hub: WATCHTOWER_HUB_DIR is not an absolute path")
	ErrSwiftHubDir       = errors.New("hub: the hub dir is the Swift hub's MobileHub dir")
	ErrNotTestWorkspace  = errors.New("hub: not a hubtest-* test workspace named by WATCHTOWER_HUB_TEST_WORKSPACE")
	ErrNoRelayOrigin     = errors.New("hub: no relay origin is set (WATCHTOWER_RELAY_ORIGIN, hub.relay_origin or the build's default)")
	ErrSidecarUnreadable = errors.New("hub: the hub state is unreadable")
	// ErrStartFailed: a start step other than reading the sidecar failed
	// (the identity file, a first-start write, the asset dir); retried.
	ErrStartFailed = errors.New("hub: the hub could not start")
)

// Refusal is the class of a FromEnv or Run error for a log line, never its
// text.
func Refusal(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrNotTestWorkspace):
		return ReasonNotTestWorkspace
	case errors.Is(err, ErrSidecarUnreadable):
		return ReasonSidecarUnreadable
	case errors.Is(err, ErrStartFailed):
		return ReasonStartFailed
	case errors.Is(err, ErrDirNotAbsolute):
		return "dir_not_absolute"
	case errors.Is(err, ErrSwiftHubDir):
		return "swift_hub_dir"
	case errors.Is(err, ErrNoRelayOrigin):
		return ReasonNoRelayOrigin
	case errors.Is(err, ErrHubDisabled):
		return ReasonDisabled
	case errors.Is(err, ErrPolicyOff):
		return ReasonPolicyOff
	case errors.Is(err, sessionhost.ErrRunDirUnusable):
		return ReasonRunDirUnusable
	case errors.Is(err, context.Canceled):
		return "stopped"
	default:
		return "error"
	}
}

// Options configures Run. RecordingsDir is <Dir>/recordings in phase 1 (used
// by Plan 1b). DB is the daemon's watchtower.db (the heartbeat's accounts;
// nil = none). CycleTick fires once per daemon cycle (nil = never). Register
// adds Plan 1b's action handlers after the probe; Sources adds its slices.
type Options struct {
	Dir, RelayOrigin, RecordingsDir string
	DB                              *db.DB
	CycleTick                       <-chan struct{}
	Clock                           func() time.Time
	Register                        func(*actions.Dispatcher)
	Sources                         func(*state.Store) []slices.Source
	// Sessions is the session-host port of the handlers; nil = the real
	// port (sessionstart.Port) over SessionStart, whose DB and DBPath the
	// runtime fills from DB.
	Sessions handlers.SessionPort
	// Answerer is the one answer path of asks and permission requests the
	// handlers write through; the daemon passes the one it shares with
	// Watchman, nil = the hub builds its own (tests).
	Answerer *askanswer.Answerer
	// SessionStart is what the real port starts sessions with: the host
	// socket (FromEnv: WATCHTOWER_SESSION_HOST_SOCKET only — the phase-1
	// test workspace never reaches the host the Desktop uses; "" leaves
	// the hub with no session host), the CLI path and cmd's seams
	// (launch-args, the worktree integration, the default agent).
	SessionStart sessionstart.Deps
	// Mode and Host are what Resolve found (shown by `hub status`; zero in
	// a hub started without Resolve).
	Mode Mode
	Host hostkind.Kind
	// Transports is what a desktop host's hub runs and announces to phones
	// (["cloudkit","relay"], or ["cloudkit"] with no relay origin); nil = the
	// hosted relay alone (a headless host, the test mode).
	Transports []string
	// Desktop is a desktop host's live mode (resolveDesktop): the gate, the
	// identity store and the CloudKit bridge. nil on every other hub.
	Desktop *Desktop
	// RelayOnlyRules turns on spec §7.3's rules of a headless hub (the live
	// mode sets it; FromEnv's test mode leaves it off): with no paying phone
	// in the account state the hub pauses — it publishes nothing, applies no
	// action and writes no echo or control, keeps its state and local work,
	// and goes on pairing — and resumes when a paying phone is back. The
	// transport must have the relay's get_account_state.
	RelayOnlyRules bool
	// The AI chat from the phone (iPhone chat §4.5), set by the daemon:
	// ChatEngine is the daemon's chat engine (unified chat §4: started
	// before the hub, stopped after it; nil = chat off, runner_down; its AI
	// titles and preferred provider are its own config); ChatTools approves
	// the chat's actions and runs the ones no chat session runs (nil = a
	// registry with no tools).
	ChatEngine *chatengine.Engine
	ChatTools  *tools.Registry
	// ChatRouting reads the routing pill's catalog for the chat_list record
	// (unified chat T17): the providers, their pair and capability rows and
	// the routing status, read on every build. nil leaves `routing` out.
	ChatRouting func(context.Context) *chatengine.RoutingCatalog
	// Tune (nil = no Inbox Tune on the phone) runs the Tune chat's turns:
	// the daemon's binary and config (cmd/sync.go); the hub serves the
	// tune_* kinds and the tune_feed record only with it, under MobileSync
	// allowed, beside the chat.
	Tune *TuneOptions
	// Tower is the daemon's tower (the socket's): the phone Inbox's feed
	// (inbox.feed) and writes (inbox.act, as the hub) go through it. nil =
	// no Inbox on the phone and no inbox capability in the heartbeat.
	Tower *tower.Tower
	// SessionTitle names a session the phone started without a target after
	// its brief (the daemon's `terminal title` code, #2720): only over the
	// provisional title, an owner call. nil = the hub names none (the Mac's
	// title poll does once the session is opened there).
	SessionTitle func(ctx context.Context, sessionID int64, brief string) error
	// SessionClose is the daemon's session cleanup for a phone close
	// (session_close, phone session close spec §4.1): the hub has stopped
	// the agent and marked the row; this runs the same cleanup as the
	// Desktop's auto cleanup and returns what it kept. The hub fills Live and
	// LiveNow from the session host. nil = session_close is not registered
	// and the phone hides Close.
	SessionClose func(ctx context.Context, r handlers.CloseRequest) (handlers.CloseResult, error)
	// Watchman is the hand-over to Watchman from the phone: the daemon's
	// workspace and wake-ups. nil = the watchman_* kinds are refused.
	Watchman *handlers.WatchmanDeps
	// Activity reads what a session's agent does at the moment, for the
	// progress the phone gets; the slice redacts it. nil = no Now.
	Activity watchmangoal.ActivityFunc
	// AgentEnv is where the session chat finds the agents' transcripts and,
	// for one read through its CLI, the binary (zero = the modules' defaults).
	AgentEnv harness.Env
	// PlanUsageEnabled reads the plan limits setting and UsageSpend builds
	// the AI spend, for the usage slice (#2819). nil = enabled / no spend.
	PlanUsageEnabled func() (bool, error)
	UsageSpend       func(ctx context.Context, now time.Time) (sources.UsageSpend, error)
	// MacLoad measures this Mac's load, for the mac_load slice (nil = none).
	MacLoad *macload.Service
	// AOHRelay, when set, lends the running hub's relay transport to the
	// always-on hub's host runner in this process (aoh_relay.go).
	AOHRelay *AOHRelay
	// PhoneCounter and PhoneScope are the daemon's late-bound phone facts
	// its tower's notifications.get reports (nil = none to set). While a hub
	// runs, PhoneCounter counts its linked phones and PhoneScope says
	// whether its MobileSync mode is workbench_only; a stopped hub sets them
	// back to 0 and false. A mode change restarts the hub, so the new run
	// sets the scope before its first publish and the notification_settings
	// record is republished with it.
	PhoneCounter *notify.PhoneCounter
	PhoneScope   *notify.PhoneScope

	// Test seams (zero = production).
	newTransport func(ctx context.Context, id identity.Identity, st *state.Store, zones []string) (transport.Transport, error)
	httpClient   *http.Client // the relay client's and the attachments' (nil = their own)
	openStore    func(dir string) (*state.Store, error)
	report       func(Status)
	peerUID      func(net.Conn) (int, error) // nil = unixPeerUID
	// listen binds the control socket (nil = listenControl). A test in a
	// synctest bubble hands an in-memory listener: a goroutine in a real
	// Accept is not durably blocked and would stop the bubble's clock.
	listen       func(path string) (net.Listener, error)
	mobileSync   func() string
	lockRetry    time.Duration
	lockWindow   time.Duration
	checkEvery   time.Duration
	passEvery    time.Duration
	linkEvery    time.Duration
	writeTimeout time.Duration
	pairQueue    int // events one pairing stream may have waiting (0 = pairQueue)
	trace        func(step string)
	onPass       func()              // called as a mailbox pass starts
	reportFetch  sources.ReportFetch // nil = the in-process report
	gitFetch     sources.GitFetch    // nil = the in-process git status
	laneBackstop time.Duration       // 0 = laneBackstop
	// running is the process's running actions (nil = a new set).
	running   *handlers.Running
	runnerGap time.Duration // 0 = the runners' standard 5 s
	liveEvery time.Duration // 0 = livenessEvery
	away      platform.Away // nil = platform.NewAway(), the console's state
	// payTimer is the PayingWatch's poll timer (nil = a real one).
	payTimer func(time.Duration) (<-chan time.Time, func())
	// soonTimer is the link check's short retry after a link change (nil =
	// a real one).
	soonTimer func(time.Duration) (<-chan time.Time, func())
	// passTicker is the worker's mailbox pass ticker (nil = a real one).
	passTicker func(time.Duration) (<-chan time.Time, func())
	// staleAfter is the stale check's delay after a Desktop heartbeat (0 =
	// staleCheckAfter); published sees every publishSoon (nil = none).
	staleAfter time.Duration
	published  func(kinds []slices.Kind)
	// afterFreshRead runs between the heartbeat freshness read and its
	// caching (nil = none).
	afterFreshRead func()
	// started sees each hub runtime once it runs (nil = none).
	started func(h *hubRuntime)
	// switcherRun runs a desktop host's switcher loop (nil = sw.Run).
	switcherRun func(ctx context.Context, sw *switcher.Switcher) error
}

// staleCheck is the stale check's delay after a Desktop heartbeat.
func (o Options) staleCheck() time.Duration {
	if o.staleAfter > 0 {
		return o.staleAfter
	}
	return staleCheckAfter
}

func (o Options) withDefaults() Options {
	if o.Clock == nil {
		o.Clock = time.Now
	}
	if o.openStore == nil {
		o.openStore = state.Open
	}
	if o.peerUID == nil {
		o.peerUID = unixPeerUID
	}
	if o.listen == nil {
		o.listen = listenControl
	}
	if o.mobileSync == nil {
		o.mobileSync = policy.MobileSync
	}
	if o.newTransport == nil {
		o.newTransport = o.relayTransport
	}
	if o.lockRetry <= 0 {
		o.lockRetry = lockRetry
	}
	if o.lockWindow <= 0 {
		o.lockWindow = lockWindow
	}
	if o.checkEvery <= 0 {
		o.checkEvery = checkEvery
	}
	if o.passEvery <= 0 {
		o.passEvery = passEvery
	}
	if o.linkEvery <= 0 {
		o.linkEvery = linkEvery
	}
	if o.soonTimer == nil {
		o.soonTimer = realTimer
	}
	if o.passTicker == nil {
		o.passTicker = realTicker
	}
	if o.writeTimeout <= 0 {
		o.writeTimeout = controlWriteTimeout
	}
	if o.pairQueue <= 0 {
		o.pairQueue = pairQueue
	}
	return o
}

// FromEnv reads the phase-1 switch. ok is false with a nil error when
// WATCHTOWER_HUB_DIR is unset (the hub is simply not configured). Every
// refusal is an error and leaves the dir untouched: a relative dir, the
// Swift hub's dir or anything below it, a workspace that is not the
// daemon's active one or not named hubtest-*, or no relay origin.
func FromEnv(cfg *config.Config, database *db.DB) (Options, bool, error) {
	dir := os.Getenv(EnvHubDir)
	if dir == "" {
		return Options{}, false, nil
	}
	if err := checkDir(dir); err != nil {
		return Options{}, false, err
	}
	ws := os.Getenv(EnvTestWorkspace)
	if cfg == nil || ws == "" || ws != cfg.ActiveWorkspace || !strings.HasPrefix(ws, TestWorkspacePrefix) {
		return Options{}, false, ErrNotTestWorkspace
	}
	origin := os.Getenv(EnvRelayOrigin)
	if u, err := url.Parse(origin); origin == "" || err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return Options{}, false, ErrNoRelayOrigin
	}
	dir = filepath.Clean(dir)
	return Options{Dir: dir, RelayOrigin: origin, RecordingsDir: filepath.Join(dir, "recordings"), DB: database,
		SessionStart: sessionstart.Deps{Socket: os.Getenv(sessionhost.SocketEnv)}}, true, nil
}

// checkDir refuses a relative dir and the Swift hub's <AppSupportDir>/MobileHub
// or anything below it (symlinks resolved as far as the path exists).
func checkDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return ErrDirNotAbsolute
	}
	support, err := config.AppSupportDir()
	if err != nil {
		return fmt.Errorf("hub: locating the app support dir: %w", err)
	}
	swift := resolvePath(filepath.Join(support, "MobileHub"))
	d := resolvePath(dir)
	if d == swift || strings.HasPrefix(d, swift+string(filepath.Separator)) {
		return ErrSwiftHubDir
	}
	return nil
}

// resolvePath cleans p and resolves symlinks in its longest existing prefix.
func resolvePath(p string) string {
	p = filepath.Clean(p)
	rest := ""
	for cur := p; ; {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

// Run is the hub until ctx ends: lock → state → (when on) identity →
// keyring → transport → link, processor and publisher. The lock is retried
// every second for 30 s, then once per CycleTick; meanwhile the status reads
// starting/locked. An unreadable sidecar keeps the hub off, says so in the
// status and returns ErrSidecarUnreadable. Run releases the lock when it
// returns; on ctx's end it returns nil.
func Run(ctx context.Context, o Options) error {
	o = o.withDefaults()
	if err := checkDir(o.Dir); err != nil {
		return err
	}
	s := &supervisor{o: o, run: newRunID(), wake: make(chan struct{}, 1), running: o.running, unfinished: handlers.NewUnfinished(), pairs: map[*pairListener]bool{}, watches: map[*pairListener]bool{}}
	if s.running == nil {
		s.running = handlers.NewRunning()
	}
	o.AOHRelay.attach(s)
	defer o.AOHRelay.attach(nil)
	for {
		if o.Desktop != nil && !s.awaitDesktop(ctx) {
			// Never two hubs: no lock was taken and no sidecar opened.
			s.setStatus(Status{State: StateOff})
			return nil
		}
		regate, err := s.runLocked(ctx)
		if !regate {
			return err
		}
		// A desktop host's Swift state waits for its adoption again: the
		// lock and the sidecar are let go (the adoption needs them).
	}
}

// runLocked is Run with the hub lock: the store, the control socket and the
// reconcile loop until ctx ends (nil), or until a desktop host's gate closes
// again (regate true: the hub, the socket, the sidecar and the lock are let
// go first).
func (s *supervisor) runLocked(ctx context.Context) (regate bool, err error) {
	o := s.o
	lock, err := s.acquire(ctx)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return false, nil
		}
		return false, err
	}
	defer func() { _ = lock.Release() }()
	s.locked = true
	defer func() { s.locked = false }()
	st, err := o.openStore(o.Dir)
	// Opening the sidecar re-points this process's dblock.jsonl sink: the
	// daemon's stays its database's.
	keepLockMetrics(o.DB)
	if err != nil {
		s.setStatus(Status{State: StateOff, Reason: ReasonSidecarUnreadable})
		log.Printf("hub: off (%s)", ReasonSidecarUnreadable)
		return false, fmt.Errorf("%w: %w", ErrSidecarUnreadable, err)
	}
	defer func() { _ = st.Close() }()
	s.st = st
	if err := s.markImpl(); err != nil {
		s.setStatus(Status{State: StateOff, Reason: ReasonSidecarUnreadable})
		log.Printf("hub: off (%s)", ReasonSidecarUnreadable)
		return false, fmt.Errorf("%w: %w", ErrSidecarUnreadable, err)
	}
	cctx, cancelControl := context.WithCancel(ctx)
	defer cancelControl()
	stopControl := s.serveControl(cctx)
	defer stopControl()
	defer s.stopStaleCheck()
	defer s.setStatus(Status{State: StateOff})

	tick := time.NewTicker(o.checkEvery)
	defer tick.Stop()
	for {
		if s.desktopRegate() {
			s.stopHub(nil)
			log.Printf("hub: off (%s): a Swift hub's state waits for its adoption", ReasonAwaitingAdoption)
			return true, nil
		}
		s.reconcile(ctx)
		select {
		case <-ctx.Done():
			s.stopHub(nil)
			return false, nil
		case <-s.wake:
		case <-tick.C:
		case <-o.CycleTick:
			s.cycle()
		}
	}
}

// supervisor is one Run: the lock, the store, the running hub (nil while
// off) and the control socket's pairing listeners.
type supervisor struct {
	o      Options
	run    string
	st     *state.Store
	locked bool
	wake   chan struct{}
	// running is the phone actions still running past their deadline,
	// handed from a stopped hub to the next one in this process (#2572).
	running *handlers.Running
	// unfinished is the typed phone lines whose end was not stored, kept
	// across the hubs this Run starts (#2573).
	unfinished *handlers.Unfinished

	// hubMu: the control handlers hold it for reading while they use the
	// running hub; starting and stopping take it for writing.
	hubMu sync.RWMutex
	hub   *hubRuntime
	// offlineMu runs the offline link decisions (no hub runs) one at a
	// time, as the running hub's center does.
	offlineMu sync.Mutex

	// Only Run's goroutine touches these.
	nextStart time.Time
	backoff   time.Duration
	failure   string
	// held is why a desktop host's hub waits to start ("" = it does not):
	// a v1 session host answers. laterLogged: the later MobileHub/ line was
	// logged.
	held        string
	laterLogged bool
	// nextWipe: a desktop host's stopped policy wipe (which starts the
	// bridge) is not tried again before it.
	nextWipe time.Time
	// The owner's off wipe (off_delete.go): its last try, whether it left
	// published records, and when the stopped retry may run again.
	offDeleteAt     time.Time
	offDeleteFailed bool
	nextOffWipe     time.Time
	// offWipeBackoff: the wait before the next stopped retry, doubling while
	// tries leave records (offWipeRetry .. offWipeMaxBackoff); readLogged:
	// a failed read of what is left was logged in this streak.
	offWipeBackoff    time.Duration
	offWipeReadLogged bool
	// offUnlinkLogged: a failed unlink of the phones at the owner's off was
	// logged in this streak (unlinkForOff).
	offUnlinkLogged bool
	// v1 is the last v1 session-host probe's answer (v1Known: probed in
	// this daemon cycle; the cycle's tick forgets it).
	v1, v1Known bool

	statusMu sync.Mutex
	status   Status

	// pairMu guards the pairing streams and the desktop_watch streams.
	pairMu  sync.Mutex
	pairs   map[*pairListener]bool
	watches map[*pairListener]bool
	// pairSeq numbers the pairing streams (pairListener.token).
	pairSeq atomic.Uint64

	// view is the Desktop's last desktop_view (in memory only).
	view desktopViewBox
}

func newRunID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// poke wakes Run's loop.
func (s *supervisor) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// acquire takes the hub lock, retrying every lockRetry within lockWindow,
// then once per CycleTick.
func (s *supervisor) acquire(ctx context.Context) (*state.Lock, error) {
	started := time.Now()
	waiting := false
	for {
		l, err := state.AcquireLock(s.o.Dir)
		if err == nil {
			return l, nil
		}
		if !errors.Is(err, state.ErrLocked) {
			return nil, fmt.Errorf("hub: taking the hub lock: %w", err)
		}
		if !waiting {
			waiting = true
			s.setStatus(Status{State: StateStarting, Reason: ReasonLocked})
			log.Printf("hub: starting (%s)", ReasonLocked)
		}
		var (
			retry <-chan time.Time
			timer *time.Timer
		)
		if time.Since(started) < s.o.lockWindow {
			timer = time.NewTimer(s.o.lockRetry)
			retry = timer.C
		}
		select {
		case <-ctx.Done():
		case <-retry:
		case <-s.o.CycleTick:
		}
		if timer != nil {
			timer.Stop()
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
}

// markImpl records hub_impl = go on the first start.
func (s *supervisor) markImpl() error {
	if _, ok, err := s.st.Meta(state.MetaHubImpl); err != nil || ok {
		return err
	}
	return s.st.SetMeta(state.MetaHubImpl, "go")
}

// enabled reads the owner's switch.
func (s *supervisor) enabled() (bool, error) {
	v, _, err := s.st.Meta(state.MetaEnabled)
	return v == "1", err
}

// reconcile brings the hub in line with the switch and the policy.
func (s *supervisor) reconcile(ctx context.Context) {
	mode := s.o.mobileSync()
	on, err := s.enabled()
	if err != nil {
		log.Printf("hub: reading the switch failed (%s)", errClass(err))
		return
	}
	name := s.hostName()
	want := on && mode != policy.MobileOff
	hadHub := s.hub != nil
	if h := s.hub; h != nil && (!want || h.mode != mode || h.name != name) {
		switch {
		case mode == policy.MobileOff:
			// Also while paused: deleting published data is the safe direction.
			s.stopHub(keepNothing)
		case !on:
			s.ownerOff()
		case mode == policy.MobileWorkbenchOnly && h.mode != mode:
			s.stopHub(workbenchOnly)
		default:
			s.stopHub(nil)
		}
	}
	if s.hub == nil && on && mode == policy.MobileOff {
		s.wipeStopped(ctx)
	}
	if s.hub == nil && !on {
		s.unlinkForOff() // ask #956: the owner's off unlinks the phones
	}
	if s.hub == nil && !on && mode != policy.MobileOff && !time.Now().Before(s.nextOffWipe) {
		s.retryOffWipe(ctx)
	}
	if !want || s.hub != nil {
		s.held = ""
	}
	if s.hub != nil {
		s.hub.followMacLoad()
	}
	s.laterMobileHub()
	if want && s.hub == nil && !time.Now().Before(s.nextStart) {
		if s.held = s.desktopHold(ctx); s.held == "" {
			if hadHub {
				// The stopped run's relay facts must not stay in the status
				// while the new runtime's start waits on its first account read.
				s.refreshStatus(mode, on)
			}
			s.startHub(ctx, mode, name)
		}
	}
	s.refreshStatus(mode, on)
}

// cycle is the daemon cycle's tick: the running hub does its housekeeping.
func (s *supervisor) cycle() {
	s.v1Known = false
	if h := s.hub; h != nil {
		h.kick(h.houseKick)
	}
}

// startHub starts the hub; a failure is retried after a growing backoff.
func (s *supervisor) startHub(ctx context.Context, mode, name string) {
	h, err := newHubRuntime(ctx, s, mode, name)
	if err != nil {
		s.failure = startFailure(err)
		s.backoff = min(max(2*s.backoff, time.Second), startBackoffMax)
		s.nextStart = time.Now().Add(s.backoff)
		log.Printf("hub: start failed (%s), retried in %s", s.failure, s.backoff)
		return
	}
	s.failure, s.backoff, s.nextStart = "", 0, time.Time{}
	h.aohLink = loadAOHLink(s.o.Dir)
	s.hubMu.Lock()
	s.hub = h
	s.hubMu.Unlock()
	if s.o.started != nil {
		s.o.started(h)
	}
	log.Printf("hub: running (hub %s, %s)", h.kr.HubID(), h.tr.Kind())
}

// stopHub stops the running hub; with keep set it first deletes from the
// data zone every published record whose kind keep refuses.
func (s *supervisor) stopHub(keep func(slices.Kind) bool) {
	s.hubMu.Lock()
	h := s.hub
	s.hub = nil
	s.hubMu.Unlock()
	if h != nil {
		h.stop(keep)
		log.Printf("hub: stopped")
	}
}

// wipeStopped deletes what an earlier run published while the policy is off
// and the owner's switch on: once, since a wipe leaves no published record.
func (s *supervisor) wipeStopped(ctx context.Context) {
	published, err := publishedRecords(s.st, func(slices.Kind) bool { return false })
	if err != nil {
		log.Printf("hub: policy off: reading what was published failed (%s)", errClass(err))
		return
	}
	if len(published) == 0 {
		return
	}
	if s.o.Desktop != nil {
		// A bridge is started for it: not more often than wipeRetry.
		if time.Now().Before(s.nextWipe) {
			return
		}
		s.nextWipe = time.Now().Add(wipeRetry)
		s.wipeStoppedDesktop(ctx, published)
		return
	}
	id, err := loadIdentity(s.o.Dir)
	if err != nil {
		log.Printf("hub: policy off: wipe skipped (%s)", errClass(err))
		return
	}
	defer id.Zero()
	tr, err := s.o.newTransport(ctx, id, s.st, nil)
	if err != nil {
		log.Printf("hub: policy off: wipe deferred (%s)", startFailure(err))
		return
	}
	defer closeTransport(tr)
	wipe(ctx, s.st, tr, dataZoneOf(id), published)
}

// hostName is the name the hub shows phones: hub_meta.display_name, else
// the host name up to its first '.' (pi-acme.local shows as pi-acme).
func (s *supervisor) hostName() string {
	v, ok, err := s.st.Meta(state.MetaDisplayName)
	if err != nil {
		log.Printf("hub: reading the display name failed (%s): the host name is used", errClass(err))
	}
	if ok && v != "" {
		return v
	}
	return shortHostName(os.Hostname)
}

// shortHostName is hostname() up to its first '.', or "Watchtower hub" when
// it fails or is empty.
func shortHostName(hostname func() (string, error)) string {
	n, err := hostname()
	if err != nil {
		return "Watchtower hub"
	}
	if n, _, _ = strings.Cut(n, "."); n == "" {
		return "Watchtower hub"
	}
	return n
}

// refreshStatus writes the status from the switch, the policy and the hub.
func (s *supervisor) refreshStatus(mode string, on bool) {
	st := Status{State: StateOff}
	impl, _, implErr := s.st.Meta(state.MetaHubImpl)
	hubID, _, idErr := s.st.Meta(state.MetaHubID)
	devices, devErr := s.st.Devices()
	if err := errors.Join(implErr, idErr, devErr); err != nil {
		log.Printf("hub: reading the status facts failed (%s)", errClass(err))
	}
	st.Impl, st.HubID, st.Phones = impl, hubID, len(devices)
	adoption, ident, sw, err := statusFacts(s.st, s.o.Desktop != nil)
	if err != nil {
		log.Printf("hub: reading the status facts failed (%s)", errClass(err))
	}
	st.Adoption, st.Identity, st.SwitchedAt, st.SwitchedBy = adoption, ident, sw.switchedAt, sw.switchedBy
	switch h := s.hub; {
	case mode == policy.MobileOff:
		st.Reason = ReasonPolicyOff
	case !on:
		st.Reason = ReasonDisabled
		st.OffDelete = s.offDeleteStatus()
	case h == nil && s.held != "":
		st.Reason = s.held
	case h == nil && s.failure == ReasonSidecarUnreadable:
		st.Reason = s.failure
	case h == nil:
		st.State, st.Reason = StateStarting, s.failure
	default:
		st.State, st.Reason = StateRunning, h.reason()
		if h.isPaused() || h.iCloudPaused() {
			st.State = StatePaused
		}
		// The transport comes from the switch's snapshot when there is one, so
		// it matches the attribution; the refusals and paying read the same
		// kind, so the status never mixes two transports.
		kind := h.tr.Kind()
		if h.sw != nil && sw.kind != "" {
			kind = transport.Kind(sw.kind)
		}
		st.RelayDeviceID, st.Transport = h.relayID, string(kind)
		st.Bridge = h.bridgeState()
		st.CloudKit = h.cloudKitStatus()
		st.Relay, st.PayingPhones, st.MailboxFullPhones, st.ApnsFailures = h.relayFacts(kind, devices, devErr == nil)
	}
	s.setStatus(st)
}

// setStatus records the status: the file gets it unless this Run waits for
// the lock while another live run's status is there; the report hook then
// sees every one (after the file, so a reader that saw it reads it there).
func (s *supervisor) setStatus(st Status) {
	st.Dir, st.Host, st.Mode = s.o.Dir, string(s.o.Host), string(s.o.Mode)
	if d := s.o.Desktop; d != nil && st.Bridge == "" && !d.hasBridge() {
		st.Bridge = BridgeUnavailable // also while the hub is off
	}
	st.CloudKit.Signed = s.o.Desktop != nil && signedBuild(st)
	st = st.withLists()
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	if reflect.DeepEqual(st, s.status) {
		return
	}
	s.status = st
	if s.locked || !s.otherLiveStatus() {
		if err := writeStatusRun(s.o.Dir, st, s.run); err != nil {
			log.Printf("hub: writing the status failed (%s)", errClass(err))
		}
	}
	if s.o.report != nil {
		s.o.report(st)
	}
	s.notifyDesktop(ControlAnswer{Event: EventStatus, OK: true, State: st.State, Reason: st.Reason})
}

// otherLiveStatus: the status file holds a live status of another run.
func (s *supervisor) otherLiveStatus() bool {
	f, err := readStatusFile(s.o.Dir)
	return err == nil && f.State != StateOff && f.Run != s.run && processAlive(f.PID)
}

// errClass is an error's class for a log line, never its text.
func errClass(err error) string {
	for _, c := range []struct {
		err   error
		class string
	}{
		{context.Canceled, "canceled"}, {context.DeadlineExceeded, "timeout"},
		{relay.ErrRelayInternal, "relay_internal"},
		{transport.ErrUnavailable, "unavailable"}, {transport.ErrForbidden, "forbidden"},
		{transport.ErrEntitlementInactive, "entitlement_inactive"}, {transport.ErrRateLimited, "rate_limited"},
		{transport.ErrTokenExpired, "token_expired"}, {transport.ErrUnsupportedVersion, "unsupported_version"},
		{transport.ErrNotVouched, "not_vouched"},
		{identity.ErrSealedKeyUnreadable, "sealed_key_unreadable"}, {identity.ErrInsecureMode, "insecure_mode"},
		{identity.ErrKeysUnavailable, "keys_unavailable"}, {state.ErrNoDevice, "no_device"},
		{sessionhost.ErrRunDirUnusable, "run_dir_unusable"}, {cloudkit.ErrBridgeRefused, "bridge_refused"},
		{transport.ErrUnsupportedZone, "unsupported_zone"}, {link.ErrOwnerUnreadable, "owner_unreadable"},
	} {
		if errors.Is(err, c.err) {
			return c.class
		}
	}
	if c := relay.CodeClass(err); c != "" {
		return c
	}
	return "other"
}

// startFailure is the status reason of a failed start.
func startFailure(err error) string {
	switch {
	case errors.Is(err, ErrSidecarUnreadable):
		return ReasonSidecarUnreadable
	case errors.Is(err, ErrStartFailed):
		return ReasonStartFailed
	case errors.Is(err, transport.ErrNotVouched):
		return ReasonNotVouched
	case errors.Is(err, transport.ErrForbidden), errors.Is(err, transport.ErrEntitlementInactive):
		return ReasonNotAdmitted
	default:
		return ReasonRelayUnreachable
	}
}
