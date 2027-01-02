package sources

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"maps"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/hub/alerts"
	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/slices"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	notifyrules "watchtower/internal/notify"
	"watchtower/internal/policy"

	"github.com/rivo/uniseg"
)

// Go twins of WorkAlertSliceTests: one sealed ask_alert per stop of work,
// pushed only while the owner is away, a stop left at the Mac pushed once on
// leaving, never twice; deleted when the stop resolves or 7 days after its
// push; nothing older than enabled_at.

const alertZone = "data/hubtest-acme"

type fakeAway struct {
	mu   sync.Mutex
	away bool
}

func (f *fakeAway) Away() (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.away, nil
}

type alertRig struct {
	t         *testing.T
	d         *db.DB
	st        *state.Store
	away      *fakeAway
	mu        sync.Mutex
	now       time.Time
	live      map[int64]bool
	hidden    map[int64]bool
	over      map[int64]ShownOver
	started   time.Time
	enabledAt time.Time
	kr        *identity.Keyring
	tr        *memfake.Fake
	chatText  bool            // the phone may read goal-chat text (WorkAlertConfig.ChatText)
	rule      *fakeNotifyRule // nil = WorkAlertConfig.Notify unset
	// workbenchOnly is MobileSync workbench_only (WorkAlertConfig.WorkbenchOnly).
	workbenchOnly bool
}

func newAlertRig(t *testing.T) *alertRig {
	t.Helper()
	st, err := state.Open(filepath.Join(t.TempDir(), "hub"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	r := &alertRig{t: t, d: openDB(t), st: st, away: &fakeAway{away: true}, now: time.Unix(1_800_000_000, 0).UTC(),
		live: map[int64]bool{}, hidden: map[int64]bool{}}
	r.started = r.now.Add(-10 * time.Minute)
	ctx := context.Background()
	if r.enabledAt, err = st.EnsureMetaTime(ctx, state.MetaEnabledAt, r.now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	// A hub whose work alerts have run since its enable.
	if _, err := st.EnsureMetaTime(ctx, state.MetaWorkAlertsStartedAt, r.enabledAt); err != nil {
		t.Fatal(err)
	}
	id, err := identity.New()
	if err != nil {
		t.Fatal(err)
	}
	if r.kr, err = identity.NewKeyring(id, st, r.clock); err != nil {
		t.Fatal(err)
	}
	r.tr = memfake.New(transport.KindCloudKit, r.clock)
	return r
}

func (r *alertRig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *alertRig) advance(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}

func (r *alertRig) setAway(v bool) {
	r.away.mu.Lock()
	r.away.away = v
	r.away.mu.Unlock()
}

func (r *alertRig) setLive(ids ...int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.live = map[int64]bool{}
	for _, id := range ids {
		r.live[id] = true
	}
}

func (r *alertRig) source() slices.Source {
	var rule NotifyRule
	if r.rule != nil {
		rule = r.rule
	}
	return WorkAlert(WorkAlertConfig{
		DB: r.d, Store: r.st, Away: r.away, Now: r.clock, Notify: rule, WorkbenchOnly: r.workbenchOnly,
		ChatText: func() (bool, error) { return r.chatText, nil },
		Live: func() Liveness {
			r.mu.Lock()
			defer r.mu.Unlock()
			l := Liveness{Runs: map[int64]time.Time{}, Settled: true}
			for id := range r.live {
				l.Runs[id] = r.started
			}
			return l
		},
		View: func() (map[int64]bool, map[int64]ShownOver) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return maps.Clone(r.hidden), maps.Clone(r.over)
		},
	})
}

func (r *alertRig) alerts() []secure.WorkAlertFields {
	r.t.Helper()
	items, err := r.source().Items(context.Background())
	if err != nil {
		r.t.Fatalf("Items: %v", err)
	}
	out := []secure.WorkAlertFields{}
	for _, it := range items {
		var p secure.WorkAlertFields
		if err := json.Unmarshal(it.Payload, &p); err != nil {
			r.t.Fatal(err)
		}
		if it.ID != p.Key {
			r.t.Fatalf("item %s carries key %s", it.ID, p.Key)
		}
		out = append(out, p)
	}
	return out
}

func (r *alertRig) keys() []string {
	var out []string
	for _, a := range r.alerts() {
		out = append(out, a.Key)
	}
	return out
}

func (r *alertRig) publisher() *slices.Publisher {
	return slices.NewPublisher(slices.Config{
		Store: r.st, Transport: r.tr, Sealer: secure.NewSealer(r.kr), DataZone: alertZone,
		Sources: []slices.Source{r.source()}, Spacing: time.Nanosecond, Clock: r.clock,
	})
}

func (r *alertRig) cycle(p *slices.Publisher) slices.CycleReport {
	r.t.Helper()
	rep, err := p.Cycle(context.Background(), []slices.Kind{slices.KindAskAlert})
	if err != nil {
		r.t.Fatalf("Cycle: %v", err)
	}
	return rep
}

// savedAlerts is the plain names of every alert saved, opened under K_alert
// as the phone's extension does.
func (r *alertRig) savedAlerts() []string {
	r.t.Helper()
	var out []string
	pub := r.kr.Signer().Public().(ed25519.PublicKey)
	for _, f := range r.tr.Frames() {
		if len(f) == 0 {
			continue
		}
		// The envelope's AAD binds its wire name, which a frame dump does
		// not carry: try every wire name the zone ever held.
		for _, w := range r.wireNames() {
			_, fr, err := secure.OpenSymmetric(f, []secure.EnvelopeClass{secure.ClassAlert},
				secure.Context{Zone: secure.ZoneData, WireName: w}, pub,
				func(h secure.Header) ([]byte, error) { return r.kr.AlertKey(h.Epoch) })
			if err == nil {
				out = append(out, fr.ID)
				break
			}
		}
	}
	return out
}

// wireNames is the alert wire names of asks and requests 1..50 (the tests'
// ids) and of every alert the sidecar knows as published.
func (r *alertRig) wireNames() []string {
	s := secure.NewSealer(r.kr)
	var out []string
	for i := int64(1); i <= 50; i++ {
		for _, plain := range []string{"ask_alert-" + askKey(i), "ask_alert-perm-" + strconv.FormatInt(i, 10)} {
			w, err := s.WireName(secure.ZoneData, plain)
			if err != nil {
				r.t.Fatal(err)
			}
			out = append(out, w)
		}
	}
	known, err := r.st.SliceHashes(string(slices.KindAskAlert))
	if err != nil {
		r.t.Fatal(err)
	}
	for _, k := range known {
		out = append(out, k.WireName)
	}
	return out
}

func (r *alertRig) signals() int {
	n := 0
	for _, f := range r.tr.Frames() {
		if len(f) == 0 {
			n++
		}
	}
	return n
}

func (r *alertRig) workbench(name string) int64 { return seedWorkbench(r.t, r.d, name) }

func (r *alertRig) session(project int64) int64 { return seedSession(r.t, r.d, project, "claude") }

func (r *alertRig) ask(a askSpec) int64 {
	if a.createdAt == "" {
		a.createdAt = dbStamp(r.clock())
	}
	if a.payload == "" {
		a.payload = "{}"
	}
	return seedAsk(r.t, r.d, a)
}

// setState writes the session's hook state entered at `at`.
func (r *alertRig) setState(id int64, st string, at time.Time, finished bool, failedError string) {
	stamp := db.AgentStateStamp(at)
	var agentState, stateAt, finishedAt, failedAt any
	if st != "" {
		agentState, stateAt = st, stamp
	}
	if finished {
		finishedAt = stamp
	}
	if failedError != "" {
		failedAt = stamp
	}
	execID(r.t, r.d, `UPDATE terminal_sessions SET agent_state = ?, agent_state_at = ?, finished_at = ?,
		agent_failed_at = ?, agent_error = ? WHERE id = ?`, agentState, stateAt, finishedAt, failedAt, failedError, id)
}

func (r *alertRig) request(session, workbench int64) int64 {
	return execID(r.t, r.d, `INSERT INTO permission_requests (terminal_session_id, workbench_id, tool_name, summary, status, created_at)
		VALUES (?, ?, 'Bash', 'git push', 'pending', ?)`, session, workbench, db.AgentStateStamp(r.clock()))
}

func (r *alertRig) answer(id int64) {
	execID(r.t, r.d, `UPDATE owner_asks SET status = 'answered', answer = '{}' WHERE id = ?`, id)
}

func (r *alertRig) marks() map[string]state.WorkAlertMark {
	r.t.Helper()
	_, m, err := r.st.NoteWorkAlerts(context.Background(), nil, nil, r.clock())
	if err != nil {
		r.t.Fatal(err)
	}
	return m
}

func askKey(id int64) string { return "ask-" + strconv.FormatInt(id, 10) }

func equalStrings(a, b []string) bool {
	return strings.Join(a, "|") == strings.Join(b, "|")
}

// ---- the away gate ----

func TestWorkAlertAtTheMacNothingIsPublished(t *testing.T) {
	r := newAlertRig(t)
	r.setAway(false)
	id := r.ask(askSpec{project: r.workbench("acme")})
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("alerts at the Mac: %v", got)
	}
	m, ok := r.marks()[askKey(id)]
	if !ok || m.Pushed() {
		t.Fatalf("mark %+v (seen %v), want seen and not pushed", m, ok)
	}
}

func TestWorkAlertGoingAwayPublishesTheStillOpenAsk(t *testing.T) {
	r := newAlertRig(t)
	r.setAway(false)
	id := r.ask(askSpec{project: r.workbench("acme")})
	p := r.publisher()
	r.cycle(p)
	if len(r.savedAlerts()) != 0 {
		t.Fatal("saved at the Mac")
	}
	r.advance(5 * time.Minute)
	r.setAway(true)
	r.cycle(p)
	if got := r.savedAlerts(); !equalStrings(got, []string{"ask_alert-" + askKey(id)}) || r.signals() != 1 {
		t.Fatalf("saved %v, %d signals", got, r.signals())
	}
}

func TestWorkAlertASecondAwayPeriodDoesNotRepushTheSameAsk(t *testing.T) {
	r := newAlertRig(t)
	id := r.ask(askSpec{project: r.workbench("acme")})
	p := r.publisher()
	r.cycle(p)
	r.setAway(false)
	r.advance(time.Minute)
	r.cycle(p)
	if got := r.keys(); !equalStrings(got, []string{askKey(id)}) {
		t.Fatalf("a pushed alert left at the Mac: %v", got)
	}
	r.setAway(true)
	r.advance(time.Minute)
	r.cycle(p)
	if got := r.savedAlerts(); len(got) != 1 || r.signals() != 1 {
		t.Fatalf("pushed again: %v, %d signals", got, r.signals())
	}
}

func TestWorkAlertAResolvedStopSeenAtTheMacNeverPushes(t *testing.T) {
	r := newAlertRig(t)
	r.setAway(false)
	id := r.ask(askSpec{project: r.workbench("acme")})
	r.alerts()
	r.answer(id)
	r.setAway(true)
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("alerts %v", got)
	}
}

// ---- no push storm ----

func TestWorkAlertAnUpgradedHubDoesNotPushOldStops(t *testing.T) {
	r := newAlertRig(t)
	if err := r.st.DeleteMeta(state.MetaWorkAlertsStartedAt); err != nil {
		t.Fatal(err)
	}
	project := r.workbench("acme")
	finished := r.session(project)
	r.setState(finished, "", r.clock().Add(-2*time.Minute), true, "")
	stopped := r.session(project)
	r.setLive(stopped)
	r.setState(stopped, "approval", r.clock().Add(-time.Minute), false, "")
	r.request(stopped, project)
	execID(t, r.d, `UPDATE permission_requests SET created_at = ?`, db.AgentStateStamp(r.clock().Add(-time.Minute)))
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("work from before the first pass alerts: %v", got)
	}
	// The positive control: a stop after the start still alerts.
	r.advance(30 * time.Second)
	r.setState(finished, "waiting", r.clock(), false, "")
	r.setLive(stopped, finished)
	r.advance(30 * time.Second)
	got := r.alerts()
	if len(got) != 1 || got[0].SessionID == nil || *got[0].SessionID != finished {
		t.Fatalf("alerts %v", got)
	}
}

func TestWorkAlertAStaleSuppressedStopDoesNotPushOnDeparture(t *testing.T) {
	r := newAlertRig(t)
	r.setAway(false)
	s := r.session(r.workbench("acme"))
	r.setState(s, "", r.clock().Add(-time.Minute), true, "")
	r.alerts()
	r.advance(31*time.Minute - time.Minute)
	r.setAway(true)
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("stale stop pushed: %v", got)
	}
	r.advance(time.Hour)
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("stale stop pushed later: %v", got)
	}
}

func TestWorkAlertARecentSuppressedStopPushesOnDeparture(t *testing.T) {
	r := newAlertRig(t)
	r.setAway(false)
	s := r.session(r.workbench("acme"))
	r.setState(s, "", r.clock().Add(-time.Minute), true, "")
	r.alerts()
	r.advance(29*time.Minute - time.Minute)
	r.setAway(true)
	if got := r.alerts(); len(got) != 1 || got[0].Body != "Finished" {
		t.Fatalf("alerts %v", got)
	}
}

func TestWorkAlertAnOldOpenAskStillPushesOnDeparture(t *testing.T) {
	r := newAlertRig(t)
	r.setAway(false)
	id := r.ask(askSpec{project: r.workbench("acme")})
	r.alerts()
	r.advance(5 * time.Hour)
	r.setAway(true)
	if got := r.keys(); !equalStrings(got, []string{askKey(id)}) {
		t.Fatalf("alerts %v", got)
	}
}

func TestWorkAlertTheDepartureIsTheFirstAwayPassAndClearsOnReturn(t *testing.T) {
	r := newAlertRig(t)
	r.setAway(false)
	r.alerts()
	if _, ok, _ := r.st.Meta(state.MetaWorkAlertsAwaySince); ok {
		t.Fatal("away_since set at the Mac")
	}
	r.setAway(true)
	left := r.clock()
	r.alerts()
	r.advance(time.Minute)
	r.alerts()
	if raw, _, _ := r.st.Meta(state.MetaWorkAlertsAwaySince); raw != state.SwiftSeconds(left) {
		t.Fatalf("away_since %q", raw)
	}
	r.setAway(false)
	r.alerts()
	if _, ok, _ := r.st.Meta(state.MetaWorkAlertsAwaySince); ok {
		t.Fatal("away_since kept after the return")
	}
}

// A push whose publish failed (no recorded hash) waits for the owner's next
// departure: it never first reaches the zone, with its signal, at the Mac.
func TestWorkAlertAPushThatNeverReachedTheZoneWaitsForTheNextDeparture(t *testing.T) {
	r := newAlertRig(t)
	id := r.ask(askSpec{project: r.workbench("acme")})
	if got := r.keys(); !equalStrings(got, []string{askKey(id)}) {
		t.Fatalf("pushed while away: %v", got)
	}
	r.setAway(false)
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("held at the Mac: %v", got)
	}
	p := r.publisher()
	r.advance(30 * time.Second)
	r.cycle(p)
	if len(r.savedAlerts()) != 0 || r.signals() != 0 {
		t.Fatal("saved at the Mac")
	}
	r.setAway(true)
	r.advance(30 * time.Second)
	r.cycle(p)
	if len(r.savedAlerts()) != 1 || r.signals() != 1 {
		t.Fatalf("saved %v, %d signals", r.savedAlerts(), r.signals())
	}
	r.setAway(false)
	r.advance(30 * time.Second)
	r.cycle(p)
	if got := r.keys(); !equalStrings(got, []string{askKey(id)}) || r.signals() != 1 {
		t.Fatalf("a published alert stays at the Mac: %v", got)
	}
}

// A session waiting in the Desktop's Undo batch (PROJ-17) never alerts.
func TestWorkAlertASessionInTheUndoBatchNeverAlerts(t *testing.T) {
	r := newAlertRig(t)
	project := r.workbench("acme")
	gone := r.session(project)
	r.setLive(gone)
	r.setState(gone, "waiting", r.clock().Add(-time.Minute), false, "")
	r.ask(askSpec{project: project, session: gone})
	r.request(gone, project)
	r.mu.Lock()
	r.hidden = map[int64]bool{gone: true}
	r.mu.Unlock()
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("alerts %v", got)
	}
	r.mu.Lock()
	r.hidden = map[int64]bool{}
	r.mu.Unlock()
	events := map[string]bool{}
	for _, a := range r.alerts() {
		events[a.Event] = true
	}
	if len(events) != 2 || !events[eventAsk] || !events[eventPermission] {
		t.Fatalf("after Undo: %v", events)
	}
}

// A hidden session takes no slot of the 50-per-workbench window (as
// WorkAlertSlice reads TerminalSessionSlice.publishedSessions): the 51st
// newest session's stop still alerts when one newer session is hidden.
func TestWorkAlertAHiddenSessionTakesNoWindowSlot(t *testing.T) {
	r := newAlertRig(t)
	project := r.workbench("acme")
	oldest := r.session(project)
	r.setState(oldest, "", r.clock().Add(-2*time.Minute), true, "")
	execID(t, r.d, `UPDATE terminal_sessions SET last_active_at = '2020-01-01T00:00:00Z' WHERE id = ?`, oldest)
	var hidden int64
	for i := 0; i < newestSessionsPerWorkbench; i++ {
		hidden = r.session(project)
	}
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("the 51st session alerted outside the window: %+v", got)
	}
	r.mu.Lock()
	r.hidden = map[int64]bool{hidden: true}
	r.mu.Unlock()
	got := r.alerts()
	if len(got) != 1 || *got[0].SessionID != oldest || got[0].Body != "Finished" {
		t.Fatalf("with one newer session hidden: %+v", got)
	}
}

// A background count the Desktop shows over reads stopped, so its stop
// alerts as WorkAlertSlice does; a newer report is agents working again.
func TestWorkAlertAShownOverCountAlertsAsStopped(t *testing.T) {
	r := newAlertRig(t)
	s := r.session(r.workbench("acme"))
	r.setLive(s)
	r.setState(s, "waiting", r.clock().Add(-time.Minute), false, "")
	reported := db.AgentStateStamp(r.clock().Add(-time.Minute))
	execID(t, r.d, `UPDATE terminal_sessions SET agent_background = 2, agent_background_at = ? WHERE id = ?`, reported, s)
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("agents working alerted: %+v", got)
	}
	r.mu.Lock()
	r.over = map[int64]ShownOver{s: {Run: r.started, ReportedAt: reported}}
	r.mu.Unlock()
	if got := r.alerts(); len(got) != 1 || got[0].Event != eventSessionStopped {
		t.Fatalf("shown over: %+v", got)
	}
	newer := db.AgentStateStamp(r.clock().Add(-30 * time.Second))
	execID(t, r.d, `UPDATE terminal_sessions SET agent_background_at = ? WHERE id = ?`, newer, s)
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("a newer report than the one shown over alerted: %+v", got)
	}
}

// ---- one stop, one push ----

func TestWorkAlertAWaitingOnAskSessionPushesOnlyTheAsk(t *testing.T) {
	r := newAlertRig(t)
	project := r.workbench("acme")
	s := r.session(project)
	id := r.ask(askSpec{project: project, session: s})
	got := r.alerts()
	if len(got) != 1 || got[0].Event != eventAsk || *got[0].AskID != id || got[0].Title != "acme · Session" || got[0].Body != "Which way?" {
		t.Fatalf("alerts %+v", got)
	}
}

func TestWorkAlertReadyToCheckPushesAsItsAskAndItsStopNeverAgain(t *testing.T) {
	r := newAlertRig(t)
	project := r.workbench("acme")
	s := r.session(project)
	r.setState(s, "", r.clock().Add(-2*time.Minute), true, "")
	id := r.ask(askSpec{project: project, kind: "check", session: s})
	if got := r.keys(); !equalStrings(got, []string{askKey(id)}) {
		t.Fatalf("alerts %v", got)
	}
	r.answer(id)
	r.advance(time.Minute)
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("the answered check's stop pushed: %v", got)
	}
}

func TestWorkAlertNeedsApprovalPushesOnlyTheRequest(t *testing.T) {
	r := newAlertRig(t)
	project := r.workbench("acme")
	s := r.session(project)
	r.setLive(s)
	r.setState(s, "approval", r.clock().Add(-time.Minute), false, "")
	id := r.request(s, project)
	got := r.alerts()
	if len(got) != 1 || got[0].Event != eventPermission || got[0].Key != "perm-"+strconv.FormatInt(id, 10) ||
		*got[0].RequestID != id || got[0].Body != "Needs approval: Bash" || got[0].Title != "acme · Session" {
		t.Fatalf("alerts %+v", got)
	}
}

func TestWorkAlertStopHold(t *testing.T) {
	r := newAlertRig(t)
	s := r.session(r.workbench("acme"))
	r.setLive(s)
	r.setState(s, "waiting", r.clock().Add(-19*time.Second), false, "")
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("a stop under 20 s pushed: %v", got)
	}
	at := r.clock().Add(-20 * time.Second)
	r.setState(s, "waiting", at, false, "")
	got := r.alerts()
	if len(got) != 1 || got[0].Event != eventSessionStopped || got[0].Body != "Waiting for you" || *got[0].SessionID != s ||
		got[0].Key != "stop-"+strconv.FormatInt(s, 10)+"-"+strconv.FormatInt(at.UnixMilli(), 10) {
		t.Fatalf("alerts %+v", got)
	}
}

func TestWorkAlertFinishedAndFailed(t *testing.T) {
	r := newAlertRig(t)
	project := r.workbench("acme")
	finished := r.session(project)
	r.setState(finished, "", r.clock().Add(-2*time.Minute), true, "")
	failed := r.session(project)
	r.setLive(failed)
	r.setState(failed, "waiting", r.clock().Add(-time.Minute), false, "rate_limit")
	got := map[int64]secure.WorkAlertFields{}
	for _, a := range r.alerts() {
		got[*a.SessionID] = a
	}
	if a := got[finished]; a.Event != eventSessionStopped || a.Body != "Finished" {
		t.Errorf("finished: %+v", a)
	}
	if a := got[failed]; a.Event != eventSessionFailed || a.Body != "Failed" {
		t.Errorf("failed: %+v", a)
	}
}

func TestWorkAlertAStopThatWorksAgainDropsItsRecord(t *testing.T) {
	r := newAlertRig(t)
	s := r.session(r.workbench("acme"))
	r.setLive(s)
	r.setState(s, "waiting", r.clock().Add(-time.Minute), false, "")
	p := r.publisher()
	r.cycle(p)
	if len(r.savedAlerts()) != 1 {
		t.Fatal("the stop was not saved")
	}
	r.setState(s, "working", r.clock(), false, "")
	r.advance(time.Second)
	if rep := r.cycle(p); rep.Deleted != 1 {
		t.Fatalf("report %+v", rep)
	}
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("alerts %v", got)
	}
}

func TestWorkAlertNothingBeforeEnabledAt(t *testing.T) {
	r := newAlertRig(t)
	project := r.workbench("acme")
	r.ask(askSpec{project: project, createdAt: dbStamp(r.enabledAt.Add(-time.Minute))})
	s := r.session(project)
	r.setState(s, "", r.enabledAt.Add(-time.Minute), true, "")
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("alerts %v", got)
	}
	if m := r.marks(); len(m) != 0 {
		t.Fatalf("old work remembered: %v", m)
	}
}

// ---- restart, republish, deletion ----

func TestWorkAlertAHubRestartRepublishesWithoutNewSignals(t *testing.T) {
	r := newAlertRig(t)
	project := r.workbench("acme")
	id := r.ask(askSpec{project: project})
	r.cycle(r.publisher())
	rebuilt := r.publisher()
	r.advance(30 * time.Second)
	r.cycle(rebuilt)
	if got := r.savedAlerts(); len(got) != 1 {
		t.Fatalf("a rebuilt hub saved again: %v", got)
	}
	execID(t, r.d, `UPDATE projects SET name = 'beta' WHERE id = ?`, project)
	r.advance(time.Second)
	if rep := r.cycle(rebuilt); rep.Saved != 1 {
		t.Fatalf("report %+v", rep)
	}
	if got := r.savedAlerts(); !equalStrings(got, []string{"ask_alert-" + askKey(id), "ask_alert-" + askKey(id)}) || r.signals() != 1 {
		t.Fatalf("saved %v, %d signals", got, r.signals())
	}
}

func TestWorkAlertAnsweredAskDropsItsRecordAndSignal(t *testing.T) {
	r := newAlertRig(t)
	id := r.ask(askSpec{project: r.workbench("acme"), title: "Ship the acme release?"})
	p := r.publisher()
	r.cycle(p)
	w, err := secure.NewSealer(r.kr).WireName(secure.ZoneData, "ask_alert-"+askKey(id))
	if err != nil {
		t.Fatal(err)
	}
	zone := r.zone()
	env, ok := zone[w]
	if !ok || strings.Contains(string(env), "acme") {
		t.Fatalf("alert present %v, or its title in the clear", ok)
	}
	if _, ok := zone[secure.SignalName(w)]; !ok {
		t.Fatal("no signal record")
	}
	r.answer(id)
	r.advance(time.Second)
	if rep := r.cycle(p); rep.Deleted != 1 {
		t.Fatalf("report %+v", rep)
	}
	if zone := r.zone(); len(zone) != 0 {
		t.Fatalf("left in the zone: %d records", len(zone))
	}
}

func (r *alertRig) zone() map[string][]byte {
	r.t.Helper()
	out := map[string][]byte{}
	var since uint64
	for {
		b, err := r.tr.Changes(context.Background(), alertZone, since)
		if err != nil {
			r.t.Fatal(err)
		}
		for _, s := range b.Changed {
			out[s.Name] = s.Envelope
		}
		for _, n := range b.Deleted {
			delete(out, n)
		}
		since = b.NewSeq
		if !b.More {
			return out
		}
	}
}

func TestWorkAlertAnAlertOlderThan7DaysIsDeletedAndNeverRaisedAgain(t *testing.T) {
	r := newAlertRig(t)
	id := r.ask(askSpec{project: r.workbench("acme")})
	p := r.publisher()
	r.cycle(p)
	r.advance(WorkAlertLifetime)
	if got := r.keys(); !equalStrings(got, []string{askKey(id)}) {
		t.Fatalf("exactly 7 days after the push: %v", got)
	}
	r.advance(time.Second)
	if rep := r.cycle(p); rep.Deleted != 1 {
		t.Fatalf("report %+v", rep)
	}
	if got := r.alerts(); len(got) != 0 || len(r.savedAlerts()) != 1 {
		t.Fatalf("raised again: %v", got)
	}
}

func TestWorkAlertAResolvedStopsRowIsPrunedAfter7Days(t *testing.T) {
	r := newAlertRig(t)
	project := r.workbench("acme")
	id := r.ask(askSpec{project: project})
	r.alerts()
	execID(t, r.d, `UPDATE owner_asks SET status = 'withdrawn' WHERE id = ?`, id)
	open := r.ask(askSpec{project: project})
	r.alerts()
	r.advance(WorkAlertLifetime + time.Second)
	r.alerts()
	m := r.marks()
	if _, ok := m[askKey(open)]; !ok || len(m) != 1 {
		t.Fatalf("marks %v", m)
	}
}

// A rotation moves the alerts with the sync generation (Swift's
// wipeForRotation): the alert is resealed and stays, with no second signal.
func TestWorkAlertSurvivesARotation(t *testing.T) {
	r := newAlertRig(t)
	id := r.ask(askSpec{project: r.workbench("acme")})
	p := r.publisher()
	r.cycle(p)
	if err := r.kr.Rotate(identity.ReasonManual); err != nil {
		t.Fatal(err)
	}
	r.advance(time.Second)
	if rep := r.cycle(p); rep.Saved != 1 || rep.Deleted != 0 {
		t.Fatalf("report %+v", rep)
	}
	if got := r.keys(); !equalStrings(got, []string{askKey(id)}) || r.signals() != 1 {
		t.Fatalf("after rotation: %v, %d signals", got, r.signals())
	}
}

// wipe is the CloudKit reset (state.WipeSyncState) at the rig's now, as the
// runtime runs it after an iCloud account change.
func (r *alertRig) wipe() {
	r.t.Helper()
	if err := r.st.WipeSyncState(context.Background(), r.clock().Add(-WorkAlertLifetime), r.clock().Add(-alerts.Freshness)); err != nil {
		r.t.Fatal(err)
	}
}

// twin of WorkAlertSliceTests.testAnAccountResetRaisesNoAlertForPushedWork
func TestWorkAlertAnAccountResetRaisesNoAlertForPushedWork(t *testing.T) {
	r := newAlertRig(t)
	project := r.workbench("acme")
	r.ask(askSpec{project: project})
	p := r.publisher()
	r.cycle(p)
	r.wipe()
	before := len(r.savedAlerts())
	r.advance(time.Second)
	r.cycle(p)
	if got := len(r.savedAlerts()); got != before {
		t.Fatalf("the new zone got %d alerts for an old ask", got-before)
	}
	// The positive control: an ask filed after the reset still alerts.
	r.advance(10 * time.Second)
	fresh := r.ask(askSpec{project: project})
	r.cycle(p)
	if got := r.savedAlerts()[before:]; !equalStrings(got, []string{"ask_alert-" + askKey(fresh)}) {
		t.Fatalf("after the reset: %v", got)
	}
}

// twin of WorkAlertSliceTests.testAnAlertNeverConfirmedPublishedIsRaisedAfterAReset
func TestWorkAlertAnAlertNeverConfirmedPublishedIsRaisedAfterAReset(t *testing.T) {
	r := newAlertRig(t)
	id := r.ask(askSpec{project: r.workbench("acme")})
	// Pushed, but no save ever recorded its hash.
	if got := r.keys(); !equalStrings(got, []string{askKey(id)}) {
		t.Fatalf("alerts %v", got)
	}
	if h, err := r.st.SliceHashes(string(slices.KindAskAlert)); err != nil || len(h) != 0 {
		t.Fatalf("hashes %v, %v", h, err)
	}
	r.wipe()
	r.cycle(r.publisher())
	if got := r.savedAlerts(); !equalStrings(got, []string{"ask_alert-" + askKey(id)}) {
		t.Fatalf("saved %v", got)
	}
}

// twin of WorkAlertSliceTests.testAnExpiredAlertOfAnOpenAskIsNotRaisedAgainAfterAReset
func TestWorkAlertAnExpiredAlertOfAnOpenAskIsNotRaisedAgainAfterAReset(t *testing.T) {
	r := newAlertRig(t)
	id := r.ask(askSpec{project: r.workbench("acme")})
	p := r.publisher()
	r.cycle(p)
	r.advance(WorkAlertLifetime + time.Second)
	r.cycle(p)
	if h, err := r.st.SliceHashes(string(slices.KindAskAlert)); err != nil || len(h) != 0 {
		t.Fatalf("the expired record is still in the zone: %v, %v", h, err)
	}
	r.wipe()
	r.advance(time.Second)
	r.cycle(p)
	if got := r.savedAlerts(); !equalStrings(got, []string{"ask_alert-" + askKey(id)}) {
		t.Fatalf("alerted once, ever: %v", got)
	}
}

// ---- payload ----

func TestWorkAlertThePayloadIsCappedAndTitled(t *testing.T) {
	r := newAlertRig(t)
	project := r.workbench(strings.Repeat("w", 61))
	s := r.session(project)
	execID(t, r.d, `UPDATE terminal_sessions SET title = ? WHERE id = ?`, strings.Repeat("s", 61), s)
	quick := `{"focus": [], "questions": [{"id": "q", "question": "Which?", "options": [{"label": "A", "recommended": true}, {"label": "B"}]}], "checklist": []}`
	id := r.ask(askSpec{project: project, title: strings.Repeat("t", 121), payload: quick, session: s})
	items, err := r.source().Items(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("items %d, %v", len(items), err)
	}
	var raw map[string]any
	if err := json.Unmarshal(items[0].Payload, &raw); err != nil {
		t.Fatal(err)
	}
	if items[0].ID != askKey(id) {
		t.Fatalf("id %s", items[0].ID)
	}
	if got := strings.Join(keysOf(raw), ","); got != "ask_id,body,event,key,kind_id,quick,session_id,title,workbench_id,workbench_name" {
		t.Fatalf("keys %s", got)
	}
	var p secure.WorkAlertFields
	_ = json.Unmarshal(items[0].Payload, &p)
	if uniseg.GraphemeClusterCount(p.WorkbenchName) != 60 ||
		p.Title != strings.Repeat("w", 59)+"… · "+strings.Repeat("s", 59)+"…" ||
		uniseg.GraphemeClusterCount(p.Body) != 120 || !strings.HasSuffix(p.Body, "…") ||
		p.WorkbenchID != project || *p.SessionID != s || !p.Quick {
		t.Fatalf("payload %+v", p)
	}
}

func TestWorkAlertAWorkbenchAskIsTitledByTheWorkbenchAlone(t *testing.T) {
	r := newAlertRig(t)
	r.ask(askSpec{project: r.workbench("acme"), kind: "check"})
	got := r.alerts()
	if len(got) != 1 || got[0].Title != "acme" || got[0].Quick || got[0].SessionID != nil {
		t.Fatalf("alerts %+v", got)
	}
}

func TestWorkAlertSkipsAuthorLoop(t *testing.T) {
	r := newAlertRig(t)
	r.setAway(false)
	project := r.workbench("acme")
	hidden := r.ask(askSpec{project: project, kind: "review"})
	shown := r.ask(askSpec{project: project})
	execID(t, r.d, `INSERT INTO spec_reviews (ask_id, status, queued_at, loop) VALUES (?, 'running', '2026-10-26T10:00:00Z', 'author')`, hidden)
	p := r.publisher()
	r.cycle(p)
	r.advance(5 * time.Minute)
	r.setAway(true)
	r.cycle(p)
	if got := r.savedAlerts(); !equalStrings(got, []string{"ask_alert-" + askKey(shown)}) {
		t.Fatalf("saved %v", got)
	}
}

// The sidecar's work_alerts ledger and hub_meta hold keys and times only:
// no workbench, session, ask or tool text.
func TestWorkAlertLedgerHoldsNoText(t *testing.T) {
	r := newAlertRig(t)
	project := r.workbench("acme-secret-wb")
	s := r.session(project)
	execID(t, r.d, `UPDATE terminal_sessions SET title = 'secret-session-title' WHERE id = ?`, s)
	r.ask(askSpec{project: project, session: s, title: "secret-ask-title"})
	other := r.session(project)
	r.setLive(other)
	r.setState(other, "approval", r.clock().Add(-time.Minute), false, "")
	execID(t, r.d, `INSERT INTO permission_requests (terminal_session_id, workbench_id, tool_name, summary, status, created_at)
		VALUES (?, ?, 'SecretTool', 'secret summary', 'pending', ?)`, other, project, db.AgentStateStamp(r.clock()))
	stopped := r.session(project)
	r.setState(stopped, "", r.clock().Add(-time.Minute), true, "")
	r.cycle(r.publisher())
	if n := len(r.alerts()); n != 3 {
		t.Fatalf("%d alerts, want 3", n)
	}
	key := regexp.MustCompile(`^(cover-)?(ask-[0-9]+|perm-[0-9]+|stop-[0-9]+-[0-9]+)$`)
	m := r.marks()
	if len(m) < 3 {
		t.Fatalf("ledger %v", m)
	}
	for k := range m {
		if !key.MatchString(k) {
			t.Errorf("ledger key %q is not a bare key", k)
		}
	}
	dump := r.sidecarText()
	for _, secret := range []string{"secret", "acme", "SecretTool", "Needs approval"} {
		if strings.Contains(dump, secret) {
			t.Errorf("the sidecar holds %q", secret)
		}
	}
}

// sidecarText is every text value of work_alerts and hub_meta.
func (r *alertRig) sidecarText() string {
	r.t.Helper()
	var b strings.Builder
	err := r.st.WithTx(context.Background(), func(tx *sql.Tx) error {
		for _, q := range []string{`SELECT key FROM work_alerts`, `SELECT key || '=' || value FROM hub_meta`} {
			if err := dumpText(tx, q, &b); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return b.String()
}

func dumpText(tx *sql.Tx, q string, b *strings.Builder) error {
	rows, err := tx.Query(q)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return err
		}
		b.WriteString(s + "\n")
	}
	return rows.Err()
}

// ---- a goal Watchman reached ----

// goal seeds a goal on a new target of project, reached at `at`, with a
// session on a sub-target.
func (r *alertRig) goal(project int64, at time.Time) (target, session int64) {
	const ins = `INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id, parent_id)
		VALUES ('t', 'custom', 'project', '2026-12-01', '2026-12-01', 'chat', ?, ?)`
	target = execID(r.t, r.d, ins, project, nil)
	sub := execID(r.t, r.d, ins, project, target)
	session = r.session(project)
	execID(r.t, r.d, `UPDATE terminal_sessions SET target_id = ?, title = 'Export' WHERE id = ?`, sub, session)
	execID(r.t, r.d, `INSERT INTO watchman_goals (target_id, goal, revision, updated_at, updated_by, reached_at) VALUES (?, 'secret goal text', 1, ?, 'owner_ui', ?)`,
		target, dbStamp(at), at.UTC().Format(time.RFC3339))
	return target, session
}

// The alert reads watchman_goals, so a write there feeds ask_alert.
func TestWorkAlertGoalTableFeedsTheAlert(t *testing.T) {
	for _, k := range ChangeTables["watchman_goals"] {
		if k == slices.KindAskAlert {
			return
		}
	}
	t.Fatalf("watchman_goals feeds %v", ChangeTables["watchman_goals"])
}

func TestWorkAlertGoalReachedPushesOnce(t *testing.T) {
	r := newAlertRig(t)
	wb := r.workbench("acme")
	target, session := r.goal(wb, r.clock())
	key := "goal-" + strconv.FormatInt(target, 10) + "-" + strconv.FormatInt(r.clock().UnixMilli(), 10)
	got := r.alerts()
	if len(got) != 1 || got[0].Key != key || got[0].Event != eventSessionStopped || got[0].Body != "Goal reached" ||
		got[0].Title != "acme · Export" || got[0].SessionID == nil || *got[0].SessionID != session {
		t.Fatalf("alerts %+v, want %s of session %d", got, key, session)
	}
	p := r.publisher()
	r.cycle(p)
	r.advance(time.Minute)
	r.cycle(p)
	if saved := r.savedAlerts(); !equalStrings(saved, []string{"ask_alert-" + key}) || r.signals() != 1 {
		t.Fatalf("saved %v, %d signals", saved, r.signals())
	}
	// The session goes to Undo: the goal is still reached, the alert names no session.
	r.hidden[session] = true
	if got := r.alerts(); len(got) != 1 || got[0].SessionID != nil {
		t.Fatalf("alerts %+v", got)
	}
	// The owner edits the goal: it is open again.
	execID(t, r.d, `UPDATE watchman_goals SET reached_at = NULL`)
	if got := r.keys(); len(got) != 0 {
		t.Fatalf("alerts %v of an open goal", got)
	}
}

func TestWorkAlertGoalReachedGates(t *testing.T) {
	r := newAlertRig(t)
	wb := r.workbench("acme")
	r.goal(wb, r.enabledAt.Add(-time.Minute)) // before the hub was on
	if got := r.keys(); len(got) != 0 {
		t.Fatalf("alerts %v", got)
	}
	r.setAway(false)
	r.goal(wb, r.clock())
	if got := r.keys(); len(got) != 0 {
		t.Fatalf("alerts at the Mac: %v", got)
	}
	r.advance(time.Minute)
	r.setAway(true)
	if got := r.keys(); len(got) != 1 {
		t.Fatalf("alerts after leaving: %v, want the goal", got)
	}
}

// The push of a reached goal fails: the goal stays reached and the next
// publish sends it.
func TestWorkAlertGoalReachedFailedPushIsRetried(t *testing.T) {
	r := newAlertRig(t)
	target, _ := r.goal(r.workbench("acme"), r.clock())
	key := "ask_alert-goal-" + strconv.FormatInt(target, 10) + "-" + strconv.FormatInt(r.clock().UnixMilli(), 10)
	p := r.publisher()
	r.tr.FailNext("save", transport.ErrUnavailable)
	_, _ = p.Cycle(context.Background(), []slices.Kind{slices.KindAskAlert})
	if got := r.savedAlerts(); len(got) != 0 {
		t.Fatalf("saved %v through a failed save", got)
	}
	r.advance(10 * time.Minute)
	r.cycle(p)
	if got := r.savedAlerts(); !equalStrings(got, []string{key}) {
		t.Fatalf("saved %v, want %s", got, key)
	}
}

// ---- a Watchman check-in report ----

// checkin stamps goal's last check-in at `at` with a reply of text in a chat
// message (replyID 0 = the reply's row is missing).
func (r *alertRig) checkin(goal int64, at time.Time, text string) {
	r.t.Helper()
	r.chatText = true
	conv := execID(r.t, r.d, `INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at) VALUES ('', ?, ?, 1, 1)`,
		db.WatchmanGoalContextType, strconv.FormatInt(goal, 10))
	reply := execID(r.t, r.d, `INSERT INTO chat_messages (conversation_id, role, text, created_at) VALUES (?, 'assistant', ?, 1)`, conv, text)
	execID(r.t, r.d, `UPDATE watchman_goals SET checkin_at = ?, checkin_reply_id = ? WHERE target_id = ?`, at.UTC().Format(time.RFC3339), reply, goal)
}

func TestWorkAlert_CheckinPushesOnce(t *testing.T) {
	r := newAlertRig(t)
	wb := r.workbench("acme")
	target, session := r.goal(wb, r.clock().Add(-30*24*time.Hour))
	at := r.clock()
	r.checkin(target, at, "\n  \nAll on track\nsecond line")
	key := "checkin-" + strconv.FormatInt(target, 10) + "-" + strconv.FormatInt(at.UnixMilli(), 10)
	got := r.alerts()
	if len(got) != 1 || got[0].Key != key || got[0].Event != eventSessionStopped || got[0].Body != "All on track" ||
		got[0].SessionID == nil || *got[0].SessionID != session {
		t.Fatalf("alerts %+v, want %s of session %d", got, key, session)
	}
	if again := r.keys(); !equalStrings(again, []string{key}) {
		t.Fatalf("second read %v, want the same key", again)
	}
	// A report older than WorkAlertLifetime pushes nothing.
	r.advance(WorkAlertLifetime + time.Hour)
	if got := r.keys(); len(got) != 0 {
		t.Fatalf("alerts %v of an old check-in", got)
	}
}

func TestWorkAlert_CheckinWithoutItsReplyIsNoAlert(t *testing.T) {
	r := newAlertRig(t)
	wb := r.workbench("acme")
	target, _ := r.goal(wb, r.clock().Add(-30*24*time.Hour))
	r.checkin(target, r.clock(), "report")
	execID(t, r.d, `DELETE FROM chat_messages`)
	if got := r.keys(); len(got) != 0 {
		t.Fatalf("alerts %v of a deleted chat", got)
	}
}

// The report's text reaches the push only where the phone may read the goal
// chat (the chat grant, chat on, MobileSync allowed); otherwise, with a
// whitespace-only reply, or a Live Slack reply, the body is generic.
func TestWorkAlert_CheckinBodyIsGatedLikeTheGoalChat(t *testing.T) {
	r := newAlertRig(t)
	wb := r.workbench("acme")
	target, _ := r.goal(wb, r.clock().Add(-30*24*time.Hour))
	r.checkin(target, r.clock(), "secret first line\nmore")
	body := func() string {
		t.Helper()
		got := r.alerts()
		if len(got) != 1 {
			t.Fatalf("alerts %+v", got)
		}
		return got[0].Body
	}
	if b := body(); b != "secret first line" {
		t.Fatalf("allowed: body %q", b)
	}
	r.chatText = false
	if b := body(); b != checkinGenericBody {
		t.Fatalf("gated: body %q", b)
	}
	r.chatText = true
	execID(t, r.d, `UPDATE chat_messages SET text = ' ' || char(10) || '  '`)
	if b := body(); b != checkinGenericBody {
		t.Fatalf("blank reply: body %q", b)
	}
	execID(t, r.d, `UPDATE chat_messages SET text = 'live text'`)
	execID(t, r.d, `UPDATE chat_conversations SET live_slack_since = (SELECT MIN(id) FROM chat_messages)`)
	if b := body(); b != checkinGenericBody {
		t.Fatalf("live slack reply: body %q", b)
	}
}

// The check-in text goes into the one record every phone receives, so it
// needs every linked phone to hold the chat grant (not one of them).
func TestConfig_GoalChatTextNeedsEveryPhone(t *testing.T) {
	r := newAlertRig(t)
	link := func(id string) {
		t.Helper()
		if err := r.st.WithTx(context.Background(), func(tx *sql.Tx) error {
			return state.LinkDevice(tx, state.Device{ID: id, Name: "p", Scope: "private", LinkedAt: r.clock()})
		}); err != nil {
			t.Fatal(err)
		}
	}
	const a, b = "AAAAAAAA-0000-4000-8000-000000000002", "BBBBBBBB-0000-4000-8000-000000000002"
	link(a)
	link(b)
	c := Config{Store: r.st, Mode: policy.MobileAllowed, Tune: &TuneFeedOptions{Available: func() bool { return true }}}
	text := func() bool {
		t.Helper()
		ok, err := c.goalChatText()
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !text() {
		t.Fatal("two phones with the grant: text allowed")
	}
	if err := r.st.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE devices SET chat_allowed = 0 WHERE device_id = ?`, b)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if text() {
		t.Fatal("one phone without the grant: generic body")
	}
}

// A parent goal's report opens a session that shows that goal, never one
// under a child goal that shows the child's chat (#3048 codex 8); with no
// such session the alert opens the goal itself.
func TestWorkAlert_CheckinOfAParentGoalSkipsAChildGoalsSession(t *testing.T) {
	r := newAlertRig(t)
	wb := r.workbench("acme")
	parent, own := r.goal(wb, r.clock().Add(-30*24*time.Hour))
	execID(t, r.d, `UPDATE watchman_goals SET reached_at = NULL WHERE target_id = ?`, parent)
	if err := r.d.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: parent, ArmedAt: r.clock().Add(-time.Hour), ArmedBy: "desktop"}); err != nil {
		t.Fatal(err)
	}
	child := execID(t, r.d, `INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id, parent_id)
		VALUES ('c', 'custom', 'project', '2026-12-01', '2026-12-01', 'chat', ?, ?)`, wb, parent)
	execID(t, r.d, `INSERT INTO watchman_goals (target_id, goal, revision, updated_at, updated_by) VALUES (?, 'child goal', 1, ?, 'owner_ui')`,
		child, dbStamp(r.clock()))
	if err := r.d.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: child, ArmedAt: r.clock().Add(-time.Hour), ArmedBy: "desktop"}); err != nil {
		t.Fatal(err)
	}
	other := r.session(wb)
	execID(t, r.d, `UPDATE terminal_sessions SET target_id = ?, title = 'Child', last_active_at = '2099-01-01T00:00:00Z' WHERE id = ?`, child, other)
	execID(t, r.d, `UPDATE terminal_sessions SET last_active_at = '2000-01-01T00:00:00Z' WHERE id = ?`, own)
	r.checkin(parent, r.clock(), "All on track")
	got := r.alerts()
	if len(got) != 1 || got[0].SessionID == nil || *got[0].SessionID != own {
		t.Fatalf("alerts %+v, want session %d (not the child goal's %d)", got, own, other)
	}
	r.hidden[own] = true
	if got := r.alerts(); len(got) != 1 || got[0].SessionID != nil {
		t.Fatalf("alerts %+v, want the goal itself", got)
	}
}

// A goal's report opens the session handed over by its own row on a task under
// the goal, not a newer one on that task nobody handed over.
func TestWorkAlert_CheckinOpensTheMovedHandedOverSession(t *testing.T) {
	r := newAlertRig(t)
	wb := r.workbench("acme")
	goal, own := r.goal(wb, r.clock().Add(-30*24*time.Hour))
	execID(t, r.d, `UPDATE watchman_goals SET reached_at = NULL WHERE target_id = ?`, goal)
	task := execID(t, r.d, `INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id, parent_id)
		VALUES ('c', 'custom', 'project', '2026-12-01', '2026-12-01', 'chat', ?, ?)`, wb, goal)
	other := r.session(wb)
	execID(t, r.d, `UPDATE terminal_sessions SET target_id = ?, last_active_at = '2099-01-01T00:00:00Z' WHERE id = ?`, task, other)
	execID(t, r.d, `UPDATE terminal_sessions SET target_id = ?, last_active_at = '2000-01-01T00:00:00Z' WHERE id = ?`, task, own)
	if err := r.d.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: own, ArmedAt: r.clock().Add(-time.Hour), ArmedBy: "desktop"}); err != nil {
		t.Fatal(err)
	}
	r.checkin(goal, r.clock(), "All on track")
	if got := r.alerts(); len(got) != 1 || got[0].SessionID == nil || *got[0].SessionID != own {
		t.Fatalf("alerts %+v, want session %d (not %d)", got, own, other)
	}
}

// A goal's alert opens the goal's umbrella, which shows its report, and not a
// sub-session that was active later. A reached goal has nobody handed over any
// more; its sessions are then told apart by the same order.
func TestWorkAlert_AGoalOpensItsUmbrella(t *testing.T) {
	for name, c := range map[string]struct {
		reached, armed bool
		set            func(r *alertRig, umbrella, sub int64)
		want           string
	}{
		"a report":               {false, true, nil, "umbrella"},
		"reached":                {true, false, nil, "umbrella"},
		"a report, taken back":   {false, false, nil, "sub"},
		"the umbrella is hidden": {false, true, func(r *alertRig, umbrella, _ int64) { r.hidden[umbrella] = true }, "sub"},
		"the umbrella is over": {true, false, func(r *alertRig, umbrella, _ int64) {
			execID(r.t, r.d, `UPDATE terminal_sessions SET finished_at = '2026-12-01T00:00:00Z' WHERE id = ?`, umbrella)
		}, "sub"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newAlertRig(t)
			wb := r.workbench("acme")
			goal, umbrella := r.goal(wb, r.clock())
			task := execID(t, r.d, `INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id, parent_id)
				VALUES ('c', 'custom', 'project', '2026-12-01', '2026-12-01', 'chat', ?, ?)`, wb, goal)
			sub := r.session(wb)
			execID(t, r.d, `UPDATE terminal_sessions SET target_id = ?, last_active_at = '2000-01-01T00:00:00Z' WHERE id = ?`, goal, umbrella)
			execID(t, r.d, `UPDATE terminal_sessions SET target_id = ?, parent_session_id = ?, last_active_at = '2099-01-01T00:00:00Z' WHERE id = ?`, task, umbrella, sub)
			if !c.reached {
				execID(t, r.d, `UPDATE watchman_goals SET reached_at = NULL`)
				r.checkin(goal, r.clock(), "All on track")
			}
			if c.armed {
				if err := r.d.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: goal, ArmedAt: r.clock().Add(-time.Hour), ArmedBy: "desktop"}); err != nil {
					t.Fatal(err)
				}
			} else if !c.reached { // both still show the goal's target
				execID(t, r.d, `UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, goal, sub)
			}
			if c.set != nil {
				c.set(r, umbrella, sub)
			}
			want := map[string]int64{"umbrella": umbrella, "sub": sub}[c.want]
			if got := r.alerts(); len(got) != 1 || got[0].SessionID == nil || *got[0].SessionID != want {
				t.Fatalf("alerts %+v, want one that opens the %s, session %d", got, c.want, want)
			}
		})
	}
}

// ---- the notification rules (notifyrules.Resolve, phone_mode) ----

// fakeNotifyRule is a NotifyRule the test moves: phone answers each kind
// (nil = deliver), mode is the phone mode ("" = away).
type fakeNotifyRule struct {
	mu    sync.Mutex
	mode  string
	phone func(kindID string, now time.Time) notifyrules.Decision
	asked []string
}

func (f *fakeNotifyRule) Phone(_ context.Context, kindID string, now time.Time) notifyrules.Decision {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, kindID)
	if f.phone == nil {
		return notifyrules.Decision{Deliver: true, Reason: notifyrules.ReasonOK}
	}
	return f.phone(kindID, now)
}

func (f *fakeNotifyRule) Mode(context.Context) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mode == "" {
		return notifyrules.PhoneModeAway
	}
	return f.mode
}

// Snapshot is the fake itself: the test moves it between passes only.
func (f *fakeNotifyRule) Snapshot(context.Context) NotifyRule { return f }

func (f *fakeNotifyRule) set(mode string, phone func(string, time.Time) notifyrules.Decision) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mode, f.phone = mode, phone
}

func (f *fakeNotifyRule) kinds() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.asked...)
}

// refusing refuses kindID with reason and delivers every other kind.
func refusing(kindID string, reason notifyrules.Reason) func(string, time.Time) notifyrules.Decision {
	return func(k string, _ time.Time) notifyrules.Decision {
		if k == kindID {
			return notifyrules.Decision{Reason: reason}
		}
		return notifyrules.Decision{Deliver: true, Reason: notifyrules.ReasonOK}
	}
}

// An alert the rule refuses when it would push is dropped, not held: turning
// the route back on never pushes it late.
func TestWorkAlert_RouteOffDropsNotHolds(t *testing.T) {
	r := newAlertRig(t)
	r.rule = &fakeNotifyRule{}
	r.rule.set(notifyrules.PhoneModeAway, refusing("agent.ask", notifyrules.ReasonRouteOff))
	id := r.ask(askSpec{project: r.workbench("acme")})
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("alerts with the route off: %+v", got)
	}
	m := r.marks()
	if mk, ok := m[mutedKey(askKey(id))]; !ok || mk.Pushed() {
		t.Fatalf("muted mark %+v (%v), want seen only", mk, ok)
	}
	if mk := m[askKey(id)]; mk.Pushed() {
		t.Fatalf("the ask's mark %+v was pushed", mk)
	}
	r.rule.set(notifyrules.PhoneModeAway, nil)
	r.advance(time.Minute)
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("alerts once the route is back on: %+v", got)
	}
	// The muted mark lives as long as the ask is open.
	r.advance(WorkAlertLifetime + time.Hour)
	r.alerts()
	if _, ok := r.marks()[mutedKey(askKey(id))]; !ok {
		t.Fatal("the muted mark of an open ask was pruned")
	}
}

func TestWorkAlert_QuietDropsAndQuietEndPushesNothingLate(t *testing.T) {
	r := newAlertRig(t)
	r.rule = &fakeNotifyRule{}
	quiet := func(string, time.Time) notifyrules.Decision {
		return notifyrules.Decision{Reason: notifyrules.ReasonQuiet}
	}
	r.rule.set(notifyrules.PhoneModeAway, quiet)
	project := r.workbench("acme")
	early := r.ask(askSpec{project: project})
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("alerts in quiet hours: %+v", got)
	}
	r.rule.set(notifyrules.PhoneModeAway, nil) // quiet hours end
	r.advance(time.Minute)
	later := r.ask(askSpec{project: project})
	if got := r.keys(); !equalStrings(got, []string{askKey(later)}) {
		t.Fatalf("alerts after quiet hours %v, want only %s (not %s late)", got, askKey(later), askKey(early))
	}
}

// Pausing the Mac alone leaves the phone's pushes as they are.
func TestWorkAlert_PausedMacAloneStillPushes(t *testing.T) {
	r := newAlertRig(t)
	r.rule = &fakeNotifyRule{}
	s := notifyrules.DefaultSettings()
	s.PausedMac = true
	r.rule.set(notifyrules.PhoneModeAway, func(k string, now time.Time) notifyrules.Decision {
		return notifyrules.Resolve(k, notifyrules.DevicePhone, now, s, nil)
	})
	id := r.ask(askSpec{project: r.workbench("acme")})
	if got := r.keys(); !equalStrings(got, []string{askKey(id)}) {
		t.Fatalf("alerts %v, want %s", got, askKey(id))
	}
}

func TestWorkAlert_AlwaysModePushesAtTheMac(t *testing.T) {
	r := newAlertRig(t)
	r.setAway(false)
	r.rule = &fakeNotifyRule{}
	project := r.workbench("acme")
	s := r.session(project)
	r.setLive(s)
	r.setState(s, "waiting", r.clock().Add(-time.Minute), false, "")
	r.rule.set(notifyrules.PhoneModeAlways, nil)
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("a stop that began before the switch pushed: %+v", got)
	}
	r.advance(time.Minute)
	id := r.ask(askSpec{project: project})
	if got := r.keys(); !equalStrings(got, []string{askKey(id)}) {
		t.Fatalf("alerts at the Mac in always mode %v, want %s", got, askKey(id))
	}
	// Back to away mode at the Mac: the switch's stamp goes.
	r.rule.set(notifyrules.PhoneModeAway, nil)
	r.alerts()
	if _, ok, err := r.st.Meta(state.MetaNotifyAlwaysSince); err != nil || ok {
		t.Fatalf("always-since kept in away mode (%v, %v)", ok, err)
	}
}

// Entering always mode removes the away stamp, so a switch back to away
// while away is a fresh departure stamped at the switch.
func TestWorkAlert_AlwaysModeDropsTheAwayStamp(t *testing.T) {
	r := newAlertRig(t)
	r.rule = &fakeNotifyRule{}
	r.rule.set(notifyrules.PhoneModeAway, nil)
	r.alerts()
	if _, ok, err := r.st.Meta(state.MetaWorkAlertsAwaySince); err != nil || !ok {
		t.Fatalf("no away stamp while away (%v, %v)", ok, err)
	}
	r.advance(time.Hour)
	r.rule.set(notifyrules.PhoneModeAlways, nil)
	r.alerts()
	if _, ok, err := r.st.Meta(state.MetaWorkAlertsAwaySince); err != nil || ok {
		t.Fatalf("away stamp kept in always mode (%v, %v)", ok, err)
	}
	r.advance(time.Hour)
	r.rule.set(notifyrules.PhoneModeAway, nil)
	r.alerts()
	// Stored already, so EnsureMetaTime only reads it.
	since, err := r.st.EnsureMetaTime(context.Background(), state.MetaWorkAlertsAwaySince, time.Time{})
	if err != nil || !since.Equal(r.clock()) {
		t.Fatalf("away stamp after the switch back %v (%v), want %v", since, err, r.clock())
	}
}

func TestWorkAlert_AlwaysModeIsNotRetroactive(t *testing.T) {
	r := newAlertRig(t)
	r.setAway(false)
	r.rule = &fakeNotifyRule{}
	project := r.workbench("acme")
	before := r.ask(askSpec{project: project})
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("alerts at the Mac: %+v", got)
	}
	r.advance(time.Minute)
	r.rule.set(notifyrules.PhoneModeAlways, nil)
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("asks open before the switch pushed: %+v", got)
	}
	r.advance(time.Minute)
	after := r.ask(askSpec{project: project})
	if got := r.keys(); !equalStrings(got, []string{askKey(after)}) {
		t.Fatalf("alerts %v, want only %s (not %s)", got, askKey(after), askKey(before))
	}
}

// A session enters the window with the stop it already had once newer ones
// leave it. In always mode only the mode's start
// bounds a stop's age, and the mark of a stop already sent is pruned after a
// week outside the window: a stop older than that is never pushed, a fresh
// one is.
func TestWorkAlert_AlwaysModeDropsALongPastStopThatEntersTheWindow(t *testing.T) {
	r := newAlertRig(t)
	r.rule = &fakeNotifyRule{}
	r.rule.set(notifyrules.PhoneModeAlways, nil)
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("alerts with no work: %+v", got)
	}
	project := r.workbench("acme")
	old, fresh := r.session(project), r.session(project)
	oldStop := r.clock().Add(time.Minute)
	r.advance(WorkAlertLifetime + time.Hour)
	r.setState(old, "", oldStop, true, "")
	r.setState(fresh, "", r.clock().Add(-time.Hour), true, "")
	execID(t, r.d, `UPDATE terminal_sessions SET last_active_at = '2020-01-01T00:00:00Z' WHERE id IN (?, ?)`, old, fresh)
	var newer []int64
	for range newestSessionsPerWorkbench {
		newer = append(newer, r.session(project))
	}
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("sessions outside the window alerted: %+v", got)
	}
	r.mu.Lock()
	r.hidden = map[int64]bool{newer[0]: true, newer[1]: true}
	r.mu.Unlock()
	got := r.alerts()
	if len(got) != 1 || *got[0].SessionID != fresh || got[0].Body != "Finished" {
		t.Fatalf("alerts once both are in the window: %+v, want only session %d", got, fresh)
	}
}

// A reached goal and a check-in travel as session stops and are gated as
// agent.session_stopped.
func TestWorkAlert_GoalAndCheckinUseSessionStopped(t *testing.T) {
	r := newAlertRig(t)
	r.rule = &fakeNotifyRule{}
	wb := r.workbench("acme")
	target, _ := r.goal(wb, r.clock())
	r.checkin(target, r.clock(), "report")
	r.rule.set(notifyrules.PhoneModeAway, refusing("agent.session_stopped", notifyrules.ReasonRouteOff))
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("goal alerts with agent.session_stopped off: %+v", got)
	}
	if got := r.rule.kinds(); !equalStrings(got, []string{"agent.session_stopped", "agent.session_stopped"}) {
		t.Fatalf("kinds asked %v", got)
	}
}

func TestWorkAlert_PayloadCarriesKindID(t *testing.T) {
	r := newAlertRig(t)
	project := r.workbench("acme")
	s := r.session(project)
	r.setLive(s)
	r.setState(s, "approval", r.clock().Add(-time.Minute), false, "")
	r.request(s, project)
	got := r.alerts()
	if len(got) != 1 || got[0].Event != eventPermission || got[0].KindID != "agent.permission" {
		t.Fatalf("alerts %+v, want one permission alert of kind agent.permission", got)
	}
}

func TestKindOfEvent(t *testing.T) {
	for event, want := range map[string]string{
		"ask": "agent.ask", "permission": "agent.permission", "session_stopped": "agent.session_stopped",
		"session_failed": "agent.session_failed", "chat_answer": "agent.chat_answer", "other": "",
	} {
		if got := KindOfEvent(event); got != want {
			t.Errorf("KindOfEvent(%q) = %q, want %q", event, got, want)
		}
		if want == "" {
			continue
		}
		if k, ok := notifyrules.Lookup(want); !ok || !k.HubNative {
			t.Errorf("%s is not a hub-native kind of the catalog", want)
		}
	}
}

// A push whose publish failed is retried only if the rules still let it
// through (NOTIFY-01): the owner pausing the phone in between drops it, as a
// refusal at its first push would (muted, never pushed later).
func TestWorkAlert_RetriedPushRechecksTheRule(t *testing.T) {
	r := newAlertRig(t)
	r.rule = &fakeNotifyRule{}
	r.rule.set(notifyrules.PhoneModeAway, nil)
	id := r.ask(askSpec{project: r.workbench("acme")})
	// The pass marks it pushing; nothing publishes it (the publish failed).
	if got := r.keys(); !equalStrings(got, []string{askKey(id)}) {
		t.Fatalf("pushed while away: %v", got)
	}
	if !r.marks()[askKey(id)].Pushed() {
		t.Fatal("the ask is not marked pushing")
	}
	s := notifyrules.DefaultSettings()
	s.PausedPhone = true
	r.rule.set(notifyrules.PhoneModeAway, func(k string, now time.Time) notifyrules.Decision {
		return notifyrules.Resolve(k, notifyrules.DevicePhone, now, s, nil)
	})
	r.advance(30 * time.Second)
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("the retry pushed under Pause: %+v", got)
	}
	if _, ok := r.marks()[mutedKey(askKey(id))]; !ok {
		t.Fatal("the refused retry left no muted mark")
	}
	p := r.publisher()
	r.cycle(p)
	if len(r.savedAlerts()) != 0 || r.signals() != 0 {
		t.Fatalf("saved %v, %d signals under Pause", r.savedAlerts(), r.signals())
	}
	// Unpaused: still dropped, never pushed late.
	r.rule.set(notifyrules.PhoneModeAway, nil)
	r.advance(30 * time.Second)
	if got := r.alerts(); len(got) != 0 {
		t.Fatalf("the dropped alert came back: %+v", got)
	}
}

// An alert already in the zone is never re-decided: a route turned off after
// it was published keeps it (no muted mark), so it is not deleted.
func TestWorkAlert_PublishedAlertSurvivesARouteTurnedOff(t *testing.T) {
	r := newAlertRig(t)
	r.rule = &fakeNotifyRule{}
	r.rule.set(notifyrules.PhoneModeAway, nil)
	id := r.ask(askSpec{project: r.workbench("acme")})
	p := r.publisher()
	r.cycle(p)
	if len(r.savedAlerts()) != 1 {
		t.Fatalf("saved %v", r.savedAlerts())
	}
	r.rule.set(notifyrules.PhoneModeAway, refusing("agent.ask", notifyrules.ReasonRouteOff))
	r.advance(30 * time.Second)
	if got := r.keys(); !equalStrings(got, []string{askKey(id)}) {
		t.Fatalf("alerts %v after the route went off, want %s kept", got, askKey(id))
	}
	if _, ok := r.marks()[mutedKey(askKey(id))]; ok {
		t.Fatal("a published alert was muted")
	}
}
