package watchmanact

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"watchtower/internal/askanswer"
	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	_ "watchtower/internal/harness/opencode"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
	"watchtower/internal/sessionhost"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmangoal"
)

// twinSessions is a session-host with one scripted answer: live sessions
// take every line (submitted); any other session is gone.
type twinSessions struct {
	mu    sync.Mutex
	live  map[int64]bool
	lines []askanswer.DeliverRequest
	// onLive runs inside Live: before a line's last checks.
	onLive func()
	// onDeliver runs inside Deliver, after the answer's commit.
	onDeliver func()
	// outcome is what Deliver answers ("" = submitted).
	outcome string
	// reason goes with outcome (a no_session's return_lost).
	reason string
	// deliverErr fails Deliver after the line was recorded (a host that
	// failed mid-delivery).
	deliverErr error
}

func (s *twinSessions) Live(_ context.Context, id int64) (askanswer.LiveRun, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.onLive != nil {
		s.onLive()
	}
	if !s.live[id] {
		return askanswer.LiveRun{}, false, nil
	}
	return askanswer.LiveRun{SessionID: id, Run: 1, Agent: "claude", StartedAt: time.Now().Add(-time.Minute)}, true, nil
}

func (s *twinSessions) Deliver(_ context.Context, r askanswer.DeliverRequest) (askanswer.DeliverResult, error) {
	s.mu.Lock()
	s.lines = append(s.lines, r)
	hook, outcome, reason, deliverErr := s.onDeliver, s.outcome, s.reason, s.deliverErr
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	if deliverErr != nil {
		return askanswer.DeliverResult{}, deliverErr
	}
	if outcome == "" {
		outcome = askanswer.DeliverSubmitted
	}
	return askanswer.DeliverResult{Outcome: outcome, Reason: reason}, nil
}

func (s *twinSessions) delivered() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.lines)
}

type startCall struct {
	workbench, target int64
	brief             string
}

// twinEnv is a learned workbench with one armed, live session on a target,
// the twin over fakes for the model, the label check and session starts.
type twinEnv struct {
	t                   *testing.T
	db                  *db.DB
	port                *twinSessions
	wb, session, target int64
	mu                  sync.Mutex
	decideFn            func(ctx context.Context, it watchman.Item) (watchman.Decision, error)
	parkedFn            func(ctx context.Context, text string) (bool, string, error)
	decided             []watchman.Item
	labelled            []string
	started             []startCall
	twin                *Twin
}

func newTwinEnv(t *testing.T) *twinEnv {
	t.Helper()
	return newTwinEnvOn(t, db.OpenTestDB(t))
}

// newTwinEnvOn is newTwinEnv over d.
func newTwinEnvOn(t *testing.T, d *db.DB) *twinEnv {
	t.Helper()
	e := &twinEnv{t: t, db: d, port: &twinSessions{live: map[int64]bool{}}}
	wb, err := e.db.CreateWorkbench("acme", t.TempDir())
	e.must(err)
	e.wb = wb
	e.must(e.db.EnableWatchmanWorkbench(wb, time.Now().Add(-48*time.Hour), 10))
	e.must(e.db.MarkWatchmanLearned(wb, time.Now().Add(-time.Hour)))
	res, err := e.db.Exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id)
		VALUES ('Ship the export', 'custom', 'project', '2026-11-18', '2026-11-18', 'chat', ?)`, wb)
	e.must(err)
	e.target, _ = res.LastInsertId()
	res, err = e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id, agent_state, agent_state_at)
		VALUES (?, 'claude', 'New session', '/tmp/acme', 'uuid', ?, 'waiting', ?)`, wb, e.target, db.AgentStateStamp(time.Now()))
	e.must(err)
	e.session, _ = res.LastInsertId()
	e.port.live[e.session] = true
	e.arm()
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) { return decision("SQLite"), nil }
	e.parkedFn = func(context.Context, string) (bool, string, error) { return false, "", nil }
	e.twin = NewTwin(TwinDeps{
		DB:       e.db,
		Answerer: askanswer.New(askanswer.Deps{DB: e.db, Sessions: e.port}),
		Decide: func(ctx context.Context, it watchman.Item) (watchman.Decision, error) {
			e.mu.Lock()
			e.decided = append(e.decided, it)
			fn := e.decideFn
			e.mu.Unlock()
			return fn(ctx, it)
		},
		Parked: func(ctx context.Context, text string) (bool, string, error) {
			e.mu.Lock()
			e.labelled = append(e.labelled, text)
			fn := e.parkedFn
			e.mu.Unlock()
			return fn(ctx, text)
		},
		StartSession: func(_ context.Context, wb, target int64, brief string) (int64, error) {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.started = append(e.started, startCall{wb, target, brief})
			return 0, nil
		},
	})
	return e
}

func (e *twinEnv) must(err error) {
	e.t.Helper()
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *twinEnv) arm() {
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: e.session, ArmedAt: time.Now(), ArmedBy: "cli"}))
}

func (e *twinEnv) disarm() {
	_, err := e.db.DeleteWatchmanArming("session", e.session)
	e.must(err)
}

func (e *twinEnv) decideCalls() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.decided)
}

func decision(choice string) watchman.Decision {
	return watchman.Decision{Choice: choice, Rationale: "the owner keeps data local", Category: "design",
		Confidence: "high", Importance: "low", Handoff: watchman.HandoffNone, PrecedentIDs: []int64{7}}
}

const oneQuestion = `{"questions":[{"id":"a","question":"Which store?","options":[{"label":"SQLite"},{"label":"Files"}]}]}`

// fileAsk files an open ask of kind with payload from the armed session and
// queues its item of itemKind.
func (e *twinEnv) fileAsk(kind, title, payload, itemKind string) (askID, itemID int64) {
	e.t.Helper()
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		var err error
		askID, _, err = e.db.InsertOwnerAsk(tx, db.OwnerAsk{
			WorkbenchID: e.wb, SessionID: sql.NullInt64{Int64: e.session, Valid: true},
			TargetID: sql.NullInt64{Int64: e.target, Valid: true}, Kind: kind, Title: title, Payload: payload,
		})
		return err
	}))
	itemID, inserted, err := queueItem(e.db, db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, TargetID: e.target,
		Kind: itemKind, RefKind: "ask", RefID: askID, Question: title})
	e.must(err)
	if !inserted {
		e.t.Fatal("item not queued")
	}
	return askID, itemID
}

func (e *twinEnv) question(title string) (askID, itemID int64) {
	return e.fileAsk(asks.KindQuestion, title, oneQuestion, "ask")
}

// run is one RunOnce and the wait for what it started.
func (e *twinEnv) run() int {
	n := e.twin.RunOnce(context.Background())
	e.twin.Wait()
	return n
}

func (e *twinEnv) item(id int64) db.WatchmanItem {
	e.t.Helper()
	var it db.WatchmanItem
	var prec string
	var unsure int
	e.must(e.db.QueryRow(`SELECT state, outcome, attempts, choice, rationale, precedent_ids, unsure, park_reason, delivery, error, category, confidence
		FROM watchman_items WHERE id = ?`, id).Scan(&it.State, &it.Outcome, &it.Attempts, &it.Choice, &it.Rationale, &prec, &unsure,
		&it.ParkReason, &it.Delivery, &it.Error, &it.Category, &it.Confidence))
	it.Unsure = unsure == 1
	e.must(json.Unmarshal([]byte(prec), &it.PrecedentIDs))
	return it
}

func (e *twinEnv) askAnswer(id int64) (string, asks.Answer) {
	e.t.Helper()
	a, err := e.db.GetOwnerAskByID(id)
	e.must(err)
	if a.Answer == "" {
		return a.Status, asks.Answer{}
	}
	ans, err := asks.ParseAnswer([]byte(a.Answer))
	e.must(err)
	return a.Status, ans
}

func wantOutcome(t *testing.T, it db.WatchmanItem, outcome string) {
	t.Helper()
	if it.State != "done" || it.Outcome != outcome {
		t.Fatalf("item = %s/%q, want done/%q (park reason %q, error %q)", it.State, it.Outcome, outcome, it.ParkReason, it.Error)
	}
}

// wantParked checks the item parked for reason and the ask answered
// "Parked for the owner: <reason>".
func (e *twinEnv) wantParked(askID, itemID int64, reason string) {
	e.t.Helper()
	it := e.item(itemID)
	wantOutcome(e.t, it, OutcomeParked)
	if !strings.Contains(it.ParkReason, reason) {
		e.t.Fatalf("park reason = %q, want it to contain %q", it.ParkReason, reason)
	}
	status, ans := e.askAnswer(askID)
	if status != "answered" || len(ans.Answers) != 1 || ans.Answers[0].Other != ParkedPrefix+it.ParkReason {
		e.t.Fatalf("ask = %s %+v, want answered %q", status, ans, ParkedPrefix+it.ParkReason)
	}
}

func TestTwin_AnswersAskUnsure(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.question("Which store?")
	if n := e.run(); n != 1 {
		t.Fatalf("RunOnce = %d, want 1", n)
	}
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeAnswered)
	if !it.Unsure || it.Choice != "SQLite" || it.Rationale != "the owner keeps data local" || len(it.PrecedentIDs) != 1 || it.PrecedentIDs[0] != 7 {
		t.Fatalf("item = %+v, want unsure with the choice, rationale and precedents", it)
	}
	if it.Delivery != askanswer.DeliverySubmitted {
		t.Fatalf("delivery = %q, want submitted", it.Delivery)
	}
	status, ans := e.askAnswer(askID)
	if status != "answered" || len(ans.Answers) != 1 || len(ans.Answers[0].Labels) != 1 || ans.Answers[0].Labels[0] != "SQLite" {
		t.Fatalf("ask = %s %+v, want the option SQLite", status, ans)
	}
	if got := e.decided[0]; got.Category != "" || strings.Join(got.Options, "|") != "SQLite|Files|run it yourself" || got.WorkbenchID != e.wb || got.TargetID != e.target ||
		!strings.Contains(got.Situation, "Which store?") {
		t.Fatalf("Decide item = %+v", got)
	}
}

func TestTwin_OwnerFirstJournalledNothingDelivered(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.question("Which store?")
	owner := `{"answers":[{"id":"a","labels":["Files"],"other":""}],"checklist":[],"comments":[],"note":"","verdict":""}`
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		// The owner answers at the Mac while the twin's model call runs.
		_, err := e.db.Exec(`UPDATE owner_asks SET status = 'answered', answer = ?, answered_at = '2026-11-18T08:00:00Z' WHERE id = ?`, owner, askID)
		e.must(err)
		return decision("SQLite"), nil
	}
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeOwnerFirst)
	if n := e.port.delivered(); n != 0 {
		t.Fatalf("%d lines delivered, want none", n)
	}
	if _, ans := e.askAnswer(askID); ans.Answers[0].Labels[0] != "Files" {
		t.Fatalf("the owner's answer was overwritten: %+v", ans)
	}
}

func TestTwin_OwnerAnsweredBeforeLeaseIsOwnerFirst(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.question("Which store?")
	_, err := e.db.Exec(`UPDATE owner_asks SET status = 'answered', answer = '{"answers":[{"id":"a","labels":["Files"],"other":""}]}', answered_at = '2026-11-18T08:00:00Z' WHERE id = ?`, askID)
	e.must(err)
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeOwnerFirst)
	if e.decideCalls() != 0 {
		t.Fatal("Decide ran on an ask the owner had answered")
	}
}

func TestTwin_WithdrawnAskDropsItem(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.question("Which store?")
	_, err := e.db.Exec(`UPDATE owner_asks SET status = 'withdrawn', withdrawn_reason = 'superseded' WHERE id = ?`, askID)
	e.must(err)
	e.run()
	var n int
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE id = ?`, itemID).Scan(&n))
	if n != 0 || e.decideCalls() != 0 {
		t.Fatalf("a superseded ask's item stayed (%d) or was decided (%d)", n, e.decideCalls())
	}
}

// silentPluginUnarmed: the reasons to stop a session whose plugin stays silent
// or whose guard is lost hold while it is armed, and end with unarm.
func silentPluginUnarmed(t *testing.T, unarm func(e *twinEnv)) {
	t.Helper()
	e := newTwinEnv(t)
	_, err := e.db.Exec(`UPDATE terminal_sessions SET kind = 'opencode' WHERE id = ?`, e.session)
	e.must(err)
	why := func(lost bool) string {
		r, err := e.db.PluginRunOf(e.session)
		e.must(err)
		return sessionhost.PluginStopReason(r, r.Start, time.Hour, lost)
	}
	e.arm()
	if why(false) != db.PluginSilentStop || why(true) != db.PluginLostStop {
		t.Fatalf("armed: %q, %q: want both stops", why(false), why(true))
	}
	unarm(e)
	if why(false) != "" || why(true) != "" {
		t.Fatalf("stops an unarmed session: %q, %q", why(false), why(true))
	}
}

// feedUnarmed: a goal with a command to tell gets no line once unarm ran.
func feedUnarmed(t *testing.T, unarm func(*twinEnv)) {
	t.Helper()
	e := newTwinEnv(t)
	now := time.Now().UTC()
	goal := e.target
	_, err := e.db.Exec(`INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by) VALUES (?, 'Ship it', ?, 'owner_ui')`, goal, now.Format(time.RFC3339))
	e.must(err)
	_, err = e.db.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, outcome, choice, question, park_reason, created_at, decided_at)
		VALUES (?, ?, ?, 'guard', 'guard', 1, 'done', 'answered', 'allow', 'tag — Bash: x', 'tag', ?4, ?4)`, e.wb, e.session, goal, now.Add(time.Minute).Format(time.RFC3339))
	e.must(err)
	lacking, err := e.db.WatchmanFeed(context.Background(), now, strings.TrimSpace)
	e.must(err)
	if len(lacking) != 1 {
		t.Fatalf("armed: %d goals lack a line, want 1", len(lacking))
	}
	unarm(e)
	written, err := watchmangoal.WriteFeed(context.Background(), e.db, now)
	var notes int
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM chat_messages`).Scan(&notes))
	if err != nil || written != 0 || notes != 0 {
		t.Fatalf("unarmed: %d written, %v, %d in the chat: want no line", written, err, notes)
	}
}

func TestWATCHMAN04_NothingActsOnUnarmedSession(t *testing.T) {
	for _, c := range []struct {
		name        string
		unarm       func(e *twinEnv)
		unarmTarget func(e *relEnv)
		// unarmDrive takes the drive env's target arming the same way.
		unarmDrive func(e *driveEnv)
	}{
		{"never armed", func(e *twinEnv) { e.disarm() }, func(e *relEnv) { e.disarmTarget() }, func(e *driveEnv) { e.disarmTarget() }},
		{"disarmed", func(e *twinEnv) { e.disarm(); e.arm(); e.disarm() }, func(e *relEnv) { e.disarmTarget(); e.armTarget(); e.disarmTarget() },
			func(e *driveEnv) { e.disarmTarget(); e.armTarget(e.target); e.disarmTarget() }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newTwinEnv(t)
			_, itemID := e.question("Which store?")
			c.unarm(e)
			if n := e.run(); n != 0 {
				t.Fatalf("RunOnce = %d, want 0", n)
			}
			if it := e.item(itemID); it.State != "queued" || it.Attempts != 0 {
				t.Fatalf("item = %+v, want queued untouched", it)
			}
			if e.decideCalls() != 0 {
				t.Fatal("Decide ran for an unarmed session")
			}
		})
		// A red PR on an unarmed session or target starts no fix session.
		t.Run(c.name+"/no fix session start", func(t *testing.T) {
			e := newFixStartEnv(t)
			c.unarm(e.twinEnv)
			_, err := e.db.DeleteWatchmanArming("target", e.target)
			e.must(err)
			e.run()
			if len(e.briefs) != 0 {
				t.Fatalf("started a fix session for an unarmed target: %q", e.briefs)
			}
			if it := e.full(e.itemID); it.State != "queued" {
				t.Fatalf("item = %s, want queued untouched", it.State)
			}
		})
		// A review that would park tells nothing to an unarmed session: it is
		// never taken up (spec 2026-12-08 §3).
		t.Run(c.name+"/no park line", func(t *testing.T) {
			e := newReviewEnv(t)
			e.twin.d.PRBase = nil // an Approve here would park
			itemID := e.queueReview()
			c.unarm(e.twinEnv)
			e.run()
			if it := e.item(itemID); it.State != "queued" || e.port.delivered() != 0 || e.decideCalls() != 0 {
				t.Fatalf("item = %s, %d lines, %d decisions: want queued, nothing told", it.State, e.port.delivered(), e.decideCalls())
			}
		})
		// The stall watch pings no unarmed or taken-back session (spec
		// 2026-11-21-watchman-tuning §4b), however long it has been stopped.
		t.Run(c.name+"/no stall ping", func(t *testing.T) {
			e := newTwinEnv(t)
			stall := e.stallTwin()
			c.unarm(e)
			stall.CheckStalls(context.Background())
			if n := e.port.delivered(); n != 0 {
				t.Fatalf("pinged an unarmed session (%d lines)", n)
			}
		})
		// The relevance check (spec 2026-12-01-watchman-autofinish §3) neither
		// fetches, reads main, calls the model nor closes a leaf of a target
		// no armed target covers: not the sweep, not the leaf-start check.
		t.Run(c.name+"/no relevance check", func(t *testing.T) {
			e := newRelEnv(t)
			leaf := e.leaf("Add the export", "")
			started := e.startedLeaf("Add the import")
			c.unarmTarget(e)
			c.unarm(e.twinEnv)
			e.sweep()
			e.pass()
			if len(e.seq) != 0 || e.status(leaf) != "todo" || e.status(started) != "in_progress" || e.port.delivered() != 0 {
				t.Fatalf("acted on an unarmed target: %q, leaves %s/%s, %d lines", e.seq, e.status(leaf), e.status(started), e.port.delivered())
			}
		})
		// The drive step (spec 2026-12-01-watchman-autofinish §4) starts no
		// session, queues no final merge and journals nothing on a target
		// that is not armed.
		t.Run(c.name+"/no drive", func(t *testing.T) { driveUnarmed(t, c.unarmDrive) })
		// The session host's plugin watch (spec
		// 2026-12-26-opencode-watchman-design §3) stops no unarmed session
		// whose plugin stays silent, or whose guard is lost.
		t.Run(c.name+"/unarmed silent session is not stopped", func(t *testing.T) { silentPluginUnarmed(t, c.unarm) })
		// The permission-evaluate hook answers no permission question of an
		// unarmed session: neither allows a clean command nor denies and parks
		// a hard limit's.
		t.Run(c.name+"/no permission-evaluate opinion", func(t *testing.T) {
			e := newTwinEnv(t)
			for command, armed := range map[string]string{"go test ./...": PermissionAllow, "git push origin main": PermissionDeny} {
				e.arm()
				e.wantOpinion(e.session, command, "armed", armed)
				_, err := e.db.Exec(`DELETE FROM watchman_items`)
				e.must(err)
				c.unarm(e)
				got, err := e.hookOpinion(e.session, command)
				var parked int
				e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_items`).Scan(&parked))
				if err != nil || got != "" || parked != 0 {
					t.Fatalf("%s, unarmed: %q, %v, %d parked: want no opinion", command, got, err, parked)
				}
			}
		})
		// The minute pass (spec 2026-12-29-watchman-live-handover §2.3) writes
		// no line into the chat of a goal that is not armed.
		t.Run(c.name+"/no feed line", func(t *testing.T) { feedUnarmed(t, c.unarm) })
	}
	// A sub-session is covered through its parent (spec
	// 2026-12-29-watchman-manager 4.3a) only while that one is: under a parent
	// never armed, or taken back, nothing answers, allows or pings it.
	for name, c := range map[string]struct {
		deep  bool // a sub-session of the sub-session
		unarm func(e *twinEnv, sub int64)
	}{
		"sub-session of a never armed session": {unarm: func(e *twinEnv, _ int64) { e.disarm() }},
		"sub-session of a session taken back":  {unarm: func(e *twinEnv, _ int64) { e.disarm(); e.arm(); e.disarm() }},
		"depth 2 under a session taken back":   {deep: true, unarm: func(e *twinEnv, _ int64) { e.disarm() }},
		"sub-session in another workbench": {unarm: func(e *twinEnv, sub int64) {
			other, err := e.db.CreateWorkbench("other", t.TempDir())
			e.must(err)
			_, err = e.db.Exec(`UPDATE terminal_sessions SET project_id = ? WHERE id = ?`, other, sub)
			e.must(err)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newTwinEnv(t)
			main := e.session
			sub := e.addSession("claude", 0, main)
			if c.deep {
				sub = e.addSession("claude", 0, sub)
			}
			e.session = sub
			ask, item := e.question("Which store?")
			e.session = main
			c.unarm(e, sub)
			e.stallTwin().CheckStalls(context.Background())
			if n := e.run(); n != 0 || e.decideCalls() != 0 || e.port.delivered() != 0 {
				t.Fatalf("RunOnce = %d, %d decisions, %d lines, want nothing done", n, e.decideCalls(), e.port.delivered())
			}
			e.wantUntouched(ask, item)
			for _, command := range []string{"go test ./...", "git push origin main"} {
				e.wantOpinion(sub, command, "a sub-session under no armed one", "")
			}
		})
	}
	// The merge gate's owed check (spec 2026-12-01-watchman-autofinish §3):
	// the relevance pass neither fetches nor calls the model for a request
	// whose merge item's session is not armed, and drops the request.
	t.Run("never armed/no owed merge-gate check", func(t *testing.T) {
		m := newRelevantMerge(t, watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "gone", Commits: []string{"abc1234"}}, nil)
		// A second session on the target that was never armed, with an item
		// whose request reaches the queue.
		res, err := m.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id)
			VALUES (?, 'claude', 'Never armed', '/tmp/acme', 'uuid3', ?)`, m.wb, m.target)
		m.must(err)
		never, _ := res.LastInsertId()
		m.disarm() // the target's only armed session goes too: nothing covers the target
		id := m.queueMerge(never, m.target, m.approvedRound(never, "h1"), "task/export", "h1")
		m.twin.oweLeaves([]int64{m.target}, "/tmp/acme", "main", m.full(id))
		m.wantOwedCheckDropped("never-armed", 0)
	})
	t.Run("disarmed/no owed merge-gate check", func(t *testing.T) {
		m := newRelevantMerge(t, watchman.RelevanceVerdict{Verdict: watchman.RelevanceObsolete, Reason: "gone", Commits: []string{"abc1234"}}, nil)
		m.run() // the gate waits and owes the leaf
		fetches := m.gh.called("git fetch")
		m.disarm() // Take back
		m.wantOwedCheckDropped("taken-back", fetches)
	})
	// Armed, but the owner merges on this project (auto_merge off, or umbrella
	// for a merge into main): no merge is called, however often the item runs.
	for _, mode := range []string{"off", "umbrella"} {
		t.Run("armed but "+mode+"/no merge call", func(t *testing.T) {
			m := newMergeEnv(t)
			m.autoMerge(mode)
			for range 3 {
				m.run()
				m.wantAtGate()
				m.advance(ownerMergeDefer)
			}
		})
	}
	// "Do not merge" goes only into a session still handed to Watchman, each
	// receiver judged by itself: the item's own, and the one started to make
	// the merge.
	for name, c := range map[string]struct {
		takeBack func(m *fixStartEnv) int64
		told     func(m *fixStartEnv) int64
	}{
		"item's session taken back": {func(m *fixStartEnv) int64 { return m.session }, func(*fixStartEnv) int64 { return 601 }},
		"fix session taken back":    {func(*fixStartEnv) int64 { return 601 }, func(m *fixStartEnv) int64 { return m.session }},
	} {
		t.Run(name+"/no stop line", func(t *testing.T) {
			for _, held := range []bool{false, true} {
				m := newFixStartEnv(t)
				m.task()
				m.run() // starts fix session 601
				m.fixSessionUp()
				m.port.mu.Lock()
				m.port.live[m.session] = true
				m.port.mu.Unlock()
				takeBack := func() {
					_, err := m.db.Exec(`UPDATE terminal_sessions SET target_id = NULL WHERE id = ?`, c.takeBack(m))
					m.must(err)
					_, err = m.db.DeleteWatchmanArming("session", c.takeBack(m))
					m.must(err)
				}
				if !held {
					takeBack()
				}
				m.autoMerge("off")
				m.advance(mergeDefer)
				if held { // both sessions at a permission prompt until after the take back
					_, err := m.db.Exec(`UPDATE terminal_sessions SET agent_state = 'approval'`)
					m.must(err)
				}
				m.run()
				m.wantAtGate()
				if held {
					takeBack()
					_, err := m.db.Exec(`UPDATE terminal_sessions SET agent_state = 'waiting'`)
					m.must(err)
					m.twin.DeliverHeld(t.Context())
				}
				if got := m.toldToStop(); len(got) != 1 || got[0] != c.told(m) {
					t.Fatalf("held %v: told %v, want only session %d", held, got, c.told(m))
				}
			}
		})
	}
	// A fix line held by the session's prompt is not typed after a Take back,
	// and does not count as made: handed over again, it is asked again.
	for name, setup := range map[string]func(m *mergeEnv){
		"merge":    func(m *mergeEnv) { m.task() },
		"CI":       func(m *mergeEnv) { m.set(func(g *fakeGH) { g.pr.Rollup = redCI() }) },
		"conflict": func(m *mergeEnv) { m.set(func(g *fakeGH) { g.pr.Mergeable = "CONFLICTING" }) },
	} {
		t.Run("taken back/no held "+name+" line", func(t *testing.T) {
			m := newMergeEnv(t)
			setup(m)
			m.deliver(askanswer.DeliverHeld)
			m.run()
			if it := m.full(m.itemID); it.State != "waiting_fix" || m.port.delivered() != 1 {
				t.Fatalf("item = %s, %d lines offered: want waiting_fix, 1", it.State, m.port.delivered())
			}
			m.disarm()
			m.deliver(askanswer.DeliverSubmitted)
			m.twin.DeliverHeld(t.Context())
			if n := m.port.delivered(); n != 1 {
				t.Fatalf("typed into a taken-back session: %q", m.lines()[1:])
			}
			m.arm()
			m.advance(2 * fixWaitMax)
			for range 2 {
				m.run()
				m.advance(mergeDefer)
			}
			if it := m.full(m.itemID); it.State != "waiting_fix" || it.FixRequests != 1 || m.port.delivered() != 2 {
				t.Fatalf("handed over again: item = %s (%s), %d requests, %d lines: want asked once more",
					it.State, it.ParkReason, it.FixRequests, m.port.delivered())
			}
		})
	}
	// The control for the relevance rows: the same target, armed, is checked.
	r := newRelEnv(t)
	r.leaf("Add the export", "")
	r.sweep()
	if r.calls() != 1 {
		t.Fatalf("armed target: %d relevance calls, want 1", r.calls())
	}
	// The restart of a stalled agent stops and starts nothing for a session or
	// target taken back (Task 8): the unarmed twin only ever parks, and an
	// unarmed stall is not even parked.
	t.Run("no stall restart", func(t *testing.T) {
		e := newRestartEnv(t)
		at := e.stalledAfterThreePings()
		e.disarmAll()
		e.decide(at)
		if len(e.stopped()) != 0 || len(e.placed()) != 0 || len(e.stallItems()) != 0 {
			t.Fatalf("an unarmed stall acted: %d stops, %d starts, %d items", len(e.stopped()), len(e.placed()), len(e.stallItems()))
		}
	})
	// The control: the same stopped session, armed, is pinged.
	e := newTwinEnv(t)
	e.stallTwin().CheckStalls(context.Background())
	if n := e.port.delivered(); n != 1 {
		t.Fatalf("armed stopped session: %d pings, want 1", n)
	}
}

// hookOpinion is the permission-evaluate hook's answer to a Bash command of
// session, on a feature branch.
func (e *twinEnv) hookOpinion(session int64, command string) (string, error) {
	got, _, err := EvaluatePermission(context.Background(), e.db, session, PermissionQuestion{Tool: "Bash", Summary: command},
		func(context.Context, string) string { return "feature/x" }, nil, time.Now())
	return got, err
}

// wantOpinion: the hook answers want ("" is no opinion); who names the
// session in the failure.
func (e *twinEnv) wantOpinion(session int64, command, who, want string) {
	e.t.Helper()
	if got, err := e.hookOpinion(session, command); err != nil || got != want {
		e.t.Fatalf("%s, %s: %q, %v, want %q", command, who, got, err, want)
	}
}

// wantOwedCheckDropped runs the relevance pass: it calls no model, keeps no
// owed leaf and fetches nothing past the fetches made before it.
func (m *relevantMerge) wantOwedCheckDropped(who string, fetches int) {
	m.t.Helper()
	m.twin.RelevancePass(context.Background())
	m.twin.rel.mu.Lock()
	owed := len(m.twin.rel.leaves)
	m.twin.rel.mu.Unlock()
	if m.calls != 0 || owed != 0 || m.gh.called("git fetch") != fetches {
		m.t.Fatalf("acted for a %s session: %d calls, %d owed, fetches %d → %d", who, m.calls, owed, fetches, m.gh.called("git fetch"))
	}
}

// stallTwin is a twin whose clock runs past StallAfter after the session's
// stop (its `waiting` stamped at setup), with the live reader and a fixed
// HEAD, for the stall watch.
func (e *twinEnv) stallTwin() *Twin {
	later := func() time.Time { return time.Now().Add(StallAfter + time.Minute) }
	return NewTwin(TwinDeps{
		DB: e.db, Answerer: askanswer.New(askanswer.Deps{DB: e.db, Sessions: e.port, Clock: later}),
		Live: e.port.Live, Clock: later,
		Head: func(context.Context, string) (string, error) { return "c0ffee", nil },
	})
}

func TestTwin_ActsWhileOwnerPresent(t *testing.T) {
	e := newTwinEnv(t)
	_, itemID := e.question("Which store?")
	// D47: the owner looking at the armed session does not stop the twin.
	_, err := e.db.Exec(`INSERT INTO owner_presence (id, session_id, seen_at) VALUES (1, ?, ?)`, e.session, db.AgentStateStamp(time.Now()))
	e.must(err)
	if n := e.run(); n != 1 {
		t.Fatalf("RunOnce = %d, want 1", n)
	}
	wantOutcome(t, e.item(itemID), OutcomeAnswered)
}

func TestTwin_ArmingReadErrorLeavesQueued(t *testing.T) {
	e := newTwinEnv(t)
	_, itemID := e.question("Which store?")
	_, err := e.db.Exec(`DROP TABLE watchman_arming`)
	e.must(err)
	if n := e.run(); n != 0 {
		t.Fatalf("RunOnce = %d, want 0 (fail closed)", n)
	}
	if it := e.item(itemID); it.State != "queued" || e.decideCalls() != 0 {
		t.Fatalf("item = %s, %d decisions; want queued, none", it.State, e.decideCalls())
	}
}

func TestTwin_DisarmLeavesQueued(t *testing.T) {
	e := newTwinEnv(t)
	_, itemID := e.question("Which store?")
	e.disarm()
	if n := e.run(); n != 0 || e.item(itemID).State != "queued" {
		t.Fatalf("RunOnce = %d, state %s; want 0, queued", n, e.item(itemID).State)
	}
}

func TestTwin_DecidingItemFinishesAfterDisarm(t *testing.T) {
	e := newTwinEnv(t)
	_, itemID := e.question("Which store?")
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		e.disarm() // Take back while the model call runs
		return decision("SQLite"), nil
	}
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeAnswered)

	// The same for a sub-session when its parent is taken back.
	e = newTwinEnv(t)
	sub, _ := e.throughParent("claude")
	_, itemID = e.askOf(sub, "Which store?")
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		e.disarm()
		return decision("SQLite"), nil
	}
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeAnswered)
	covered, err := e.db.WatchmanSessionArmed(sub)
	if err != nil || covered {
		t.Fatalf("the sub-session after the Take back of its parent: covered %v, err %v", covered, err)
	}
}

func TestTwin_LeaseExpiryRetakenThenParked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newTwinEnv(t)
		askID, itemID := e.question("Which store?")
		release := make(chan struct{})
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
			<-release // the Mac slept: the call never returns within its lease
			return decision("SQLite"), nil
		}
		ctx := context.Background()
		for attempt := 1; attempt <= MaxAttempts; attempt++ {
			if n := e.twin.RunOnce(ctx); n != 1 {
				t.Fatalf("attempt %d: RunOnce = %d, want 1", attempt, n)
			}
			synctest.Wait()
			if it := e.item(itemID); it.State != "deciding" || it.Attempts != attempt {
				t.Fatalf("attempt %d: item %s/%d", attempt, it.State, it.Attempts)
			}
			if n := e.twin.RunOnce(ctx); n != 0 {
				t.Fatalf("attempt %d: a live lease was retaken", attempt)
			}
			time.Sleep(LeaseFor + time.Second)
		}
		if n := e.twin.RunOnce(ctx); n != 1 {
			t.Fatalf("final RunOnce = %d, want 1", n)
		}
		synctest.Wait()
		close(release) // the stale attempts return: their writes are refused
		e.twin.Wait()
		e.wantParked(askID, itemID, "could not decide this in 3 attempts")
		if e.decideCalls() != MaxAttempts {
			t.Fatalf("Decide ran %d times, want %d", e.decideCalls(), MaxAttempts)
		}
	})
}

func TestTwin_ProviderRefusalRetriesOnceThenParks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newTwinEnv(t)
		askID, itemID := e.question("Which store?")
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
			return watchman.Decision{}, providers.WithFailure("claude", providers.Quota, errors.New("plan limit reached"))
		}
		start := time.Now()
		e.run()
		it := e.item(itemID)
		if it.State != "queued" || !strings.Contains(it.Error, "plan limit reached") {
			t.Fatalf("after the first refusal: %+v", it)
		}
		var notBefore string
		e.must(e.db.QueryRow(`SELECT not_before FROM watchman_items WHERE id = ?`, itemID).Scan(&notBefore))
		if want := start.Add(ProviderRetry).UTC().Format(time.RFC3339); notBefore != want {
			t.Fatalf("not_before = %s, want %s", notBefore, want)
		}
		time.Sleep(ProviderRetry - time.Minute)
		if n := e.run(); n != 0 {
			t.Fatalf("leased %d before the retry time", n)
		}
		time.Sleep(time.Minute)
		if n := e.run(); n != 1 {
			t.Fatalf("retry RunOnce = %d, want 1", n)
		}
		e.wantParked(askID, itemID, "plan limit reached")
		if e.decideCalls() != 2 {
			t.Fatalf("Decide ran %d times, want 2", e.decideCalls())
		}
	})
}

func TestTwin_HardLimitParksBeforeModel(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.question("Push feature/x to main now?")
	e.run()
	e.wantParked(askID, itemID, "a push or rebase onto main")
	if e.decideCalls() != 0 {
		t.Fatal("Decide ran on a hard limit")
	}
}

func TestTwin_LabelOnlyAddsPark(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.question("Which store?")
	e.parkedFn = func(context.Context, string) (bool, string, error) {
		return true, "the label says the owner decides", nil
	}
	e.run()
	e.wantParked(askID, itemID, "the label says the owner decides")
	if e.decideCalls() != 0 {
		t.Fatal("Decide ran after the label parked")
	}
}

func TestTwin_LabelErrorParks(t *testing.T) {
	cases := []struct {
		name   string
		parked func(ctx context.Context, text string) (bool, string, error)
	}{
		{"error", func(context.Context, string) (bool, string, error) { return false, "", errors.New("provider down") }},
		{"timeout", func(ctx context.Context, _ string) (bool, string, error) { <-ctx.Done(); return false, "", ctx.Err() }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := newTwinEnv(t)
				askID, itemID := e.question("Which store?")
				e.parkedFn = c.parked
				e.run()
				e.wantParked(askID, itemID, reasonLabelFailed)
				if e.decideCalls() != 0 {
					t.Fatal("Decide ran after the label check failed")
				}
			})
		})
	}
}

func TestTwin_ChoiceParkedAfterModel(t *testing.T) {
	e := newTwinEnv(t)
	// An option naming main is not a decision: the twin may choose it or not.
	payload := `{"questions":[{"id":"a","question":"What next?","options":[{"label":"Push to main"},{"label":"Wait"}]}]}`
	askID, itemID := e.fileAsk(asks.KindQuestion, "What next?", payload, "ask")
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		return decision("Push to main"), nil
	}
	e.run()
	e.wantParked(askID, itemID, "a push or rebase onto main")
	if e.decideCalls() != 1 {
		t.Fatalf("Decide ran %d times, want 1 (the option did not park before the model)", e.decideCalls())
	}
	if strings.Contains(e.labelled[0], "Push to main") {
		t.Fatalf("the before-check read the options: %q", e.labelled[0])
	}

	// Choosing the other option is answered.
	e3 := newTwinEnv(t)
	_, itemID = e3.fileAsk(asks.KindQuestion, "What next?", payload, "ask")
	e3.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) { return decision("Wait"), nil }
	e3.run()
	wantOutcome(t, e3.item(itemID), OutcomeAnswered)

	// The label call on question + choice parks too (the Go table is clean).
	e2 := newTwinEnv(t)
	askID, itemID = e2.question("Which store?")
	e2.parkedFn = func(_ context.Context, text string) (bool, string, error) {
		return strings.Contains(text, "SQLite\n") || strings.HasSuffix(text, "SQLite"), "the choice needs the owner", nil
	}
	e2.run()
	e2.wantParked(askID, itemID, "the choice needs the owner")
}

// unlearn puts the env's workbench back to learning: not learned, or
// learned with a precedent the relabel pass has not tried.
func (e *twinEnv) unlearn(relabelPending bool) {
	e.t.Helper()
	if relabelPending {
		_, err := e.db.Exec(`INSERT INTO watchman_precedents (workbench_id, source, source_key, category, situation, decided_at)
			VALUES (?, 'ask', '1', 'design', 'Which store?', '2026-11-01T00:00:00Z')`, e.wb)
		e.must(err)
		return
	}
	_, err := e.db.Exec(`UPDATE watchman_workbenches SET learned_through = NULL WHERE workbench_id = ?`, e.wb)
	e.must(err)
}

// learned ends the learning the way the learner does: learned_through
// set and every precedent flagged.
func (e *twinEnv) learned() {
	e.t.Helper()
	_, err := e.db.Exec(`UPDATE watchman_precedents SET flags_at = '2026-11-21T00:00:00Z' WHERE workbench_id = ?`, e.wb)
	e.must(err)
	e.must(e.db.MarkWatchmanLearned(e.wb, time.Now()))
}

// wantItemUntouched checks an item still queued with no lease and no attempt.
func (e *twinEnv) wantItemUntouched(itemID int64) {
	e.t.Helper()
	var state string
	var attempts int
	var lease sql.NullString
	e.must(e.db.QueryRow(`SELECT state, attempts, lease_until FROM watchman_items WHERE id = ?`, itemID).Scan(&state, &attempts, &lease))
	if state != "queued" || attempts != 0 || lease.Valid {
		e.t.Fatalf("item = %s, %d attempts, lease %v; want queued, untouched", state, attempts, lease)
	}
}

// wantUntouched checks an item still queued with no lease and no attempt,
// its ask still open.
func (e *twinEnv) wantUntouched(askID, itemID int64) {
	e.t.Helper()
	e.wantItemUntouched(itemID)
	if status, _ := e.askAnswer(askID); status != "open" {
		e.t.Fatalf("ask = %s, want open", status)
	}
}

// While a workbench is learning (not learned, or its relabel pass pending)
// the twin leases none of its questions, checks, handovers or document
// reviews: they stay queued with no attempt and no model call (spec
// 2026-11-21 D5).
func TestTwin_DoesNotLeaseWhileLearning(t *testing.T) {
	for _, relabel := range []bool{false, true} {
		for _, kind := range []string{"ask", "check", "review_doc", "handover"} {
			t.Run(fmt.Sprintf("%s relabel=%v", kind, relabel), func(t *testing.T) {
				e := newTwinEnv(t)
				askID, itemID := e.fileAsk(asks.KindQuestion, "Which store?", oneQuestion, kind)
				e.unlearn(relabel)
				if n := e.run(); n != 0 {
					t.Fatalf("RunOnce = %d, want 0", n)
				}
				e.wantUntouched(askID, itemID)
				if e.decideCalls() != 0 || len(e.labelled) != 0 {
					t.Fatalf("model calls while learning: %d decide, %d label", e.decideCalls(), len(e.labelled))
				}
			})
		}
		// A diff review, with its review place wired (it would lease).
		t.Run(fmt.Sprintf("review_code relabel=%v", relabel), func(t *testing.T) {
			e := newReviewEnv(t)
			itemID := e.queueReview()
			e.unlearn(relabel)
			if n := e.run(); n != 0 {
				t.Fatalf("RunOnce = %d, want 0", n)
			}
			e.wantItemUntouched(itemID)
			if e.decideCalls() != 0 || len(e.rounds()) != 0 {
				t.Fatalf("acted while learning: %d decide, %d rounds", e.decideCalls(), len(e.rounds()))
			}
		})
	}
}

// Handovers while learning: one whose ask the owner answered closes
// owner_first, held or not, with no model call; one beside the twin's own
// earlier answer would be decided, so it waits queued.
func TestTwin_HandoverWhileLearning(t *testing.T) {
	ownerAnswers := func(e *twinEnv, askID int64) {
		_, err := e.db.Exec(`UPDATE owner_asks SET status = 'answered', answer = '{"answers":[{"id":"a","labels":["Files"],"other":""}]}',
			answered_at = '2026-11-21T08:00:00Z' WHERE id = ?`, askID)
		e.must(err)
	}
	handoverOf := func(e *twinEnv, askID int64) int64 {
		h, err := e.db.WatchmanItemByRef("ask", askID, "handover")
		e.must(err)
		if h == nil {
			e.t.Fatal("no handover row")
		}
		return h.ID
	}
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("owner answered held=%v", held), func(t *testing.T) {
			e := newTwinEnv(t)
			e.unlearn(false)
			askID, _ := e.question("Left: the CSV import")
			e.promoteHandover(askID, held)
			h := handoverOf(e, askID)
			e.run()
			e.wantUntouched(askID, h)
			ownerAnswers(e, askID)
			e.run()
			wantOutcome(t, e.item(h), OutcomeOwnerFirst)
			if e.decideCalls() != 0 || len(e.labelled) != 0 || e.startCount() != 0 {
				t.Fatalf("acted: %d decide, %d label, %d starts", e.decideCalls(), len(e.labelled), e.startCount())
			}
		})
	}
	t.Run("twin answered", func(t *testing.T) {
		e := newTwinEnv(t)
		askID, itemID := e.question("Left: the CSV import")
		e.run()
		wantOutcome(t, e.item(itemID), OutcomeAnswered)
		e.unlearn(false)
		e.decideFn = continueDecision
		e.promoteHandover(askID, false)
		h := handoverOf(e, askID)
		if n := e.run(); n != 0 {
			t.Fatalf("RunOnce = %d, want 0", n)
		}
		e.wantItemUntouched(h)
		if e.decideCalls() != 1 || e.startCount() != 0 {
			t.Fatalf("decided while learning: %d decide, %d starts", e.decideCalls(), e.startCount())
		}
	})
}

// A workbench whose learning state cannot be read leases nothing but
// permission prompts.
func TestTwin_LearningReadErrorLeavesQueued(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.question("Which store?")
	_, err := e.db.Exec(`DROP TABLE watchman_precedents`)
	e.must(err)
	if n := e.run(); n != 0 {
		t.Fatalf("RunOnce = %d, want 0", n)
	}
	e.wantUntouched(askID, itemID)
}

// Once learned, the next pass leases the items that waited, oldest first.
func TestTwin_LeasesHeldItemsAfterLearning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newTwinEnv(t)
		e.unlearn(false)
		_, first := e.question("One?")
		_, second := e.question("Two?")
		_, oldest := e.question("Three?")
		// The third was created first.
		for id, at := range map[int64]string{oldest: "2026-11-20T00:00:00Z", first: "2026-11-20T01:00:00Z", second: "2026-11-20T02:00:00Z"} {
			_, err := e.db.Exec(`UPDATE watchman_items SET created_at = ? WHERE id = ?`, at, id)
			e.must(err)
		}
		release := make(chan struct{})
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
			<-release
			return decision("SQLite"), nil
		}
		ctx := context.Background()
		if n := e.twin.RunOnce(ctx); n != 0 {
			t.Fatalf("RunOnce while learning = %d, want 0", n)
		}
		e.learned()
		if n := e.twin.RunOnce(ctx); n != MaxDeciding {
			t.Fatalf("RunOnce after learning = %d, want %d", n, MaxDeciding)
		}
		synctest.Wait()
		for id, want := range map[int64]string{oldest: "deciding", first: "deciding", second: "queued"} {
			if it := e.item(id); it.State != want {
				t.Fatalf("item %d %s, want %s (creation order)", id, it.State, want)
			}
		}
		close(release)
		e.twin.Wait()
		e.run()
		for _, id := range []int64{oldest, first, second} {
			wantOutcome(t, e.item(id), OutcomeAnswered)
		}
	})
}

// The owner answers a question himself while it waits for the learning:
// the next pass closes it owner_first with no model call, the learning
// still running (WATCHMAN-02); a withdrawn one goes.
func TestTwin_OwnerAnswersWhileLearning_OwnerFirst(t *testing.T) {
	e := newTwinEnv(t)
	e.unlearn(false)
	askID, itemID := e.question("Which store?")
	gone, goneItem := e.question("Which cache?")
	e.run()
	e.wantUntouched(askID, itemID)

	owner := `{"answers":[{"id":"a","labels":["Files"],"other":""}],"checklist":[],"comments":[],"note":"","verdict":""}`
	_, err := e.db.Exec(`UPDATE owner_asks SET status = 'answered', answer = ?, answered_at = '2026-11-21T08:00:00Z' WHERE id = ?`, owner, askID)
	e.must(err)
	_, err = e.db.Exec(`UPDATE owner_asks SET status = 'withdrawn', withdrawn_reason = 'superseded' WHERE id = ?`, gone)
	e.must(err)
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeOwnerFirst)
	if _, ans := e.askAnswer(askID); ans.Answers[0].Labels[0] != "Files" {
		t.Fatalf("the owner's answer was overwritten: %+v", ans)
	}
	var n int
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE id = ?`, goneItem).Scan(&n))
	if n != 0 {
		t.Fatal("a withdrawn ask's item stayed")
	}
	if e.decideCalls() != 0 || len(e.labelled) != 0 || e.port.delivered() != 0 {
		t.Fatalf("model calls or deliveries: %d decide, %d label, %d delivered", e.decideCalls(), len(e.labelled), e.port.delivered())
	}
}

func TestTwin_HandoffAnswersHanded(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.question("Which store?")
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		d := decision("SQLite")
		d.Handoff, d.Rationale = watchman.HandoffOwnerOnly, "Sign in to the store's console"
		return d, nil
	}
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeHanded)
	_, ans := e.askAnswer(askID)
	if ans.Answers[0].Other != HandedPrefix+"Sign in to the store's console" || len(ans.Answers[0].Labels) != 0 {
		t.Fatalf("answer = %+v, want the hand-back line, no option", ans)
	}
}

func TestTwin_CheckAnswersFixedText(t *testing.T) {
	e := newTwinEnv(t)
	payload := `{"checklist":[{"id":"c1","text":"The export opens"},{"id":"c2","text":"No crash"}]}`
	askID, itemID := e.fileAsk(asks.KindCheck, "Check the export", payload, "check")
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeAnswered)
	_, ans := e.askAnswer(askID)
	if ans.Note != CheckAnswerText || len(ans.Checklist) != 2 || ans.Checklist[0].State != asks.StateSkipped {
		t.Fatalf("answer = %+v, want the fixed check text", ans)
	}
	var checkDone sql.NullString
	e.must(e.db.QueryRow(`SELECT check_done_at FROM watchman_items WHERE id = ?`, itemID).Scan(&checkDone))
	if checkDone.Valid || e.decideCalls() != 0 {
		t.Fatal("a check is never marked done by the twin, nor decided by the model")
	}
}

func TestTwin_HandoverContinueStartsSession(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.fileAsk(asks.KindQuestion, "Left: the CSV import", oneQuestion, "handover")
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		d := decision(HandoverContinue)
		d.Category = "finish"
		return d, nil
	}
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeAnswered)
	if got := e.decided[0]; got.Category != watchman.CategoryFinish || strings.Join(got.Options, "|") != strings.Join(HandoverOptions, "|") {
		t.Fatalf("Decide item = %+v", got)
	}
	if len(e.started) != 1 || e.started[0].workbench != e.wb || e.started[0].target != e.target || !strings.Contains(e.started[0].brief, "Left: the CSV import") {
		t.Fatalf("started = %+v, want one session on the target with the handover text", e.started)
	}
	if _, ans := e.askAnswer(askID); ans.Answers[0].Other != HandoverContinue {
		t.Fatalf("answer = %+v", ans)
	}
}

func TestTwin_HandoverAcceptAnswersOnly(t *testing.T) {
	e := newTwinEnv(t)
	_, itemID := e.fileAsk(asks.KindQuestion, "Left: nothing", oneQuestion, "handover")
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) { return decision(HandoverAccept), nil }
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeAnswered)
	if len(e.started) != 0 {
		t.Fatalf("started = %+v, want none", e.started)
	}
}

func TestTwin_HandoverParkForMorning(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.fileAsk(asks.KindQuestion, "Left: the release", oneQuestion, "handover")
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		d := decision(HandoverPark)
		d.Rationale = "the owner reviews schema changes himself"
		return d, nil
	}
	e.run()
	e.wantParked(askID, itemID, "the owner reviews schema changes himself")
	if len(e.started) != 0 {
		t.Fatal("a parked handover started a session")
	}
}

func TestTwin_SessionGoneJournalled(t *testing.T) {
	e := newTwinEnv(t)
	_, itemID := e.question("Which store?")
	e.port.mu.Lock()
	e.port.live = map[int64]bool{} // the session's process ended; its row is still live
	e.port.mu.Unlock()
	e.run()
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeAnswered)
	if it.Delivery != askanswer.DeliveryNoSession {
		t.Fatalf("delivery = %q, want no_session (journal: session ended)", it.Delivery)
	}
}

func TestTwin_AtMostTwoDeciding(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newTwinEnv(t)
		e.question("One?")
		e.question("Two?")
		_, third := e.question("Three?")
		release := make(chan struct{})
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
			<-release
			return decision("SQLite"), nil
		}
		ctx := context.Background()
		if n := e.twin.RunOnce(ctx); n != MaxDeciding {
			t.Fatalf("RunOnce = %d, want %d", n, MaxDeciding)
		}
		synctest.Wait()
		if n := e.twin.RunOnce(ctx); n != 0 {
			t.Fatalf("RunOnce while two decide = %d, want 0", n)
		}
		if it := e.item(third); it.State != "queued" {
			t.Fatalf("third item %s, want queued", it.State)
		}
		close(release)
		e.twin.Wait()
		if n := e.run(); n != 1 {
			t.Fatalf("RunOnce after = %d, want 1", n)
		}
	})
}

func TestTwin_UnmappableReplyParks(t *testing.T) {
	e := newTwinEnv(t)
	payload := `{"questions":[{"id":"a","question":"Which store?","options":[{"label":"SQLite"},{"label":"Files"}]},` +
		`{"id":"b","question":"Which format?","options":[{"label":"CSV"},{"label":"JSON"}]}]}`
	askID, itemID := e.fileAsk(asks.KindQuestion, "Two questions", payload, "ask")
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		return decision("SQLite and CSV"), nil
	}
	e.run()
	e.wantParkedTwo(askID, itemID, reasonUnmappable)
}

// wantParkedTwo is wantParked for an ask with two questions.
func (e *twinEnv) wantParkedTwo(askID, itemID int64, reason string) {
	e.t.Helper()
	it := e.item(itemID)
	wantOutcome(e.t, it, OutcomeParked)
	if it.ParkReason != reason {
		e.t.Fatalf("park reason = %q, want %q", it.ParkReason, reason)
	}
	_, ans := e.askAnswer(askID)
	if len(ans.Answers) != 2 || ans.Answers[1].Other != ParkedPrefix+reason {
		e.t.Fatalf("answer = %+v", ans)
	}
}

func TestAnswerFromDecision(t *testing.T) {
	two := asks.Payload{Questions: []asks.Question{
		{ID: "a", Question: "Which store?", Options: []asks.Option{{Label: "SQLite"}, {Label: "Files"}}},
		{ID: "b", Question: "Which store? Really", Options: []asks.Option{{Label: "Yes"}}},
	}}
	one := asks.Payload{Questions: two.Questions[:1]}
	multi := asks.Payload{Questions: []asks.Question{{ID: "m", Question: "Formats?", Multi: true, Options: []asks.Option{{Label: "CSV"}, {Label: "JSON"}}}}}
	ownerQ := asks.Payload{Questions: []asks.Question{{ID: "o", Question: "Q1", Options: []asks.Option{{Label: "Owner"}, {Label: "Agent"}}}}}
	yesQ := asks.Payload{Questions: []asks.Question{{ID: "y", Question: "Ship?", Options: []asks.Option{{Label: "Yes"}, {Label: "yes"}, {Label: "No"}}}}}
	ownerTwo := asks.Payload{Questions: []asks.Question{ownerQ.Questions[0], {ID: "q2", Question: "Q2"}}}
	yesTwo := asks.Payload{Questions: []asks.Question{yesQ.Questions[0], {ID: "q2", Question: "Q2"}}}
	yesMulti := asks.Payload{Questions: []asks.Question{{ID: "ym", Question: "Ship?", Multi: true, Options: []asks.Option{{Label: "Yes"}, {Label: "yes"}, {Label: "No"}}}}}
	cases := []struct {
		name   string
		p      asks.Payload
		choice string
		want   []asks.QuestionAnswer // nil = error
	}{
		{"option", one, "SQLite", []asks.QuestionAnswer{{ID: "a", Labels: []string{"SQLite"}}}},
		{"other", one, "Postgres", []asks.QuestionAnswer{{ID: "a", Labels: []string{}, Other: "Postgres"}}},
		{"multi labels", multi, "CSV, JSON", []asks.QuestionAnswer{{ID: "m", Labels: []string{"CSV", "JSON"}}}},
		{"per question", two, "- Which store?: Files\nWhich store? Really: maybe later", []asks.QuestionAnswer{
			{ID: "a", Labels: []string{"Files"}}, {ID: "b", Labels: []string{}, Other: "maybe later"}}},
		{"a question left out", two, "Which store?: Files", nil},
		{"a line naming no question", two, "Files\nWhich store? Really: Yes", nil},
		{"a question twice", two, "Which store?: Files\nWhich store?: SQLite\nWhich store? Really: Yes", nil},
		{"empty", one, " ", nil},
		// An option named in another case is that option, in its spelling,
		// only when exactly one folds equal (spec 2026-12-08-watchman-held-handover §5a).
		{"an option in another case", ownerQ, "owner", []asks.QuestionAnswer{{ID: "o", Labels: []string{"Owner"}}}},
		// Two options folding equal make the answer a bad reply, refused —
		// never stored as "Other", for one question or one of several.
		{"two fold-equal options", yesQ, "YES", nil},
		{"two fold-equal options, one question of several", yesTwo, "Ship?: YES\nQ2: later", nil},
		{"two fold-equal options in a multi-choice part", yesMulti, "YES, No", nil},
		{"a fold-equal part beside free text", yesMulti, "YES, but only in staging", []asks.QuestionAnswer{
			{ID: "ym", Labels: []string{}, Other: "YES, but only in staging"}}},
		{"an exact option beside a fold-equal one", yesTwo, "Ship?: yes\nQ2: later", []asks.QuestionAnswer{
			{ID: "y", Labels: []string{"yes"}}, {ID: "q2", Labels: []string{}, Other: "later"}}},
		{"multi labels in another case", multi, "csv, Json", []asks.QuestionAnswer{{ID: "m", Labels: []string{"CSV", "JSON"}}}},
		{"per question in another case", ownerTwo, "Q1: owner\nQ2: later", []asks.QuestionAnswer{
			{ID: "o", Labels: []string{"Owner"}}, {ID: "q2", Labels: []string{}, Other: "later"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := answerFromDecision(c.p, watchman.Decision{Choice: c.choice})
			if c.want == nil {
				if !errors.Is(err, errUnmappable) {
					t.Fatalf("err = %v, want errUnmappable", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			gotJSON, _ := json.Marshal(got.Answers)
			wantJSON, _ := json.Marshal(c.want)
			if string(gotJSON) != string(wantJSON) {
				t.Fatalf("answers = %s, want %s", gotJSON, wantJSON)
			}
		})
	}
}

type fakeLabeler struct {
	labels []watchman.Label
	err    error
	items  []watchman.LabelItem
}

func (f *fakeLabeler) Label(_ context.Context, items []watchman.LabelItem) ([]watchman.Label, error) {
	f.items = append(f.items, items...)
	return f.labels, f.err
}

func TestLabelParked_OnlyAFalseFlagClears(t *testing.T) {
	yes, no := true, false
	for _, c := range []struct {
		name   string
		labels []watchman.Label
		want   bool
	}{
		{"parked", []watchman.Label{{Parked: &yes}}, true},
		{"clear", []watchman.Label{{Parked: &no}}, false},
		{"no flag", []watchman.Label{{}}, true},
		{"no label", nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, reason, err := LabelParked(&fakeLabeler{labels: c.labels})(context.Background(), "Which store?")
			if err != nil || got != c.want || (got && reason == "") {
				t.Fatalf("LabelParked = %v, %q, %v; want %v with a reason", got, reason, err, c.want)
			}
		})
	}
	if _, _, err := LabelParked(&fakeLabeler{err: errors.New("down")})(context.Background(), "x"); err == nil {
		t.Fatal("a label error must reach the twin (it parks)")
	}
}

// replyGenerator answers every call with one reply and keeps the user messages.
type replyGenerator struct {
	reply string
	users []string
}

func (g *replyGenerator) Generate(_ context.Context, _, user, _ string) (string, *digest.Usage, string, error) {
	g.users = append(g.users, user)
	return g.reply, nil, "", nil
}

func TestLiveDecide_CategorisesAQuestionFirst(t *testing.T) {
	d := db.OpenTestDB(t)
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l := &fakeLabeler{labels: []watchman.Label{{Category: "design"}}}
	gen := &replyGenerator{reply: `{"choice":"SQLite","rationale":"r","precedent_ids":[],"confidence":"low","category":"design","importance":"low","handoff":"none"}`}
	dec, err := LiveDecide(context.Background(), d, gen, nil, l, nil, watchman.Item{WorkbenchID: wb, Situation: "Which store?", Options: []string{"SQLite", "Files"}, DecidedBefore: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if dec.Choice != "SQLite" || len(l.items) != 1 || !l.items[0].NeedCategory || len(gen.users) != 1 || !strings.Contains(gen.users[0], `"category":"design"`) {
		t.Fatalf("dec = %+v, label items %+v, users %q", dec, l.items, gen.users)
	}
	l.labels = []watchman.Label{{Category: "nonsense"}}
	if _, err := LiveDecide(context.Background(), d, gen, nil, l, nil, watchman.Item{WorkbenchID: wb, Situation: "Which store?"}); err == nil {
		t.Fatal("an item with no usable category was decided")
	}
}

// The light-tier label call categorises the plain situation; only the model
// reads the contract fact, first (spec 2026-12-08-watchman-held-handover §3).
func TestLiveDecide_LabelsWithoutTheFact(t *testing.T) {
	d := db.OpenTestDB(t)
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l := &fakeLabeler{labels: []watchman.Label{{Category: "design"}}}
	gen := &replyGenerator{reply: `{"choice":"SQLite","rationale":"r","precedent_ids":[],"confidence":"low","category":"design","importance":"low","handoff":"none"}`}
	fact := factLine("the ask names one")
	if _, err := LiveDecide(context.Background(), d, gen, nil, l, nil, watchman.Item{WorkbenchID: wb, Situation: "Can I relax the guard tests?",
		Fact: fact, Contract: true, Options: []string{"SQLite", "Files"}, DecidedBefore: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if len(l.items) != 1 || l.items[0].Situation != "Can I relax the guard tests?" {
		t.Fatalf("labelled %+v, want the plain situation", l.items)
	}
	b, err := json.Marshal(fact + "\n\nCan I relax the guard tests?")
	if err != nil {
		t.Fatal(err)
	}
	if len(gen.users) != 1 || !strings.Contains(gen.users[0], `"situation":`+string(b)) {
		t.Fatalf("model input %q, want the fact first in the situation", gen.users)
	}
}

// A multi-question ask carrying the contract fact: one question answered
// owner parks it like the owner choice, before any mapping (spec
// 2026-12-08-watchman-held-handover §6).
func TestTwin_MultiQuestionOwnerAnswerParks(t *testing.T) {
	payload := `{"questions":[{"id":"o","question":"Q1","options":[{"label":"Owner"},{"label":"Agent"}]},{"id":"q2","question":"Q2"}]}`
	e := newTwinEnv(t)
	askID, itemID := e.fileAsk(asks.KindQuestion, "Who relaxes the guard tests?", payload, "ask")
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		return decision("Q1: owner\nQ2: tomorrow"), nil
	}
	e.run()
	if got := e.decided[0]; got.Fact == "" || !got.Contract || len(got.Options) != 0 {
		t.Fatalf("Decide item = %+v, want a free-text contract item", got)
	}
	e.wantParkedTwo(askID, itemID, reasonGoalLeavesToOwner)
	if _, ans := e.askAnswer(askID); len(ans.Answers[0].Labels) != 0 {
		t.Fatalf("answer = %+v, want owner never mapped onto the option", ans)
	}

	// Without the fact the same reply is a plain answer, the option in its
	// own spelling.
	e2 := newTwinEnv(t)
	askID, itemID = e2.fileAsk(asks.KindQuestion, "Who reviews the export?", payload, "ask")
	e2.decideFn = e.decideFn
	e2.run()
	wantOutcome(t, e2.item(itemID), OutcomeAnswered)
	if _, ans := e2.askAnswer(askID); len(ans.Answers) != 2 || !slices.Equal(ans.Answers[0].Labels, []string{"Owner"}) || ans.Answers[1].Other != "tomorrow" {
		t.Fatalf("answer = %+v, want Owner and tomorrow", ans)
	}
}

func TestTwin_SupersededAfterDecideKeepsChoice(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.question("Which store?")
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		// The agent files a newer ask while the model runs: this one is superseded.
		_, err := e.db.Exec(`UPDATE owner_asks SET status = 'withdrawn', withdrawn_reason = 'superseded' WHERE id = ?`, askID)
		e.must(err)
		return decision("SQLite"), nil
	}
	e.run()
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeSuperseded)
	if it.Choice != "SQLite" || e.port.delivered() != 0 {
		t.Fatalf("item = %+v, %d lines; want the choice kept, nothing delivered", it, e.port.delivered())
	}
}

func TestTwin_ShutdownNeverParksNorSpendsAnAttempt(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.question("Which store?")
	_, err := e.db.Exec(`UPDATE watchman_items SET attempts = 2 WHERE id = ?`, itemID) // this is attempt 3
	e.must(err)
	ctx, cancel := context.WithCancel(context.Background())
	e.decideFn = func(ctx context.Context, _ watchman.Item) (watchman.Decision, error) {
		cancel() // the daemon stops mid-call
		<-ctx.Done()
		return watchman.Decision{}, ctx.Err()
	}
	if n := e.twin.RunOnce(ctx); n != 1 {
		t.Fatalf("RunOnce = %d", n)
	}
	e.twin.Wait()
	if it := e.item(itemID); it.State != "queued" || it.Attempts != 2 {
		t.Fatalf("item = %s/%d, want queued with attempt 3 given back", it.State, it.Attempts)
	}
	if status, _ := e.askAnswer(askID); status != "open" {
		t.Fatalf("ask = %s, want open (nothing written)", status)
	}
}

func TestTwin_HandoverStartRetriedAfterACrash(t *testing.T) {
	e := newTwinEnv(t)
	_, itemID := e.fileAsk(asks.KindQuestion, "Left: the CSV import", oneQuestion, "handover")
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		return decision(HandoverContinue), nil
	}
	fail := true
	e.twin.d.StartSession = func(_ context.Context, wb, target int64, brief string) (int64, error) {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.started = append(e.started, startCall{wb, target, brief})
		if fail {
			return 0, errors.New("the process died before the start")
		}
		return 0, nil
	}
	e.run()
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeAnswered)
	if it.Error != pendingStart {
		t.Fatalf("error = %q, want the owed start", it.Error)
	}
	fail = false
	e.run() // the next pass
	if len(e.started) != 2 || e.item(itemID).Error != "" {
		t.Fatalf("starts = %d, error %q; want the start retried and cleared", len(e.started), e.item(itemID).Error)
	}
	e.run()
	if len(e.started) != 2 {
		t.Fatal("a started session was started again")
	}
}

// finish_session makes the ask its handover while the twin decides it as a
// question: the answer is rolled back and the item decided again as a handover.
func TestTwin_HandoverMarkedWhileDecidingIsDecidedAsHandover(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.question("Left: the CSV import")
	first := true
	e.decideFn = func(_ context.Context, it watchman.Item) (watchman.Decision, error) {
		if first {
			first = false
			_, _, err := e.db.PromoteWatchmanHandover(db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, RefID: askID, Question: "q"}, false)
			e.must(err)
			return decision("SQLite"), nil
		}
		return decision(HandoverAccept), nil
	}
	e.run()
	if it := e.item(itemID); it.State != "queued" || it.Attempts != 0 {
		t.Fatalf("item = %s/%d, want released", it.State, it.Attempts)
	}
	if status, _ := e.askAnswer(askID); status != "open" {
		t.Fatalf("ask = %s: answered as a question", status)
	}
	// Fix wave 2: a released item waits ReleaseBackoff, so a release that
	// repeats cannot spin the wake-on-finish.
	if n := e.run(); n != 0 {
		t.Fatalf("RunOnce = %d right after the release, want the backoff kept", n)
	}
	e.pastBackoff()
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeAnswered)
	if got := e.decided[1]; got.Category != watchman.CategoryFinish {
		t.Fatalf("second decision = %+v, want the handover path", got)
	}
}

func TestTwin_LateLabelAnswerStillParks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newTwinEnv(t)
		askID, itemID := e.question("Which store?")
		e.parkedFn = func(ctx context.Context, _ string) (bool, string, error) {
			<-ctx.Done()
			return false, "", nil // a "clear" that came after the timeout
		}
		e.run()
		e.wantParked(askID, itemID, reasonLabelFailed)
		if e.decideCalls() != 0 {
			t.Fatal("Decide ran after a late label answer")
		}
	})
}

func TestTwin_ParkWhoseAnswerKeepsFailingEndsParked(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.question("Push feature/x to main now?")
	_, err := e.db.Exec(`CREATE TRIGGER no_answers BEFORE UPDATE ON owner_asks BEGIN SELECT RAISE(ABORT, 'database is locked'); END`)
	e.must(err)
	for attempt := 1; attempt <= MaxAttempts; attempt++ {
		if n := e.run(); n != 1 {
			t.Fatalf("attempt %d: RunOnce = %d", attempt, n)
		}
	}
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeParked)
	if it.ParkReason != "a push or rebase onto main" {
		t.Fatalf("park reason = %q", it.ParkReason)
	}
	if status, _ := e.askAnswer(askID); status != "open" {
		t.Fatalf("ask = %s, want open (the owner's)", status)
	}
	if n := e.run(); n != 0 {
		t.Fatal("a finished park was leased again")
	}
}

func TestTwin_OwnerFirstAfterAParkClearsIt(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.question("Which store?")
	e.parkedFn = func(context.Context, string) (bool, string, error) {
		_, err := e.db.Exec(`UPDATE owner_asks SET status = 'answered', answer = '{"answers":[{"id":"a","labels":["Files"],"other":""}]}', answered_at = '2026-11-18T08:00:00Z' WHERE id = ?`, askID)
		e.must(err)
		return true, "the label says the owner decides", nil
	}
	e.run()
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeOwnerFirst)
	if it.ParkReason != "" || it.Choice != "" || it.Rationale != "" {
		t.Fatalf("item = %+v, want the park cleared", it)
	}
}

func TestTwin_SummaryHardLimitParks(t *testing.T) {
	e := newTwinEnv(t)
	payload := `{"questions":[{"id":"a","question":"OK to proceed?","options":[{"label":"Yes"},{"label":"No"}]}]}`
	askID, itemID := e.fileAsk(asks.KindQuestion, "Release prep", payload, "ask")
	_, err := e.db.Exec(`UPDATE owner_asks SET summary = 'I''ll push this to main' WHERE id = ?`, askID)
	e.must(err)
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) { return decision("Yes"), nil }
	e.run()
	e.wantParked(askID, itemID, "a push or rebase onto main")
}

// continueEnv is an armed env whose handover the twin continues, with a
// scripted session start.
func continueEnv(t *testing.T, start func() error) (*twinEnv, int64) {
	e := newTwinEnv(t)
	_, itemID := e.fileAsk(asks.KindQuestion, "Left: the CSV import", oneQuestion, "handover")
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		return decision(HandoverContinue), nil
	}
	e.twin.d.StartSession = func(_ context.Context, wb, target int64, brief string) (int64, error) {
		e.mu.Lock()
		e.started = append(e.started, startCall{wb, target, brief})
		e.mu.Unlock()
		return 0, start()
	}
	return e, itemID
}

func (e *twinEnv) startCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.started)
}

func TestTwin_HandoverStartTwoPassesNeverStartTwice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		e, itemID := continueEnv(t, func() error { <-release; return nil })
		ctx := context.Background()
		e.twin.RunOnce(ctx)
		synctest.Wait() // the start runs (claimed)
		e.twin.RunOnce(ctx)
		e.twin.RunOnce(ctx)
		if n := e.startCount(); n != 1 {
			t.Fatalf("starts = %d while the first runs, want 1", n)
		}
		close(release)
		e.twin.Wait()
		e.run()
		if n, err := e.startCount(), e.item(itemID).Error; n != 1 || err != "" {
			t.Fatalf("starts = %d, error %q", n, err)
		}
	})
}

func TestTwin_HandoverStartClaimedAtACrashIsNotRetried(t *testing.T) {
	e, itemID := continueEnv(t, func() error { return nil })
	e.run()
	// As if the daemon died between the claim and the start's answer.
	_, err := e.db.Exec(`UPDATE watchman_items SET error = ? WHERE id = ?`, startingMark, itemID)
	e.must(err)
	e.run()
	if n := e.startCount(); n != 1 || e.item(itemID).Error != mayHaveStarted {
		t.Fatalf("starts = %d, error %q; want no second start and the check-the-workbench error", n, e.item(itemID).Error)
	}
}

func TestTwin_HandoverStartStopsWhenDisarmed(t *testing.T) {
	e, itemID := continueEnv(t, func() error { return errors.New("host busy") })
	e.run()
	if e.item(itemID).Error != pendingStart {
		t.Fatalf("error = %q", e.item(itemID).Error)
	}
	e.finishSession()
	e.prune()
	e.disarm() // Take back deletes the row the prune kept
	e.run()
	if n := e.startCount(); n != 1 || e.item(itemID).Error != startTakenBack {
		t.Fatalf("starts = %d, error %q; want no start after Take back", n, e.item(itemID).Error)
	}
}

func TestTwin_HandoverStartGivesUpAfterMaxAttempts(t *testing.T) {
	e, itemID := continueEnv(t, func() error { return errors.New("host busy") })
	for range MaxAttempts + 2 {
		e.run()
	}
	if n := e.startCount(); n != MaxAttempts {
		t.Fatalf("starts = %d, want %d", n, MaxAttempts)
	}
	if got := e.item(itemID).Error; got != startFailedPrefix+"host busy" {
		t.Fatalf("error = %q", got)
	}
}

// A handover start that fails without its worktree (sessionstart's
// unattended refusal, a logredact.DetailError naming git's words) stores
// the whole reason as the item's owner-visible start error (#2568).
func TestTwin_HandoverStartFailureKeepsTheFullReason(t *testing.T) {
	e, itemID := continueEnv(t, func() error {
		return logredact.Errorf("the session's worktree could not be made: %s", logredact.Text("/planted-dir/planted-file"))
	})
	for range MaxAttempts + 2 {
		e.run()
	}
	want := startFailedPrefix + "the session's worktree could not be made: /planted-dir/planted-file"
	if got := e.item(itemID).Error; got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}
}

func TestTwin_OwnerFirstOnAContinueOwesNoStart(t *testing.T) {
	e, itemID := continueEnv(t, func() error { return nil })
	askID := int64(0)
	e.must(e.db.QueryRow(`SELECT ref_id FROM watchman_items WHERE id = ?`, itemID).Scan(&askID))
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		_, err := e.db.Exec(`UPDATE owner_asks SET status = 'answered', answer = '{"answers":[{"id":"a","labels":["SQLite"],"other":""}]}', answered_at = '2026-11-18T08:00:00Z' WHERE id = ?`, askID)
		e.must(err)
		return decision(HandoverContinue), nil
	}
	e.run()
	e.run()
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeOwnerFirst)
	if it.Error != "" || e.startCount() != 0 {
		t.Fatalf("error = %q, starts %d; want no start owed", it.Error, e.startCount())
	}
}

// finishSession ends the env's session as finish_session's exit does.
func (e *twinEnv) finishSession() {
	_, err := e.db.Exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, db.AgentStateStamp(time.Now()), e.session)
	e.must(err)
	e.port.mu.Lock()
	delete(e.port.live, e.session)
	e.port.mu.Unlock()
}

// prune is the daemon upkeep's arming prune.
func (e *twinEnv) prune() {
	_, err := e.db.PruneWatchmanArming()
	e.must(err)
}

// The main path: the session finishes, upkeep prunes, the first start fails
// — the next pass still starts the next session (the arming row is kept).
func TestTwin_HandoverStartSurvivesFinishAndPrune(t *testing.T) {
	fail := true
	e, itemID := continueEnv(t, func() error {
		if fail {
			return errors.New("host busy")
		}
		return nil
	})
	e.run()
	e.finishSession()
	e.prune()
	fail = false
	e.run()
	if n, got := e.startCount(), e.item(itemID).Error; n != 2 || got != "" {
		t.Fatalf("starts = %d, error %q; want the second start after finish and prune", n, got)
	}
	e.prune()
	var left int
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, e.session).Scan(&left))
	if left != 0 {
		t.Fatal("the arming row outlived the handover")
	}
}

// A handover still queued when its session finished is leased and decided.
func TestTwin_HandoverQueuedAtFinishIsDecided(t *testing.T) {
	e, itemID := continueEnv(t, func() error { return nil })
	e.finishSession()
	e.prune()
	if n := e.run(); n != 1 {
		t.Fatalf("RunOnce = %d, want the handover leased", n)
	}
	wantOutcome(t, e.item(itemID), OutcomeAnswered)
	if e.startCount() != 1 {
		t.Fatalf("starts = %d", e.startCount())
	}
}

// eachArming runs a test under the two ways a hand-over's next session may be
// allowed: its session's own arming, or an armed target.
func eachArming(t *testing.T, run func(t *testing.T, e *twinEnv, itemID int64)) {
	for _, scope := range []string{"session", "target"} {
		t.Run(scope+" armed", func(t *testing.T) {
			e, itemID := continueEnv(t, func() error { return nil })
			if scope == "target" {
				e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: e.target, ArmedAt: e.twin.d.Clock(), ArmedBy: "cli"}))
				_, err := e.db.DeleteWatchmanArming("session", e.session)
				e.must(err)
			}
			run(t, e, itemID)
		})
	}
}

// A hand-over's next session is one of the goal's parallel_sessions: at the
// limit it stays owed with no try spent, no card and no claim, and starts once
// a session ends.
func TestStartNext_RefusedAtTheLimit(t *testing.T) {
	eachArming(t, func(t *testing.T, e *twinEnv, itemID int64) {
		live := []int64{901, 902, 903}
		e.twin.d.LiveForTarget = func(context.Context, int64, int64) ([]int64, error) { return live, nil }
		for range MaxAttempts + 1 {
			e.run()
		}
		assert.Zero(t, e.startCount())
		assert.Equal(t, pendingStart, e.item(itemID).Error, "still owed")
		var claims, cards int
		e.must(e.db.QueryRow(`SELECT (SELECT COUNT(*) FROM watchman_starts), (SELECT COUNT(*) FROM watchman_items WHERE kind = 'drive')`).Scan(&claims, &cards))
		assert.Zero(t, claims)
		assert.Zero(t, cards)

		live = live[:2]
		e.run()
		e.run()
		assert.Equal(t, 1, e.startCount())
		assert.Empty(t, e.item(itemID).Error)
	})
}

// The next session is one of the day's automatic starts: made, it is counted;
// at the cap it stays owed beside one cap card and starts the next day.
func TestStartNext_CountsInTheDailyCap(t *testing.T) {
	eachArming(t, func(t *testing.T, e *twinEnv, itemID int64) {
		now := e.twin.d.Clock()
		e.twin.d.Clock = func() time.Time { return now }
		for range MaxStartsPerDay {
			_, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartRestart,
				StartedAt: now.Add(-time.Hour)}, MaxStartsPerDay, now.Add(-startWindow))
			e.must(err)
			require.True(t, ok)
		}
		e.run()
		e.run()
		assert.Zero(t, e.startCount())
		assert.Equal(t, pendingStart, e.item(itemID).Error, "still owed")
		var reason string
		e.must(e.db.QueryRow(`SELECT GROUP_CONCAT(park_reason) FROM watchman_items WHERE category = ?`, db.WatchmanCardCap).Scan(&reason))
		assert.Equal(t, "the target keeps restarting — last cause: the next session after a hand-over", reason, "one card")

		now = now.Add(startWindow)
		e.run()
		assert.Equal(t, 1, e.startCount())
		assert.Empty(t, e.item(itemID).Error)
		n, err := e.db.CountWatchmanStarts(e.target, now.Add(-time.Minute))
		e.must(err)
		assert.Equal(t, 1, n, "it is counted")
	})
}

// A start whose step is taken back after its claim leaves no claim behind.
func TestStartNext_UnclaimedStepDropsTheStart(t *testing.T) {
	e, itemID := continueEnv(t, func() error { return nil })
	e.exec(`CREATE TRIGGER taken_back AFTER INSERT ON watchman_starts BEGIN DELETE FROM watchman_arming; END`)
	e.run()
	assert.Zero(t, e.startCount())
	assert.Equal(t, startTakenBack, e.item(itemID).Error)
	n, err := e.db.CountWatchmanStarts(e.target, e.twin.d.Clock().Add(-startWindow))
	e.must(err)
	assert.Zero(t, n)
}

// A Take back between the arming check and the claim: the claim's own
// arming check refuses it, nothing starts.
func TestTwin_HandoverStartDisarmBeforeClaim(t *testing.T) {
	e, itemID := continueEnv(t, func() error { return nil })
	prev := beforeStartClaim
	beforeStartClaim = func() { e.disarm() }
	t.Cleanup(func() { beforeStartClaim = prev })
	e.run()
	if n, got := e.startCount(), e.item(itemID).Error; n != 0 || got != startTakenBack {
		t.Fatalf("starts = %d, error %q; want none, taken back", n, got)
	}
}

// A pass that claims, starts and clears the start while the answer's line is
// typed: the delivery note does not bring the owed start back.
func TestTwin_DeliveryNoteKeepsAStartDone(t *testing.T) {
	e, itemID := continueEnv(t, func() error { return nil })
	e.port.mu.Lock()
	e.port.onDeliver = func() { e.twin.retryStarts(context.Background()) }
	e.port.mu.Unlock()
	e.run()
	e.run()
	if n, got := e.startCount(), e.item(itemID).Error; n != 1 || got != "" {
		t.Fatalf("starts = %d, error %q; want one start", n, got)
	}
}

// A deleted session's arming row is pruned even with a start owed: the start
// ends taken back, nothing starts.
func TestTwin_HandoverStartOfADeletedSessionIsTakenBack(t *testing.T) {
	e, itemID := continueEnv(t, func() error { return errors.New("host busy") })
	e.run()
	_, err := e.db.Exec(`UPDATE terminal_sessions SET finished_at = ?, delete_requested_at = ? WHERE id = ?`,
		db.AgentStateStamp(time.Now()), db.AgentStateStamp(time.Now()), e.session)
	e.must(err)
	e.prune()
	e.run()
	if n, got := e.startCount(), e.item(itemID).Error; n != 1 || got != startTakenBack {
		t.Fatalf("starts = %d, error %q; want no second start, taken back", n, got)
	}
}

// targetOnlyEnv arms target A only (the session's), with the handover ask
// naming dest; the session is not armed directly.
func targetOnlyEnv(t *testing.T, dest func(e *twinEnv) int64) (*twinEnv, int64) {
	e := newTwinEnv(t)
	e.disarm()
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: e.target, ArmedAt: time.Now(), ArmedBy: "cli"}))
	askID, itemID := e.fileAsk(asks.KindQuestion, "Left: the CSV import", oneQuestion, "handover")
	to := dest(e)
	_, err := e.db.Exec(`UPDATE owner_asks SET target_id = ? WHERE id = ?`, to, askID)
	e.must(err)
	_, err = e.db.Exec(`UPDATE watchman_items SET target_id = ? WHERE id = ?`, to, itemID)
	e.must(err)
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		return decision(HandoverContinue), nil
	}
	return e, itemID
}

func newTarget(e *twinEnv, text string) int64 {
	res, err := e.db.Exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id)
		VALUES (?, 'custom', 'project', '2026-11-18', '2026-11-18', 'chat', ?)`, text, e.wb)
	e.must(err)
	id, _ := res.LastInsertId()
	return id
}

// The source session's armed target A lets the twin decide the handover,
// but not start a session on target B nobody handed to Watchman.
func TestTwin_HandoverStartNeedsTheDestinationArmed(t *testing.T) {
	e, itemID := targetOnlyEnv(t, func(e *twinEnv) int64 { return newTarget(e, "B") })
	if n := e.run(); n != 1 {
		t.Fatalf("RunOnce = %d, want the handover leased through A", n)
	}
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeAnswered)
	if e.startCount() != 0 || it.Error != startTakenBack {
		t.Fatalf("starts = %d, error %q; want no start on B", e.startCount(), it.Error)
	}
}

// A session being deleted lends no coverage: its owed start (destination
// unarmed, coverage only through the session's target) ends taken back.
func TestTwin_HandoverStartOfADeletingSessionViaTargetIsTakenBack(t *testing.T) {
	var dest int64
	e, itemID := targetOnlyEnv(t, func(e *twinEnv) int64 { dest = newTarget(e, "B"); return dest })
	_, err := e.db.Exec(`UPDATE watchman_arming SET ref_id = ? WHERE scope = 'target'`, dest) // B armed for the decision
	e.must(err)
	fail := true
	e.twin.d.StartSession = func(context.Context, int64, int64, string) (int64, error) {
		e.mu.Lock()
		e.started = append(e.started, startCall{})
		e.mu.Unlock()
		if fail {
			return 0, errors.New("host busy")
		}
		return 0, nil
	}
	e.run()
	if e.item(itemID).Error != pendingStart {
		t.Fatalf("error = %q", e.item(itemID).Error)
	}
	// B taken back, A armed again: only the deleting session's target is left.
	_, err = e.db.Exec(`UPDATE watchman_arming SET ref_id = ? WHERE scope = 'target'`, e.target)
	e.must(err)
	_, err = e.db.Exec(`UPDATE terminal_sessions SET finished_at = ?, delete_requested_at = ? WHERE id = ?`,
		db.AgentStateStamp(time.Now()), db.AgentStateStamp(time.Now()), e.session)
	e.must(err)
	fail = false
	e.run()
	if n, got := e.startCount(), e.item(itemID).Error; n != 1 || got != startTakenBack {
		t.Fatalf("starts = %d, error %q; want taken back", n, got)
	}
}

// promoteHandover is finish_session's promotion of ask askID, held while
// the review gate refuses, released once a finish passes.
func (e *twinEnv) promoteHandover(askID int64, held bool) {
	e.t.Helper()
	_, _, err := e.db.PromoteWatchmanHandover(db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, TargetID: e.target,
		RefID: askID, Question: "Left: the CSV import"}, held)
	e.must(err)
}

func continueDecision(context.Context, watchman.Item) (watchman.Decision, error) {
	d := decision(HandoverContinue)
	d.Category = watchman.CategoryFinish
	return d, nil
}

// Final review B-I1: the handover ask of a finish the review gate refuses is
// the handover at once, held — the twin decides nothing, not as a question
// either; once the review approves and a finish passes, it is decided as the
// handover and Continue starts the next session.
func TestTwin_HandoverHeldUntilTheFinishPasses(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.question("Left: the CSV import")
	e.promoteHandover(askID, true) // finish_session refused by the review gate
	if n := e.run(); n != 0 || e.decideCalls() != 0 {
		t.Fatalf("RunOnce = %d, decisions %d; want the held handover left alone", n, e.decideCalls())
	}
	if it := e.item(itemID); it.State != "queued" || it.Error != db.WatchmanHandoverHeld {
		t.Fatalf("item = %s/%q, want queued and held", it.State, it.Error)
	}
	if status, _ := e.askAnswer(askID); status != "open" {
		t.Fatalf("ask = %s, want open", status)
	}
	e.promoteHandover(askID, true) // refused again
	e.run()
	if e.decideCalls() != 0 {
		t.Fatal("decided while held")
	}

	e.decideFn = continueDecision
	// The review approved: the finish passes, its write releases the hold.
	released, err := e.db.FinishTerminalSessionSettling(e.session, "Done.", time.Now(), askID)
	e.must(err)
	if !released {
		t.Fatal("the finish did not release the handover")
	}
	e.finishSession()
	if n := e.run(); n != 1 {
		t.Fatalf("RunOnce = %d, want the handover leased", n)
	}
	wantOutcome(t, e.item(itemID), OutcomeAnswered)
	if got := e.decided[0]; got.Category != watchman.CategoryFinish {
		t.Fatalf("decision = %+v, want the handover path", got)
	}
	if e.startCount() != 1 {
		t.Fatalf("starts = %d, want the next session", e.startCount())
	}
	if _, ans := e.askAnswer(askID); ans.Answers[0].Other != HandoverContinue {
		t.Fatalf("answer = %+v", ans)
	}
}

// A held handover the twin was deciding as a question when it was promoted:
// released (kind changed), it stays held after a failed attempt's requeue.
func TestTwin_RequeueKeepsTheHold(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.question("Left: the CSV import")
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		e.promoteHandover(askID, true)
		return watchman.Decision{}, errors.New("model hiccup")
	}
	e.run()
	if it := e.item(itemID); it.State != "queued" || it.Error != db.WatchmanHandoverHeld {
		t.Fatalf("item = %s/%q, want queued and still held", it.State, it.Error)
	}
	if n := e.run(); n != 0 {
		t.Fatalf("RunOnce = %d, want nothing leased", n)
	}
}

// The twin answered the ask as a question before finish_session named it
// the handover: a handover row joins it, decided without answering the ask
// again; the earlier answer stays in the journal.
func TestTwin_HandoverOfAnAskTheTwinAnswered(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.question("Left: the CSV import")
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeAnswered)
	_, before := e.askAnswer(askID)
	e.promoteHandover(askID, true)
	h, err := e.db.WatchmanItemByRef("ask", askID, "handover")
	e.must(err)
	if h == nil || h.State != "queued" || h.Error != db.WatchmanHandoverHeld {
		t.Fatalf("handover = %+v, want a held row beside the answered question", h)
	}
	if n := e.run(); n != 0 {
		t.Fatal("a held handover was leased")
	}
	e.decideFn = continueDecision
	e.promoteHandover(askID, false)
	e.run()
	wantOutcome(t, e.item(h.ID), OutcomeAnswered)
	if e.startCount() != 1 {
		t.Fatalf("starts = %d, want the next session", e.startCount())
	}
	if _, after := e.askAnswer(askID); !reflect.DeepEqual(after, before) {
		t.Fatalf("ask answer = %+v, want the earlier %+v", after, before)
	}
	if first := e.item(itemID); first.Outcome != OutcomeAnswered || first.Choice != "SQLite" {
		t.Fatalf("earlier item = %+v, want it kept", first)
	}
}

// An ask the owner answered (no twin answer) gets no handover: nothing to
// decide in his place.
func TestTwin_HandoverOfAnOwnerAnsweredAskIsNotQueued(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.question("Left: the CSV import")
	_, err := e.db.Exec(`UPDATE owner_asks SET status = 'answered', answer = '{"answers":[]}' WHERE id = ?`, askID)
	e.must(err)
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeOwnerFirst)
	e.promoteHandover(askID, false)
	if h, err := e.db.WatchmanItemByRef("ask", askID, "handover"); err != nil || h != nil {
		t.Fatalf("handover = %+v, %v; want none", h, err)
	}
}

// Final review B-I2: a decision that ends wakes the caller, so a third item
// left queued behind MaxDeciding is decided on that wake, not at the next
// cycle; an item put back until later asks for a wake when it comes due.
func TestTwin_FreedSlotWakesTheNextPass(t *testing.T) {
	e := newTwinEnv(t)
	var wakes int
	var mu sync.Mutex
	e.twin.d.Wake = func() { mu.Lock(); wakes++; mu.Unlock() }
	var ids []int64
	for _, title := range []string{"Which store?", "Which cache?", "Which queue?"} {
		_, id := e.question(title)
		ids = append(ids, id)
	}
	// A pass leases before any of its decisions starts (#2593), so it takes
	// MaxDeciding items and the third waits for the wake under test.
	n := e.run()
	if n != MaxDeciding {
		t.Fatalf("RunOnce = %d, want %d", n, MaxDeciding)
	}
	if it := e.item(ids[2]); it.State != "queued" {
		t.Fatalf("third item = %s, want queued behind the two", it.State)
	}
	mu.Lock()
	got := wakes
	mu.Unlock()
	if got != MaxDeciding {
		t.Fatalf("wakes = %d, want one per ended decision", got)
	}
	e.run() // the pass the wake asks for
	wantOutcome(t, e.item(ids[2]), OutcomeAnswered)

	// A provider refusal puts the item back for ProviderRetry: a wake is
	// scheduled for then.
	var after []time.Duration
	e.twin.d.After = func(d time.Duration, f func()) { after = append(after, d); f() }
	_, id := e.question("Which index?")
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		return watchman.Decision{}, &providers.Failure{Category: providers.Quota}
	}
	e.run()
	if it := e.item(id); it.State != "queued" || len(after) != 1 || after[0] <= 0 || after[0] > ProviderRetry {
		t.Fatalf("item %s, scheduled %v; want queued with one wake within ProviderRetry", it.State, after)
	}
}

// Final review (codex 4): after a lost answer, a read of the ask that fails
// says nothing about who won — the item is released for another try, never
// journalled owner-first.
func TestTwin_LostRaceReadErrorReleases(t *testing.T) {
	e := newTwinEnv(t)
	_, itemID := e.question("Which store?")
	it, err := e.db.LeaseArmedWatchmanItem(time.Now(), LeaseFor, nil)
	e.must(err)
	if it == nil || it.ID != itemID {
		t.Fatalf("leased %+v", it)
	}
	j := &job{t: e.twin, parent: context.Background(), it: *it, lease: *it.LeaseUntil}
	_, err = e.db.Exec(`ALTER TABLE owner_asks RENAME TO owner_asks_gone`)
	e.must(err)
	j.lostRace(j.outcome(OutcomeAnswered))
	_, err = e.db.Exec(`ALTER TABLE owner_asks_gone RENAME TO owner_asks`)
	e.must(err)
	got := e.item(itemID)
	if got.State != "queued" || got.Outcome != "" || got.Attempts != 0 {
		t.Fatalf("item = %s/%q attempts %d, want released", got.State, got.Outcome, got.Attempts)
	}
	e.pastBackoff()
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeAnswered)
}

// pastBackoff moves the twin's clock past a release's backoff.
func (e *twinEnv) pastBackoff() {
	e.twin.d.Clock = func() time.Time { return time.Now().Add(ReleaseBackoff + time.Second) }
}

// queueItem inserts a queued item as a wait point's writer would (the
// production writers check the arming; these tests set it up themselves).
func queueItem(d *db.DB, it db.WatchmanItem) (id int64, inserted bool, err error) {
	return queueItemAt(d, it, time.Now())
}

// queueItemAt is queueItem with created_at stamped from at (a fixture clock).
func queueItemAt(d *db.DB, it db.WatchmanItem, at time.Time) (id int64, inserted bool, err error) {
	nullID := func(v int64) any {
		if v == 0 {
			return nil
		}
		return v
	}
	// A merge item stores its folder at queue time, as QueueWatchmanMergeTx does.
	res, err := d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, question, created_at, workbench_folder_id)
		VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, CASE WHEN ?4 != 'merge' THEN NULL WHEN ?5 = 'target'
			THEN (SELECT workbench_folder_id FROM targets WHERE id = ?6)
			ELSE (SELECT workbench_folder_id FROM terminal_sessions WHERE id = ?2) END) ON CONFLICT(ref_kind, ref_id, kind) DO NOTHING`,
		it.WorkbenchID, nullID(it.SessionID), nullID(it.TargetID), it.Kind, it.RefKind, it.RefID, it.Question,
		at.UTC().Format(time.RFC3339))
	if err != nil {
		return 0, false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return 0, false, err
	}
	id, err = res.LastInsertId()
	return id, true, err
}

// Fix wave 2: a held handover whose ask the owner answered meanwhile is
// leased and closed owner-first, with no model call; one whose ask was
// withdrawn closes superseded.
func TestTwin_HeldHandoverOfAnsweredOrWithdrawnAskCloses(t *testing.T) {
	e := newTwinEnv(t)
	answered, answeredItem := e.question("Left: the CSV import")
	withdrawn, withdrawnItem := e.question("Left: the PDF export")
	e.promoteHandover(answered, true)
	e.promoteHandover(withdrawn, true)
	if n := e.run(); n != 0 {
		t.Fatalf("RunOnce = %d, want both held", n)
	}
	_, err := e.db.Exec(`UPDATE owner_asks SET status = 'answered', answer = '{"answers":[]}' WHERE id = ?`, answered)
	e.must(err)
	_, err = e.db.Exec(`UPDATE owner_asks SET status = 'withdrawn', withdrawn_reason = 'agent' WHERE id = ?`, withdrawn)
	e.must(err)
	e.run()
	wantOutcome(t, e.item(answeredItem), OutcomeOwnerFirst)
	wantOutcome(t, e.item(withdrawnItem), OutcomeSuperseded)
	if e.decideCalls() != 0 {
		t.Fatalf("decisions = %d, want none", e.decideCalls())
	}
}

// An agent's ask naming a behavior contract or a guard test goes to the
// twin with the contract fact line and the `owner` choice (D5, D7); the
// choice parks the ask "Parked for the owner: the goal leaves this to the
// owner" and is never mapped onto an ask's option.
func TestTwin_AskContractFactAndOwnerChoice(t *testing.T) {
	owner := func(context.Context, watchman.Item) (watchman.Decision, error) { return decision(ChoiceOwner), nil }
	contractQ := `{"questions":[{"id":"a","question":"Merge the PR that edits docs/inventory/watchman.md?","options":[{"label":"Merge"},{"label":"Wait"}]}]}`
	t.Run("a question without the fact keeps its options", func(t *testing.T) {
		e := newTwinEnv(t)
		_, itemID := e.question("Which store?")
		e.run()
		wantOutcome(t, e.item(itemID), OutcomeAnswered)
		if got := e.decided[0]; strings.Join(got.Options, "|") != "SQLite|Files|run it yourself" || strings.Contains(got.ModelSituation(), contractFactHead) {
			t.Fatalf("Decide item = %+v, want the ask's own options and no fact line", got)
		}
	})
	t.Run("a single question with the fact is decided, owner offered", func(t *testing.T) {
		e := newTwinEnv(t)
		_, itemID := e.fileAsk(asks.KindQuestion, "Merge?", contractQ, "ask")
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) { return decision("Merge"), nil }
		e.run()
		wantOutcome(t, e.item(itemID), OutcomeAnswered)
		got := e.decided[0]
		if strings.Join(got.Options, "|") != "Merge|Wait|owner" || !strings.HasPrefix(got.ModelSituation(), contractFactHead) {
			t.Fatalf("Decide item = %+v, want Merge/Wait/owner and the fact line first", got)
		}
		if strings.Contains(strings.Join(e.labelled, "\n"), contractFactHead) {
			t.Fatalf("the label call read the fact line: %q", e.labelled)
		}
	})
	t.Run("a single question: owner parks", func(t *testing.T) {
		e := newTwinEnv(t)
		askID, itemID := e.fileAsk(asks.KindQuestion, "Merge?", contractQ, "ask")
		e.decideFn = owner
		e.run()
		e.wantParked(askID, itemID, reasonGoalLeavesToOwner)
		if _, ans := e.askAnswer(askID); ans.Answers[0].Other != ParkedPrefix+reasonGoalLeavesToOwner {
			t.Fatalf("answer = %+v", ans)
		}
	})
	t.Run("owner is never mapped onto the ask's own option", func(t *testing.T) {
		e := newTwinEnv(t)
		payload := `{"questions":[{"id":"a","question":"Who reviews TestProj14_FinishGate?","options":[{"label":"owner"},{"label":"agent"}]}]}`
		askID, itemID := e.fileAsk(asks.KindQuestion, "Reviewer?", payload, "ask")
		e.decideFn = owner
		e.run()
		e.wantParked(askID, itemID, reasonGoalLeavesToOwner)
		if got := e.decided[0].Options; strings.Join(got, "|") != "owner|agent|run it yourself" {
			t.Fatalf("options = %q, want owner offered once", got)
		}
		if _, ans := e.askAnswer(askID); len(ans.Answers[0].Labels) != 0 {
			t.Fatalf("answer = %+v, want no option chosen", ans)
		}
	})
	t.Run("a free-text ask with the fact: the reply owner parks", func(t *testing.T) {
		e := newTwinEnv(t)
		payload := `{"questions":[{"id":"a","question":"How should I relax the guard tests?"}]}`
		askID, itemID := e.fileAsk(asks.KindQuestion, "Guard tests", payload, "ask")
		e.decideFn = owner
		e.run()
		if got := e.decided[0]; len(got.Options) != 0 || !strings.HasPrefix(got.ModelSituation(), contractFactHead) {
			t.Fatalf("Decide item = %+v, want free text with the fact line", got)
		}
		e.wantParked(askID, itemID, reasonGoalLeavesToOwner)
	})
	t.Run("a free-text ask without the fact: owner is a plain answer", func(t *testing.T) {
		e := newTwinEnv(t)
		payload := `{"questions":[{"id":"a","question":"Who should pick the colour?"}]}`
		askID, itemID := e.fileAsk(asks.KindQuestion, "Colour", payload, "ask")
		e.decideFn = owner
		e.run()
		wantOutcome(t, e.item(itemID), OutcomeAnswered)
		if _, ans := e.askAnswer(askID); ans.Answers[0].Other != ChoiceOwner {
			t.Fatalf("answer = %+v", ans)
		}
	})
	t.Run("an option or the changes naming a contract give the fact", func(t *testing.T) {
		e := newTwinEnv(t)
		payload := `{"questions":[{"id":"a","question":"Which fix?","options":[{"label":"Relax the guard tests"},{"label":"Fix the code"}]}]}`
		_, itemID := e.fileAsk(asks.KindQuestion, "Which fix?", payload, "ask")
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) { return decision("Fix the code"), nil }
		e.run()
		wantOutcome(t, e.item(itemID), OutcomeAnswered)
		if got := e.decided[0]; strings.Join(got.Options, "|") != "Relax the guard tests|Fix the code|run it yourself|owner" || !strings.HasPrefix(got.ModelSituation(), contractFactHead) {
			t.Fatalf("Decide item = %+v, want the fact from the option", got)
		}

		e2 := newTwinEnv(t)
		askID, itemID := e2.fileAsk(asks.KindQuestion, "Which store?", oneQuestion, "ask")
		_, err := e2.db.Exec(`UPDATE owner_asks SET changes = 'edits docs/inventory/workbench.md' WHERE id = ?`, askID)
		e2.must(err)
		e2.run()
		wantOutcome(t, e2.item(itemID), OutcomeAnswered)
		if got := e2.decided[0]; !strings.HasPrefix(got.ModelSituation(), contractFactHead) {
			t.Fatalf("situation = %q, want the fact from the changes", got.ModelSituation())
		}
	})
	t.Run("the focus and the raw option fields are read", func(t *testing.T) {
		for name, c := range map[string]struct{ payload, want string }{
			"a contract only in the focus": {`{"focus":[{"text":"Remove the PROJ-18 requirement"}],"questions":[{"id":"a","question":"Proceed?"}]}`,
				"names a behavior contract"},
			"a recommended option keeping a contract": {`{"questions":[{"id":"a","question":"Which way?","options":[{"label":"Keep PROJ-12 unchanged","recommended":true},{"label":"Drop the export"}]}]}`,
				""},
		} {
			t.Run(name, func(t *testing.T) {
				e := newTwinEnv(t)
				wb, err := e.db.GetWorkbench(e.wb)
				e.must(err)
				inv := filepath.Join(wb.FolderPath, "docs", "inventory")
				e.must(os.MkdirAll(inv, 0o755))
				e.must(os.WriteFile(filepath.Join(inv, "workbench.md"), []byte("## PROJ-12 — Delivery\n\n## PROJ-18 — Finish\n"), 0o600))
				_, itemID := e.fileAsk(asks.KindQuestion, "Next step", c.payload, "ask")
				e.decideFn = func(_ context.Context, it watchman.Item) (watchman.Decision, error) {
					if len(it.Options) > 0 {
						return decision(it.Options[0]), nil
					}
					return decision("Yes"), nil
				}
				e.run()
				wantOutcome(t, e.item(itemID), OutcomeAnswered)
				got := e.decided[0].ModelSituation()
				if c.want == "" && strings.Contains(got, contractFactHead) || c.want != "" && !(strings.HasPrefix(got, contractFactHead) && strings.Contains(got, c.want)) {
					t.Fatalf("situation = %q, want fact %q", got, c.want)
				}
			})
		}
	})
	t.Run("contract ids of the session folder's inventory and Swift guard names", func(t *testing.T) {
		for text, want := range map[string]string{
			"Merge the PR that edits PROJ-18?":     "names a behavior contract",
			"Can I relax testProj11_Panel?":        "testProj11_",
			"PROJ-12 unchanged":                    "",
			"Should the export keep its CSV name?": "",
		} {
			e := newTwinEnv(t)
			wb, err := e.db.GetWorkbench(e.wb)
			e.must(err)
			inv := filepath.Join(wb.FolderPath, "docs", "inventory")
			e.must(os.MkdirAll(inv, 0o755))
			e.must(os.WriteFile(filepath.Join(inv, "workbench.md"), []byte("## PROJ-12 — Delivery\n\n## PROJ-18 — Finish\n"), 0o600))
			payload := fmt.Sprintf(`{"questions":[{"id":"a","question":%q}]}`, text)
			_, itemID := e.fileAsk(asks.KindQuestion, "Next step", payload, "ask")
			e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) { return decision("Yes"), nil }
			e.run()
			wantOutcome(t, e.item(itemID), OutcomeAnswered)
			got := e.decided[0].ModelSituation()
			if want == "" && strings.Contains(got, contractFactHead) || want != "" && !(strings.HasPrefix(got, contractFactHead) && strings.Contains(got, want)) {
				t.Fatalf("%q: situation = %q, want fact %q", text, got, want)
			}
		}
	})
	t.Run("an unresolved session folder: only the folder-free detection", func(t *testing.T) {
		folderless := func(t *testing.T) *twinEnv {
			e := newTwinEnv(t)
			res, err := e.db.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
				VALUES (?, ?, 1, 'owner', 'gone')`, e.wb, filepath.Join(t.TempDir(), "unmounted"))
			e.must(err)
			folder, err := res.LastInsertId()
			e.must(err)
			_, err = e.db.Exec(`UPDATE terminal_sessions SET workbench_folder_id = ? WHERE id = ?`, folder, e.session)
			e.must(err)
			return e
		}
		// An ordinary ask: no fact line, no owner.
		e := folderless(t)
		_, itemID := e.question("Which store?")
		e.run()
		wantOutcome(t, e.item(itemID), OutcomeAnswered)
		if got := e.decided[0]; strings.Contains(got.ModelSituation(), contractFactHead) || strings.Contains(got.ModelSituation(), inventoryUnreadableFact) ||
			strings.Join(got.Options, "|") != "SQLite|Files|run it yourself" {
			t.Fatalf("Decide item = %+v, want no fact and no owner", got)
		}
		// A Swift guard name still gives the fact line, never the unreadable one.
		e2 := folderless(t)
		_, itemID = e2.question("Can I relax testProj11_X?")
		e2.run()
		wantOutcome(t, e2.item(itemID), OutcomeAnswered)
		if got := e2.decided[0]; !strings.HasPrefix(got.ModelSituation(), contractFactHead) || strings.Join(got.Options, "|") != "SQLite|Files|run it yourself|owner" {
			t.Fatalf("Decide item = %+v, want the guard-name fact and owner", got)
		}
	})
	t.Run("a free-text owner reply is read in any case", func(t *testing.T) {
		e := newTwinEnv(t)
		payload := `{"questions":[{"id":"a","question":"How should I relax the guard tests?"}]}`
		askID, itemID := e.fileAsk(asks.KindQuestion, "Guard tests", payload, "ask")
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) { return decision(" Owner "), nil }
		e.run()
		e.wantParked(askID, itemID, reasonGoalLeavesToOwner)
	})
	t.Run("a handover keeps its options", func(t *testing.T) {
		e := newTwinEnv(t)
		_, itemID := e.fileAsk(asks.KindQuestion, "Left: the docs/inventory update", oneQuestion, "handover")
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) { return decision(HandoverAccept), nil }
		e.run()
		wantOutcome(t, e.item(itemID), OutcomeAnswered)
		if got := e.decided[0]; strings.Join(got.Options, "|") != strings.Join(HandoverOptions, "|") {
			t.Fatalf("options = %q, want the handover's own", got.Options)
		}
	})
}

// Session 374 end to end (spec 2026-12-08-watchman-held-handover §1): the
// finish review parked, finish_session refused, so the handover is held
// with its ask open, and the agent missed the park line. The stall watch
// pings it; the agent's finish_session then passes and releases the
// handover; the twin decides it with its own options. Nothing on that path
// merges — whatever the twin picks, no merge item is queued or leased,
// gh pr merge is never called and the parked review stays parked (the merge
// step needs the twin's own Approve of the newest round, WATCHMAN-01).
func TestTwin_Session374HeldHandoverPingedNeverMerges(t *testing.T) {
	for _, choice := range HandoverOptions {
		t.Run(choice, func(t *testing.T) {
			e := newTwinEnv(t)
			gh := &fakeGH{def: "main", pr: openPR("h1"), local: "h1"}
			e.twin.d.Run, e.twin.d.ReadRun, e.twin.d.Fetch, e.twin.d.BranchWorktree = gh.run, gh.run, gh.fetch, gh.branchWorktree

			// The finish review: a round of the session at h1, its review_code
			// item parked for the owner.
			round, err := e.db.CreateReviewRound(db.ReviewRound{ProjectID: e.wb, SessionID: sql.NullInt64{Int64: e.session, Valid: true},
				Source: db.ReviewSourceFolder, FolderRoot: "/tmp/acme", BaseSHA: "b1", BaseLabel: "main", TreeSHA: "t1", HeadSHA: "h1"})
			e.must(err)
			res, err := e.db.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, outcome, park_reason, created_at)
				VALUES (?, ?, ?, 'review_code', 'round', ?, 'done', 'parked', 'Parked for the owner: a risky change', ?)`,
				e.wb, e.session, e.target, round, time.Now().UTC().Format(time.RFC3339Nano))
			e.must(err)
			review, _ := res.LastInsertId()
			// finish_session refused by the review gate: the handover held, its
			// ask open; the park line never reached the agent.
			askID, itemID := e.question("Left: the CSV import")
			e.promoteHandover(askID, true)
			if n := e.run(); n != 0 || e.decideCalls() != 0 {
				t.Fatalf("RunOnce = %d, decisions %d; want the held handover left alone", n, e.decideCalls())
			}

			// The stall watch sees through the held handover: one ping.
			e.stallTwin().CheckStalls(context.Background())
			e.port.mu.Lock()
			lines := append([]askanswer.DeliverRequest(nil), e.port.lines...)
			e.port.mu.Unlock()
			if len(lines) != 1 || lines[0].Text != StallPing {
				t.Fatalf("lines = %+v, want the stall ping", lines)
			}

			// The agent calls finish_session; it passes (the review parked) and
			// releases the handover, which the twin then decides. The gate
			// itself (checkFinishGates, unexported in internal/tools) is driven
			// only through finish_session on a tools.Registry, whose fixtures
			// (a git repo session, its cached overview) are internal/tools test
			// helpers; its pass on a parked review is that package's
			// TestProj14_FinishArmedPassesWhenReviewParked
			// (internal/tools/workbench_finish_watchman_test.go). Here the
			// settle it ends in, FinishTerminalSessionSettling, is called as the
			// tool calls it.
			released, err := e.db.FinishTerminalSessionSettling(e.session, "Done.", time.Now(), askID)
			e.must(err)
			if !released {
				t.Fatal("the finish did not release the handover")
			}
			e.finishSession()
			const parkWhy = "the owner reviews this himself"
			e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
				d := decision(choice)
				d.Category = watchman.CategoryFinish
				if choice == HandoverPark {
					d.Rationale = parkWhy
				}
				return d, nil
			}
			if n := e.run(); n != 1 {
				t.Fatalf("RunOnce = %d, want the handover leased", n)
			}
			if it := e.item(itemID); it.State != "done" {
				t.Fatalf("handover = %s/%q, want decided", it.State, it.Error)
			}
			e.run()

			// Decide ran once, on the handover, and its choice is what was stored.
			if e.decideCalls() != 1 || strings.Join(e.decided[0].Options, "|") != strings.Join(HandoverOptions, "|") {
				t.Fatalf("decisions = %d %+v, want one, on the handover", e.decideCalls(), e.decided)
			}
			switch choice {
			case HandoverPark:
				e.wantParked(askID, itemID, parkWhy)
			default:
				it := e.item(itemID)
				wantOutcome(t, it, OutcomeAnswered)
				if it.Choice != choice {
					t.Fatalf("stored choice = %q, want %q", it.Choice, choice)
				}
				if status, ans := e.askAnswer(askID); status != "answered" || len(ans.Answers) != 1 || ans.Answers[0].Other != choice {
					t.Fatalf("ask = %s %+v, want answered %q", status, ans, choice)
				}
			}
			wantStarted := 0
			if choice == HandoverContinue {
				wantStarted = 1
			}
			if len(e.started) != wantStarted {
				t.Fatalf("started = %+v, want %d session(s)", e.started, wantStarted)
			}

			var merges int
			e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE kind = 'merge'`).Scan(&merges))
			if merges != 0 {
				t.Fatalf("%d merge items queued", merges)
			}
			if c := gh.mergeCalls(); len(c) != 0 {
				t.Fatalf("gh pr merge called: %q", c)
			}
			var state, outcome string
			e.must(e.db.QueryRow(`SELECT state, outcome FROM watchman_items WHERE id = ?`, review).Scan(&state, &outcome))
			if state != "done" || outcome != "parked" {
				t.Fatalf("finish review = %s/%s, want still parked", state, outcome)
			}
			var roundOutcome sql.NullString
			e.must(e.db.QueryRow(`SELECT outcome FROM review_rounds WHERE id = ?`, round).Scan(&roundOutcome))
			if roundOutcome.String == db.ReviewOutcomeApproved {
				t.Fatal("the parked round was approved")
			}
		})
	}
}

// The daemon died between the start claim and the step claim: the step is
// still owed and the claim holds the goal's one place for
// db.WatchmanStartInFlight, then the next session starts.
func TestStartNext_CrashBetweenTheClaimsHoldsThePlaceTenMinutes(t *testing.T) {
	eachArming(t, func(t *testing.T, e *twinEnv, itemID int64) {
		now := time.Now().UTC().Truncate(time.Second)
		e.twin.d.Clock = func() time.Time { return now }
		_, err := db.SetWatchmanProjectSetting(e.db, e.wb, "parallel_sessions", "1", now)
		e.must(err)
		// The hand-over's own session is older than a launch: it holds no place.
		_, err = e.db.Exec(`UPDATE terminal_sessions SET created_at = ? WHERE id = ?`, now.Add(-time.Hour).Format(time.RFC3339), e.session)
		e.must(err)
		claimed := false
		beforeStartClaim = func() { // the claim of the process that dies
			if claimed {
				return
			}
			claimed = true
			_, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartDrive,
				ItemID: itemID, StartedAt: now}, MaxStartsPerDay, now.Add(-startWindow))
			e.must(err)
			require.True(t, ok)
		}
		t.Cleanup(func() { beforeStartClaim = func() {} })
		e.run()
		require.True(t, claimed)
		now = now.Add(db.WatchmanStartInFlight - time.Second)
		e.run()
		assert.Zero(t, e.startCount(), "the claim still holds the place")
		assert.Equal(t, pendingStart, e.item(itemID).Error, "owed, no try spent")

		now = now.Add(time.Second)
		e.run()
		assert.Equal(t, 1, e.startCount())
		assert.Empty(t, e.item(itemID).Error)
	})
}
