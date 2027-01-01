package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"watchtower/internal/chatengine"
	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/hub/logreason"
	"watchtower/internal/hub/slices"
	"watchtower/internal/hub/slices/sources"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/wire"
	"watchtower/internal/inboxfeed"
	"watchtower/internal/macload"
	"watchtower/internal/policy"
	"watchtower/internal/sessioncleanup"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionstart"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// transcriptAssetDir is meeting_transcript's own staging dir inside the
// sealer's asset dir (the relay uploads only files under that): the
// source's first call sweeps every *.asset in it, so nothing else may live
// there.
const transcriptAssetDir = "transcripts"

// hostWarmBudget bounds the start's first reach of session-host.
const hostWarmBudget = 10 * time.Second

// reportKinds is what a stored report or summary changes: the report, its
// timeline milestones and the terminal_session record's report_* fields.
var reportKinds = []slices.Kind{"session_report", "session_timeline", "terminal_session"}

// watchBusy is the dedicated read handle's busy timeout: one data_version
// read never waits longer for a lock.
const watchBusy = time.Second

// errNoSessionHost answers a session action on a hub with no session-host
// socket.
var errNoSessionHost = errors.New("hub: no session host")

// noSessionHost is the SessionPort of a hub given no session-host socket
// (Options.SessionStart.Socket ""; phase 1 never falls back to the
// Desktop's host): no session is live, and starting, typing into or stopping
// one fails.
type noSessionHost struct{}

var _ handlers.Hostless = noSessionHost{}

func (noSessionHost) Live(context.Context, int64) (handlers.LiveRun, bool, error) {
	return handlers.LiveRun{}, false, nil
}

func (noSessionHost) Deliver(context.Context, handlers.DeliverRequest) (handlers.DeliverResult, error) {
	return handlers.DeliverResult{}, errNoSessionHost
}

func (noSessionHost) Interrupt(context.Context, int64, uint64) error { return errNoSessionHost }

func (noSessionHost) Start(context.Context, handlers.StartRequest) (handlers.StartResult, error) {
	return handlers.StartResult{}, errNoSessionHost
}

func (noSessionHost) Stop(context.Context, int64) error { return errNoSessionHost }

func (noSessionHost) StopLaunch(context.Context, int64, uint64) error { return errNoSessionHost }

// Hostless marks this port as a tower with no session host (handlers.Hostless).
func (noSessionHost) Hostless() {}

// wiring is the database part of a running hub (Plan 1b): the sources and
// their runners, the action handlers, the data_version watch on its own read
// handle and the session-state lane.
type wiring struct {
	set      *sources.Set
	handlers *handlers.Handlers
	lane     *stateLane
	watch    *slices.ChangeWatch
	watchDB  *db.DB
	// watchConnClose returns the watch's connection to its handle.
	watchConnClose func() error
	watchErr       error // why there is no watch (logged at start)
	// seed is the report runner's Seed; seeded is closed once it succeeded.
	seed   func(context.Context) error
	seeded chan struct{}
	// port is the real session port the wiring built (nil when Options
	// carried one, or no socket); closed with the wiring.
	port *sessionstart.Port
	// live is the sources' liveness over the port's host list (nil when the
	// port cannot list: nothing is live).
	live *liveness
	// away nudges the work alerts when the owner leaves the Mac.
	away *awayWatch
	// notify is the owner's notification rules for the phone: the work
	// alerts, the chat_answer pushes and the pusher's away input read it.
	notify *notifyRule
	// chat is the daemon's chat engine (Options.ChatEngine; nil = chat off,
	// runner_down). The hub uses it and never closes it: the daemon stops
	// it after the hub.
	chat *chatengine.Engine
	// chatTimer republishes what only time changes (nil under
	// workbench_only).
	chatTimer *chatTimer
	chatPush  *chatPushWatch
	// macLoad is the mac_load slice and macLoadTimer its loop (nil without
	// Options.MacLoad or a database file); macLoadOn is what followMacLoad
	// saw last.
	macLoad      *sources.MacLoad
	macLoadTimer *macLoadTimer
	macLoadOn    bool
	// tune runs the Inbox Tune chat's turns (nil = no Tune: Options.Tune
	// unset, not MobileSync allowed, or no database file).
	tune *tuneRunner
	// bg is the chat's background work (turn-end pushes, approved actions'
	// applies), started only through spawn: bgClosed, set under bgMu at
	// close, refuses new work so no Add ever races the close's Wait. An
	// apply runs to its end within chatBackgroundBudget.
	bgMu     sync.Mutex
	bgClosed bool
	bg       sync.WaitGroup
	// titles is the context of the session titles' model calls (#2720),
	// cancelled by close before it waits for the background work.
	titles       context.Context
	cancelTitles context.CancelFunc
}

// sessionTitleBudget bounds one session title's model call (a light-tier
// call takes seconds; a stuck CLI must not hold the hub's background).
const sessionTitleBudget = 2 * time.Minute

// nameSession is handlers.Deps.NameSession over title: on the tracked
// background, bounded, a failure logged (the provisional title stays).
func (w *wiring) nameSession(title func(ctx context.Context, sessionID int64, brief string) error) func(int64, string) {
	if title == nil {
		return nil
	}
	return func(sessionID int64, brief string) {
		started := w.spawn(func() {
			ctx, cancel := context.WithTimeout(w.titles, sessionTitleBudget)
			defer cancel()
			if err := title(ctx, sessionID, brief); err != nil {
				log.Printf("hub: session %d keeps its provisional title (%s)", sessionID, logreason.With("title", err))
			}
		})
		if !started {
			log.Printf("hub: session %d started while the hub stops: it keeps its provisional title", sessionID)
		}
	}
}

// chatBackgroundBudget bounds the hub stop's wait for the chat's background
// work (an approved action's apply, a cancelled title): as the runner's
// close, the stop never waits longer.
const chatBackgroundBudget = 30 * time.Second

// spawn runs work on its own goroutine, tracked for the close; false once
// the wiring is closing (work does not run).
func (w *wiring) spawn(work func()) bool {
	w.bgMu.Lock()
	defer w.bgMu.Unlock()
	if w.bgClosed {
		return false
	}
	w.bg.Add(1)
	go func() {
		defer w.bg.Done()
		work()
	}()
	return true
}

// stopBackground refuses new background work and waits for what runs, at
// most budget (close cancels the titles first).
func (w *wiring) stopBackground(budget time.Duration) {
	w.bgMu.Lock()
	w.bgClosed = true
	w.bgMu.Unlock()
	done := make(chan struct{})
	go func() {
		w.bg.Wait()
		close(done)
	}()
	t := time.NewTimer(budget)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
		log.Printf("hub: the chat's background work did not end within %s: stopping without it", budget)
	}
}

// Seed retry at start: 1 s doubling to 10 s.
const (
	seedRetryFirst = time.Second
	seedRetryMax   = 10 * time.Second
)

// errNotSeeded skips the timeline in a publish cycle until the report runner
// is seeded (the publisher retries the kind).
var errNotSeeded = errors.New("hub: the session states are not seeded yet")

func (w *wiring) isSeeded() bool {
	select {
	case <-w.seeded:
		return true
	default:
		return false
	}
}

// trySeed runs Seed once; true (and seeded closed) when it succeeded.
func (w *wiring) trySeed(ctx context.Context) bool {
	if w.isSeeded() {
		return true
	}
	if err := w.seed(ctx); err != nil {
		log.Printf("hub: seeding the session states failed (%s)", errClass(err))
		return false
	}
	close(w.seeded)
	return true
}

// gatedSource is a source whose Items fail until ready: the timeline's first
// read waits for the report runner's Seed.
type gatedSource struct {
	slices.Source
	ready func() bool
}

func (g gatedSource) Items(ctx context.Context) ([]slices.Item, error) {
	if !g.ready() {
		return nil, errNotSeeded
	}
	return g.Source.Items(ctx)
}

// eventDeps gives the handlers the hub's own ways out: what the Desktop is
// told, and the slices published at once.
func (h *hubRuntime) eventDeps(deps *handlers.Deps) {
	deps.RecordingQueued = func(uploadID string) {
		h.sup.notifyDesktop(ControlAnswer{Event: EventRecordingQueued, OK: true, UploadID: uploadID})
	}
	// A headless host has no Desktop watching: nobody hears it.
	deps.BringForward = func(workbenchID, sessionID int64) {
		h.sup.notifyDesktop(ControlAnswer{Event: EventBringForward, OK: true, WorkbenchID: workbenchID, SessionID: sessionID})
	}
	deps.SessionClosed = func(workbenchID, sessionID int64) {
		h.sup.notifyDesktop(ControlAnswer{Event: EventSessionClosed, OK: true, WorkbenchID: workbenchID, SessionID: sessionID})
	}
	deps.NudgeSlices = func(kinds []string) {
		if h.pub != nil {
			h.pub.PublishNow(toKinds(kinds)...)
		}
	}
}

// buildWiring builds the sources over o.DB in mode and registers the
// handlers on d. publishSoon is the publisher's (set after the sources are
// built); lateEcho the processor's. Nothing runs yet (start does that).
func (h *hubRuntime) buildWiring(o Options, st *state.Store, mode string, d *actions.Dispatcher,
	lateEcho func(context.Context, actions.Request, actions.Outcome) error,
) (*wiring, error) {
	w := &wiring{}
	w.titles, w.cancelTitles = context.WithCancel(context.Background())
	// An open_existing start never reopens a session in the Desktop's Undo
	// batch (PROJ-17), as the published sessions leave it out.
	o.SessionStart.Hidden = func() map[int64]bool {
		hidden, _ := h.sup.desktopView()
		return hidden
	}
	port, err := w.sessionPort(context.Background(), o)
	if err != nil {
		return nil, err
	}
	// The sources see the same host list the handlers' Live reads; a port
	// that cannot list (no session host) leaves nothing live.
	var live func() sources.Liveness
	if l, ok := port.(runLister); ok {
		w.live = newLiveness(l, h.phoneLinked, o.liveEvery, func() { h.publishSoon(livenessKinds...) })
		live = w.live.get
	}
	away := o.awayInput()
	w.notify = newNotifyRule(o.DB)
	w.away = &awayWatch{away: away, active: h.phoneLinked, nudge: func() { h.publishSoon(slices.KindAskAlert) }}
	home, _ := os.UserHomeDir()
	watches := handlers.NewChatWatchRegistry()
	// The daemon's chat engine first: the chat sources read it and the
	// chat handlers call it.
	dbPath, _ := mainFile(context.Background(), o.DB)
	w.chat = h.useChatEngine(o, w.spawn)
	var chatReader sources.ChatReader
	if w.chat != nil {
		chatReader = w.chat
	}
	var tune *sources.TuneFeedOptions
	if o.Tune != nil && mode == policy.MobileAllowed && dbPath != "" {
		w.tune = newTuneRunner(tuneRunnerConfig{
			Exe: o.Tune.Exe, Workspace: o.Tune.Workspace, Config: o.Tune.Config, DBPath: dbPath, Provider: o.Tune.Provider,
			Spawn: w.spawn, Publish: func() { h.publishSoon(slices.KindTuneFeed) }, Now: o.Clock, Devices: st,
			Ended: func() { w.handlers.WakeTakenTurns() }, Latency: st.AddLatencySamples,
		})
		tune = &sources.TuneFeedOptions{
			Available: func() bool { on, _ := h.chatAvailable(); return on },
			LockPath:  w.tune.lockPath,
			Turns:     w.tune,
		}
	}
	clock := o.Clock
	if clock == nil {
		clock = time.Now
	}
	if o.MacLoad != nil && dbPath != "" {
		w.macLoad = sources.NewMacLoad(sources.MacLoadOptions{
			Service: o.MacLoad, Path: filepath.Join(filepath.Dir(dbPath), macload.DirName, "phone.json"),
		})
		w.macLoadTimer = &macLoadTimer{src: w.macLoad, onRelay: h.onRelay, now: clock, publish: h.publishSoon}
		w.macLoadOn = w.macLoad.On()
	}
	set, err := sources.All(sources.Config{
		DB: o.DB, Store: st, Watches: watches, Sealer: h.kr, Mode: mode, Live: live, Starting: sessionstart.Starting,
		AssetDir: filepath.Join(o.Dir, assetDirName, transcriptAssetDir),
		Home:     home, Away: away, Active: h.phoneLinked, View: h.sup.desktopView,
		Activity:       o.Activity,
		AgentEnv:       o.AgentEnv,
		OnChatChange:   func() { h.publishSoon(slices.KindSessionChat) },
		OnChatRead:     h.noteChatRead,
		OnReportChange: func() { h.publishSoon(reportKinds...) },
		OnGitChange:    func() { h.publishSoon("workbench") },
		ReportFetch:    o.reportFetch,
		GitFetch:       o.gitFetch,
		RunnerGap:      o.runnerGap,
		Now:            o.Clock,
		ChatEngine:     chatReader,
		ChatRouting:    o.ChatRouting,
		InboxFeed:      towerInboxFeed(o.Tower),
		Tune:           tune,
		Orchestrator:   &sources.OrchestratorOptions{Logf: log.Printf},

		PlanUsageEnabled: o.PlanUsageEnabled,
		UsageSpend:       o.UsageSpend,
		Notify:           w.notify,

		NotificationSettings: sources.NotificationSettingsFromTower(o.Tower),
		MacLoad:              w.macLoad,
	})
	if err != nil {
		w.close()
		return nil, err
	}
	w.set = set
	deps := handlerDeps(o, st, set, watches, h.kr, port, lateEcho)
	if h.sup != nil {
		deps.Running = h.sup.running
		deps.Unfinished = h.sup.unfinished
	}
	deps.Chat = h.chatDeps(o, w, dbPath)
	if w.macLoad != nil {
		deps.MacLoad = w.macLoad
	}
	if set.ChatWatches != nil {
		w.chatTimer = &chatTimer{
			watches: set.ChatWatches, fresh: o.DB.FreshChatLeases, grant: st.ChatGrantState,
			available: h.chatAvailable, now: clock, publish: h.publishSoon, grantMoved: h.publishPastRetry,
		}
		if w.tune != nil {
			w.chatTimer.tune, w.chatTimer.held = set.TuneWatches, w.tune.Held
		}
		w.chatPush = newChatPushWatch(o.DB.DB, set.ChatWatches, w.notify, h.onRelay, clock, h.chatPushEnqueue)
		h.chatPush.Store(w.chatPush)
	}
	h.eventDeps(&deps)
	deps.NameSession = w.nameSession(o.SessionTitle)
	deps.SessionClose = closeWithRuns(o.SessionClose, port)
	w.handlers = handlers.Register(d, deps)
	if w.chatTimer != nil {
		w.chatTimer.drain = w.handlers.DrainTakenTurns
	}

	w.lane = newStateLane(o.DB.DB, o.Clock)
	if o.laneBackstop > 0 {
		w.lane.backstop = o.laneBackstop
	}
	w.lane.held = w.handlers.RetryHeld
	w.lane.nudge = h.publishSoon
	w.seeded = make(chan struct{})
	if set.Report != nil {
		w.seed = set.Report.Seed
	} else {
		close(w.seeded)
	}
	if tl := set.Timeline; tl != nil {
		// T8 ordering: nothing observes the timeline before the report
		// runner's Seed succeeded (a failed Seed at start is retried).
		w.lane.observe = func(ctx context.Context, at time.Time) error {
			if !w.isSeeded() {
				return nil // Items observes as the fallback once seeded
			}
			return tl.Observe(ctx, at)
		}
		for i, src := range set.Sources {
			if src == slices.Source(tl) {
				set.Sources[i] = gatedSource{Source: tl, ready: w.isSeeded}
			}
		}
	}
	if set.Report != nil {
		w.lane.changed = append(w.lane.changed, set.Report.SessionStateChanged)
	}
	if set.Git != nil {
		w.lane.changed = append(w.lane.changed, set.Git.SessionStateChanged)
	}
	if set.Chat != nil {
		// A changed session state reads its watched chat at once.
		w.lane.changedSessions = append(w.lane.changedSessions, func(ids []int64) {
			for _, id := range ids {
				set.Chat.Kick(id)
			}
		})
	}
	return w, nil
}

// handlerDeps is what the handlers run against. Windows, ChatWatches and
// Reports are all set (a nil one would answer applied and do nothing), and
// so are the sealer of held lines and the processor's late echo.
func handlerDeps(o Options, st *state.Store, set *sources.Set, watches handlers.ChatWatches, sealer handlers.LocalSealer,
	port handlers.SessionPort, lateEcho func(context.Context, actions.Request, actions.Outcome) error,
) handlers.Deps {
	deps := handlers.Deps{
		DB: o.DB, Store: st, Sessions: port, RecordingsDir: o.RecordingsDir, Clock: o.Clock, Policy: o.mobileSync,
		ChatWatches: watches, Sealer: sealer, LateEcho: lateEcho, ServerHost: hubKindOf(o.Desktop) == wire.HubKindServer,
		Answerer:   o.Answerer,
		Tower:      o.Tower,
		Watchman:   o.Watchman,
		UploadsDir: phoneUploadsDir(o),
		Starting:   sessionstart.Starting,
	}
	// Typed nils stay nil interfaces.
	if set.Sessions != nil {
		deps.Windows = set.Sessions
	}
	if set.Report != nil {
		deps.Reports = set.Report
	}
	// A phone's session_chat_request wakes the session chat runner at once
	// (runners on request).
	if set.Chat != nil {
		deps.ChatWatches = set.Chat.RequestWatches()
		// An applied phone line reads the watched chat at once.
		deps.OnSessionInputApplied = set.Chat.Kick
	}
	return deps
}

// sessionPort is o.Sessions, else NewSessionPort on o.SessionStart (its
// Clock defaulting to o.Clock).
func (w *wiring) sessionPort(ctx context.Context, o Options) (handlers.SessionPort, error) {
	if o.Sessions != nil {
		return o.Sessions, nil
	}
	sd := o.SessionStart
	if sd.Clock == nil {
		sd.Clock = o.Clock
	}
	port, err := NewSessionPort(ctx, o.DB, sd)
	if p, ok := port.(*sessionstart.Port); ok {
		w.port = p
	}
	return port, err
}

// NewSessionPort is the real port over session-host (Task 15) on sd with
// d's file as its scope (a *sessionstart.Port, closed by its owner), else —
// no socket given — a port with no session host: nothing is live, nothing
// can be typed or started. The daemon builds one for the Answerer it shares
// with Watchman while the hub is off.
func NewSessionPort(ctx context.Context, d *db.DB, sd sessionstart.Deps) (handlers.SessionPort, error) {
	if sd.Socket == "" {
		log.Printf("hub: no session host (%s not set)", sessionhost.SocketEnv)
		return noSessionHost{}, nil
	}
	sd.DB = d
	path, err := mainFile(ctx, d)
	if err != nil {
		return nil, fmt.Errorf("hub: the session host scope: %w", err)
	}
	sd.DBPath = path
	return sessionstart.NewPort(sd, nil), nil
}

// openWatch opens the data_version watch on a read-only handle of its own:
// the daemon's pool has one connection, which the watch must never hold.
//
// TODO(db-encryption Stage 2): this handle opens without a SQLCipher key
// (correct while every file is plaintext, Stage 1); Stage 2 must pass the
// key here as it does to db.Open.
func (w *wiring) openWatch(ctx context.Context, main *db.DB, touched, clock func() time.Time) {
	path, err := mainFile(ctx, main)
	if err != nil {
		w.watchErr = err
		return
	}
	r, err := db.OpenExisting(path, watchBusy)
	if err != nil {
		w.watchErr = err
		return
	}
	conn, err := r.Conn(ctx)
	if err != nil {
		_ = r.Close()
		w.watchErr = err
		return
	}
	w.watchDB = r
	w.watch = slices.NewChangeWatch(conn, sources.ChangeTables, touched, clock)
	w.watchConnClose = conn.Close
}

// mainFile is the file of the database's main schema; an in-memory database
// has none.
func mainFile(ctx context.Context, d *db.DB) (string, error) {
	rows, err := d.QueryContext(ctx, `PRAGMA database_list`)
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var seq int
		var name, file string
		if err := rows.Scan(&seq, &name, &file); err != nil {
			return "", err
		}
		if name == "main" && file != "" {
			return file, rows.Err()
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return "", errors.New("hub: the database has no file")
}

// start runs the wiring in goroutines of the hub's lifetime: the report
// runner is seeded first — before the timeline's first Observe or Items,
// which write the current state as the newest milestone (T8 ordering) —
// then the runners, the lane and the watch. The publisher starts after it.
//
// A Seed that fails here is retried (1 s doubling to 10 s) until it succeeds
// or the hub stops; meanwhile the timeline is gated (its Items fail, so the
// publisher retries it, and the lane does not observe). Nothing else waits:
// the device_grant and the other kinds keep publishing.
func (h *hubRuntime) startWiring(ctx context.Context, w *wiring) {
	if w.chatPush != nil {
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			w.chatPush.run(ctx)
		}()
	}
	if w.chatTimer != nil {
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			w.chatTimer.run(ctx)
		}()
	}
	if w.macLoadTimer != nil {
		h.wg.Go(func() { w.macLoadTimer.run(ctx) })
	}
	if w.port != nil {
		// Ensure the host on start when none answers (a later call dials
		// again if this fails).
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			wctx, cancel := context.WithTimeout(ctx, hostWarmBudget)
			defer cancel()
			if err := w.port.Warm(wctx); err != nil {
				log.Printf("hub: session host not reached at start (%s)", errClass(err))
			}
		}()
	}
	if w.trySeed(ctx) {
		h.trace("seeded")
	} else {
		h.trace("seed_failed")
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			w.retrySeed(ctx)
		}()
	}
	if w.live != nil {
		// Before the runners: the first list settles the liveness soon.
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			w.live.run(ctx)
		}()
	}
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		w.away.run(ctx)
	}()
	h.trace("runners")
	for _, r := range w.set.Runners {
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			_ = r.Run(ctx)
		}()
	}
	h.trace("lane")
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		w.lane.Run(ctx)
	}()
	if w.watch == nil {
		log.Printf("hub: no data_version watch (%s): other processes' writes publish on the full diff", errClass(w.watchErr))
		return
	}
	h.trace("watch")
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		_ = w.watch.Run(ctx, func(kinds ...slices.Kind) {
			h.publishSoon(kinds...)
			w.lane.kick()
			if w.chatPush != nil {
				w.chatPush.kick()
			}
			if w.live != nil {
				w.live.kick() // a start or an exit wrote its row
			}
		})
	}()
}

// retrySeed retries Seed until it succeeds or ctx ends.
func (w *wiring) retrySeed(ctx context.Context) {
	wait := seedRetryFirst
	for {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		if w.trySeed(ctx) {
			return
		}
		wait = min(wait*2, seedRetryMax)
	}
}

// useChatEngine hooks the daemon's chat engine (o.ChatEngine; nil = chat
// off) into this hub: a turn's text, steps and end reach the phone's feed
// and list (the publisher coalesces the per-event calls), and a turn's end
// pushes through spawn (wiring.spawn: close waits for it). close unhooks
// it; the engine itself, its sweep and its close are the daemon's.
func (h *hubRuntime) useChatEngine(o Options, spawn func(func()) bool) *chatengine.Engine {
	e := o.ChatEngine
	if e == nil {
		return nil
	}
	e.OnChange(func(int64) { h.publishSoon(slices.KindChatFeed, slices.KindChatList) })
	e.OnTurnEnd(h.chatTurnEnded(spawn))
	return e
}

// chatTurnEnded is the runner's OnTurnEnd: the chat_answer push (spec
// §4.7) is a database read and the pusher's enqueue, so it runs off the
// runner's goroutine (OnTurnEnd must not block) through spawn.
func (h *hubRuntime) chatTurnEnded(spawn func(func()) bool) func(conv int64, turnID, status string) {
	return func(conv int64, turnID, status string) {
		p := h.chatPush.Load()
		if p == nil {
			return
		}
		if !spawn(func() { p.turnEnded(conv, turnID, status) }) {
			log.Printf("hub: chat %d turn %s ended while the hub stops: no push", conv, turnID)
		}
	}
}

// close unhooks the chat engine (it keeps running: the daemon owns it) and
// releases the watch's handle once the goroutines are done.
func (w *wiring) close() {
	if w == nil {
		return
	}
	// Unhook the engine first, so no turn end spawns work any more; then
	// the background work (spawn refuses anything later).
	if w.chat != nil {
		w.chat.OnChange(func(int64) {})
		w.chat.OnTurnEnd(func(int64, string, string) {})
	}
	// The Tune children get SIGTERM (their replies end partial); their
	// readers are background work the stop waits for.
	if w.tune != nil {
		w.tune.close()
	}
	if w.cancelTitles != nil {
		w.cancelTitles()
	}
	w.stopBackground(chatBackgroundBudget)
	if w.handlers != nil {
		// Before the processor goes: work still running is handed to the
		// next hub of this process.
		w.handlers.StopRunning()
		// The lane stopped and its context is cancelled: a native answer
		// line still being retried ends before the port closes.
		w.handlers.WaitAnswerer()
		w.handlers.ReleaseAnswerer()
	}
	if w.port != nil {
		_ = w.port.Close()
	}
	if w.watchConnClose != nil {
		_ = w.watchConnClose()
	}
	if w.watchDB != nil {
		_ = w.watchDB.Close()
	}
}

// sweepTemps removes what a crash left in the recordings and asset dirs,
// and the recording jobs (with their audio) finished more than 31 days ago.
func sweepTemps(o Options, st *state.Store) {
	dirs := []string{o.RecordingsDir, filepath.Join(o.Dir, assetDirName)}
	if o.DB != nil {
		// A chat attachment's sealed download a crash left (.<id>.sealed).
		if path, err := mainFile(context.Background(), o.DB); err == nil {
			dirs = append(dirs, chatFilesDir(path))
		}
	}
	// An upload's sealed download or temp copy a crash left.
	if dir := phoneUploadsDir(o); dir != "" {
		dirs = append(dirs, dir)
	}
	n, err := handlers.SweepRecordingTemps(dirs...)
	if err != nil {
		log.Printf("hub: sweeping temp files failed (%s)", errClass(err))
	}
	if n > 0 {
		log.Printf("hub: %d temp files of an earlier run removed", n)
	}
	pruneRecordingJobs(o, st)
	sweepPhoneUploads(o)
}

// phoneUploadsDirName holds the phone's workbench images beside the
// database (phone image paste spec §3).
const phoneUploadsDirName = "phone_uploads"

// phoneUploadsDir is the phone uploads folder beside the main database; ""
// when the database is unknown (workbench uploads are then refused).
func phoneUploadsDir(o Options) string {
	if o.DB == nil {
		return ""
	}
	path, err := mainFile(context.Background(), o.DB)
	if err != nil || path == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(path), phoneUploadsDirName)
}

// sweepPhoneUploads drops the phone uploads older than
// handlers.PhoneUploadsKeptFor (at start and on every housekeeping tick).
func sweepPhoneUploads(o Options) {
	dir := phoneUploadsDir(o)
	if dir == "" {
		return
	}
	n, err := handlers.SweepPhoneUploads(dir, o.Clock().Add(-handlers.PhoneUploadsKeptFor))
	if err != nil {
		log.Printf("hub: sweeping old phone uploads failed (%s)", errClass(err))
	}
	if n > 0 {
		log.Printf("hub: %d phone uploads older than 7 days removed", n)
	}
}

// pruneRecordingJobs drops the recording jobs finished more than 31 days ago
// (a hub_moved job's kept audio with it): at start and on every
// housekeeping tick.
func pruneRecordingJobs(o Options, st *state.Store) {
	n, err := st.PruneRecordingJobs(o.RecordingsDir, o.Clock().Add(-state.RecordingJobKeptFor))
	if err != nil {
		log.Printf("hub: pruning old recording jobs failed (%s)", errClass(err))
	}
	if n > 0 {
		log.Printf("hub: %d recording jobs older than 31 days removed", n)
	}
}

// towerInboxFeed is the phone Inbox's feed: inbox.feed through the daemon's
// tower, as the Mac reads it (the same registration, its feature switches
// included), for the root feed and for each past brief day (Folder and Day,
// inbox_brief_day); nil without a tower. The tower reads at its own clock.
func towerInboxFeed(t *tower.Tower) sources.InboxFeed {
	if t == nil {
		return nil
	}
	return func(ctx context.Context, o inboxfeed.Options) (api.Feed, error) {
		params, err := json.Marshal(api.FeedRequest{
			Folder: o.Folder, Limit: o.Limit, Clip: o.Clip, OmitMacOnly: o.OmitMacOnly, Day: o.Day,
		})
		if err != nil {
			return api.Feed{}, err
		}
		resp := t.Call(ctx, api.Request{V: api.EnvelopeVersion, ID: "hub-inbox-feed", Command: "inbox.feed", Params: params},
			tower.Origin{Transport: "hub"})
		if resp.Status != api.StatusOK {
			code := api.RefusalCode("")
			if resp.Refusal != nil {
				code = resp.Refusal.Code
			}
			return api.Feed{}, fmt.Errorf("hub: inbox.feed answered %s %s", resp.Status, code)
		}
		var feed api.Feed
		if err := json.Unmarshal(resp.Result, &feed); err != nil {
			return api.Feed{}, fmt.Errorf("hub: inbox.feed: %w", err)
		}
		return feed, nil
	}
}

// closeListTimeout bounds each read of the session host's list for a phone
// close: the host client honours only a context deadline, and a stalled
// host must fail the close (its mark taken back), not hide the row.
const closeListTimeout = 10 * time.Second

// closeWithRuns is the daemon's cleanup with the live sessions filled from
// the session host's list (the one the handlers' Live reads): Live before
// the cleanup, LiveNow for its re-check before each removal. A host that
// does not answer runs nothing; any other list failure fails the close
// (the handler clears its mark: nothing was removed). A port that cannot
// list (no session host) runs nothing. nil cleanup = nil (no session_close).
func closeWithRuns(
	cleanup func(ctx context.Context, r handlers.CloseRequest) (handlers.CloseResult, error),
	port handlers.SessionPort,
) func(ctx context.Context, r handlers.CloseRequest) (handlers.CloseResult, error) {
	if cleanup == nil {
		return nil
	}
	lister, _ := port.(runLister)
	liveNow := func(ctx context.Context) ([]int64, error) {
		if lister == nil {
			return nil, nil
		}
		lctx, cancel := context.WithTimeout(ctx, closeListTimeout)
		runs, _, err := lister.RunsWithPrompts(lctx)
		cancel()
		live, err := sessioncleanup.LiveRows(runs, err)
		if err != nil {
			return nil, fmt.Errorf("listing the running sessions: %w", err)
		}
		ids := make([]int64, 0, len(live))
		for id := range live {
			ids = append(ids, id)
		}
		return ids, nil
	}
	return func(ctx context.Context, r handlers.CloseRequest) (handlers.CloseResult, error) {
		live, err := liveNow(ctx)
		if err != nil {
			return handlers.CloseResult{}, err
		}
		r.Live, r.LiveNow = live, liveNow
		return cleanup(ctx, r)
	}
}
