package hub

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	goslices "slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"watchtower/docs/guide"
	"watchtower/internal/aiconsent"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/alerts"
	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/link"
	"watchtower/internal/hub/logreason"
	"watchtower/internal/hub/measure"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/slices"
	"watchtower/internal/hub/slices/sources"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/switcher"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/cloudkit"
	"watchtower/internal/hub/transport/relay"
	"watchtower/internal/hub/transport/relay/client"
	"watchtower/internal/hub/transport/relay/relayv1"
	"watchtower/internal/hub/wire"
	"watchtower/internal/policy"
)

// The running hub's own cadence.
const (
	// passEvery is the processor's backstop pass (events are best effort).
	passEvery = 30 * time.Second
	// linkEvery is the backstop for the readers, the pair keyboxes and the
	// mailbox subscriptions: no event fires after promote_pairing.
	linkEvery = time.Minute
	// linkSoonEvery and linkSoonFor: after a link change (a phone linked or
	// unlinked) the link check runs every linkSoonEvery until every linked
	// phone holds the hub in a slot, for at most linkSoonFor, so a phone
	// promoted after its link (promote_pairing sends the hub no event) is a
	// reader, and in live mode ends the pause, within seconds instead of at
	// the next linkEvery.
	linkSoonEvery = 2 * time.Second
	linkSoonFor   = 2 * time.Minute
	// houseEvery is the housekeeping backstop between daemon cycles: link
	// sweep, epoch rotation, the daily hygiene (which gates itself).
	houseEvery = 10 * time.Minute
	// opTimeout bounds one network step of the worker.
	opTimeout = 2 * time.Minute
)

// assetDirName is the sealer's own asset directory inside the hub dir: the
// relay transport uploads only files under it, and the CloudKit bridge reads
// assets only from it (one constant for both).
const assetDirName = cloudkit.AssetsDirName

// workbenchOnly is what MobileSync = workbench_only keeps (the Swift
// SliceKind.workbenchOnly): the sources' workbench kinds and the hub's own
// liveness and link records.
func workbenchOnly(k slices.Kind) bool {
	if k == slices.KindHeartbeat || k == slices.KindDeviceGrant {
		return true
	}
	for _, w := range sources.WorkbenchOnlyKinds {
		if w == k {
			return true
		}
	}
	return false
}

// readersSetter is the hosted relay's set_hub_readers for the linked phones
// held in a slot by the account state given.
type readersSetter interface {
	SetReadersFrom(ctx context.Context, st *relayv1.AccountState, linked []string) error
}

// zoneWatcher is the hosted relay's subscription of a zone added after
// Connect (a newly linked phone's mailbox).
type zoneWatcher interface {
	WatchZone(ctx context.Context, zone string) error
}

// hubRuntime is the hub while it runs: the identity it borrows to the
// keyring, the transport, the link center, the processor and the publisher,
// one worker goroutine and the publisher's.
type hubRuntime struct {
	// afterStatusRead is a test seam: run by notificationsOffChanged between
	// reading the status and notifying.
	afterStatusRead func()
	aohLink         aohLinkState      // the workspace link read at start (aoh_link.go)
	stuck           stuckRotationNote // the daily stuck-rotation log line
	// readersFailLog keeps a readers sync that fails on every link upkeep
	// to one line per logreason.RepeatEvery and reason (#1873).
	readersFailLog *logreason.Limiter
	sup            *supervisor
	st             *state.Store
	lat            *measure.Recorder // the content-free latency samples (RC §10)
	mode           string
	name           string
	id             identity.Identity
	kr             *identity.Keyring
	tr             transport.Transport
	relayID        string
	data           string
	center         *link.Center
	proc           *actions.Processor // nil on a desktop host: the switcher's (processor)
	// A desktop host's two transports (phase 3 Task 21): rel the hosted
	// relay (nil without a relay origin), ck the CloudKit bridge client, sw
	// the switch between them, whose Front() is tr; bridge supervises the
	// bridge process (nil: this build has none). All nil elsewhere.
	rel, ck transport.Transport
	sw      *switcher.Switcher
	bridge  bridgeRunner
	// bridgeStop ends the bridge's supervisor and waits for it (stop calls
	// it after the policy wipe, which may need the bridge).
	bridgeStop func()
	// relDown: the relay is not connected yet (a desktop host connects it
	// in the link upkeep, so an unreachable relay never holds CloudKit up).
	// Written by the worker, read by the pair's relay-code fallback too.
	relDown atomic.Bool
	pub     *slices.Publisher
	copier  *HeartbeatCopier // set before the first hold or release (refreshCopy)
	wiring  *wiring          // nil without a database
	// chatPush sends the chat_answer pushes (chat_turn_watch.go); set once
	// the wiring is built, read by the chat runner's OnTurnEnd.
	chatPush atomic.Pointer[chatPushWatch]
	// paying is the relay-only rules' watch (nil when they are off), and
	// paused is true while no phone pays (guarded by mu).
	paying *PayingWatch
	paused bool
	// acct is the account-state door (nil without one); unvouched is true
	// while the relay has not vouched for the hub (mu); gateHeld is the
	// hold applyGate last applied (gateMu, which orders holds and releases).
	acct      *accountReader
	unvouched bool
	gateMu    sync.Mutex
	gateHeld  bool
	// health is the relay's status indicators (relayhealth.go; nil
	// without a relay).
	health *relayHealth

	// ctx is the hub's own context (cancelled by stop): the CloudKit share
	// calls an owner request starts run under it (cloudkit_runtime.go).
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	watched map[string]bool // zones subscribed (worker only)
	// subRetry backs off a zone whose subscription the relay refused, and
	// wasVouched is the vouch state the last link upkeep saw (worker only).
	subRetry   map[string]*subRetry
	wasVouched bool
	// zonesDue: the relay admitted the hub for a phone (a new admission
	// stamp, SLOT_ADDED) since the last watchZones, which then tries the
	// refused zones at once instead of at their backoff (#1761). Set from
	// any goroutine, taken by the worker.
	zonesDue atomic.Bool
	// lastPass is when the last mailbox pass started (laneMu: the event lane
	// runs passes too): the CloudKit cadence counts from it
	// (cloudkit_runtime.go).
	laneMu   sync.Mutex
	lastPass time.Time

	passKick, linkKick, houseKick chan struct{}
	// soonKick opens the link check's short-retry window (linkSoonFor).
	soonKick chan struct{}

	mu          sync.Mutex
	unreachable bool
	lastRelay   time.Time
	lastTouch   time.Time // a phone's last write the hub saw (the active poll)
	// lastContact: this run's last admitted phone contact (the processors'
	// Config.Contact; the keep-awake input, desktop_facts.go).
	lastContact time.Time
	// storedContact: the last phone contact hub_meta holds (desktop_facts.go).
	storedContact time.Time
	// contacts: this run's last admitted contact per phone, keyed by the
	// uppercase device id; savedContacts: the ones savePhoneContact stored
	// (desktop_facts.go). Not pruned on unlink: bounded by the phones seen in
	// one run.
	contacts, savedContacts map[string]time.Time
	// ckAccount: the iCloud account the bridge last reported (desktop_facts.go).
	ckAccount transport.Account
	// ckReadFail is the class of the last failed account read and
	// ckReadLogged the class the log last named, both of the current run of
	// failures ("" = the last read answered, or nothing logged; worker only,
	// desktop_facts.go).
	ckReadFail, ckReadLogged string
	// ckLaunchSeen is the bridge's launch generation the last houseEvery
	// tick saw, and ckLaunchSettled whether the tick before it saw the same:
	// that launch has had at least one whole houseEvery interval to serve
	// its socket (worker only, desktop_facts.go).
	ckLaunchSeen    uint64
	ckLaunchSettled bool

	// ckHoldMu orders the iCloud holds (icloud.go): ckHeld while the account
	// cannot be used, ckPubHeld while that also holds the publisher and the
	// worker's pass (CloudKit active; read lock-free by pass and the status).
	ckHoldMu  sync.Mutex
	ckHeld    bool
	ckPubHeld atomic.Bool
	// ckResetPending: a CloudKit reset whose wipe failed keeps CloudKit held
	// until a retry succeeds; ckResetAccount: it was an account change.
	// Worker goroutine only (icloud.go).
	ckResetPending bool
	ckResetAccount bool
	// ckRetire: the retirement of the uppercase CloudKit zones (zone_spelling.go;
	// worker goroutine only).
	ckRetire zoneRetirement

	// push is the work-alert pusher (nil without a relay that sends them).
	push *alerts.Pusher
}

// loadIdentity reads the hub identity from the hub dir's 0600 file,
// creating it on the first start (spec §7.3: a headless host's store).
func loadIdentity(dir string) (identity.Identity, error) {
	fs := identity.FileStore{Path: filepath.Join(dir, identity.FileName)}
	id, err := fs.Load()
	if errors.Is(err, identity.ErrNoIdentity) {
		if id, err = identity.New(); err != nil {
			return identity.Identity{}, fmt.Errorf("%w: %w", ErrStartFailed, err)
		}
		if err := fs.Save(id); err != nil {
			id.Zero()
			return identity.Identity{}, fmt.Errorf("%w: %w", ErrStartFailed, err)
		}
		return id, nil
	}
	if err != nil {
		return identity.Identity{}, fmt.Errorf("%w: %w", ErrStartFailed, err)
	}
	return id, nil
}

func dataZoneOf(id identity.Identity) string {
	return transport.DataZone(identity.RelayDeviceID(id.RelayAuth.Public().(ed25519.PublicKey)))
}

// relayTransport is the production transport: the hosted relay at
// RelayOrigin, signed in with relay_auth, its zone tokens in the sidecar
// and its uploads confined to the hub's asset dir. With zones it connects
// (live events); without, it serves ops over HTTPS only (the policy wipe).
func (o Options) relayTransport(ctx context.Context, id identity.Identity, st *state.Store, zones []string) (transport.Transport, error) {
	assets := filepath.Join(o.Dir, assetDirName)
	if err := os.MkdirAll(assets, 0o700); err != nil {
		return nil, fmt.Errorf("%w: creating the asset dir: %w", ErrStartFailed, err)
	}
	// The client's HTTP is watched for its WebSocket connects (the alert
	// pushes waiting after UNAVAILABLE wake on one).
	connects := relay.WatchConnects(o.httpClient)
	t := relay.New(relay.NewClient(o.RelayOrigin, id.RelayAuth, client.WithHTTPClient(connects.HTTPClient())), relay.Options{
		Origin: o.RelayOrigin, Store: st, Clock: o.Clock, AssetDir: assets, HTTP: o.httpClient, Connects: connects,
	})
	if len(zones) == 0 {
		return t, nil
	}
	// The relay refuses a subscription to the hub's own zones (FORBIDDEN)
	// until a phone holds the hub in a slot, and Connect subscribes all or
	// none: connect with none, so a hub not paired yet still gets
	// PAIRING_OPENED, and the link upkeep subscribes each zone (WatchZone),
	// retrying a refused one on its timer.
	if err := t.Connect(ctx, nil); err != nil {
		_ = t.Close()
		return nil, err
	}
	return t, nil
}

func closeTransport(t transport.Transport) {
	if c, ok := t.(io.Closer); ok {
		_ = c.Close()
	}
}

// newHubRuntime starts the hub: identity → keyring → transport → link,
// processor and publisher, then its goroutines.
func newHubRuntime(ctx context.Context, s *supervisor, mode, name string) (*hubRuntime, error) {
	o, st := s.o, s.st
	if err := ensureEnabledAt(st, o.Clock()); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrStartFailed, err)
	}
	id, err := o.hubIdentity(st)
	if err != nil {
		return nil, err
	}
	h := &hubRuntime{
		sup: s, st: st, mode: mode, name: name, id: id, watched: map[string]bool{}, subRetry: map[string]*subRetry{},
		passKick: make(chan struct{}, 1), linkKick: make(chan struct{}, 1), houseKick: make(chan struct{}, 1),
		soonKick: make(chan struct{}, 1), readersFailLog: logreason.NewLimiter(logreason.RepeatEvery, time.Now),
	}
	ok := false
	defer func() {
		if !ok {
			h.closeTransports()
			if h.kr != nil {
				h.kr.Wipe()
			}
			h.id.Zero()
		}
	}()
	h.kr, err = identity.NewKeyring(h.id, st, o.Clock)
	if errors.Is(err, identity.ErrSealedKeyUnreadable) {
		// The sidecar's sealed keys do not open under this identity.
		return nil, fmt.Errorf("%w: %w", ErrSidecarUnreadable, err)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrStartFailed, err)
	}
	authPub := h.id.RelayAuth.Public().(ed25519.PublicKey)
	h.relayID = identity.RelayDeviceID(authPub)
	h.data = transport.DataZone(h.relayID)
	zones, err := h.zones()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrStartFailed, err)
	}
	if o.Desktop != nil {
		if err := h.desktopTransports(ctx, o); err != nil {
			return nil, err
		}
	} else if h.tr, err = o.newTransport(ctx, h.id, st, zones); err != nil {
		return nil, err
	}
	h.health = newRelayHealth(st, o.Clock, h.relayID, h.relayT())
	if as, ok := h.relayT().(accountStater); ok {
		h.acct = &accountReader{read: as.AccountState, vouched: h.relayVouched, clock: o.Clock}
	}
	if o.RelayOnlyRules {
		if h.acct == nil {
			return nil, fmt.Errorf("%w: the transport has no account state", ErrStartFailed)
		}
		h.paying = NewPayingWatch(h.readAccount)
		if o.payTimer != nil {
			h.paying.timer = o.payTimer
		}
	}
	if _, ok := h.relayT().(zoneWatcher); !ok {
		// A transport that sends every zone's events (memfake).
		for _, z := range zones {
			h.watched[z] = true
		}
	}

	sealer := secure.NewSealer(h.kr)
	opener := secure.NewOpener(h.kr, h.kr)
	h.lat = measure.New(st, o.Clock)
	var pub *slices.Publisher
	h.center = link.NewCenter(link.Config{
		Store: st, Keys: h.kr, Opener: opener, Host: hostInfo(o, name, authPub), Clock: o.Clock,
		KeysInZone: h.keysInZone,
		Publish: func(kinds ...string) {
			pub.PublishSoon(toKinds(kinds)...)
			h.devicesChanged(kinds)
			h.kick(h.linkKick)
			h.kick(h.soonKick)
			if h.paying != nil {
				// A link changed: a newly promoted phone may pay.
				h.paying.Recheck()
			}
		},
	})
	// PROJ-16 (OD-2): a phone asking to type asks the owner through
	// Desktop's macOS notice; a headless host has no watch stream.
	h.center.OnTypingRequest(h.typingRequested)
	// An upgraded phone's device record named its relay id (Task 23, R22).
	h.center.OnRelayIDNamed(func(string) { h.relayIDNamed() })
	// A phone's notification permission flipped: the Desktop re-reads `hub phones`.
	h.center.OnNotificationsOffChanged(h.notificationsOffChanged)
	d := actions.NewDispatcher()
	actions.RegisterProbe(d)
	if o.Register != nil {
		o.Register(d)
	}
	ac := actions.Config{
		Store: st, Transport: h.tr, Sealer: sealer, Opener: opener, Keys: h.kr, Dispatcher: d,
		HubRelayID: h.relayID, Clock: o.Clock, Links: h.center,
		Nudge: func(kinds []string) { pub.PublishNow(toKinds(kinds)...) },
		Hello: h.cloudKitHello, HelloWanted: h.center.WantsHellos, Contact: h.noteContact, Latency: h.lat,
		EpochFor: h.phoneEpoch, HeldEpoch: h.phoneHeldEpoch,
	}
	if o.Desktop != nil {
		// One processor per transport, the switcher their Switch; the
		// publisher writes through its Front (the active transport).
		if err := h.newSwitcher(ac); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrStartFailed, err)
		}
	} else {
		h.proc = actions.NewProcessor(ac)
		// No switcher: the transport alone says whether the hub is on the
		// relay (the processor's rule), never a stale hub_meta.transport.
		tr := h.tr
		h.kr.SetRelayRule(func(*sql.Tx) (bool, error) { return tr.Kind() == transport.KindRelay, nil })
	}
	// The rule is known now (the switcher stored its transport): a current
	// epoch with no on_relay (a new sidecar's epoch 1) takes the hub's, so it
	// is erased at its retention end on the relay and an offline unlink reads
	// it (a headless sidecar has no hub_meta.transport).
	if err := h.kr.StampCurrentEpoch(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrStartFailed, err)
	}
	h.kr.SetHeld(h.isHeld)
	sweepTemps(o, st)
	if o.DB != nil {
		// Registered after the processor exists: the handlers' start may
		// already late-echo a held line it ends. No pass runs before the
		// worker starts, so the table is complete by the first dispatch.
		lateEcho := func(ctx context.Context, r actions.Request, out actions.Outcome) error {
			return h.processor().LateEcho(ctx, r, out)
		}
		if h.wiring, err = h.buildWiring(o, st, mode, d, lateEcho); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrStartFailed, err)
		}
		// PROJ-16: a phone whose typing is taken away fails its held lines.
		h.center.OnRevoke(h.wiring.handlers.Revoked)
	}
	hb := slices.HeartbeatSource(h.heartbeat(st, name))
	srcs := []slices.Source{slices.GrantSource(h.center), hb}
	if h.wiring != nil {
		srcs = append(srcs, h.wiring.set.Sources...)
	}
	if o.Sources != nil {
		srcs = append(srcs, o.Sources(st)...)
	}
	if mode == policy.MobileWorkbenchOnly {
		kept := srcs[:0]
		for _, src := range srcs {
			if workbenchOnly(src.Kind()) {
				kept = append(kept, src)
			}
		}
		srcs = kept
	}
	h.newPusher(sealer)
	pc := slices.Config{
		Store: st, Transport: h.tr, Sealer: sealer, DataZone: h.data, Sources: srcs, Clock: o.Clock,
		OnError: h.observe, Latency: h.lat,
		Linked: func() (bool, error) {
			devices, err := st.Devices()
			return len(devices) > 0, err
		},
	}
	h.withAlerts(&pc)
	var chatSaved func(slices.Kind, string, time.Time, bool)
	if h.wiring != nil && h.wiring.set.Chat != nil {
		chatSaved = h.wiring.set.Chat.Saved
	}
	// The heartbeat's copy in each relay phone's mailbox (#2771).
	copier := NewHeartbeatCopier(h.copyHeartbeat)
	h.copier = copier
	pc.OnSaved = onSavedWith(chatSaved, hb.(slices.HeartbeatStamper).Stamped, copier.Notify, copier.Refresh)
	// The copy also carries the first-load hint (#3549): one more goes out when
	// the hint moves.
	pc.OnFirstLoad = copier.Refresh
	pub = slices.NewPublisher(pc)
	h.pub = pub
	if h.sw != nil {
		h.sw.SetPublisher(pub)
	}
	h.respellCloudKitZones(ctx)
	if h.paying != nil {
		// Paused until the first account state shows a paying phone.
		h.paused = true
		log.Printf("hub: relay-only rules on: paused until the account state shows a paying phone")
	}
	if a, ok := h.relayT().(relayAdmission); ok && h.acct != nil {
		// The account state Connect read takes the one door: it stamps the
		// phones it lists and sets the vouch state.
		st := a.LastAccountState()
		h.acct.seed(st)
		h.followAccount(st)
	}
	h.applyGate()
	if h.wiring != nil {
		// Late echoes of work running past its deadline only once the gate
		// says whether the hub may write (#2572).
		h.wiring.handlers.StartRunning()
	}

	// Before the publisher's first cycle: the notification_settings record
	// it publishes reads both through the tower.
	h.setPhoneFacts(o)

	hctx, cancel := context.WithCancel(context.Background())
	h.ctx, h.cancel = hctx, cancel
	if h.wiring != nil {
		h.wiring.openWatch(ctx, o.DB, h.touched, o.Clock)
		// Seeded before the publisher's start cycle reads the timeline.
		h.startWiring(hctx, h.wiring)
	}
	h.startPusher(hctx)
	h.trace("publisher")
	h.wg.Add(5)
	go func() {
		defer h.wg.Done()
		_ = pub.Run(hctx)
	}()
	go func() {
		defer h.wg.Done()
		copier.Run(hctx)
	}()
	go func() {
		defer h.wg.Done()
		h.measureLoop(hctx)
	}()
	go func() {
		defer h.wg.Done()
		h.forwardPairEvents(hctx)
	}()
	go func() {
		defer h.wg.Done()
		h.work(hctx)
	}()
	if h.paying != nil {
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			_ = h.paying.Run(hctx, h.setPaying)
		}()
	}
	h.startDesktop(hctx)
	h.loadPhoneContact()
	h.kick(h.passKick)
	h.kick(h.linkKick)
	h.kick(h.houseKick)
	ok = true
	return h, nil
}

// measureLoop writes the latency samples once a second and prunes them to
// the window and the row cap once a minute, then writes what is left when
// the hub stops. A failure is logged by class and the samples it held are
// dropped (timings, never retried).
func (h *hubRuntime) measureLoop(ctx context.Context) {
	flush := time.NewTicker(time.Second)
	defer flush.Stop()
	prune := time.NewTicker(time.Minute)
	defer prune.Stop()
	for {
		select {
		case <-ctx.Done():
			if err := h.lat.Flush(); err != nil {
				log.Printf("hub: writing latency samples failed (%s)", errClass(err))
			}
			return
		case <-flush.C:
			if err := h.lat.Flush(); err != nil {
				log.Printf("hub: writing latency samples failed (%s)", errClass(err))
			}
		case <-prune.C:
			if err := h.lat.Prune(); err != nil {
				log.Printf("hub: pruning latency samples failed (%s)", errClass(err))
			}
			h.pruneAlertPushes()
		}
	}
}

// ensureEnabledAt stamps hub_meta.enabled_at once, as the Swift hub does
// (seconds since 1970 as a decimal string).
func ensureEnabledAt(st *state.Store, now time.Time) error {
	if _, ok, err := st.Meta(state.MetaEnabledAt); err != nil || ok {
		return err
	}
	return st.SetMeta(state.MetaEnabledAt, strconv.FormatFloat(float64(now.UnixNano())/1e9, 'f', -1, 64))
}

// hubKindOf is the heartbeat's hub kind: a desktop host's live mode runs
// beside the Watchtower app (a Mac), every other hub is headless (#1783).
func hubKindOf(d *Desktop) string {
	if d != nil {
		return wire.HubKindMac
	}
	return wire.HubKindServer
}

// heartbeat is the heartbeat source's facts.
func (h *hubRuntime) heartbeat(st *state.Store, name string) slices.HeartbeatFacts {
	f := slices.HeartbeatFacts{
		HubID: h.kr.HubIDText(), MacName: name, AppVersion: guide.Version, Flavor: wire.FlavorOf(BuildFlavor),
		HubKind: hubKindOf(h.sup.o.Desktop), Clock: h.sup.o.Clock, FirstLoad: true,
		WatchmanStart: h.sup.o.Watchman != nil,
		LastPublishAt: func() (time.Time, bool) {
			if h.pub == nil {
				return time.Time{}, false
			}
			return h.pub.LastPublishAt()
		},
		StuckSince: func() (time.Time, bool) {
			if h.pub == nil {
				return time.Time{}, false
			}
			return h.pub.StuckSince()
		},
		LastRelayAt: func() (time.Time, bool) {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.lastRelay, !h.lastRelay.IsZero()
		},
		Chat:         h.chatAvailable,
		Inbox:        h.inboxAvailable(),
		InboxTune:    func() bool { return h.wiring != nil && h.wiring.tune != nil },
		BackgroundAI: func() string { return BackgroundAIValue(aiconsent.Current()) },
		AOHReason: func() string {
			now := time.Now
			if h.sup.o.Clock != nil {
				now = h.sup.o.Clock
			}
			return aohHeartbeatReason(h.sup.o.Dir, now())
		},
		AOHLink: func() *wire.HeartbeatAOHLink { return aohHeartbeatLink(h.sup.o.Dir) },
		AOHHost: func() bool { return isLinkedAOH(h.sup.o.Dir) },
		Recordings: func() bool {
			on, _, err := st.Recordings()
			if err != nil {
				log.Printf("hub: recording switch unreadable (%s): heartbeat says off", errClass(err))
				return false
			}
			return on
		},
	}
	if raw, ok, err := st.Meta(state.MetaEnabledAt); err == nil && ok {
		if secs, err := strconv.ParseFloat(raw, 64); err == nil {
			f.EnabledAt = time.Unix(0, int64(secs*1e9)).UTC()
		}
	}
	if h.sup.o.DB != nil {
		f.Accounts = slices.DBAccounts(h.sup.o.DB)
	}
	if h.wiring != nil && h.wiring.macLoad != nil {
		f.MacLoad = h.wiring.macLoad.On
	}
	return f
}

// BackgroundAIValue is the heartbeat's background_ai for a consent state:
// allowed; paused by the organization; otherwise paused (the owner's answer
// or none yet).
func BackgroundAIValue(s aiconsent.State) string {
	switch {
	case s.Allowed():
		return wire.BackgroundAIAllowed
	case s.Reason == aiconsent.ReasonOrganization:
		return wire.BackgroundAIOrganization
	default:
		return wire.BackgroundAIPaused
	}
}

// publishPastRetry is publishSoon for a change that must not wait out a
// kind's failure backoff (a grant change: a revoked grant's records go at
// once). See Publisher.PublishPastRetry.
func (h *hubRuntime) publishPastRetry(kinds ...slices.Kind) {
	if h.sup != nil && h.sup.o.published != nil {
		h.sup.o.published(kinds)
	}
	if h.pub != nil {
		h.pub.PublishPastRetry(kinds...)
	}
}

// publishSoon marks kinds dirty on the publisher (none before it is built).
func (h *hubRuntime) publishSoon(kinds ...slices.Kind) {
	if h.sup != nil && h.sup.o.published != nil {
		h.sup.o.published(kinds)
	}
	if h.pub != nil {
		h.pub.PublishSoon(kinds...)
	}
}

// noteChatRead gives the latency recorder a chat feed read that found nothing
// new (none before the publisher is built); a read that did is published, and
// measured by the cycle that saves it.
func (h *hubRuntime) noteChatRead(id string, readAt time.Time, changed bool) {
	if h.pub != nil && !changed {
		h.pub.NoteRead(slices.KindSessionChat, id, readAt)
	}
}

// phoneLinked is the runners' gate: they work only while a phone is linked.
func (h *hubRuntime) phoneLinked() bool {
	devices, err := h.st.Devices()
	return err == nil && len(devices) > 0
}

// touch records that a phone wrote to the hub just now.
func (h *hubRuntime) touch() {
	h.mu.Lock()
	h.lastTouch = h.sup.o.Clock()
	h.mu.Unlock()
}

// noteContact records device's admitted contact at at, for the hub and for
// that phone; an earlier time never lowers either.
func (h *hubRuntime) noteContact(device string, at time.Time) {
	key := strings.ToUpper(device)
	h.mu.Lock()
	if at.After(h.lastContact) {
		h.lastContact = at
	}
	if at.After(h.contacts[key]) {
		if h.contacts == nil {
			h.contacts = map[string]time.Time{}
		}
		h.contacts[key] = at
	}
	h.mu.Unlock()
}

// touched is when a phone last wrote to the hub (zero = not since start).
func (h *hubRuntime) touched() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastTouch
}

// trace tells a test the start's steps in order.
func (h *hubRuntime) trace(step string) {
	if h.sup.o.trace != nil {
		h.sup.o.trace(step)
	}
}

func toKinds(kinds []string) []slices.Kind {
	out := make([]slices.Kind, len(kinds))
	for i, k := range kinds {
		out[i] = slices.Kind(k)
	}
	return out
}

// zones is the data zone and the mailbox of each linked phone with a relay
// device id.
func (h *hubRuntime) zones() ([]string, error) {
	devices, err := h.st.Devices()
	if err != nil {
		return nil, err
	}
	zones := []string{h.data}
	for _, d := range devices {
		if d.RelayDeviceID != "" {
			zones = append(zones, transport.MailboxZone(h.relayID, d.RelayDeviceID))
		}
	}
	return zones, nil
}

// kick wakes the worker for one kind of work.
func (h *hubRuntime) kick(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// reason is the running hub's status reason.
func (h *hubRuntime) reason() string {
	if h.iCloudPaused() {
		return ReasonNoICloud
	}
	h.mu.Lock()
	unreachable := h.unreachable
	h.mu.Unlock()
	if unreachable {
		return ReasonRelayUnreachable
	}
	if h.isUnvouched() {
		return h.vouchReason()
	}
	if h.isPaused() {
		return ReasonNeedsRelay
	}
	if a, ok := h.tr.(relayAdmission); ok && !a.Admitted() {
		return ReasonNotAdmitted
	}
	return ""
}

// observe hands a relay write's error to the gate (HUB_NOT_VOUCHED holds
// the hub) and to the PayingWatch (ENTITLEMENT_INACTIVE re-reads the
// account state).
func (h *hubRuntime) observe(err error) {
	h.noteNotVouched(err)
	if h.paying != nil {
		h.paying.Observe(transport.Event{}, err)
	}
}

// isPaused: the relay-only rules hold the hub paused (no paying phone).
func (h *hubRuntime) isPaused() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.paused
}

// setPaying follows the PayingWatch (spec §7.3): no paying phone pauses the
// publisher and the processor, keeping every queue and the sidecar; a paying
// phone again resumes them with one full diff and one mailbox pass, which
// writes the queued echoes and controls.
func (h *hubRuntime) setPaying(paying bool) {
	h.mu.Lock()
	was := h.paused
	h.paused = !paying
	changed := was != h.paused
	h.mu.Unlock()
	if !changed {
		return
	}
	if paying {
		log.Printf("hub: resumed (a paying phone)")
	} else {
		log.Printf("hub: paused (%s)", ReasonNeedsRelay)
	}
	h.applyGate()
	h.sup.poke()
}

func (h *hubRuntime) setUnreachable(v bool) {
	h.mu.Lock()
	changed := h.unreachable != v
	h.unreachable = v
	h.mu.Unlock()
	if changed {
		h.sup.poke()
	}
}

// work is the hub's worker: the transport events the event lane hands it,
// mailbox passes, link upkeep and housekeeping, one at a time. A mailbox
// event does not wait for them: the event lane (eventLane) reads it — but
// for the daily Processor.Hygiene, which holds every pass while it sweeps
// CloudKit's RelayZone (v1 limit).
func (h *hubRuntime) work(ctx context.Context) {
	h.cloudKitStart(ctx)
	events := make(chan transport.Event, laneHandOff)
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		h.eventLane(ctx, events)
	}()
	passC, stopPasses := h.sup.o.passTicker(h.passTickEvery())
	defer stopPasses()
	links := time.NewTicker(h.sup.o.linkEvery)
	defer links.Stop()
	house := time.NewTicker(houseEvery)
	defer house.Stop()
	soon := &soonWindow{stop: func() {}}
	defer func() { soon.stop() }()
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-events:
			h.onEvent(ctx, ev)
		case <-h.passKick:
			h.pass(ctx)
		case <-passC:
			h.passTick(ctx)
		case <-h.linkKick:
			h.linkUpkeep(ctx)
		case <-links.C:
			h.linkUpkeep(ctx)
		case <-h.soonKick:
			soon.until, soon.checked = h.sup.o.Clock().Add(linkSoonFor), false
			if soon.c == nil {
				soon.c, soon.stop = h.sup.o.soonTimer(linkSoonEvery)
			}
		case <-soon.c:
			h.soonTick(ctx, soon)
		case <-h.houseKick:
			h.housekeeping(ctx)
		case <-house.C:
			h.noteBridgeLaunch() // only the ticker's runs are spaced houseEvery apart
			h.housekeeping(ctx)
		}
	}
}

// laneHandOff is how many events the event lane can hand work() before it
// waits for it. Only events that ask work() for something go there (errors,
// controls, resyncs, pairing, the CloudKit bridge's): the hub's own data-zone
// write echoes, one per slice save, stay on the lane.
const laneHandOff = 64

// eventLane reads the transports' events (live link R4): a phone's mailbox
// write is read and applied here at once — the processor holds only that
// mailbox's lock and its apply — not behind work()'s backstop pass, link
// upkeep or housekeeping (Hygiene aside, see work); a plain zone write
// elsewhere only says the transport is reachable; every other event goes to
// work() in order. A mailbox write may so overtake an earlier event handed
// to work(): the pass reads the current links, so a pairing or control it
// passes changes nothing it decides.
func (h *hubRuntime) eventLane(ctx context.Context, work chan<- transport.Event) {
	evA, evB := h.events()
	for {
		var ev transport.Event
		select {
		case <-ctx.Done():
			return
		case ev = <-evA:
		case ev = <-evB:
		}
		h.noteReach(ev)
		if h.laneEvent(ev) {
			if h.isMailbox(ev.Zone) {
				h.onMailboxEvent(ctx, ev)
			} // else a plain zone write: noteReach was all there is to it
			continue
		}
		select {
		case work <- ev:
		case <-ctx.Done():
			return
		}
	}
}

// noteReach follows what ev says of the transport's reach, in the order the
// events arrive (the lane's), never in the order the lane and work() get to
// them: an error not tied to a zone makes it unreachable, a zone write or
// CloudKit's PullNow reachable again.
func (h *hubRuntime) noteReach(ev transport.Event) {
	switch {
	case ev.Err != nil && ev.Zone == "":
		h.setUnreachable(true)
	case ev.Err == nil && ev.Control == nil && (ev.Zone != "" || ev.PullNow):
		h.setUnreachable(false)
	}
}

// laneEvent: ev is a zone's write and nothing else (no error, control,
// resync or CloudKit bridge event) outside the pair zones, which the event
// lane handles.
func (h *hubRuntime) laneEvent(ev transport.Event) bool {
	return ev.Err == nil && ev.Control == nil && !ev.Resync && !ev.PullNow && !ev.AccountChanged &&
		!ev.ZonesRecreated && ev.Zone != "" && !strings.HasPrefix(ev.Zone, transport.PairZone(""))
}

// onMailboxEvent is the pass a mailbox zone's event asks for.
func (h *hubRuntime) onMailboxEvent(ctx context.Context, ev transport.Event) {
	if h.passEvent(ctx, ev) {
		return // only the hub's own writes: no phone wrote, nothing to poll
	}
	h.touch()
	if h.sw != nil {
		// The other transport's mailbox may have news too (a switch back,
		// an epoch_ack): its poll runs now.
		h.sw.Kick()
	}
}

// onEvent handles one transport event the event lane handed over (its
// reach already noted there, noteReach).
func (h *hubRuntime) onEvent(ctx context.Context, ev transport.Event) {
	if h.cloudKitEvent(ctx, ev) {
		return
	}
	h.noteNotVouched(ev.Err)
	if h.paying != nil {
		h.paying.Observe(ev, nil)
	}
	switch {
	case ev.Err != nil && ev.Zone != "":
		// The relay dropped this zone's subscription (refused on a
		// resubscribe): the link upkeep subscribes it again.
		log.Printf("hub: the %s subscription dropped (%s): subscribed again", zoneKind(ev.Zone, h.data), errClass(ev.Err))
		delete(h.watched, ev.Zone)
		delete(h.subRetry, ev.Zone)
		h.kick(h.linkKick)
	case ev.Err != nil:
		log.Printf("hub: transport event: %s", errClass(ev.Err))
	case ev.Control != nil:
		h.onControl(ctx, *ev.Control)
	case ev.Zone != "":
		if ev.Resync {
			// A reconnect: what the phones wait for goes out again, and
			// the account state the relay re-read may have new readers.
			h.pub.PublishSoon(slices.UrgentKinds...)
			h.kick(h.linkKick)
		}
		switch {
		case strings.HasPrefix(ev.Zone, transport.PairZone("")):
			h.pairing(ctx, strings.TrimPrefix(ev.Zone, transport.PairZone("")))
		case h.isMailbox(ev.Zone):
			h.onMailboxEvent(ctx, ev) // a resync's
		}
	}
}

// isMailbox: zone is a phone's mailbox — relay/<relay id>/<phone>, or the
// shared mailbox relay/<relay id>/* every phone has on CloudKit.
func (h *hubRuntime) isMailbox(zone string) bool {
	return strings.HasPrefix(zone, transport.MailboxZone(h.relayID, ""))
}

// onControl handles a server control event.
func (h *hubRuntime) onControl(ctx context.Context, c transport.Control) {
	switch c.Kind {
	case transport.PairingOpened:
		h.pairing(ctx, c.Detail)
	case transport.EntitlementExpired, transport.SlotRemoved, transport.SubscriptionMoved:
		log.Printf("hub: relay control %d: readers synced again", c.Kind)
		h.kick(h.linkKick)
		if h.sw != nil {
			// A phone's relay entitlement lapsed (sim rule 16).
			if err := h.sw.OnControl(ctx, c); err != nil {
				log.Printf("hub: relay control %d not taken by the switch (%s)", c.Kind, errClass(err))
			}
		}
	case transport.SlotAdded:
		h.onSlotAdded()
	case transport.SessionExpired:
		// The relay client signs in again by itself.
	case transport.PushHealthChanged:
		// The relay transport re-read the account state on it (and so does
		// PayingWatch.Observe, on a headless hub); the status picks the new
		// push_failure up at the supervisor's next refresh.
	}
}

// pairing reads a pairing slot's zone and answers its hellos.
func (h *hubRuntime) pairing(ctx context.Context, slot string) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	rt := h.relayT()
	if rt == nil {
		return
	}
	if err := h.center.OnPairingOpened(ctx, rt, slot); err != nil {
		log.Printf("hub: pairing slot read failed (%s)", errClass(err))
	}
}

// pass is one processor pass, run again at once while it left records.
func (h *hubRuntime) pass(ctx context.Context) {
	h.runPass(ctx, nil, true)
}

// passEvent is the pass a mailbox event asks for: on the hosted relay only
// that mailbox, read from the event (actions.Processor.PassEvent). It is not
// the backstop: lastPass stays, so the timer's pass over every mailbox
// still comes. own reports an event that stood only for the hub's own
// writes (actions.PassReport.OwnEcho): nothing was read.
func (h *hubRuntime) passEvent(ctx context.Context, ev transport.Event) (own bool) {
	return h.runPass(ctx, &ev, false)
}

// runPass runs a mailbox pass (PassEvent for ev when set), again while the
// batch limit left records, up to 10 times, then once more on a kick. An
// event pass the processor narrows to its mailbox goes on with that mailbox
// only (the same event again reads on from the stored token) and kicks the
// worker's pass for the others: the event lane never reads every mailbox.
// The
// CloudKit account read and share sweep run with work()'s passes only
// (worker): link.Center.SweepShares acts on its due marks outside its lock,
// so two at once could both close the link or sweep.
func (h *hubRuntime) runPass(ctx context.Context, ev *transport.Event, worker bool) (ownEcho bool) {
	if worker && h.ckAccountUnread() {
		h.refreshCloudKitAccount(ctx) // the bridge may have come up since start
	}
	if h.isHeld() || h.iCloudPaused() {
		return false
	}
	if h.sup.o.onPass != nil {
		h.sup.o.onPass()
	}
	if ev == nil || !h.processor().ReadsEvents() {
		h.laneMu.Lock()
		h.lastPass = h.sup.o.Clock()
		h.laneMu.Unlock()
	}
	if worker {
		defer h.sweepShares(ctx)
	}
	narrow := ev != nil && h.processor().ReadsEvents()
	for range 10 {
		pctx, cancel := context.WithTimeout(ctx, opTimeout)
		var rep actions.PassReport
		var err error
		if ev != nil {
			rep, err = h.processor().PassEvent(pctx, *ev)
			if !narrow {
				ev = nil // what the batch limit left: a full pass
			} else {
				// A repeat past the batch limit is the same event: its event_read
				// sample was taken on the first pass (a zero ArrivedAt records none).
				ev.ArrivedAt = time.Time{}
			}
		} else {
			rep, err = h.processor().Pass(pctx)
		}
		cancel()
		if err != nil {
			h.observe(err)
			log.Printf("hub: mailbox pass failed (%s)", errClass(err))
			return false
		}
		if rep.OwnEcho {
			return true
		}
		h.mu.Lock()
		h.lastRelay = h.sup.o.Clock()
		if rep.Read > 0 {
			h.lastTouch = h.lastRelay
		}
		h.mu.Unlock()
		if rep.Remaining == 0 {
			return false
		}
		if narrow {
			// The other mailboxes and queues are the worker's.
			h.kick(h.passKick)
		}
	}
	h.kick(h.passKick)
	return false
}

// linkUpkeep follows a link change (and backs it up on a timer): the pair
// keyboxes, the data zone's readers, the new phones' mailbox subscriptions,
// a pass over the mailboxes and the status.
func (h *hubRuntime) linkUpkeep(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	h.connectRelay(ctx)
	rt := h.relayT()
	if rt != nil {
		if err := h.center.PublishPairKeyboxes(ctx, rt); err != nil {
			h.observe(err)
			log.Printf("hub: pair keyboxes not written (%s)", errClass(err))
		}
	}
	vouched := h.relayVouched()
	h.syncReaders(ctx, rt, vouched)
	if zw, ok := rt.(zoneWatcher); ok && !h.relDown.Load() {
		h.watchZones(ctx, zw)
	}
	if !vouched && h.acct != nil && h.phoneLinked() {
		// A linked phone and no slot: the hub expects one. SLOT_ADDED is
		// best effort, so this backstop polls (at most every unvouchedPoll).
		if _, err := h.readAccount(ctx); err != nil {
			log.Printf("hub: reading the account state failed (%s)", errClass(err))
		}
	}
	h.pass(ctx)
	h.sup.poke()
}

// relayIDNamed follows a linked phone's device record naming a new relay id,
// or taking its stored id off another row:
// the link upkeep runs now and its short-retry window opens, and the account
// state is read afresh (the reader's unvouched window is dropped), so
// set_hub_readers names the phone and its admission stamp and paying state
// follow without waiting for an interval.
func (h *hubRuntime) relayIDNamed() {
	if h.acct != nil {
		h.acct.invalidate()
	}
	h.kick(h.linkKick)
	h.kick(h.soonKick)
	if h.paying != nil {
		h.paying.Recheck()
	}
}

// syncReaders sets the relay's hub readers to the linked phones the account
// state holds in a slot (link upkeep, and once before the first publish).
func (h *hubRuntime) syncReaders(ctx context.Context, rt transport.Transport, vouched bool) {
	if rs, ok := rt.(readersSetter); ok && vouched && h.acct != nil {
		// set_hub_readers is closed to an unvouched hub; the account state
		// it is computed from comes through the one door.
		set := func(ctx context.Context, linked []string) error {
			st, err := h.readAccount(ctx)
			if err != nil {
				return fmt.Errorf("hub: readers: account state: %w", err)
			}
			return rs.SetReadersFrom(ctx, st, linked)
		}
		rl, lists := rt.(readerLister)
		var before []string
		if lists {
			before = rl.Readers()
		}
		if err := h.center.SyncReaders(ctx, set); err != nil {
			h.noteNotVouched(err)
			h.readersFailLog.Printf("hub: readers not synced (%s)", logreason.With(errClass(err), err))
			return
		}
		// A phone that became a reader (or stopped being one) gets its
		// data-zone keybox with (or without) keys now, not at the next
		// full diff (KeysInZone reads the list).
		if lists && h.pub != nil && readersChanged(before, rl.Readers()) {
			h.pub.PublishSoon(slices.KindDeviceGrant)
		}
	}
}

// readersChanged: the reader list moved, unknown (nil) to known (even
// empty) included, which takes keys out of the zone.
func readersChanged(before, after []string) bool {
	return (before == nil) != (after == nil) || !goslices.Equal(before, after)
}

// soonWindow is the link check's short-retry window after a link change
// (worker only): its timer, its end, and the slotted set the last link
// check of the window saw.
type soonWindow struct {
	c       <-chan time.Time
	stop    func()
	until   time.Time
	checked bool   // a link check ran in this window
	slotted string // the slotted set at that check
}

// soonTick is one tick of the short-retry window. Per tick it costs one
// get_account_state; while the hub is unvouched, at most one per
// unvouchedPoll (the relay's limit: accountReader answers the ticks between
// from the last read). The full link check (keyboxes, readers,
// subscriptions, a pass) runs only on the window's first tick and when the slotted set
// changed since the last one, so a phone that is never promoted costs one
// read every linkSoonEvery for linkSoonFor, nothing more. The window ends
// once every linked phone holds the hub in a slot, or at its end; either
// way the PayingWatch re-reads then, so a headless hub paused for want of
// a paying phone resumes as soon as one is there.
func (h *hubRuntime) soonTick(ctx context.Context, w *soonWindow) {
	w.stop()
	w.c, w.stop = nil, func() {}
	settled, slotted, read := h.slotState(ctx)
	if read && (!w.checked || slotted != w.slotted) {
		h.linkUpkeep(ctx)
		w.checked, w.slotted = true, slotted
	}
	if read && settled {
		h.recheckPaying()
		return
	}
	if h.sup.o.Clock().Before(w.until) {
		w.c, w.stop = h.sup.o.soonTimer(linkSoonEvery)
		return
	}
	h.recheckPaying() // the window ran out unsettled: one more read
}

func (h *hubRuntime) recheckPaying() {
	if h.paying != nil {
		h.paying.Recheck()
	}
}

// slotState reads the account state once: settled when every linked phone
// with a relay id holds the hub in a slot, slotted the sorted set of the
// phones that do (a key), read false when it could not be read. A
// transport with no account state has nothing to wait for (settled).
func (h *hubRuntime) slotState(ctx context.Context) (settled bool, slotted string, read bool) {
	if h.acct == nil {
		return true, "", true
	}
	devices, err := h.st.Devices()
	if err != nil {
		return false, "", false
	}
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	st, err := h.readAccount(ctx) // throttled while unvouched
	cancel()
	if err != nil {
		return false, "", false
	}
	held := map[string]bool{}
	ids := make([]string, 0, len(st.GetPhones()))
	for _, p := range st.GetPhones() {
		held[p.GetPhoneDeviceId()] = true
		ids = append(ids, p.GetPhoneDeviceId())
	}
	sort.Strings(ids)
	settled = true
	for _, d := range devices {
		if d.RelayDeviceID != "" && !held[d.RelayDeviceID] {
			settled = false
		}
	}
	return settled, strings.Join(ids, ","), true
}

// subRetry is one refused zone subscription: how often it failed in a row
// and when the next attempt is due.
type subRetry struct {
	fails int
	next  time.Time
	// logged: the streak's refusal was logged (an expected one is not,
	// expectedRefusal; a later failure of another kind then is, once).
	logged bool
}

// maxSubBackoff caps the wait between attempts to subscribe a refused zone.
const maxSubBackoff = houseEvery

// expectedRefusal: the relay closing a zone (FORBIDDEN, ErrZoneForbidden)
// or refusing an unadmitted hub (HUB_NOT_VOUCHED) while no phone holds the
// hub in a slot (vouched false) is what it does by design, not news — a
// desktop host on CloudKit whose phones never used the relay sees it at
// every start (#2192). The same refusal while vouched, a rejected hub key
// (UNAUTHENTICATED: plain ErrForbidden), attestation and any other failure
// are logged.
func expectedRefusal(err error, vouched bool) bool {
	return !vouched && (errors.Is(err, transport.ErrZoneForbidden) || errors.Is(err, transport.ErrNotVouched))
}

// zoneKind names a zone in a log line (never its id).
func zoneKind(zone, data string) string {
	switch {
	case zone == data:
		return "data zone"
	case strings.HasPrefix(zone, transport.PairZone("")):
		return "pair zone"
	default:
		return "mailbox"
	}
}

// watchZones subscribes the hub's zones not subscribed yet. The relay
// refuses them (FORBIDDEN) until a phone holds the hub in a slot: a refused
// zone waits linkEvery, doubling up to maxSubBackoff, and is logged once
// until it succeeds (a refusal by design while the hub is unvouched is not
// logged, expectedRefusal); the hub becoming vouched (SLOT_ADDED, or a poll that
// sees a slot) clears the waits. A phone newly admitted while the hub was
// already vouched (retryZonesNow: a new admission stamp, SLOT_ADDED) makes
// the refused zones due now, keeping their failure count: a phone that
// named its relay id has its mailbox refused until the relay puts the hub
// in its slot, often within the same second, and its transport_switch must
// not wait linkEvery (#1761). A refusal after that still backs off, from
// the doubled wait, so admissions never make it spin. A subscription the
// relay confirmed means it is reachable; one the transport only queued for
// its next connect (transport.ErrWatchQueued, disconnected) counts as
// watched but says nothing of reach, so it never clears an outage the event
// lane noted.
func (h *hubRuntime) watchZones(ctx context.Context, zw zoneWatcher) {
	vouched := h.relayVouched()
	if _, ok := h.relayT().(relayAdmission); ok {
		if vouched && !h.wasVouched {
			clear(h.subRetry)
		}
		h.wasVouched = vouched
	}
	if h.zonesDue.Swap(false) {
		for _, r := range h.subRetry {
			r.next = time.Time{}
		}
	}
	zones, err := h.zones()
	if err != nil {
		log.Printf("hub: reading the linked phones failed (%s)", errClass(err))
	}
	now := h.sup.o.Clock()
	for _, z := range zones {
		if h.watched[z] {
			continue
		}
		r := h.subRetry[z]
		if r != nil && now.Before(r.next) {
			continue
		}
		err := zw.WatchZone(ctx, z)
		queued := errors.Is(err, transport.ErrWatchQueued)
		if err != nil && !queued {
			if r == nil {
				r = &subRetry{}
				h.subRetry[z] = r
			}
			if !r.logged && !expectedRefusal(err, vouched) {
				r.logged = true
				log.Printf("hub: the %s not subscribed (%s): retried with backoff", zoneKind(z, h.data), errClass(err))
			}
			r.fails++
			wait := h.sup.o.linkEvery << min(r.fails-1, 10)
			r.next = now.Add(min(wait, maxSubBackoff))
			continue
		}
		if r != nil && h.paying != nil && !queued {
			// The relay takes a zone it refused: a phone holds the hub in
			// a slot now, and may pay.
			h.paying.Recheck()
		}
		delete(h.subRetry, z)
		h.watched[z] = true
		if !queued {
			h.setUnreachable(false)
		}
	}
}

// housekeeping is the per-cycle upkeep: expired link requests, the epoch's
// age and seq cap, and the daily hygiene (CloudKit sweep, ledger prune).
func (h *hubRuntime) housekeeping(ctx context.Context) {
	h.retryCloudKitReset(ctx)
	h.refreshCloudKitAccount(ctx)
	h.retireOldCloudKitZones(ctx)
	h.savePhoneContact()
	if err := h.center.Sweep(); err != nil {
		log.Printf("hub: link sweep failed (%s)", errClass(err))
	}
	// Weekly on the relay, every 90 days elsewhere; never inside a running
	// switch (it begins its own epoch); on the relay not while held or
	// serving nobody, but for the hold's end (identity.RotateIfDue).
	rotated, err := h.kr.RotateIfDue(rotationAlso)
	if err != nil {
		log.Printf("hub: epoch rotation check failed (%s)", errClass(err))
	}
	if rotated {
		h.pub.PublishSoon(slices.AllKinds...)
	}
	h.stuck.check(h.kr, h.st, time.Now())
	// Relay sim rule 14: a retired epoch's keys go once every phone acked a
	// newer one and no held action is sealed in it, 7 days at most; an epoch
	// that began on the relay is erased then (ask #1066).
	if err := h.kr.RetireOld(); err != nil {
		log.Printf("hub: retiring old epochs failed (%s)", errClass(err))
	}
	if _, err := h.kr.EraseExpired(); err != nil {
		log.Printf("hub: erasing expired relay epochs failed (%s)", errClass(err))
	}
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	if !h.isHeld() {
		// What the switch to workbench_only failed to delete, and under any
		// policy a retired kind's records an earlier build published (#3058):
		// no source publishes those kinds now, so whatever is left is
		// retried here (not while paused or unvouched: then the hub deletes
		// nothing). Under full only the retired kinds are read.
		keep := keepAll
		if h.mode == policy.MobileWorkbenchOnly {
			keep = workbenchOnly
		}
		if left, err := publishedRecords(h.st, keep); err != nil {
			log.Printf("hub: reading what was published failed (%s)", errClass(err))
		} else {
			wipe(ctx, h.st, h.tr, h.data, left)
		}
	}
	pruneRecordingJobs(h.sup.o, h.st)
	sweepPhoneUploads(h.sup.o)
	for _, p := range h.processors() {
		if rep, err := p.Hygiene(ctx); err != nil {
			log.Printf("hub: hygiene failed (%s)", errClass(err))
		} else if rep.Ran {
			log.Printf("hub: hygiene: %d mailbox records deleted, %d ledger rows pruned", rep.Deleted, rep.Pruned)
		}
	}
	h.sup.poke()
}

// forwardPairEvents hands the link center's pairing narration to the
// control socket's pairing streams; a sas event gains MovesToRelay here,
// read on this goroutine, outside the supervisor's pairMu.
func (h *hubRuntime) forwardPairEvents(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-h.center.Events():
			if ev.Kind == link.EventSAS {
				ev.MovesToRelay = h.movesToRelay(ev)
			}
			h.sup.broadcast(ev)
		}
	}
}

// movesToRelay is the sas line's moves_to_relay (#2191, Q6): the phone
// paired through a Relay pairing slot, the hub runs on iCloud, and another
// linked phone has an iCloud route, which the move to Relay cuts off. A
// host without a switcher never moves. A failed route read answers true,
// past the plan's "false on any read error" (#2191 review): the Mac then
// warns when unsure, never stays silent before a move that cuts phones
// off. The answer is fixed at the sas: a transport switch between the sas
// and the owner's confirm can leave the line stale (a known limit). A
// replacement request that keeps its 4-digit code but flips the value is
// refused only when the confirm names the moves_to_relay it answered
// (ControlRequest.MovesToRelay); a confirm without it is not checked.
func (h *hubRuntime) movesToRelay(ev link.PairEvent) bool {
	if !ev.OverRelay || h.sw == nil || !h.sw.IsActive(transport.KindCloudKit) {
		return false
	}
	routes, err := h.st.ICloudRoutes()
	if err != nil {
		return true
	}
	self := strings.ToLower(ev.DeviceID)
	for id, icloud := range routes {
		if icloud && id != self {
			return true
		}
	}
	return false
}

// stop ends the goroutines; with keep set it then deletes from the data
// zone the published records whose kind keep refuses. The transport closes
// and the identity is zeroed last.
func (h *hubRuntime) stop(keep func(slices.Kind) bool) {
	h.cancel()
	h.wg.Wait()
	h.clearPhoneFacts()
	h.stopPusher()
	h.wiring.close()
	if keep != nil && !h.vouched() {
		// The data zone is closed to an unvouched hub: the records stay in
		// slice_state, so the next start (or the stopped wipe) retries.
		log.Printf("hub: not vouched on the relay: published records not deleted yet")
	} else if keep != nil {
		ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
		if published, err := publishedRecords(h.st, keep); err != nil {
			log.Printf("hub: reading what was published failed (%s)", errClass(err))
		} else {
			// While the bridge still runs: it is stopped after the wipe.
			wipeOthers(ctx, h.usedOthers(), h.data, published)
			wipe(ctx, h.st, h.tr, h.data, published)
		}
		cancel()
	}
	h.cloudKitStop() // while the bridge still runs
	h.stopBridge()
	h.closeTransports()
	h.kr.Wipe()
	h.id.Zero()
}

// setPhoneFacts tells the daemon's tower what this run serves: the phones
// linked to it (counted at each read) and whether its MobileSync mode limits
// the phone to agent alerts.
func (h *hubRuntime) setPhoneFacts(o Options) {
	if o.PhoneCounter != nil {
		st := h.st
		o.PhoneCounter.Set(func() (int, error) {
			devices, err := st.Devices()
			return len(devices), err
		})
	}
	if o.PhoneScope != nil {
		o.PhoneScope.Set(h.mode == policy.MobileWorkbenchOnly)
	}
}

// clearPhoneFacts is the stopped hub's answer: no phone linked, no scope.
func (h *hubRuntime) clearPhoneFacts() {
	if h.sup == nil {
		return
	}
	if c := h.sup.o.PhoneCounter; c != nil {
		c.Set(nil)
	}
	if s := h.sup.o.PhoneScope; s != nil {
		s.Set(false)
	}
}

// published is one record the publisher pushed: its plain record name and
// wire name.
type published struct{ record, wire string }

// keepAll is the filter that deletes only the retired kinds.
func keepAll(slices.Kind) bool { return true }

// publishedRecords lists the pushed records (slice_state) whose kind keep
// refuses, and every record of a retired kind (slices.RetiredKinds), which
// nothing keeps.
func publishedRecords(st *state.Store, keep func(slices.Kind) bool) ([]published, error) {
	var out []published
	kinds := make([]slices.Kind, 0, len(slices.AllKinds)+len(slices.RetiredKinds))
	for _, k := range slices.AllKinds {
		if !keep(k) {
			kinds = append(kinds, k)
		}
	}
	for _, k := range append(kinds, slices.RetiredKinds...) {
		recs, err := st.SliceHashes(string(k))
		if err != nil {
			return nil, err
		}
		for name, r := range recs {
			if r.WireName != "" {
				out = append(out, published{record: name, wire: r.WireName})
			}
		}
	}
	return out, nil
}

// wipe deletes recs from the data zone and forgets each one deleted (or
// already gone), so a later publish reseals it.
func wipe(ctx context.Context, st *state.Store, tr transport.Transport, zone string, recs []published) {
	if len(recs) == 0 {
		return
	}
	items := make([]transport.DeleteItem, len(recs))
	for i, r := range recs {
		items[i] = transport.DeleteItem{Name: r.wire}
	}
	out, err := tr.Delete(ctx, zone, items)
	if err != nil {
		log.Printf("hub: deleting %d published records failed (%s): retried", len(recs), errClass(err))
		return
	}
	var gone []string
	for i, o := range out {
		if i < len(recs) && o.Refused == nil {
			gone = append(gone, recs[i].record)
		}
	}
	err = st.WithTx(ctx, func(tx *sql.Tx) error {
		for _, r := range gone {
			if err := state.DeleteSliceState(tx, r); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		log.Printf("hub: forgetting deleted records failed (%s)", errClass(err))
		return
	}
	log.Printf("hub: %d published records deleted from the data zone", len(gone))
}

// devicesChanged tells Desktop's watch that the linked phones changed (a
// link, an unlink from either side, a grant): kinds is what a link-center
// change touched, and only device_grant counts. Desktop reads `hub status`
// again (its phones count, Learn's "iPhone paired"); the always-on hub's
// runner ticks at once.
func (h *hubRuntime) devicesChanged(kinds []string) {
	if h.sup == nil {
		return
	}
	for _, k := range kinds {
		if k == link.KindDeviceGrant {
			h.sup.notifyDesktop(ControlAnswer{Event: EventDevicesChanged, OK: true})
			h.sup.o.AOHRelay.phonesChanged() // the key keeper's reader add or remove (AOH Task 34)
			return
		}
	}
}

// typingRequested tells Desktop's watch that a linked phone newly asks to
// type (PROJ-16, OD-2): its device id and display name, nothing else.
// Desktop asks the owner with a macOS notice; a headless host has no watch.
func (h *hubRuntime) typingRequested(device, name string) {
	if h.sup == nil {
		return
	}
	h.sup.notifyDesktop(ControlAnswer{Event: EventTypingRequest, OK: true, DeviceID: device, Name: name})
}

// stuckRotationAfter: a relay hub's epoch rotates weekly, so one past this
// age means the rotation is held back (a running switch, held, or serving
// nobody before the hold's end).
const stuckRotationAfter = 14 * 24 * time.Hour

// stuckRotationNote logs, at most once a day, that a relay hub's epoch is
// past stuckRotationAfter. The housekeeping goroutine is its only caller.
type stuckRotationNote struct{ last time.Time }

func (n *stuckRotationNote) check(kr *identity.Keyring, st *state.Store, now time.Time) {
	if !n.last.IsZero() && now.Sub(n.last) < 24*time.Hour {
		return
	}
	if on, err := kr.OnRelay(); err != nil || !on {
		return
	}
	epochs, err := st.Epochs()
	if err != nil || len(epochs) == 0 {
		return
	}
	cur := epochs[len(epochs)-1]
	age := now.Sub(cur.CreatedAt)
	if age < stuckRotationAfter {
		return
	}
	n.last = now
	log.Printf("hub: epoch rotation is stuck: epoch %d is %d days old on the relay", cur.Epoch, int(age/(24*time.Hour)))
}

// notificationsOffChanged tells the Desktop watch a phone's notification
// permission flipped: the status event, with the status unchanged, makes the
// model re-read `hub phones` (setStatus alone stays quiet on an equal status).
func (h *hubRuntime) notificationsOffChanged(string) {
	if h.sup == nil {
		return
	}
	// statusMu is held through the notify, as setStatus does: a status change
	// in between would queue its event first and this stale one after it.
	h.sup.statusMu.Lock()
	defer h.sup.statusMu.Unlock()
	st := h.sup.status
	if h.afterStatusRead != nil {
		h.afterStatusRead()
	}
	h.sup.notifyDesktop(ControlAnswer{Event: EventStatus, OK: true, State: st.State, Reason: st.Reason})
}
