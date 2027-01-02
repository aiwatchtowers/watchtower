package sources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/secure"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	"watchtower/internal/hub/wire"
	"watchtower/internal/orchestrator"
)

// orchNow is the orchestrator slices' clock in these tests.
var orchNow = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// orchFx is one workbench with the Watchman's rows.
type orchFx struct {
	t  *testing.T
	d  *db.DB
	wb int64
}

func newOrchFx(t *testing.T) *orchFx {
	t.Helper()
	d := openDB(t)
	fx := &orchFx{t: t, d: d}
	fx.wb = insertWorkbench(t, d, "acme-web", "/tmp/acme-web")
	return fx
}

func (fx *orchFx) opts() OrchestratorOptions {
	return OrchestratorOptions{
		Now:  func() time.Time { return orchNow },
		Logf: func(string, ...any) {},
	}
}

func (fx *orchFx) session() int64 { return insertSession(fx.t, fx.d, fx.wb, sessionSeed{}) }

func (fx *orchFx) twinItem(session int64, question string, at time.Time) {
	ref := lastID(fx.t, exec(fx.t, fx.d, `INSERT INTO owner_asks (project_id, session_id, kind, title, status, answer, answered_at)
		VALUES (?, ?, 'question', 'q', 'answered', '{}', '')`, fx.wb, session))
	exec(fx.t, fx.d, `INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome,
		question, choice, created_at, decided_at) VALUES (?, ?, 'ask', 'ask', ?, 'done', 'answered', ?, 'yes', ?, ?)`,
		fx.wb, session, ref, question, dbStamp(at), dbStamp(at))
}

func (fx *orchFx) merge(session int64, since time.Time) {
	tgt := lastID(fx.t, exec(fx.t, fx.d, `INSERT INTO targets (text, period_start, period_end, status, project_id)
		VALUES ('Billing', '2026-12-01', '2026-12-31', 'in_review', ?)`, fx.wb))
	exec(fx.t, fx.d, `INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state,
		created_at, owner_merge_since, owner_merge_card) VALUES (?, ?, ?, 'merge', 'target', ?, 'queued', ?, ?, ?)`,
		fx.wb, session, tgt, tgt, dbStamp(since), dbStamp(since),
		`{"pr":12,"pr_url":"https://github.com/acme/acme-web/pull/12","base":"main","branch":"feature/billing","title":"Billing","has_ci":true}`)
	exec(fx.t, fx.d, `INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('session', ?, ?, 'cli')`,
		session, dbStamp(since))
}

// seedEveryKind writes an entry of each orchestrator feed kind.
func (fx *orchFx) seedEveryKind() {
	s := fx.session()
	fx.twinItem(s, "Use EUR?", orchNow.Add(-2*time.Hour))
	fx.merge(s, orchNow.Add(-time.Hour))
}

// record is src's one item, decoded.
func record(t *testing.T, src hubslices.Source) (string, map[string]any) {
	t.Helper()
	items, err := src.Items(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("%s: %d items, %v", src.Kind(), len(items), err)
	}
	return items[0].ID, decode(t, items[0].Payload)
}

func entryKinds(t *testing.T, p map[string]any) []string {
	t.Helper()
	raw, ok := p["entries"].([]any)
	if !ok {
		t.Fatalf("no entries: %v", p)
	}
	var out []string
	for _, e := range raw {
		out = append(out, e.(map[string]any)["kind"].(string))
	}
	return out
}

// TestOrchestratorFeedSlice_HasOnlyLogAndMerge: the feed record takes the
// Watchman's log and the merge cards only — an allowlist, so an entry kind
// the builder does not name (a future one) never reaches it.
func TestOrchestratorFeedSlice_HasOnlyLogAndMerge(t *testing.T) {
	fx := newOrchFx(t)
	fx.seedEveryKind()
	src := OrchestratorFeed(fx.d, fx.opts()).(*orchestratorSource)
	read := src.feed
	src.feed = func(ctx context.Context, d *db.DB, wb int64, since time.Time) ([]orchestrator.Entry, error) {
		entries, err := read(ctx, d, wb, since)
		return append(entries, orchestrator.Entry{ID: "future-1", At: orchNow, Kind: "future", SortKey: "z"}), err
	}
	id, p := record(t, src)
	if id != strconv.FormatInt(fx.wb, 10) || p["workbench_id"] != json.Number(strconv.FormatInt(fx.wb, 10)) {
		t.Fatalf("record %s: %v", id, p["workbench_id"])
	}
	if got := entryKinds(t, p); !slices.Equal(got, []string{"watchman", "merge"}) {
		t.Fatalf("feed entry kinds %v", got)
	}
}

// TestOrchestratorFeedSlice_MergeCardCarriesPRURL: the merge card goes out
// with the pull request's page the Mac's pass stamped, the phone's Open PR.
func TestOrchestratorFeedSlice_MergeCardCarriesPRURL(t *testing.T) {
	fx := newOrchFx(t)
	fx.merge(fx.session(), orchNow.Add(-time.Hour))
	_, p := record(t, OrchestratorFeed(fx.d, fx.opts()))
	entries, _ := p["entries"].([]any)
	var card map[string]any
	for _, e := range entries {
		if merge, ok := e.(map[string]any)["merge"].(map[string]any); ok {
			card, _ = merge["card"].(map[string]any)
		}
	}
	if card["pr_url"] != "https://github.com/acme/acme-web/pull/12" {
		t.Fatalf("merge card %v", card)
	}
}

// TestOrchestratorFeedSlice_MergeCardSaysWhy: why a merge waits for the owner
// goes out as its one word; a card without one carries no key, so an older
// phone reads what it read before.
func TestOrchestratorFeedSlice_MergeCardSaysWhy(t *testing.T) {
	fx := newOrchFx(t)
	fx.merge(fx.session(), orchNow.Add(-time.Hour))
	card := func() map[string]any {
		_, p := record(t, OrchestratorFeed(fx.d, fx.opts()))
		for _, e := range p["entries"].([]any) {
			if merge, ok := e.(map[string]any)["merge"].(map[string]any); ok {
				return merge["card"].(map[string]any)
			}
		}
		t.Fatalf("no merge card: %v", p)
		return nil
	}
	if why, ok := card()["reason"]; ok {
		t.Fatalf("reason %v of a merge the setting leaves to the owner", why)
	}
	exec(t, fx.d, `UPDATE watchman_items SET owner_merge_card = json_set(owner_merge_card, '$.reason', ?) WHERE kind = 'merge'`, db.OwnerMergeWrote)
	if why := card()["reason"]; why != "owner_wrote" {
		t.Fatalf("reason %v", why)
	}
}

// orchPublisher is a hub's state, relay and publisher over sources; each
// publisher() call is a new start over the same state and relay.
func orchPublisher(t *testing.T, sources ...hubslices.Source) (*state.Store, *memfake.Fake, func() *hubslices.Publisher) {
	t.Helper()
	st := openSidecar(t)
	var (
		mu  sync.Mutex
		now = time.Unix(1_800_000_000, 0).UTC()
	)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(time.Second)
		return now
	}
	id, err := identity.New()
	if err != nil {
		t.Fatal(err)
	}
	kr, err := identity.NewKeyring(id, st, clock)
	if err != nil {
		t.Fatal(err)
	}
	fake := memfake.New(transport.KindRelay, clock)
	return st, fake, func() *hubslices.Publisher {
		return hubslices.NewPublisher(hubslices.Config{
			Store: st, Transport: fake, Sealer: secure.NewSealer(kr), DataZone: "data/hubtest-acme", Clock: clock, Sources: sources,
		})
	}
}

// TestOrchestratorFeedSlice_MacAway: while the hub is down nothing is
// published and the last record stays as it was; the next start publishes
// the new state once.
func TestOrchestratorFeedSlice_MacAway(t *testing.T) {
	fx := newOrchFx(t)
	s := fx.session()
	fx.twinItem(s, "Use EUR?", orchNow.Add(-2*time.Hour))
	st, fake, publisher := orchPublisher(t, OrchestratorFeed(fx.d, fx.opts()))
	ctx := context.Background()
	first, err := publisher().Cycle(ctx, nil)
	if err != nil || first.Saved != 1 {
		t.Fatalf("first start saved %d, %v", first.Saved, err)
	}
	hashes := func() map[string]state.SliceRecord {
		h, err := st.SliceHashes(string(hubslices.KindOrchestratorFeed))
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	name := fmt.Sprintf("orchestrator_feed-%d", fx.wb)
	before := hashes()[name]
	live := func() []string {
		var names []string
		b, err := fake.Changes(ctx, "data/hubtest-acme", 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range b.Changed {
			names = append(names, r.Name)
		}
		return names
	}
	if !slices.Contains(live(), before.WireName) {
		t.Fatalf("the record is not live: %v", live())
	}

	// The Mac is away: the twin decides; no publisher runs.
	fx.twinItem(s, "Ship it?", orchNow.Add(-time.Hour))
	if got := hashes()[name]; got.Hash != before.Hash || !slices.Contains(live(), before.WireName) {
		t.Fatal("the record changed while the hub was down")
	}

	pub := publisher()
	next, err := pub.Cycle(ctx, nil)
	if err != nil || next.Saved != 1 {
		t.Fatalf("the next start saved %d, %v", next.Saved, err)
	}
	if hashes()[name].Hash == before.Hash {
		t.Fatal("the next start kept the old record")
	}
	again, err := pub.Cycle(ctx, nil)
	if err != nil || again.Saved != 0 {
		t.Fatalf("a cycle with nothing new saved %d, %v", again.Saved, err)
	}
}

// TestOrchestratorSetupSlice_MatchesSetup: the setup record is the record
// orchestrator.Setup reads (the tower command that answered it is gone,
// #3058).
func TestOrchestratorSetupSlice_MatchesSetup(t *testing.T) {
	fx := newOrchFx(t)
	exec(t, fx.d, `INSERT INTO watchman_extra_limits (kind, pattern, created_at) VALUES ('command', 'make deploy', ?)`, dbStamp(orchNow))
	_, slice := record(t, OrchestratorSetup(fx.d, fx.opts()))

	rec, err := orchestrator.Setup(context.Background(), fx.d, fx.wb, func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := wire.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(slice)
	b, _ := json.Marshal(decode(t, raw))
	if string(a) != string(b) {
		t.Fatalf("the slice differs from orchestrator.Setup:\nslice %s\nsetup %s", a, b)
	}
}

// TestProjectSetupSlice_Reviews (checkpoints spec §5, CX-7): the setup
// record carries who approves each document type and its pre-fill.
func TestProjectSetupSlice_Reviews(t *testing.T) {
	fx := newOrchFx(t)
	exec(t, fx.d, `INSERT INTO watchman_project_settings (workbench_id, key, value, updated_at) VALUES (?, 'review_spec', 'me', ?)`,
		fx.wb, dbStamp(orchNow))
	_, p := record(t, OrchestratorSetup(fx.d, fx.opts()))
	w := p["watchman"].(map[string]any)
	settings := w["settings"].(map[string]any)
	for _, key := range []string{"review_design", "review_spec", "review_plan"} {
		if _, ok := settings[key]; !ok {
			t.Fatalf("settings lack %s: %v", key, settings)
		}
	}
	if s := settings["review_spec"].(map[string]any); s["value"] != "me" || s["source"] != "project" {
		t.Fatalf("review_spec %v", s)
	}
	pre := w["review_pre_fill"].(map[string]any)
	for _, k := range []string{"design", "spec", "plan", "hint"} {
		if _, ok := pre[k]; !ok {
			t.Fatalf("review_pre_fill lacks %s: %v", k, pre)
		}
	}
}

// TestOrchestratorSetupSlice_LearningLineErrorKeepsTheRest: a failed
// learning line is logged and reads ""; the record is still published.
func TestOrchestratorSetupSlice_LearningLineErrorKeepsTheRest(t *testing.T) {
	fx := newOrchFx(t)
	exec(t, fx.d, `INSERT INTO watchman_instructions (scope, ref_id, text, updated_at) VALUES ('workbench', ?, 'Ship billing', ?)`,
		fx.wb, dbStamp(orchNow))
	exec(t, fx.d, "DROP TABLE watchman_workbenches")
	var logged []string
	o := fx.opts()
	o.Logf = func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }
	_, p := record(t, OrchestratorSetup(fx.d, o))
	w := p["watchman"].(map[string]any)
	if w["learning_line"] != "" || p["goal"] != "Ship billing" || len(logged) == 0 {
		t.Fatalf("learning line %q, goal %q, logged %v", w["learning_line"], p["goal"], logged)
	}
}

// twinItems writes n answered twin items of session, one second apart from
// from, with a question of size bytes, in one transaction.
func (fx *orchFx) twinItems(session int64, n, size int, from time.Time) {
	fx.t.Helper()
	tx, err := fx.d.Begin()
	if err != nil {
		fx.t.Fatal(err)
	}
	q := strings.Repeat("b", size)
	for i := range n {
		at := dbStamp(from.Add(time.Duration(i) * time.Second))
		res, err := tx.Exec(`INSERT INTO owner_asks (project_id, session_id, kind, title, status, answer, answered_at)
			VALUES (?, ?, 'question', 'q', 'answered', '{}', '')`, fx.wb, session)
		if err != nil {
			fx.t.Fatal(err)
		}
		ref, _ := res.LastInsertId()
		if _, err := tx.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome,
			question, choice, created_at, decided_at) VALUES (?, ?, 'ask', 'ask', ?, 'done', 'answered', ?, 'yes', ?, ?)`,
			fx.wb, session, ref, fmt.Sprintf("%d %s", i, q), at, at); err != nil {
			fx.t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		fx.t.Fatal(err)
	}
}

// TestOrchestratorFeedSlice_OversizeDropsOldest: a feed over the cap drops
// its oldest day groups; an old merge card and the newest group stay, more
// is set and the record fits.
func TestOrchestratorFeedSlice_OversizeDropsOldest(t *testing.T) {
	fx := newOrchFx(t)
	s := fx.session()
	fx.merge(s, orchNow.Add(-12*24*time.Hour))
	for day := 13; day >= 1; day-- {
		fx.twinItems(s, 200, 300, orchNow.Add(-time.Duration(day)*24*time.Hour))
	}
	_, p := record(t, OrchestratorFeed(fx.d, fx.opts()))
	entries := p["entries"].([]any)
	kinds := entryKinds(t, p)
	if kinds[0] != "merge" || p["more"] != true || len(entries) >= 14 {
		t.Fatalf("kinds %v, more %v", kinds, p["more"])
	}
	newest := entries[len(entries)-1].(map[string]any)["watchman"].(map[string]any)
	if day := orchNow.Add(-24 * time.Hour).Local().Format(time.DateOnly); newest["day"] != day || len(newest["items"].([]any)) != 200 {
		t.Fatalf("newest group %v with %d items", newest["day"], len(newest["items"].([]any)))
	}
}

// TestOrchestratorFeedSlice_OversizeDayGroup: one day group alone over the
// cap keeps its newest items; the older ones are left out and more is set.
func TestOrchestratorFeedSlice_OversizeDayGroup(t *testing.T) {
	fx := newOrchFx(t)
	fx.twinItems(fx.session(), 2500, 300, orchNow.Add(-time.Hour))
	src := OrchestratorFeed(fx.d, fx.opts())
	items, err := src.Items(context.Background())
	if err != nil || len(items) != 1 || len(items[0].Payload) > MaxOrchestratorBytes {
		t.Fatalf("%d items, %v", len(items), err)
	}
	p := decode(t, items[0].Payload)
	entries := p["entries"].([]any)
	group := entries[0].(map[string]any)["watchman"].(map[string]any)["items"].([]any)
	last := group[len(group)-1].(map[string]any)["question"].(string)
	if len(entries) != 1 || p["more"] != true || len(group) >= 2500 || !strings.HasPrefix(last, "2499 ") {
		t.Fatalf("%d entries, more %v, %d items, newest %.10q", len(entries), p["more"], len(group), last)
	}
}

// TestEncodeOrchestrator_CountsTheMarker: the "more" marker is counted
// before entries are dropped, so dropping exactly enough without it does
// not leave the record over the cap.
func TestEncodeOrchestrator_CountsTheMarker(t *testing.T) {
	entry := func(i, pad int) orchestrator.Entry {
		return orchestrator.Entry{ID: fmt.Sprintf("w-%d", i), Kind: orchestrator.EntryWatchman,
			Watchman: &orchestrator.WatchmanEntry{Items: []orchestrator.WatchmanItemEntry{{ID: int64(i), Question: strings.Repeat("b", pad)}}}}
	}
	p := orchestratorPayload{WorkbenchID: 1}
	for i := range 6 {
		p.Entries = append(p.Entries, entry(i, 100_000))
	}
	p.Entries = append(p.Entries, entry(6, 0))
	sz, err := sizes(p.Entries)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := wire.Marshal(p)
	// Dropping two entries frees 5 bytes more than the excess: enough
	// without the marker, 7 short with it.
	target := MaxOrchestratorBytes + 2*(sz[0]+1) - 5
	p.Entries[6] = entry(6, target-len(b))
	if b, _ := wire.Marshal(p); len(b) != target {
		t.Fatalf("built %d bytes, want %d", len(b), target)
	}
	out, err := encodeOrchestrator(p, hubslices.KindOrchestratorFeed)
	if err != nil || len(out) > MaxOrchestratorBytes {
		t.Fatalf("%d bytes, %v", len(out), err)
	}
	got := decode(t, out)
	if got["more"] != true || len(got["entries"].([]any)) != 4 {
		t.Fatalf("more %v, %d entries", got["more"], len(got["entries"].([]any)))
	}
}

// TestOrchestratorSlices_OneWorkbenchFailureKeepsItsRecord: a workbench
// whose record fails (a read error, or nothing left to cut) keeps the
// record it last published — not saved, not deleted, the kind retried —
// while the other still publishes; the failure is logged once per reason,
// without the error's text, and again after a recovery.
func TestOrchestratorSlices_OneWorkbenchFailureKeepsItsRecord(t *testing.T) {
	for name, broken := range map[string]func(context.Context, *db.DB, int64, time.Time) ([]orchestrator.Entry, error){
		"a read error": func(context.Context, *db.DB, int64, time.Time) ([]orchestrator.Entry, error) {
			return nil, errors.New("disk I/O error at /tmp/acme-web")
		},
		"nothing left to cut": func(context.Context, *db.DB, int64, time.Time) ([]orchestrator.Entry, error) {
			return []orchestrator.Entry{{ID: "w-1", Kind: orchestrator.EntryWatchman, At: orchNow, Watchman: &orchestrator.WatchmanEntry{
				Items: []orchestrator.WatchmanItemEntry{{ID: 1, Question: strings.Repeat("b", MaxOrchestratorBytes)}}}}}, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newOrchFx(t)
			other := insertWorkbench(t, fx.d, "acme-api", "/tmp/acme-api")
			var logged []string
			o := fx.opts()
			o.Logf = func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }
			src := OrchestratorFeed(fx.d, o).(*orchestratorSource)
			read, fail := src.feed, false
			src.feed = func(ctx context.Context, d *db.DB, wb int64, since time.Time) ([]orchestrator.Entry, error) {
				if fail && wb == fx.wb {
					return broken(ctx, d, wb, since)
				}
				return read(ctx, d, wb, since)
			}
			st, _, publisher := orchPublisher(t, src)
			ctx := context.Background()
			if res, err := publisher().Cycle(ctx, nil); err != nil || res.Saved != 2 {
				t.Fatalf("first cycle: saved %d, %v", res.Saved, err)
			}
			before, err := st.SliceHashes(string(hubslices.KindOrchestratorFeed))
			if err != nil {
				t.Fatal(err)
			}

			fail = true
			items, err := src.Items(ctx)
			if err != nil || len(items) != 2 {
				t.Fatalf("items %v, %v", items, err)
			}
			for _, it := range items {
				if it.Keep != (it.ID == strconv.FormatInt(fx.wb, 10)) || (it.ID == strconv.FormatInt(other, 10) && it.Payload == nil) {
					t.Fatalf("item %s keep %v", it.ID, it.Keep)
				}
			}
			res, err := publisher().Cycle(ctx, nil)
			if err != nil || res.Deleted != 0 || !slices.Contains(res.Unfinished, hubslices.KindOrchestratorFeed) {
				t.Fatalf("failing cycle: deleted %d, unfinished %v, %v", res.Deleted, res.Unfinished, err)
			}
			after, err := st.SliceHashes(string(hubslices.KindOrchestratorFeed))
			if err != nil || len(after) != 2 {
				t.Fatalf("after the failure: %v, %v", after, err)
			}
			for name, rec := range before {
				if after[name].Hash != rec.Hash {
					t.Fatalf("%s changed: %v -> %v", name, rec, after[name])
				}
			}

			if len(logged) != 1 || !strings.Contains(logged[0], fmt.Sprintf("workbench %d", fx.wb)) ||
				strings.Contains(logged[0], "/tmp/") || strings.Contains(logged[0], "disk I/O") {
				t.Fatalf("logged %q", logged)
			}
			fail = false
			if _, err := src.Items(ctx); err != nil {
				t.Fatal(err)
			}
			fail = true
			if _, err := src.Items(ctx); err != nil || len(logged) != 2 {
				t.Fatalf("after a recovery: logged %q, %v", logged, err)
			}
		})
	}
}

// TestOrchestratorSetupSlice_BoundsLimits: past MaxSetupLimits the setup
// record keeps the first limits, cuts long patterns, and says so.
func TestOrchestratorSetupSlice_BoundsLimits(t *testing.T) {
	fx := newOrchFx(t)
	long := strings.Repeat("x", 4*MaxSetupLimitPattern)
	for i := range MaxSetupLimits + 50 {
		exec(t, fx.d, `INSERT INTO watchman_extra_limits (kind, pattern, created_at) VALUES ('command', ?, ?)`,
			fmt.Sprintf("deploy-%d %s", i, long), dbStamp(orchNow))
	}
	_, p := record(t, OrchestratorSetup(fx.d, fx.opts()))
	limits := p["watchman"].(map[string]any)["limits"].([]any)
	if len(limits) != MaxSetupLimits || p["limits_truncated"] != true {
		t.Fatalf("%d limits, truncated %v", len(limits), p["limits_truncated"])
	}
	first := limits[0].(map[string]any)["pattern"].(string)
	if !strings.HasPrefix(first, "deploy-0 ") || len(first) > MaxSetupLimitPattern {
		t.Fatalf("first pattern %d bytes: %.12q", len(first), first)
	}
}
