package sources

import (
	"context"
	"testing"
	"time"

	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/state"
	notifyrules "watchtower/internal/notify"
)

// The notice input: a notification the Mac detected (notification_events)
// reaches the phone as an ask_alert of event notice, decided once at its
// first sight (route, pause, quiet hours, the away rule, 5-minute freshness)
// and never pushed later.

// emitNotice adds an outbox row of kindID under key, created at `at`.
func (r *alertRig) emitNotice(key, kindID string, at time.Time) {
	r.t.Helper()
	e := notifyrules.Event{Key: key, KindID: kindID, Title: "Briefing for acme", Body: "Three decisions wait", Deeplink: "tab:inbox"}
	if err := notifyrules.Emit(context.Background(), r.d, e, at); err != nil {
		r.t.Fatal(err)
	}
}

// notices is the pass's alerts of event notice.
func (r *alertRig) notices() []secure.WorkAlertFields {
	r.t.Helper()
	var out []secure.WorkAlertFields
	for _, a := range r.alerts() {
		if a.Event == EventNotice {
			out = append(out, a)
		}
	}
	return out
}

// phoneRoutes decides with notifyrules.Resolve over the default settings and
// routes.
func phoneRoutes(routes map[string]notifyrules.Route) func(string, time.Time) notifyrules.Decision {
	return func(k string, now time.Time) notifyrules.Decision {
		return notifyrules.Resolve(k, notifyrules.DevicePhone, now, notifyrules.DefaultSettings(), routes)
	}
}

var briefingOn = map[string]notifyrules.Route{"briefing.ready": {Mac: true, Phone: true}}

func (r *alertRig) watermark() string {
	r.t.Helper()
	v, _, err := r.st.Meta(state.MetaNoticeWatermark)
	if err != nil {
		r.t.Fatal(err)
	}
	return v
}

func wantWatermark(at time.Time, key string) string {
	return at.UTC().Format(notifyrules.EventTimeLayout) + "\x00" + key
}

func TestNoticeInput_PushesFreshAllowedRowWhileAway(t *testing.T) {
	r := newAlertRig(t)
	r.rule = &fakeNotifyRule{}
	r.rule.set(notifyrules.PhoneModeAway, phoneRoutes(briefingOn))
	r.emitNotice("k1", "briefing.ready", r.clock().Add(-10*time.Second))
	got := r.notices()
	if len(got) != 1 {
		t.Fatalf("notices %+v, want one", got)
	}
	n := got[0]
	if n.Key != "ntc-k1" || n.Event != "notice" || n.KindID != "briefing.ready" || n.Category != "briefing" ||
		n.Deeplink != "tab:inbox" || n.Title != "Briefing for acme" || n.Body != "Three decisions wait" {
		t.Fatalf("notice %+v", n)
	}
	// Published on the next passes too, from the ledger.
	r.advance(time.Minute)
	if got := r.notices(); len(got) != 1 || got[0].Key != "ntc-k1" {
		t.Fatalf("notices on the next pass %+v", got)
	}
}

func TestNoticeInput_RouteOffDropsAndWatermarkPasses(t *testing.T) {
	r := newAlertRig(t)
	r.rule = &fakeNotifyRule{}
	r.rule.set(notifyrules.PhoneModeAway, phoneRoutes(nil)) // briefing.ready is off for the phone by default
	at := r.clock().Add(-10 * time.Second)
	r.emitNotice("k1", "briefing.ready", at)
	if got := r.notices(); len(got) != 0 {
		t.Fatalf("notices with the route off: %+v", got)
	}
	if w := r.watermark(); w != wantWatermark(at, "k1") {
		t.Fatalf("watermark %q, want past k1", w)
	}
	if m, ok := r.marks()["ntc-k1"]; !ok || m.Pushed() {
		t.Fatalf("mark %+v (%v), want seen only", m, ok)
	}
	// Turning the route on never pushes it late.
	r.rule.set(notifyrules.PhoneModeAway, phoneRoutes(briefingOn))
	r.advance(time.Second)
	if got := r.notices(); len(got) != 0 {
		t.Fatalf("notices once the route is on: %+v", got)
	}
}

func TestNoticeInput_AtTheMacIsDroppedNotHeld(t *testing.T) {
	r := newAlertRig(t)
	r.setAway(false)
	r.rule = &fakeNotifyRule{}
	r.rule.set(notifyrules.PhoneModeAway, phoneRoutes(briefingOn))
	r.emitNotice("k1", "briefing.ready", r.clock().Add(-10*time.Second))
	if got := r.notices(); len(got) != 0 {
		t.Fatalf("notices at the Mac: %+v", got)
	}
	r.setAway(true)
	r.advance(time.Minute)
	if got := r.notices(); len(got) != 0 {
		t.Fatalf("a notice seen at the Mac pushed on leaving: %+v", got)
	}
}

func TestNoticeInput_AlwaysModePushesAtTheMac(t *testing.T) {
	r := newAlertRig(t)
	r.setAway(false)
	r.rule = &fakeNotifyRule{}
	r.rule.set(notifyrules.PhoneModeAlways, phoneRoutes(briefingOn))
	r.emitNotice("k1", "briefing.ready", r.clock().Add(-10*time.Second))
	if got := r.notices(); len(got) != 1 || got[0].Key != "ntc-k1" {
		t.Fatalf("notices at the Mac in always mode %+v, want ntc-k1", got)
	}
}

func TestNoticeInput_StaleRowSkipped(t *testing.T) {
	r := newAlertRig(t)
	at := r.clock().Add(-6 * time.Minute) // the hub was down when it was emitted
	r.emitNotice("k1", "briefing.ready", at)
	r.rule = &fakeNotifyRule{}
	r.rule.set(notifyrules.PhoneModeAway, phoneRoutes(briefingOn))
	if got := r.notices(); len(got) != 0 {
		t.Fatalf("a stale notice pushed: %+v", got)
	}
	if w := r.watermark(); w != wantWatermark(at, "k1") {
		t.Fatalf("watermark %q, want past k1", w)
	}
	// A new source over the same store starts from the watermark.
	r.advance(time.Second)
	fresh := r.clock()
	r.emitNotice("k2", "briefing.ready", fresh)
	if got := r.notices(); len(got) != 1 || got[0].Key != "ntc-k2" {
		t.Fatalf("notices %+v, want only ntc-k2", got)
	}
	if w := r.watermark(); w != wantWatermark(fresh, "k2") {
		t.Fatalf("watermark %q, want past k2", w)
	}
}

// A full prune of the outbox leaves no row the watermark could point at:
// the next row, with a later created_at, is still read.
func TestNoticeInput_WatermarkSurvivesFullPrune(t *testing.T) {
	r := newAlertRig(t)
	r.emitNotice("k1", "agent.target_done", r.clock())
	r.emitNotice("k2", "agent.target_done", r.clock())
	if got := r.notices(); len(got) != 2 {
		t.Fatalf("notices %+v, want two", got)
	}
	r.advance(notifyrules.OutboxRetention + time.Hour)
	r.emitNotice("k3", "agent.target_done", r.clock()) // prunes k1 and k2
	var n int
	if err := r.d.QueryRow(`SELECT COUNT(*) FROM notification_events`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("outbox rows %d (%v), want 1 after the prune", n, err)
	}
	if got := r.notices(); len(got) != 1 || got[0].Key != "ntc-k3" {
		t.Fatalf("notices after a full prune %+v, want ntc-k3", got)
	}
}

func TestNoticeInput_WorkbenchOnlyKeepsAgentsOnly(t *testing.T) {
	r := newAlertRig(t)
	r.workbenchOnly = true
	r.emitNotice("done", "agent.target_done", r.clock())
	r.emitNotice("talk", "meeting.transcript", r.clock())
	if got := r.notices(); len(got) != 1 || got[0].Key != "ntc-done" || got[0].Category != "agents" {
		t.Fatalf("notices under workbench_only %+v, want ntc-done", got)
	}
	if _, ok := r.marks()["ntc-talk"]; ok {
		t.Fatal("a non-agents notice was noted under workbench_only")
	}
}

func TestNoticeInput_EmitTwiceOneAlert(t *testing.T) {
	r := newAlertRig(t)
	r.emitNotice("k1", "agent.target_done", r.clock())
	r.emitNotice("k1", "agent.target_done", r.clock().Add(time.Second))
	if got := r.notices(); len(got) != 1 || got[0].Key != "ntc-k1" {
		t.Fatalf("notices %+v, want one ntc-k1", got)
	}
}

func TestNoticeInput_KeptForLifetime(t *testing.T) {
	r := newAlertRig(t)
	r.emitNotice("k1", "agent.target_done", r.clock())
	if got := r.notices(); len(got) != 1 {
		t.Fatalf("notices %+v, want one", got)
	}
	r.advance(WorkAlertLifetime - time.Hour)
	if got := r.notices(); len(got) != 1 || got[0].Key != "ntc-k1" {
		t.Fatalf("notices before the lifetime ends %+v", got)
	}
	r.advance(2 * time.Hour)
	if got := r.notices(); len(got) != 0 {
		t.Fatalf("notices after the lifetime %+v", got)
	}
}

// Unknown kinds and Mac-only kinds never reach the phone; the watermark
// passes them.
func TestNoticeInput_UnknownAndMacOnlyKindsSkipped(t *testing.T) {
	r := newAlertRig(t)
	r.emitNotice("a", "no.such_kind", r.clock())
	r.emitNotice("b", "account.update", r.clock())
	if got := r.notices(); len(got) != 0 {
		t.Fatalf("notices %+v", got)
	}
	if w := r.watermark(); w != wantWatermark(r.clock(), "b") {
		t.Fatalf("watermark %q, want past b", w)
	}
}

// More rows than one page are all read in one pass.
func TestNoticeInput_ReadsEveryPage(t *testing.T) {
	r := newAlertRig(t)
	for i := range noticePage + 5 {
		r.emitNotice("k"+string(rune('a'+i/26))+string(rune('a'+i%26)), "agent.target_done", r.clock())
	}
	if got := r.notices(); len(got) != noticePage+5 {
		t.Fatalf("%d notices, want %d", len(got), noticePage+5)
	}
}

// A row the ledger already holds (a crash after the ledger commit, before
// the watermark moved) is not decided again: seen at the Mac, it never
// pushes on leaving.
func TestNoticeInput_KnownKeyNotDecidedAgain(t *testing.T) {
	r := newAlertRig(t)
	r.setAway(false)
	r.emitNotice("k1", "agent.target_done", r.clock())
	if got := r.notices(); len(got) != 0 {
		t.Fatalf("notices at the Mac: %+v", got)
	}
	if err := r.st.DeleteMeta(state.MetaNoticeWatermark); err != nil {
		t.Fatal(err)
	}
	r.setAway(true)
	r.advance(time.Second)
	if got := r.notices(); len(got) != 0 {
		t.Fatalf("a row decided at the Mac pushed when re-read: %+v", got)
	}
}

// An unreadable watermark restarts at the pass's stamp: no older row is
// pushed, a later one is.
func TestNoticeInput_UnreadableWatermarkRestartsAtNow(t *testing.T) {
	r := newAlertRig(t)
	r.emitNotice("old", "agent.target_done", r.clock().Add(-time.Second))
	if err := r.st.SetMeta(state.MetaNoticeWatermark, "garbage"); err != nil {
		t.Fatal(err)
	}
	if got := r.notices(); len(got) != 0 {
		t.Fatalf("notices after an unreadable watermark: %+v", got)
	}
	r.advance(time.Second)
	r.emitNotice("new", "agent.target_done", r.clock())
	if got := r.notices(); len(got) != 1 || got[0].Key != "ntc-new" {
		t.Fatalf("notices %+v, want ntc-new", got)
	}
}
