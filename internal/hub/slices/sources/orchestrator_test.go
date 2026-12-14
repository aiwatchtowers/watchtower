package sources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/secure"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	"watchtower/internal/hub/wire"
	"watchtower/internal/orchestrator"
	"watchtower/internal/tools"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// orchNow is the orchestrator slices' clock in these tests.
var orchNow = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// orchFx is one workbench with the orchestrator's rows.
type orchFx struct {
	t     *testing.T
	d     *db.DB
	wb    int64
	conv  int64
	locks string
}

func newOrchFx(t *testing.T) *orchFx {
	t.Helper()
	d := openDB(t)
	fx := &orchFx{t: t, d: d, locks: t.TempDir()}
	fx.wb = insertWorkbench(t, d, "acme-web", "/tmp/acme-web")
	fx.conv = lastID(t, exec(t, d, `INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, ?, 0, 0)`, db.OrchestratorContextType, strconv.FormatInt(fx.wb, 10)))
	return fx
}

func (fx *orchFx) opts(grant bool) OrchestratorOptions {
	return OrchestratorOptions{
		Grant:    func() (bool, error) { return grant, nil },
		Paused:   func() bool { return false },
		LockPath: fx.lockPath,
		Now:      func() time.Time { return orchNow },
		Logf:     func(string, ...any) {},
	}
}

func (fx *orchFx) lockPath(conv int64) (string, error) {
	return filepath.Join(fx.locks, strconv.FormatInt(conv, 10)+".lock"), nil
}

func (fx *orchFx) message(role, text string, at time.Time) int64 {
	return lastID(fx.t, exec(fx.t, fx.d, `INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, ?, ?, ?, 'turn-1')`,
		fx.conv, role, text, float64(at.UnixNano())/1e9))
}

func (fx *orchFx) action(status, args string, at time.Time) int64 {
	return lastID(fx.t, exec(fx.t, fx.d, `INSERT INTO agent_actions (tool, args_json, reason, surface, conversation_id, context_type, context_id,
		turn_id, status, created_at) VALUES ('move_target', ?, 'asked', 'orchestrator', ?, ?, ?, 'turn-1', ?, ?)`,
		args, fx.conv, db.OrchestratorContextType, strconv.FormatInt(fx.wb, 10), status, dbStamp(at)))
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

func (fx *orchFx) coach(title string, at time.Time) {
	exec(fx.t, fx.d, `INSERT INTO coach_proposals (fingerprint, kind, destination, workbench_id, title, why, metric, sources, created_at)
		VALUES (?, 'add', 'session', ?, ?, 'because', 'corrections', 2, ?)`, "fp-"+title, fx.wb, title, dbStamp(at))
}

// seedEveryKind writes an entry of each orchestrator feed kind.
func (fx *orchFx) seedEveryKind() {
	s := fx.session()
	fx.message("user", "Move billing", orchNow.Add(-3*time.Hour))
	fx.action("applied", `{"target_id":1}`, orchNow.Add(-3*time.Hour))
	fx.twinItem(s, "Use EUR?", orchNow.Add(-2*time.Hour))
	fx.merge(s, orchNow.Add(-time.Hour))
	fx.coach("Shorter briefs", orchNow.Add(-30*time.Minute))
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
	src := OrchestratorFeed(fx.d, fx.opts(true)).(*orchestratorSource)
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
	chat := OrchestratorChat(fx.d, fx.opts(true)).(*orchestratorSource)
	chat.feed = src.feed
	if _, p := record(t, chat); !slices.Equal(entryKinds(t, p), []string{"message", "action", "coach"}) {
		t.Fatalf("chat entry kinds %v", entryKinds(t, p))
	}
}

// TestOrchestratorFeedSlice_MergeCardCarriesPRURL: the merge card goes out
// with the pull request's page the Mac's pass stamped, the phone's Open PR.
func TestOrchestratorFeedSlice_MergeCardCarriesPRURL(t *testing.T) {
	fx := newOrchFx(t)
	fx.merge(fx.session(), orchNow.Add(-time.Hour))
	_, p := record(t, OrchestratorFeed(fx.d, fx.opts(true)))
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

// TestOrchestratorChatSlice_Fields: the chat record carries the Now card
// (paused from the background AI state), the conversation, whether a turn
// runs, and a pending action's args_sha256 (the Confirm card's answer).
func TestOrchestratorChatSlice_Fields(t *testing.T) {
	fx := newOrchFx(t)
	args := `{"target_id":7,"status":"done"}`
	fx.action("pending", args, orchNow.Add(-time.Hour))
	fx.action("applied", `{"target_id":8}`, orchNow.Add(-time.Hour))
	if err := fx.d.SaveOrchestratorNow(context.Background(), fx.wb, "Two sessions run.", "manual", orchNow.Add(-time.Minute), nil); err != nil {
		t.Fatal(err)
	}
	o := fx.opts(true)
	o.Paused = func() bool { return true }
	src := OrchestratorChat(fx.d, o)
	_, p := record(t, src)
	now := p["now"].(map[string]any)
	if now["body"] != "Two sessions run." || now["paused"] != true || now["built_at"] == "" {
		t.Fatalf("now %v", now)
	}
	if _, ok := now["error"]; !ok {
		t.Fatalf("now has no error field: %v", now)
	}
	if p["conversation_id"] != json.Number(strconv.FormatInt(fx.conv, 10)) || p["turn_running"] != false {
		t.Fatalf("conversation %v, running %v", p["conversation_id"], p["turn_running"])
	}
	var hashes []any
	for _, e := range p["entries"].([]any) {
		a := e.(map[string]any)["action"].(map[string]any)
		hashes = append(hashes, a["args_sha256"])
	}
	if !slices.Equal(hashes, []any{tools.ArgsSHA256(args), nil}) {
		t.Fatalf("args_sha256 %v", hashes)
	}

	path, _ := fx.lockPath(fx.conv)
	unlock, err := fsutil.LockFile(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if _, p := record(t, src); p["turn_running"] != true {
		t.Fatalf("a held turn lock: turn_running %v", p["turn_running"])
	}
}

// TestOrchestratorChatSlice_NowTriggerAndStale: the phone's Now card names
// its trigger and says when the feed has an event at or after the build, as
// the Mac's does (spec §4 item 1, §5).
func TestOrchestratorChatSlice_NowTriggerAndStale(t *testing.T) {
	fx := newOrchFx(t)
	built := orchNow.Add(-time.Minute)
	if err := fx.d.SaveOrchestratorNow(context.Background(), fx.wb, "Two sessions run.", "after #5 finished", built, nil); err != nil {
		t.Fatal(err)
	}
	src := OrchestratorChat(fx.d, fx.opts(true))
	_, p := record(t, src)
	now := p["now"].(map[string]any)
	if now["trigger"] != "after #5 finished" || now["stale"] != false {
		t.Fatalf("fresh now %v", now)
	}
	// A twin item decided after the build, in a fraction of the same second's
	// neighbour: the paragraph is behind the feed.
	if _, err := fx.d.Exec(`INSERT INTO watchman_items (workbench_id, kind, ref_kind, ref_id, state, outcome, created_at, decided_at)
		VALUES (?, 'ask', 'ask', 1, 'done', 'answered', ?, ?)`, fx.wb,
		built.Add(-time.Hour).Format(time.RFC3339), built.Add(500*time.Millisecond).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, p := record(t, src); p["now"].(map[string]any)["stale"] != true {
		t.Fatalf("an event after the build: now %v", p["now"])
	}
}

// TestOrchestratorChatSlice_NoRowsYet: a workbench with no chat and no Now
// still has its record, every field present.
func TestOrchestratorChatSlice_NoRowsYet(t *testing.T) {
	d := openDB(t)
	wb := insertWorkbench(t, d, "acme-web", "/tmp/acme-web")
	fx := &orchFx{t: t, d: d, wb: wb, locks: t.TempDir()}
	_, p := record(t, OrchestratorChat(d, fx.opts(true)))
	now := p["now"].(map[string]any)
	if p["conversation_id"] != json.Number("0") || now["body"] != "" || now["error"] != "" || now["built_at"] != "" {
		t.Fatalf("record %v", p)
	}
	if e, ok := p["entries"].([]any); !ok || len(e) != 0 {
		t.Fatalf("entries %v", p["entries"])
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
	st, fake, publisher := orchPublisher(t, OrchestratorFeed(fx.d, fx.opts(true)))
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

// TestOrchestratorSetupSlice_MatchesCommand: the setup record is the JSON
// the tower command orchestrator.setup answers.
func TestOrchestratorSetupSlice_MatchesCommand(t *testing.T) {
	fx := newOrchFx(t)
	exec(t, fx.d, `INSERT INTO watchman_extra_limits (kind, pattern, created_at) VALUES ('command', 'make deploy', ?)`, dbStamp(orchNow))
	_, slice := record(t, OrchestratorSetup(fx.d, fx.opts(true)))

	r := &tower.Registry{}
	orchestrator.RegisterCommands(r, orchestrator.CommandDeps{})
	tw := tower.New(fx.d, tower.Options{Registry: r})
	params, _ := json.Marshal(map[string]any{"workbench_id": fx.wb})
	resp := tw.Call(context.Background(), api.Request{V: api.EnvelopeVersion, ID: "c", Command: "orchestrator.setup", Params: params},
		tower.Origin{Transport: "socket", Desktop: func(context.Context) error { return nil }})
	if resp.Status != api.StatusOK {
		t.Fatalf("orchestrator.setup: %+v", resp.Refusal)
	}
	command := decode(t, resp.Result)
	a, _ := json.Marshal(slice)
	b, _ := json.Marshal(command)
	if string(a) != string(b) {
		t.Fatalf("the slice differs from the command:\nslice   %s\ncommand %s", a, b)
	}
}

// TestProjectSetupSlice_Reviews (checkpoints spec §5, CX-7): the setup
// record carries who approves each document type and its pre-fill.
func TestProjectSetupSlice_Reviews(t *testing.T) {
	fx := newOrchFx(t)
	exec(t, fx.d, `INSERT INTO watchman_project_settings (workbench_id, key, value, updated_at) VALUES (?, 'review_spec', 'me', ?)`,
		fx.wb, dbStamp(orchNow))
	_, p := record(t, OrchestratorSetup(fx.d, fx.opts(true)))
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
	o := fx.opts(true)
	o.Logf = func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }
	_, p := record(t, OrchestratorSetup(fx.d, o))
	w := p["watchman"].(map[string]any)
	if w["learning_line"] != "" || p["goal"] != "Ship billing" || len(logged) == 0 {
		t.Fatalf("learning line %q, goal %q, logged %v", w["learning_line"], p["goal"], logged)
	}
}

// TestOrchestratorSlices_OversizeDropsOldest: 5 000 long messages are cut
// to the cap, the oldest first; the newest entry and an old pending Confirm
// card stay, and the record is published.
func TestOrchestratorSlices_OversizeDropsOldest(t *testing.T) {
	fx := newOrchFx(t)
	pending := fx.action("pending", `{"target_id":7}`, orchNow.Add(-9*24*time.Hour))
	tx, err := fx.d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Repeat("billing ", 40)
	start := orchNow.Add(-8 * 24 * time.Hour)
	for i := range 5000 {
		if _, err := tx.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, 'assistant', ?, ?, 'turn-1')`,
			fx.conv, fmt.Sprintf("%d %s", i, text), float64(start.Add(time.Duration(i)*time.Minute).Unix())); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	src := OrchestratorChat(fx.d, fx.opts(true))
	items, err := src.Items(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("%d items, %v", len(items), err)
	}
	if n := len(items[0].Payload); n > MaxOrchestratorBytes {
		t.Fatalf("the record is %d bytes, over %d", n, MaxOrchestratorBytes)
	}
	p := decode(t, items[0].Payload)
	entries := p["entries"].([]any)
	first := entries[0].(map[string]any)
	if first["kind"] != "action" || first["action"].(map[string]any)["action_id"] != json.Number(strconv.FormatInt(pending, 10)) {
		t.Fatalf("the old pending Confirm card was dropped: %v", first)
	}
	last := entries[len(entries)-1].(map[string]any)["message"].(map[string]any)
	if !strings.HasPrefix(last["text"].(string), "4999 ") || p["more"] != true {
		t.Fatalf("newest %q, more %v", last["text"], p["more"])
	}
	if len(entries) >= 5001 {
		t.Fatalf("nothing dropped: %d entries", len(entries))
	}

	_, _, publisher := orchPublisher(t, src)
	if res, err := publisher().Cycle(context.Background(), nil); err != nil || res.Saved != 1 {
		t.Fatalf("published %d, %v", res.Saved, err)
	}
}

// TestOrchestratorSlices_LastResortCuts: one message alone over the cap is
// cut, never left out.
func TestOrchestratorSlices_LastResortCuts(t *testing.T) {
	fx := newOrchFx(t)
	fx.message("assistant", strings.Repeat("é", MaxOrchestratorBytes), orchNow.Add(-time.Hour))
	items, err := OrchestratorChat(fx.d, fx.opts(true)).Items(context.Background())
	if err != nil || len(items) != 1 || len(items[0].Payload) > MaxOrchestratorBytes {
		t.Fatalf("%d items, %v", len(items), err)
	}
	if e := decode(t, items[0].Payload)["entries"].([]any); len(e) != 1 {
		t.Fatalf("%d entries", len(e))
	}
}

// TestOrchestratorChatSlice_OnlyWithChatGrant: no phone holding the chat
// grant, no chat records (the publisher deletes what was published); the
// feed and the setup do not depend on it; a failed grant read fails the
// cycle of the kind, never publishes.
func TestOrchestratorChatSlice_OnlyWithChatGrant(t *testing.T) {
	fx := newOrchFx(t)
	var granted bool
	var grantErr error
	o := fx.opts(false)
	o.Grant = func() (bool, error) { return granted, grantErr }
	chat, feed, setup := OrchestratorChat(fx.d, o), OrchestratorFeed(fx.d, o), OrchestratorSetup(fx.d, o)
	count := func(s hubslices.Source) int {
		t.Helper()
		items, err := s.Items(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return len(items)
	}
	if count(chat) != 0 || count(feed) != 1 || count(setup) != 1 {
		t.Fatal("no phone: chat published or feed/setup missing")
	}
	granted = true
	if count(chat) != 1 {
		t.Fatal("granted: no chat record")
	}
	granted = false
	if count(chat) != 0 || count(feed) != 1 || count(setup) != 1 {
		t.Fatal("revoked: chat published or feed/setup missing")
	}
	grantErr = errors.New("state unreadable")
	if _, err := chat.Items(context.Background()); err == nil {
		t.Fatal("a failed grant read published")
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
	_, p := record(t, OrchestratorFeed(fx.d, fx.opts(true)))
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
	src := OrchestratorFeed(fx.d, fx.opts(true))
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
	entry := func(i, pad int) orchestratorEntry {
		return orchestratorEntry{Entry: orchestrator.Entry{ID: fmt.Sprintf("w-%d", i), Kind: orchestrator.EntryWatchman,
			Watchman: &orchestrator.WatchmanEntry{Items: []orchestrator.WatchmanItemEntry{{ID: int64(i), Question: strings.Repeat("b", pad)}}}}}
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
			o := fx.opts(true)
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

// TestOrchestratorTurnWatch_ProbeErrorKeepsThatConversation: a turn lock
// that cannot be probed keeps its conversation's last state, not a free
// lock, and the other conversation's lock still moves the signature; a
// failed conversation list is an error.
func TestOrchestratorTurnWatch_ProbeErrorKeepsThatConversation(t *testing.T) {
	fx := newOrchFx(t)
	wb2 := insertWorkbench(t, fx.d, "acme-api", "/tmp/acme-api")
	conv2 := lastID(t, exec(t, fx.d, `INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, ?, 0, 0)`, db.OrchestratorContextType, strconv.FormatInt(wb2, 10)))
	o := fx.opts(true)
	broken := false
	notDir := filepath.Join(fx.locks, "plain-file")
	if err := os.WriteFile(notDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	o.LockPath = func(conv int64) (string, error) {
		if broken && conv == fx.conv {
			return filepath.Join(notDir, "x.lock"), nil // ENOTDIR
		}
		return fx.lockPath(conv)
	}
	w := NewOrchestratorTurnWatch(fx.d, o)
	lock := func(conv int64) func() {
		path, _ := fx.lockPath(conv)
		unlock, err := fsutil.LockFile(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		return unlock
	}
	read := func() string {
		t.Helper()
		sig, err := w.Read(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return sig
	}
	unlock1 := lock(fx.conv)
	if sig := read(); !strings.Contains(sig, fmt.Sprintf("%d:true", fx.conv)) || !strings.Contains(sig, fmt.Sprintf("%d:false", conv2)) {
		t.Fatalf("held turn: %q", sig)
	}
	unlock1()
	broken = true
	unlock2 := lock(conv2)
	defer unlock2()
	if sig := read(); !strings.Contains(sig, fmt.Sprintf("%d:true", fx.conv)) || !strings.Contains(sig, fmt.Sprintf("%d:true", conv2)) {
		t.Fatalf("a failed probe: want the first conversation's last state and the second's new lock, got %q", sig)
	}
	broken = false
	if sig := read(); !strings.Contains(sig, fmt.Sprintf("%d:false", fx.conv)) {
		t.Fatalf("after the probe recovers: %q", sig)
	}

	if err := fx.d.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Read(context.Background()); err == nil {
		t.Fatal("a failed conversation list read as a signature")
	}
}

// TestOrchestratorTurnWatch_FirstProbeErrorIsUnknown: a first probe that
// fails reads as unknown, not free, so a later free probe moves the
// signature (the chat record republishes and a stale running turn clears).
func TestOrchestratorTurnWatch_FirstProbeErrorIsUnknown(t *testing.T) {
	fx := newOrchFx(t)
	o := fx.opts(true)
	broken := true
	notDir := filepath.Join(fx.locks, "plain-file")
	if err := os.WriteFile(notDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	o.LockPath = func(conv int64) (string, error) {
		if broken {
			return filepath.Join(notDir, "x.lock"), nil // ENOTDIR
		}
		return fx.lockPath(conv)
	}
	w := NewOrchestratorTurnWatch(fx.d, o)
	first, err := w.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(first, fmt.Sprintf("%d:unknown", fx.conv)) {
		t.Fatalf("a failed first probe: %q", first)
	}
	if again, err := w.Read(context.Background()); err != nil || again != first {
		t.Fatalf("a second failed probe moved the signature: %q -> %q (%v)", first, again, err)
	}
	broken = false
	free, err := w.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if free == first || !strings.Contains(free, fmt.Sprintf("%d:false", fx.conv)) {
		t.Fatalf("a free probe after an unknown one: %q -> %q", first, free)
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
	_, p := record(t, OrchestratorSetup(fx.d, fx.opts(true)))
	limits := p["watchman"].(map[string]any)["limits"].([]any)
	if len(limits) != MaxSetupLimits || p["limits_truncated"] != true {
		t.Fatalf("%d limits, truncated %v", len(limits), p["limits_truncated"])
	}
	first := limits[0].(map[string]any)["pattern"].(string)
	if !strings.HasPrefix(first, "deploy-0 ") || len(first) > MaxSetupLimitPattern {
		t.Fatalf("first pattern %d bytes: %.12q", len(first), first)
	}
}

// TestOrchestratorRecord_Attachments: the chat record's owner message lists
// its bound files (id, name, mime, size) under "attachments", so the phone
// shows them on the bubble; a message with none leaves the key out (#3014 A6).
func TestOrchestratorRecord_Attachments(t *testing.T) {
	fx := newOrchFx(t)
	ask := fx.message("user", "Look", orchNow.Add(-time.Hour))
	fx.message("assistant", "Seen", orchNow.Add(-time.Hour+time.Second))
	file := lastID(t, exec(t, fx.d, `INSERT INTO chat_attachments (conversation_id, message_id, name, mime, size, path, sha256, created_at)
		VALUES (?, ?, 'shot.png', 'image/png', 10, '/tmp/x/shot.png', 'ab', 0)`, fx.conv, ask))
	_, p := record(t, OrchestratorChat(fx.d, fx.opts(true)))
	entries, _ := p["entries"].([]any)
	var files [][]any
	for _, e := range entries {
		msg, ok := e.(map[string]any)["message"].(map[string]any)
		if !ok {
			continue
		}
		list, has := msg["attachments"].([]any)
		if msg["role"] == "assistant" && has {
			t.Fatalf("a reply carries attachments: %v", msg)
		}
		for _, f := range list {
			m := f.(map[string]any)
			files = append(files, []any{m["id"], m["name"], m["mime"], m["size"]})
		}
	}
	want := [][]any{{json.Number(strconv.FormatInt(file, 10)), "shot.png", "image/png", json.Number("10")}}
	if !reflect.DeepEqual(files, want) {
		t.Fatalf("attachments %v, want %v", files, want)
	}
}
