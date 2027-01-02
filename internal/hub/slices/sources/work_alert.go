package sources

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"math"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/hub/platform"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/slices"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/wire"
	notifyrules "watchtower/internal/notify"
	"watchtower/internal/watchmangoal"
)

// The work alert values (WorkAlertSlice, WorkAlertPolicy).
const (
	WorkAlertLifetime    = 7 * 24 * time.Hour
	alertMaxWorkbench    = 60
	alertMaxSession      = 60
	alertMaxBody         = 120
	alertStopHold        = 20 * time.Second
	alertDepartureWin    = 30 * time.Minute
	sessionsPerWorkbench = 50
)

// WorkAlertConfig wires the work alerts. Away nil is "always away" (no
// console, as on linux); Live nil is "nothing live, not settled" (liveOf);
// View (nil = none) is the Desktop's view (TerminalSessionOptions.View): the
// sessions waiting in its Undo batch (PROJ-17), which never alert and take
// no window slot, and the counts it shows over, which read as stopped; Now
// nil is time.Now.
type WorkAlertConfig struct {
	DB    *db.DB
	Store *state.Store
	Away  platform.Away
	Live  func() Liveness
	View  func() (hidden map[int64]bool, displayOver map[int64]ShownOver)
	Now   func() time.Time
	// ChatText says whether a phone may read the Watchman goal chat's text
	// (the gates of the tune_feed record: chat on, a phone with the chat
	// grant, MobileSync allowed); nil or false keeps a check-in report's text
	// out of the push.
	ChatText func() (bool, error)
	// Notify (nil = deliver every alert, phone mode away) is the owner's
	// notification rules for the phone.
	Notify NotifyRule
	// WorkbenchOnly is MobileSync workbench_only: the notice input publishes
	// only kinds of category agents.
	WorkbenchOnly bool
}

// NotifyRule is the owner's notification rules for the phone: Phone is
// notify.Resolve of kindID for the phone at now, Mode the phone mode
// (notify.PhoneModeAway or notify.PhoneModeAlways). An unreadable store
// answers the defaults. Snapshot is the rules as read once now: a pass asks
// it for every candidate without reading the store again.
type NotifyRule interface {
	Phone(ctx context.Context, kindID string, now time.Time) notifyrules.Decision
	Mode(ctx context.Context) string
	Snapshot(ctx context.Context) NotifyRule
}

// unmappedEventLogged keeps the unmapped-event line to one per process.
var unmappedEventLogged atomic.Bool

// KindOfEvent is the notification kind of a work alert's event ("" for an
// event the catalog has no kind of). A reached goal and a check-in travel as
// session_stopped, so they are agent.session_stopped.
func KindOfEvent(event string) string {
	switch event {
	case eventAsk:
		return "agent.ask"
	case eventPermission:
		return "agent.permission"
	case eventSessionStopped:
		return "agent.session_stopped"
	case eventSessionFailed:
		return "agent.session_failed"
	case EventChatAnswer:
		return "agent.chat_answer"
	}
	return ""
}

// WorkAlert is the ask_alert slice (WorkAlertSlice, workbench-remote spec
// §5.2), record ask_alert-<key>: one alert per stop of work in a published
// workbench — a new open ask, a pending permission request, a session that
// finished, waits for input or failed, a goal Watchman reached — pushed
// only while the owner is away (a stop left open at the Mac pushes once
// when the owner leaves; a session stop only when it began within 30
// minutes before the departure), never twice, and published until the stop
// resolves, at most WorkAlertLifetime after its push and, for a session's
// stop, at most WorkAlertLifetime after the stop began: an older stop is no
// candidate (alertCandidates). Under phone mode always the
// owner reads away at the Mac too, from the mode's first pass on (not
// retroactive). The owner's notification rules (Notify: route, pause, quiet
// hours) gate each alert when it would push; a refused one is dropped
// (muted-<key>), never pushed later; a push whose publish failed is decided
// again on each retry until it reaches the zone. Its second input is the notice outbox
// (noticeItems): notifications the Mac detected, as event notice, record
// ask_alert-ntc-<key>. The publisher seals it under K_alert (Sealer.Alert).
// The sidecar's work_alerts ledger holds keys and times only, never alert
// text.
func WorkAlert(c WorkAlertConfig) slices.Source {
	if c.Now == nil {
		c.Now = time.Now
	}
	return &workAlertSource{c: c}
}

type workAlertSource struct{ c WorkAlertConfig }

func (*workAlertSource) Kind() slices.Kind { return slices.KindAskAlert }

// The candidate events (WorkAlertPolicy.Event).
const (
	eventAsk            = "ask"
	eventPermission     = "permission"
	eventSessionStopped = "session_stopped"
	eventSessionFailed  = "session_failed"
)

// alertCandidate is one stop of work (WorkAlertPolicy.Candidate).
type alertCandidate struct {
	key, event                  string
	workbenchID                 int64
	sessionID, askID, requestID *int64
	startedAt                   time.Time
	title, body                 string
}

type alertAsk struct {
	id, workbenchID int64
	sessionID       *int64
	title, kind     string
	createdAt       time.Time
	quick           bool
}

// alertSession is a published session with its resolved state
// (WorkAlertPolicy.SessionInput).
type alertSession struct {
	id, workbenchID int64
	title           string
	kind            sessionKind
	stateAt         time.Time // zero = unknown, never pushes
	openAsks        int
	pendingRequest  bool
}

// alertReads is everything a pass reads from watchtower.db, in one snapshot.
type alertReads struct {
	names    map[int64]string
	asks     []alertAsk
	requests []pendingRequest
	sessions []alertSession
	goals    []alertGoal
	checkins []alertGoal
	// chatText: the check-in alerts may carry the report's text.
	chatText bool
}

// alertGoal is a goal Watchman reached and its newest session on the phone
// (nil = none shown).
type alertGoal struct {
	targetID, workbenchID int64
	sessionID             *int64
	title                 string
	reachedAt             time.Time
	text                  string // a check-in's report (checkinGoals); empty for a reached goal
}

func (s *workAlertSource) Items(ctx context.Context) ([]slices.Item, error) {
	c := s.c
	stamp := c.Now()
	// The hub's first enable; the heartbeat sets the same value.
	enabledAt, err := c.Store.EnsureMetaTime(ctx, state.MetaEnabledAt, stamp)
	if err != nil {
		return nil, err
	}
	rd, err := s.readPass(ctx, stamp)
	if err != nil {
		return nil, err
	}
	names, asks, sessions := rd.names, rd.asks, rd.sessions
	all := append(alertCandidates(asks, rd.requests, sessions, stamp), goalCandidates(rd.goals)...)
	all = append(all, checkinCandidates(rd.checkins, rd.chatText)...)

	// A stop an ask or a request stood for stays theirs once they resolve
	// (seen-only cover- rows, never pushed).
	covers := coveredStopKeys(sessions)
	for i, k := range covers {
		covers[i] = coverKey(k)
	}
	_, known, err := c.Store.NoteWorkAlerts(ctx, covers, nil, stamp)
	if err != nil {
		return nil, err
	}
	startedAt, err := c.Store.EnsureMetaTime(ctx, state.MetaWorkAlertsStartedAt, stamp)
	if err != nil {
		return nil, err
	}
	var candidates []alertCandidate
	for _, cand := range all {
		if _, ok := known[coverKey(cand.key)]; !ok && alertCounts(cand, enabledAt, startedAt) {
			candidates = append(candidates, cand)
		}
	}
	// One read of the notification rules for the whole pass.
	if c.Notify != nil {
		c.Notify = c.Notify.Snapshot(ctx)
	}
	always := c.Notify != nil && c.Notify.Mode(ctx) == notifyrules.PhoneModeAlways
	since, away, err := s.awaySince(ctx, stamp, always)
	if err != nil {
		return nil, err
	}
	zone := &askAlertZone{store: c.Store}
	dec, err := decideAlertPushes(ctx, c, candidates, known, zone, alertPushWindow{
		away: away, always: always, since: since, stamp: stamp,
	})
	if err != nil {
		return nil, err
	}
	// At the Mac only what already reached the zone stays: a push whose
	// publish failed waits for the next departure, so its first save (and
	// signal) never lands while the owner sits at the Mac.
	var inZone map[string]state.SliceRecord
	if !away {
		if inZone, err = zone.read(); err != nil {
			return nil, err
		}
		if inZone == nil {
			inZone = map[string]state.SliceRecord{}
		}
	}
	gen, marks, err := c.Store.NoteWorkAlerts(ctx, dec.keys, dec.pushing, stamp)
	if err != nil {
		return nil, err
	}
	// The notice input never fails the agent alerts: a pass without it
	// still publishes them, keeps the notices already published as they
	// are (Item.Keep, so none is deleted and signalled again) and the next
	// pass reads the outbox again.
	notices, err := noticeItems(ctx, c, c.WorkbenchOnly, away, stamp)
	if err != nil {
		log.Printf("hub: notices skipped this pass (%s)", errClass(err))
		if notices, err = keptNotices(c.Store); err != nil {
			return nil, err
		}
	}
	if err := c.Store.PruneWorkAlerts(ctx, stamp.Add(-WorkAlertLifetime), alertKeeping(notices, all, covers)); err != nil {
		return nil, err
	}
	quick := map[int64]bool{}
	for _, a := range asks {
		quick[a.id] = a.quick
	}
	var out []slices.Item
	for _, cand := range candidates {
		m, ok := marks[cand.key]
		if !ok || !m.Pushed() || m.Generation != gen || stamp.Sub(m.PushedAt) > WorkAlertLifetime || dec.muted[cand.key] {
			continue
		}
		if !zoneHolds(inZone, cand.key) {
			continue
		}
		b, err := wire.Marshal(alertPayload(cand, names[cand.workbenchID], cand.askID != nil && quick[*cand.askID]))
		if err != nil {
			return nil, fmt.Errorf("encoding a work alert: %w", err)
		}
		out = append(out, slices.Item{ID: cand.key, Payload: b})
	}
	for _, n := range notices {
		if !n.Keep && !zoneHolds(inZone, n.ID) {
			continue
		}
		out = append(out, n)
	}
	return out, nil
}

// readPass reads the Desktop's view, the chat-text setting and the pass's
// database half (read) in one read transaction.
func (s *workAlertSource) readPass(ctx context.Context, stamp time.Time) (alertReads, error) {
	c := s.c
	var (
		hidden map[int64]bool
		over   map[int64]ShownOver
	)
	if c.View != nil {
		hidden, over = c.View()
	}
	chatText := false
	if c.ChatText != nil {
		var err error
		if chatText, err = c.ChatText(); err != nil {
			return alertReads{}, err
		}
	}
	var rd alertReads
	if err := readTx(ctx, c.DB, func(tx *sql.Tx) error {
		var err error
		rd, err = s.read(ctx, tx, liveOf(c.Live), hidden, over, stamp)
		return err
	}); err != nil {
		return alertReads{}, err
	}
	rd.chatText = chatText
	return rd, nil
}

// askAlertZone is the ask_alert records in the zone: read once, when a
// pass needs it.
type askAlertZone struct {
	store *state.Store
	zone  map[string]state.SliceRecord
	done  bool
}

func (z *askAlertZone) read() (map[string]state.SliceRecord, error) {
	if !z.done {
		got, err := z.store.SliceHashes(string(slices.KindAskAlert))
		if err != nil {
			return nil, err
		}
		z.zone, z.done = got, true
	}
	return z.zone, nil
}

// zoneHolds reports whether the ask_alert record of id is in inZone; a nil
// inZone (the owner is away) holds everything.
func zoneHolds(inZone map[string]state.SliceRecord, id string) bool {
	if inZone == nil {
		return true
	}
	_, ok := inZone[string(slices.KindAskAlert)+"-"+id]
	return ok
}

// alertPushWindow is the pass's departure state: away (the owner left the
// Mac or the phone mode is always), since (the departure) and the stamp.
type alertPushWindow struct {
	away, always bool
	since, stamp time.Time
}

// alertDecision is what a pass notes: every candidate's key (plus the
// muted- key of each one the rules refuse), the ones pushed now, and the
// muted ones.
type alertDecision struct {
	keys    []string
	pushing map[string]bool
	muted   map[string]bool
}

// decideAlertPushes decides each candidate's push. Suppressed means
// dropped: an alert the rules refuse when it would push is remembered as
// muted and never pushed later.
func decideAlertPushes(ctx context.Context, c WorkAlertConfig, candidates []alertCandidate,
	known map[string]state.WorkAlertMark, zone *askAlertZone, w alertPushWindow,
) (alertDecision, error) {
	dec := alertDecision{
		keys:    make([]string, 0, len(candidates)),
		pushing: map[string]bool{},
		muted:   map[string]bool{},
	}
	for _, cand := range candidates {
		dec.keys = append(dec.keys, cand.key)
		if _, ok := known[mutedKey(cand.key)]; ok {
			dec.muted[cand.key] = true
			continue
		}
		pushed := known[cand.key].Pushed()
		if !w.away || (!pushed && !pushesNow(cand, w.since, w.always)) {
			continue
		}
		decide, err := mustDecide(c, cand, pushed, zone)
		if err != nil {
			return alertDecision{}, err
		}
		if decide && !c.Notify.Phone(ctx, KindOfEvent(cand.event), w.stamp).Deliver {
			if KindOfEvent(cand.event) == "" && unmappedEventLogged.CompareAndSwap(false, true) {
				// An event with no kind is not_capable, so muted for good:
				// a new event that KindOfEvent misses is said once.
				log.Printf("hub: work alert of event %s muted: it has no notification kind (unmapped_event)", cand.event)
			}
			dec.keys = append(dec.keys, mutedKey(cand.key))
			dec.muted[cand.key] = true
			continue
		}
		if !pushed {
			dec.pushing[cand.key] = true
		}
	}
	return dec, nil
}

// mustDecide reports whether the rules decide cand's push: a first push
// always, and a push whose publish failed (pushed, not in the zone) is
// retried only if the rules still let it through (NOTIFY-01): a Pause, a
// route turned off or quiet hours begun since stop it. An alert already in
// the zone is never muted, so it is never deleted. No rules decide nothing.
func mustDecide(c WorkAlertConfig, cand alertCandidate, pushed bool, zone *askAlertZone) (bool, error) {
	if c.Notify == nil {
		return false, nil
	}
	if !pushed {
		return true, nil
	}
	got, err := zone.read()
	if err != nil {
		return false, err
	}
	_, published := got[string(slices.KindAskAlert)+"-"+cand.key]
	return !published, nil
}

// alertKeeping is the work alert rows a prune keeps: the notices, every
// candidate's key with its cover- and muted- rows, and the covers.
func alertKeeping(notices []slices.Item, all []alertCandidate, covers []string) map[string]bool {
	keeping := map[string]bool{}
	for _, n := range notices {
		keeping[n.ID] = true
	}
	for _, cand := range all {
		keeping[cand.key] = true
		keeping[coverKey(cand.key)] = true
		keeping[mutedKey(cand.key)] = true
	}
	for _, k := range covers {
		keeping[k] = true
	}
	return keeping
}

// read is the pass's database half: the published workbenches, their open
// asks, the pending requests and the terminal_session window's sessions,
// outside the hidden sessions.
func (s *workAlertSource) read(ctx context.Context, tx *sql.Tx, live Liveness, hidden map[int64]bool,
	over map[int64]ShownOver, now time.Time,
) (alertReads, error) {
	rd := alertReads{names: map[int64]string{}}
	refs, err := publishedRefs(ctx, tx)
	if err != nil || len(refs) == 0 {
		return rd, err
	}
	for _, r := range refs {
		rd.names[r.id] = r.name
	}
	if rd.asks, err = openAlertAsks(ctx, tx, rd.names, hidden); err != nil {
		return rd, err
	}
	all, err := pendingRequests(ctx, tx, live, now)
	if err != nil {
		return rd, err
	}
	waiting := map[int64]bool{}
	for _, r := range all {
		if !hidden[r.SessionID] {
			rd.requests = append(rd.requests, r)
			waiting[r.SessionID] = true
		}
	}
	// The terminal_session slice's own window and states (Swift reads
	// TerminalSessionSlice.publishedSessions the same way): the hidden
	// sessions are left out before the window, a count shown over is over.
	published, err := TerminalSessions(s.c.DB, TerminalSessionOptions{
		Liveness: func() Liveness { return live }, Now: func() time.Time { return now },
		View: func() (map[int64]bool, map[int64]ShownOver) { return hidden, over },
	}).published(ctx, tx)
	if err != nil {
		return rd, err
	}
	for _, p := range published {
		a := alertSession{id: p.id, workbenchID: p.workbenchID, title: p.title, kind: p.state.kind,
			openAsks: p.state.openAsks, pendingRequest: waiting[p.id]}
		if p.stateAt != nil {
			a.stateAt = p.stateAt.Time
		}
		rd.sessions = append(rd.sessions, a)
	}
	if rd.goals, err = reachedGoals(ctx, tx, rd.names, rd.sessions, now); err != nil {
		return rd, err
	}
	rd.checkins, err = checkinGoals(ctx, tx, rd.names, rd.sessions, now)
	return rd, err
}

// reachedGoals is the goals of the published workbenches reached within
// WorkAlertLifetime, each with the session it opens (goalsWithSession).
func reachedGoals(ctx context.Context, tx *sql.Tx, names map[int64]string, shown []alertSession, now time.Time) ([]alertGoal, error) {
	return goalsWithSession(ctx, tx, names, shown, now, `SELECT target_id, reached_at, '' FROM watchman_goals
			WHERE reached_at IS NOT NULL AND datetime(reached_at) >= datetime(?)`)
}

// checkinGoals is the goals of the published workbenches whose last check-in
// landed within WorkAlertLifetime, each with the report text (the reply
// checkin_reply_id names; a deleted chat leaves no row, so no alert) and the
// session it opens (goalsWithSession).
func checkinGoals(ctx context.Context, tx *sql.Tx, names map[int64]string, shown []alertSession, now time.Time) ([]alertGoal, error) {
	return goalsWithSession(ctx, tx, names, shown, now, `SELECT g.target_id, g.checkin_at, CASE WHEN `+db.ChatNotLiveSlack+` THEN m.text ELSE '' END FROM watchman_goals g
			JOIN chat_messages m ON m.id = g.checkin_reply_id
			JOIN chat_conversations c ON c.id = m.conversation_id AND c.context_type = '`+db.WatchmanGoalContextType+`' AND c.context_id = CAST(g.target_id AS TEXT)
			WHERE g.checkin_at IS NOT NULL AND datetime(g.checkin_at) >= datetime(?)`)
}

// goalsWithSession reads the goals base selects (goal, stamp, text; one
// placeholder, the oldest stamp kept) with the session the alert opens, one of
// the shown sessions that show that goal (watchmangoal.ShownGoalTarget): a
// session under a child goal shows the child's chat, so a parent goal's alert
// never opens it and names no session when none of its own is shown (#3048).
// It is the goal's umbrella (goalUmbrella), which shows the goal's report, else
// the newest one.
func goalsWithSession(ctx context.Context, tx *sql.Tx, names map[int64]string, shown []alertSession, now time.Time, base string) ([]alertGoal, error) {
	all, err := goalAlertCandidates(ctx, tx, names, now, base)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	armings, err := db.WatchmanSessionArmings(ctx, tx)
	if err != nil {
		return nil, err
	}
	titles := map[int64]string{}
	for _, s := range shown {
		titles[s.id] = s.title
	}
	var out []alertGoal
	for len(all) > 0 {
		goal := all[0].goal
		n := 1
		for n < len(all) && all[n].goal.targetID == goal.targetID {
			n++
		}
		var own []goalAlertCandidate // newest first
		for _, c := range all[:n] {
			if !c.session.Valid || !c.target.Valid {
				continue
			}
			shows, err := watchmangoal.ShownGoalTarget(ctx, tx, c.session.Int64, c.target.Int64)
			if err != nil {
				return nil, err
			}
			if shows == goal.targetID {
				own = append(own, c)
			}
		}
		all = all[n:]
		opens := goalUmbrella(own, armings)
		if _, ok := titles[opens]; !ok {
			opens = 0
			for _, c := range own {
				if _, ok := titles[c.session.Int64]; ok {
					opens = c.session.Int64
					break
				}
			}
		}
		if opens != 0 {
			goal.sessionID, goal.title = int64Ptr(opens), titles[opens]
		}
		out = append(out, goal)
	}
	return out, nil
}

// goalUmbrella is db.WatchmanUmbrellas' umbrella among the sessions that show one
// goal, 0 = none: of those Watchman covers, as the watchman_session slice has it.
// Reaching a goal releases them all, so a reached goal with none covered takes
// any of its sessions, by the same order.
func goalUmbrella(own []goalAlertCandidate, armings map[int64]db.WatchmanSessionArming) int64 {
	var covered, all []db.UmbrellaCandidate
	for _, c := range own {
		if c.finished || c.bench != c.goal.workbenchID {
			continue
		}
		u := db.UmbrellaCandidate{SessionID: c.session.Int64, GoalTarget: c.goal.targetID, TargetID: c.target.Int64, ParentID: c.parent}
		if a, ok := armings[u.SessionID]; ok {
			u.OwnRow = a.OwnRow()
			covered = append(covered, u)
		}
		if c.reached {
			all = append(all, u)
		}
	}
	list := covered
	if len(list) == 0 {
		list = all
	}
	if len(list) == 0 {
		return 0
	}
	if umbrella, under := db.WatchmanUmbrellas(list)[list[0].SessionID]; under {
		return umbrella
	}
	return list[0].SessionID
}

// goalAlertCandidate is one (goal, session under it) row goalsWithSession
// chooses from.
type goalAlertCandidate struct {
	goal            alertGoal
	reached         bool // the goal is
	session, target sql.NullInt64
	parent, bench   int64 // of the session, 0 = none
	finished        bool
}

// goalAlertCandidates reads every row before goalsWithSession queries the
// same transaction again (watchmangoal.ShownGoalTarget).
func goalAlertCandidates(ctx context.Context, tx *sql.Tx, names map[int64]string, now time.Time, base string) ([]goalAlertCandidate, error) {
	rows, err := tx.QueryContext(ctx, `WITH RECURSIVE reached(goal, at, text) AS (`+base+`),
		down(goal, id) AS (SELECT goal, goal FROM reached UNION SELECT d.goal, t.id FROM targets t JOIN down d ON t.parent_id = d.id)
		SELECT r.goal, r.at, r.text, g.project_id, s.id, s.target_id,
			COALESCE(s.parent_session_id, 0), COALESCE(s.project_id, 0), s.finished_at IS NOT NULL,
			EXISTS (SELECT 1 FROM watchman_goals wg WHERE wg.target_id = r.goal AND wg.reached_at IS NOT NULL)
		FROM reached r JOIN targets g ON g.id = r.goal AND g.project_id IS NOT NULL
		LEFT JOIN down d ON d.goal = r.goal
		LEFT JOIN terminal_sessions s ON s.target_id = d.id AND s.`+db.NotDeletingSQL+`
		ORDER BY r.goal, s.last_active_at DESC, s.id DESC`, now.Add(-WorkAlertLifetime).UTC().Format(time.RFC3339))
	if err != nil {
		return nil, fmt.Errorf("reading the goals' alerts: %w", err)
	}
	defer rows.Close()
	var all []goalAlertCandidate
	for rows.Next() {
		var c goalAlertCandidate
		var at string
		if err := rows.Scan(&c.goal.targetID, &at, &c.goal.text, &c.goal.workbenchID, &c.session, &c.target,
			&c.parent, &c.bench, &c.finished, &c.reached); err != nil {
			return nil, fmt.Errorf("reading the goals' alerts: %w", err)
		}
		reached := parseDate(at)
		if _, published := names[c.goal.workbenchID]; !published || reached == nil {
			continue
		}
		c.goal.reachedAt = reached.Time
		all = append(all, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the goals' alerts: %w", err)
	}
	return all, nil
}

// goalCandidates is one alert per reached goal. It travels as a session stop
// — the phone's event list is closed — under a key of its own, so it opens
// the goal's session and the session's later moves do not sweep it.
func goalCandidates(goals []alertGoal) []alertCandidate {
	out := make([]alertCandidate, 0, len(goals))
	for _, g := range goals {
		out = append(out, alertCandidate{
			key:   "goal-" + strconv.FormatInt(g.targetID, 10) + "-" + strconv.FormatInt(g.reachedAt.UnixMilli(), 10),
			event: eventSessionStopped, workbenchID: g.workbenchID, sessionID: g.sessionID,
			startedAt: g.reachedAt, title: g.title, body: "Goal reached",
		})
	}
	return out
}

// checkinCandidates is one alert per fresh check-in report: a session stop of
// the goal's session under the key checkin-<goal>-<ms of checkin_at>, so the
// same report pushes once and the phone opens the goal's session (a dedicated
// event would change the phone's closed event list). The body is the report's
// first non-empty line where the phone may read the goal chat (withText),
// else checkinGenericBody.
func checkinCandidates(goals []alertGoal, withText bool) []alertCandidate {
	out := make([]alertCandidate, 0, len(goals))
	for _, g := range goals {
		body := checkinGenericBody
		if l := firstLine(g.text); withText && l != "" {
			body = l
		}
		out = append(out, alertCandidate{
			key:   "checkin-" + strconv.FormatInt(g.targetID, 10) + "-" + strconv.FormatInt(g.reachedAt.UnixMilli(), 10),
			event: eventSessionStopped, workbenchID: g.workbenchID, sessionID: g.sessionID,
			startedAt: g.reachedAt, title: g.title, body: body,
		})
	}
	return out
}

// checkinGenericBody is a check-in alert's body without the report's text.
const checkinGenericBody = "Progress report"

// firstLine is text's first line that holds more than whitespace.
func firstLine(text string) string {
	for _, l := range strings.Split(text, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}

// awaySince is when the owner left the Mac and whether they are away: the
// first pass that reads them away stores its stamp, the first pass that
// reads them back removes it. Under phone mode always (always) the owner
// reads away from the first pass of that mode, whose stamp it returns, and
// the away stamp goes: switching back to away while away then starts a
// fresh departure (its 30-minute window counts from the switch), not one
// left over from before the mode. A pass of mode away removes the always
// stamp, so the next switch is not retroactive either.
func (s *workAlertSource) awaySince(ctx context.Context, stamp time.Time, always bool) (time.Time, bool, error) {
	if always {
		if err := s.deleteMetaIfSet(state.MetaWorkAlertsAwaySince); err != nil {
			return time.Time{}, false, err
		}
		since, err := s.c.Store.EnsureMetaTime(ctx, state.MetaNotifyAlwaysSince, stamp)
		return since, true, err
	}
	if err := s.deleteMetaIfSet(state.MetaNotifyAlwaysSince); err != nil {
		return time.Time{}, false, err
	}
	away := true
	if s.c.Away != nil {
		var err error
		if away, err = s.c.Away.Away(); err != nil {
			return time.Time{}, false, err
		}
	}
	if !away {
		return time.Time{}, false, s.deleteMetaIfSet(state.MetaWorkAlertsAwaySince)
	}
	since, err := s.c.Store.EnsureMetaTime(ctx, state.MetaWorkAlertsAwaySince, stamp)
	return since, true, err
}

// deleteMetaIfSet removes a hub_meta value, reading first so a pass with
// nothing to remove takes no write lock.
func (s *workAlertSource) deleteMetaIfSet(key string) error {
	if _, ok, err := s.c.Store.Meta(key); err != nil || !ok {
		return err
	}
	return s.c.Store.DeleteMeta(key)
}

// pushesNow is whether an away pass pushes c: under phone mode always a
// candidate that began at or after the mode's first pass (since), else
// pushesWhileAway.
func pushesNow(c alertCandidate, since time.Time, always bool) bool {
	if always {
		return !c.startedAt.Before(since)
	}
	return pushesWhileAway(c, since)
}

// coverKey is the ledger key remembering that a stop was an ask's or a
// request's.
func coverKey(key string) string { return "cover-" + key }

// mutedKey is the ledger key remembering that the notification rules
// refused an alert when it would have pushed (seen only, never pushed).
func mutedKey(key string) string { return "muted-" + key }

// alertPayload is WorkAlertSlice.payload.
func alertPayload(c alertCandidate, workbenchName string, quick bool) secure.WorkAlertFields {
	workbench, _ := clipText(workbenchName, alertMaxWorkbench)
	session, _ := clipText(c.title, alertMaxSession)
	title := workbench
	if session != "" {
		title = workbench + " · " + session
	}
	body, _ := clipText(c.body, alertMaxBody)
	return secure.WorkAlertFields{
		Event: c.event, KindID: KindOfEvent(c.event), Key: c.key, WorkbenchID: c.workbenchID, WorkbenchName: workbench,
		SessionID: c.sessionID, AskID: c.askID, RequestID: c.requestID, Title: title, Body: body, Quick: quick,
	}
}

// alertCandidates is WorkAlertPolicy.candidates: asks first, then requests,
// then session stops, each in input order.
// A stop older than WorkAlertLifetime is none: an old session can enter the
// window after the mark of its stop was pruned.
func alertCandidates(asks []alertAsk, requests []pendingRequest, sessions []alertSession, now time.Time) []alertCandidate {
	titles := map[int64]string{}
	for _, s := range sessions {
		if _, ok := titles[s.id]; !ok {
			titles[s.id] = s.title
		}
	}
	sessionTitle := func(id *int64) string {
		if id == nil {
			return ""
		}
		return titles[*id]
	}
	var out []alertCandidate
	for _, a := range asks {
		out = append(out, alertCandidate{
			key: "ask-" + strconv.FormatInt(a.id, 10), event: eventAsk, workbenchID: a.workbenchID,
			sessionID: a.sessionID, askID: int64Ptr(a.id), startedAt: a.createdAt, title: sessionTitle(a.sessionID), body: a.title,
		})
	}
	for _, r := range requests {
		out = append(out, alertCandidate{
			key: "perm-" + strconv.FormatInt(r.ID, 10), event: eventPermission, workbenchID: r.WorkbenchID,
			sessionID: int64Ptr(r.SessionID), requestID: int64Ptr(r.ID), startedAt: r.CreatedAt,
			title: sessionTitle(int64Ptr(r.SessionID)), body: "Needs approval: " + r.ToolName,
		})
	}
	for _, s := range sessions {
		event, body, ok := stopOf(s.kind)
		age := now.Sub(s.stateAt)
		if !ok || s.stateAt.IsZero() || age < alertStopHold || age > WorkAlertLifetime || s.openAsks != 0 || s.pendingRequest {
			continue
		}
		out = append(out, alertCandidate{
			key: stopKey(s.id, s.stateAt), event: event, workbenchID: s.workbenchID, sessionID: int64Ptr(s.id),
			startedAt: s.stateAt, title: s.title, body: body,
		})
	}
	return out
}

// stopOf is WorkAlertPolicy.stop over the presentation state.
func stopOf(k sessionKind) (event, body string, ok bool) {
	switch k {
	case kindFinished:
		return eventSessionStopped, "Finished", true
	case kindStopped:
		return eventSessionStopped, "Waiting for you", true
	case kindFailed:
		return eventSessionFailed, "Failed", true
	// Sub-sessions working is no stop (PROJ-11, spec 2026-11-18 §6.5): the
	// parent waits on its children; the stop comes when the last one ends.
	case kindNotStarted, kindRunning, kindWorking, kindNeedsApproval, kindWaitingOnAsk, kindBackground, kindReadyToCheck,
		kindSpecReview, kindSubSessionsWorking:
	}
	return "", "", false
}

// alertCounts is WorkAlertPolicy.counts: asks from the hub's enabled_at,
// requests and stops also from the work alerts' own start.
func alertCounts(c alertCandidate, enabledAt, startedAt time.Time) bool {
	from := enabledAt
	if c.event != eventAsk && startedAt.After(from) {
		from = startedAt
	}
	return !c.startedAt.Before(from)
}

// pushesWhileAway is WorkAlertPolicy.pushesWhileAway: an ask or a request
// always; a stop only when it began within 30 minutes before the departure.
func pushesWhileAway(c alertCandidate, awaySince time.Time) bool {
	if c.event == eventAsk || c.event == eventPermission {
		return true
	}
	return !c.startedAt.Before(awaySince.Add(-alertDepartureWin))
}

// coveredStopKeys is WorkAlertPolicy.coveredStopKeys: the stop keys of every
// dated session with an open ask or a pending request.
func coveredStopKeys(sessions []alertSession) []string {
	var out []string
	for _, s := range sessions {
		if !s.stateAt.IsZero() && (s.openAsks > 0 || s.pendingRequest) {
			out = append(out, stopKey(s.id, s.stateAt))
		}
	}
	return out
}

// stopKey is the Kit's WorkAlertKey.stop: whole unix milliseconds, rounded
// to the nearest.
func stopKey(session int64, at time.Time) string {
	secs := float64(at.Unix()) + float64(at.Nanosecond())/1e9
	return "stop-" + strconv.FormatInt(session, 10) + "-" + strconv.FormatInt(int64(math.Round(secs*1000)), 10)
}

// openAlertAsks is the open asks of the published workbenches with a
// readable created_at, outside the hidden sessions and author loops.
func openAlertAsks(ctx context.Context, tx *sql.Tx, names map[int64]string, hidden map[int64]bool) ([]alertAsk, error) {
	rows, err := tx.QueryContext(ctx, `SELECT a.id, a.project_id, a.session_id, a.kind, a.title, a.payload, a.created_at
		FROM owner_asks a WHERE a.status = 'open' AND `+askVisible+` ORDER BY a.id`)
	if err != nil {
		return nil, fmt.Errorf("reading open asks: %w", err)
	}
	defer rows.Close()
	var out []alertAsk
	for rows.Next() {
		var (
			a                alertAsk
			payload, created string
		)
		if err := rows.Scan(&a.id, &a.workbenchID, &a.sessionID, &a.kind, &a.title, &payload, &created); err != nil {
			return nil, fmt.Errorf("reading open asks: %w", err)
		}
		at := parseDate(created)
		if _, published := names[a.workbenchID]; !published || at == nil || (a.sessionID != nil && hidden[*a.sessionID]) {
			continue
		}
		a.createdAt = at.Time
		if a.kind == "question" {
			v, _ := storedJSON(payload, "ask_alert-ask-"+strconv.FormatInt(a.id, 10), "payload")
			a.quick = v != nil && quickAnswer(v) != nil
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading open asks: %w", err)
	}
	return out, nil
}

// The chat_answer alert (iPhone chat spec §4.7): the event, its three kinds
// and their fixed bodies (never chat text, D14). The alert key is
// chat:<turn_id>:<kind>.
const (
	EventChatAnswer = "chat_answer"

	ChatAlertAnswer   = "answer"
	ChatAlertStopped  = "stopped"
	ChatAlertApproval = "approval"
)

// chatAlertBodies is the fixed body of each kind.
var chatAlertBodies = map[string]string{
	ChatAlertAnswer:   "Answer ready",
	ChatAlertStopped:  "The answer stopped",
	ChatAlertApproval: "Waiting for your approval",
}

// ChatAlertKey is the push ledger key of one (turn, kind).
func ChatAlertKey(turnID, kind string) string { return "chat:" + turnID + ":" + kind }

// ChatAlert is the chat_answer alert of one turn: the conversation's title
// (clipped like a session's) and the kind's fixed body. ok is false for an
// unknown kind.
func ChatAlert(conv int64, turnID, kind, convTitle string) (key string, f secure.WorkAlertFields, ok bool) {
	body, ok := chatAlertBodies[kind]
	if !ok {
		return "", secure.WorkAlertFields{}, false
	}
	title, _ := clipText(convTitle, alertMaxSession)
	key = ChatAlertKey(turnID, kind)
	return key, secure.WorkAlertFields{Event: EventChatAnswer, KindID: KindOfEvent(EventChatAnswer), Key: key, Title: title,
		Body: body, ConversationID: conv}, true
}
