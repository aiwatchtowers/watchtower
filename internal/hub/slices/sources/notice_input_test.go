package sources

import (
	"context"
	"strings"
	"testing"
	"time"

	"watchtower/internal/hub/alerts"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/slices"
	"watchtower/internal/hub/state"
	"watchtower/internal/logcanary"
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
	r.cycle(r.publisher())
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

// An unreadable watermark is replaced at once by (now − the lookback, ""),
// so it is logged once; a row decided before is not decided again.
func TestNoticeInput_UnreadableWatermarkLogsOnce(t *testing.T) {
	logs := logcanary.Capture(t)
	r := newAlertRig(t)
	r.setAway(false)
	oldAt := r.clock().Add(-time.Second)
	r.emitNotice("old", "agent.target_done", oldAt)
	r.alerts() // seen at the Mac, not pushed
	if err := r.st.SetMeta(state.MetaNoticeWatermark, "garbage"); err != nil {
		t.Fatal(err)
	}
	r.setAway(true)
	r.advance(time.Second)
	if got := r.notices(); len(got) != 0 {
		t.Fatalf("notices after an unreadable watermark: %+v", got)
	}
	// Restarted at now − the lookback, then read on past "old" again.
	if w := r.watermark(); w != wantWatermark(oldAt, "old") {
		t.Fatalf("watermark %q, want past old", w)
	}
	r.advance(time.Second)
	r.notices()
	if n := strings.Count(logs.String(), "notice watermark unreadable"); n != 1 {
		t.Fatalf("logged %d times over two passes, want 1", n)
	}
	r.emitNotice("new", "agent.target_done", r.clock())
	if got := r.notices(); len(got) != 1 || got[0].Key != "ntc-new" {
		t.Fatalf("notices %+v, want ntc-new", got)
	}
}

// A row committed after a later one the hub already passed (two emits of
// one instant) is still read: each pass reads from the lookback before the
// watermark, and the ledger skips what was decided.
func TestNoticeInput_LookbackReadsALateCommit(t *testing.T) {
	r := newAlertRig(t)
	at := r.clock()
	r.emitNotice("b", "agent.target_done", at)
	if got := r.notices(); len(got) != 1 || got[0].Key != "ntc-b" {
		t.Fatalf("notices %+v, want ntc-b", got)
	}
	r.emitNotice("a", "agent.target_done", at) // sorts before the watermark (at, b)
	r.advance(time.Second)
	if got := r.notices(); len(got) != 2 || got[0].Key != "ntc-a" || got[1].Key != "ntc-b" {
		t.Fatalf("notices %+v, want ntc-a and ntc-b", got)
	}
	if w := r.watermark(); w != wantWatermark(at, "b") {
		t.Fatalf("watermark %q moved back, want past b", w)
	}
}

// A failing notice input (an unreadable outbox) never fails the agent
// alerts, and a notice already published stays as it
// is rather than being deleted.
func TestNoticeInput_ErrorKeepsAgentAlertsAndPublishedNotices(t *testing.T) {
	logs := logcanary.Capture(t)
	r := newAlertRig(t)
	r.emitNotice("k1", "agent.target_done", r.clock())
	p := r.publisher()
	r.cycle(p)
	if got := r.savedAlerts(); !equalStrings(got, []string{"ask_alert-ntc-k1"}) {
		t.Fatalf("saved %v, want the notice", got)
	}
	// The outbox unreadable: the notice input fails this pass. (A row whose
	// created_at does not parse is skipped by notify.EventsAfter, not an
	// error.)
	exec(t, r.d, `ALTER TABLE notification_events RENAME TO notification_events_gone`)
	id := r.ask(askSpec{project: r.workbench("acme")})
	items, err := r.source().Items(context.Background())
	if err != nil {
		t.Fatalf("Items with a failing notice input: %v", err)
	}
	if len(items) != 2 || items[0].ID != askKey(id) || items[0].Keep || items[1].ID != "ntc-k1" || !items[1].Keep {
		t.Fatalf("items %+v, want the ask's alert and the kept notice", items)
	}
	r.advance(30 * time.Second)
	r.cycle(p)
	saved := r.savedAlerts()
	if !equalStrings(saved, []string{"ask_alert-ntc-k1", "ask_alert-" + askKey(id)}) || r.signals() != 2 {
		t.Fatalf("saved %v, %d signals: the notice was not kept as published", saved, r.signals())
	}
	if !strings.Contains(logs.String(), "hub: notices skipped this pass (error)") {
		t.Fatalf("no log line of the skipped notices: %q", logs.String())
	}
}

// A pushed notice whose publish never landed (relay down, the Mac asleep)
// is published only within the push freshness: its first save would alert
// late, so past it the notice is skipped for good, away or not.
func TestNoticeInput_UnpublishedPushExpiresAfterFreshness(t *testing.T) {
	r := newAlertRig(t)
	r.emitNotice("k1", "agent.target_done", r.clock())
	if got := r.notices(); len(got) != 1 || got[0].Key != "ntc-k1" {
		t.Fatalf("notices %+v, want ntc-k1", got)
	}
	// The publish failed: no slice_state row. Within the freshness it is
	// still offered.
	r.advance(alerts.Freshness)
	if got := r.notices(); len(got) != 1 {
		t.Fatalf("notices at the freshness edge %+v, want ntc-k1", got)
	}
	r.advance(10 * time.Minute)
	if got := r.notices(); len(got) != 0 {
		t.Fatalf("a stale unpublished notice offered: %+v", got)
	}
	p := r.publisher()
	r.cycle(p)
	if saved := r.savedAlerts(); len(saved) != 0 {
		t.Fatalf("saved %v, want nothing", saved)
	}
	// A published one stays past the freshness.
	r.emitNotice("k2", "agent.target_done", r.clock())
	r.cycle(p)
	r.advance(10 * time.Minute)
	if got := r.notices(); len(got) != 1 || got[0].Key != "ntc-k2" {
		t.Fatalf("notices %+v, want the published ntc-k2", got)
	}
}

// At the Mac only what reached the zone stays: a notice pushed and
// published while away stays published after the owner returns; one pushed
// that never reached the zone waits for the next departure (within the push
// freshness, see above).
func TestNoticeInput_AtTheMacKeepsOnlyWhatReachedTheZone(t *testing.T) {
	r := newAlertRig(t)
	r.emitNotice("k1", "agent.target_done", r.clock())
	p := r.publisher()
	r.cycle(p)
	r.advance(30 * time.Second)
	r.emitNotice("k2", "agent.target_done", r.clock())
	if got := r.notices(); len(got) != 2 {
		t.Fatalf("notices while away %+v, want two", got)
	}
	r.setAway(false)
	if got := r.notices(); len(got) != 1 || got[0].Key != "ntc-k1" {
		t.Fatalf("notices at the Mac %+v, want only the published ntc-k1", got)
	}
	r.setAway(true)
	r.advance(30 * time.Second)
	if got := r.notices(); len(got) != 2 {
		t.Fatalf("notices on the next departure %+v, want both", got)
	}
}

// TestNoticePush_MaxEmitFieldsFit: a notice at notifications.emit's caps
// (the key and deeplink go into the push unclipped, their caps counting the
// encoded bytes) still seals as a push for every kind the Mac may emit, the
// key and deeplink intact: plain ASCII, and the worst case for the encoding
// ("/", `"`, `\`, control characters, non-ASCII).
func TestNoticePush_MaxEmitFieldsFit(t *testing.T) {
	r := newAlertRig(t)
	s := secure.NewSealer(r.kr)
	heavy := "\U0001F468\u200d\U0001F469\u200d\U0001F467\u200d\U0001F466" // one grapheme, 25 bytes

	// 2+2+2+6+6+2+3 encoded bytes.
	worst := "/\"\\\x01\x1f\u00e9\u2028"
	for name, fields := range map[string][2]string{
		"ascii": {strings.Repeat("k", notifyrules.MaxEmitKeyBytes), strings.Repeat("d", notifyrules.MaxEmitDeeplinkBytes)},
		"escaped": {
			fillEncoded(t, worst, notifyrules.MaxEmitKeyBytes),
			fillEncoded(t, "watchtower://"+worst, notifyrules.MaxEmitDeeplinkBytes),
		},
	} {
		e := notifyrules.Event{
			Key:      fields[0],
			Title:    strings.Repeat(heavy, notifyrules.MaxEmitTitleRunes/7),
			Body:     strings.Repeat(heavy, notifyrules.MaxEmitBodyRunes/7),
			Deeplink: fields[1],
		}
		for _, k := range notifyrules.Kinds() {
			if !k.PhoneCapable || k.HubNative {
				continue
			}
			e.KindID = k.ID
			key := noticeKey(e.Key)
			p, err := s.AlertPush(key, noticePayload(e, k, key))
			if err != nil {
				t.Fatalf("%s/%s: a notice at the caps does not seal: %v", name, k.ID, err)
			}
			if !p.Sealed() || p.Key() != key {
				t.Errorf("%s/%s: push sealed=%v key=%q", name, k.ID, p.Sealed(), p.Key())
			}
		}
	}
}

// fillEncoded repeats unit rune by rune until one more rune would pass
// capBytes encoded, then pads with "a" to exactly capBytes encoded.
func fillEncoded(t *testing.T, unit string, capBytes int) string {
	t.Helper()
	encoded := func(s string) int {
		n, err := notifyrules.EncodedLen(s)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	var b strings.Builder
	for done := false; !done; {
		for _, r := range unit {
			if encoded(b.String()+string(r)) > capBytes {
				done = true
				break
			}
			b.WriteRune(r)
		}
	}
	for encoded(b.String()) < capBytes {
		b.WriteByte('a')
	}
	if got := encoded(b.String()); got != capBytes {
		t.Fatalf("filled to %d encoded bytes, want %d", got, capBytes)
	}
	return b.String()
}

// TestChangeTables_NotificationTablesWakeTheAlerts: an emit (the outbox) and
// a rule change wake the ask_alert source, so a notice is decided at its
// first sight and a Pause applies to the next pass; the rule tables also
// refresh the notification_settings record.
func TestChangeTables_NotificationTablesWakeTheAlerts(t *testing.T) {
	for table, want := range map[string][]slices.Kind{
		"notification_events":   {slices.KindAskAlert},
		"notification_routes":   {slices.KindAskAlert, slices.KindNotificationSettings},
		"notification_settings": {slices.KindAskAlert, slices.KindNotificationSettings},
	} {
		for _, k := range want {
			if !containsKind(ChangeTables[table], k) {
				t.Errorf("%s does not feed %s: %v", table, k, ChangeTables[table])
			}
		}
	}
}

func containsKind(ks []slices.Kind, k slices.Kind) bool {
	for _, x := range ks {
		if x == k {
			return true
		}
	}
	return false
}
