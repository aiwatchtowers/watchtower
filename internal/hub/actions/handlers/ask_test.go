package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/askanswer"
	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/wire"
)

// Go twins of AskAnswerHandlerTests: the phone's answer through Go's own
// reader, each outcome its echo, one store and one line per action, and the
// handler's own timeout.
// The line's own delivery and the held answers (the answer core) are
// tested where the code lives, in internal/askanswer.

const questions = `{"questions":[{"id":"a","question":"Flag?","options":[{"label":"Yes"},{"label":"No"}]}]}`

var yes = map[string]any{
	"verdict":   "",
	"answers":   []any{map[string]any{"id": "a", "labels": []string{"Yes"}, "other": ""}},
	"checklist": []any{},
	"comments":  []any{},
	"note":      "",
}

type seeded struct{ wb, session, ask int64 }

// seedAsk is a workbench with one session row and one open ask filed from it.
func (e *env) seedAsk(kind, payload string) seeded {
	e.t.Helper()
	wb := e.workbench()
	sid := e.session(wb)
	docPath := ""
	if kind == asks.KindReview {
		docPath = "docs/spec.md"
	}
	a := e.ask(db.OwnerAsk{
		WorkbenchID: wb, SessionID: sql.NullInt64{Int64: sid, Valid: true}, Kind: kind, Payload: payload, DocPath: docPath,
	})
	return seeded{wb, sid, a}
}

// hooksReport marks the session's hooks as reporting this run with state.
func (e *env) hooksReport(sid int64, agentState string) {
	e.exec(`UPDATE terminal_sessions SET agent_state = ?, agent_state_at = ? WHERE id = ?`,
		agentState, db.AgentStateStamp(time.Now()), sid)
}

func (e *env) answerAction(s seeded, answer any) actions.Request {
	return e.request("ask_answer", id(s.ask), map[string]any{"workbench_id": s.wb, "answer": answer})
}

func (e *env) stored(askID int64) (status, answer string) {
	e.t.Helper()
	if err := e.db.QueryRow(`SELECT status, answer FROM owner_asks WHERE id = ?`, askID).Scan(&status, &answer); err != nil {
		e.t.Fatal(err)
	}
	return status, answer
}

func wantDelivery(t *testing.T, got actions.Outcome, delivery string) {
	t.Helper()
	if got.Status != wire.StatusApplied || got.Delivery != delivery {
		t.Fatalf("outcome = %+v, want applied with delivery %q", got, delivery)
	}
}

func review(verdict string, comments ...any) map[string]any {
	if comments == nil {
		comments = []any{}
	}
	return map[string]any{"verdict": verdict, "answers": []any{}, "checklist": []any{}, "comments": comments, "note": ""}
}

// MARK: - Exactly once

func TestTheSameActionDeliveredTwiceStoresOnceAndTypesOneLine(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk(asks.KindQuestion, questions)
	e.port.start(s.session)
	e.hooksReport(s.session, "waiting")
	req := e.answerAction(s, yes)

	first := e.h.askAnswer(context.Background(), req)
	_, answeredFirst := e.stored(s.ask)
	second := e.h.askAnswer(context.Background(), req)

	wantDelivery(t, first, deliverySubmitted)
	wantDelivery(t, second, deliverySubmitted) // a re-run is applied again, with the delivery kept
	if _, again := e.stored(s.ask); again != answeredFirst {
		t.Fatalf("answer rewritten: %q → %q", answeredFirst, again)
	}
	if n := len(e.port.lines()); n != 1 {
		t.Fatalf("lines delivered = %d, want 1", n)
	}
}

// The answer is stored and typed, then its echo's save fails: the processor
// runs the (idempotent) kind again — applied with the kept delivery, no second
// line. (The relay-level halves of testTheSameRecordRelayedTwice… are the
// processor's exactly-once tests, Plan 1a Task 9.)
func TestARerunAfterAFailedEchoSaveIsAppliedWithTheKeptDelivery(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk(asks.KindQuestion, questions)
	e.port.start(s.session)
	e.port.result = DeliverResult{Outcome: DeliverTyped}
	req := e.answerAction(s, yes)

	wantDelivery(t, e.h.askAnswer(context.Background(), req), deliveryTyped)
	if st, _ := e.stored(s.ask); st != "answered" {
		t.Fatalf("status = %s, want answered before the echo", st)
	}
	wantDelivery(t, e.h.askAnswer(context.Background(), req), deliveryTyped)
	if n := len(e.port.lines()); n != 1 {
		t.Fatalf("lines delivered = %d, want 1", n)
	}
}

// A held Return is said beside the delivery, on a re-run too: the phone must
// not tell the owner to press it while a permission prompt may be up.
func TestAnAnswerWhoseReturnIsHeldSaysSo(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk(asks.KindQuestion, questions)
	e.port.start(s.session)
	e.port.result = DeliverResult{Outcome: DeliverTyped, ReturnHeld: true}
	req := e.answerAction(s, yes)
	for range 2 {
		out := e.h.askAnswer(context.Background(), req)
		wantDelivery(t, out, deliveryTyped)
		if out.Result["return_held"] != true {
			t.Fatalf("result = %v, want return_held", out.Result)
		}
	}
	if n := len(e.port.lines()); n != 1 {
		t.Fatalf("lines delivered = %d, want 1", n)
	}
}

// The same answer already stored with no delivery kept for this action (the
// hub stopped before keeping it): applied, the delivery left out, nothing
// written or typed again.
func TestARerunWithNoKeptDeliveryIsAppliedWithoutOne(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk(asks.KindQuestion, questions)
	e.port.start(s.session)
	a := asks.Answer{Answers: []asks.QuestionAnswer{{ID: "a", Labels: []string{"Yes"}}}}
	encoded, err := askanswer.EncodeAnswer(askanswer.NormalizeAnswer(a, asks.Payload{}))
	if err != nil {
		t.Fatal(err)
	}
	e.exec(`UPDATE owner_asks SET status = 'answered', answer = ?, answered_at = '2026-11-18T08:00:00Z' WHERE id = ?`, encoded, s.ask)

	got := e.h.askAnswer(context.Background(), e.answerAction(s, yes))

	wantDelivery(t, got, "")
	if n := len(e.port.lines()); n != 0 {
		t.Fatalf("lines delivered = %d, want none", n)
	}
}

// The answer is saved, then the kept delivery cannot be read: the re-run is
// applied without a delivery, never write_failed (the phone would read it as
// an answer not saved) (#2577).
func TestARerunWhoseKeptDeliveryIsUnreadableIsAppliedWithoutOne(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk(asks.KindQuestion, questions)
	e.port.start(s.session)
	e.port.result = DeliverResult{Outcome: DeliverTyped}
	req := e.answerAction(s, yes)
	wantDelivery(t, e.h.askAnswer(context.Background(), req), deliveryTyped)
	err := e.store.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`ALTER TABLE ask_answer_deliveries RENAME TO ask_answer_deliveries_gone`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	wantDelivery(t, e.h.askAnswer(context.Background(), req), "")
	if n := len(e.port.lines()); n != 1 {
		t.Fatalf("lines delivered = %d, want 1", n)
	}
}

// MARK: - Go's answer fixtures

type answerFixture struct {
	Kind      string          `json:"kind"`
	Payload   json.RawMessage `json:"payload"`
	Answer    json.RawMessage `json:"answer"`
	Canonical string          `json:"canonical"`
	Error     string          `json:"error"`
}

func loadFixture(t *testing.T, name string) answerFixture {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "asks", "testdata", "answers", name))
	if err != nil {
		t.Fatal(err)
	}
	var f answerFixture
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestGosValidAnswerFixturesAreStoredAsTheirCanonicalForm(t *testing.T) {
	e := newEnv(t)
	for _, name := range []string{"valid_question.json", "valid_review_changes.json"} {
		f := loadFixture(t, name)
		s := e.seedAsk(f.Kind, string(f.Payload))

		got := e.h.askAnswer(context.Background(), e.answerAction(s, f.Answer))

		wantDelivery(t, got, deliveryNoSession)
		if _, stored := e.stored(s.ask); stored != f.Canonical {
			t.Fatalf("%s: stored\n %s\nwant\n %s", name, stored, f.Canonical)
		}
	}
}

func TestGosInvalidAnswerFixtureIsInvalidAnswerWithGosMessage(t *testing.T) {
	e := newEnv(t)
	f := loadFixture(t, "invalid_review_no_verdict.json")
	s := e.seedAsk(f.Kind, string(f.Payload))

	got := e.h.askAnswer(context.Background(), e.answerAction(s, f.Answer))

	wantOutcome(t, got, wire.StatusFailed, reasonInvalidAnswer)
	if got.Message != f.Error {
		t.Fatalf("message = %q, want %q", got.Message, f.Error)
	}
	if st, _ := e.stored(s.ask); st != "open" {
		t.Fatalf("status = %s, want open", st)
	}
}

// MARK: - Deliveries

func TestAStoredAnswerEchoesItsDelivery(t *testing.T) {
	e := newEnv(t)
	// Running → submitted.
	running := e.seedAsk(asks.KindQuestion, questions)
	e.port.start(running.session)
	e.hooksReport(running.session, "waiting")
	wantDelivery(t, e.h.askAnswer(context.Background(), e.answerAction(running, yes)), deliverySubmitted)

	// At a permission prompt → held, nothing typed.
	waiting := e.seedAsk(asks.KindQuestion, questions)
	e.port.start(waiting.session)
	e.hooksReport(waiting.session, "approval")
	before := len(e.port.lines())
	wantDelivery(t, e.h.askAnswer(context.Background(), e.answerAction(waiting, yes)), deliveryHeld)
	if len(e.port.lines()) != before {
		t.Fatal("a held answer types nothing yet")
	}

	// No running session → no_session (the brief delivers it).
	idle := e.seedAsk(asks.KindQuestion, questions)
	wantDelivery(t, e.h.askAnswer(context.Background(), e.answerAction(idle, yes)), deliveryNoSession)
	if st, _ := e.stored(idle.ask); st != "answered" {
		t.Fatalf("status = %s, want answered", st)
	}
}

// An automation run's ask: its answer goes to the run, never to the brief —
// automation, kept for a re-run too; the executor is woken.
func TestAnAutomationAskEchoesAutomation(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk(asks.KindQuestion, questions)
	e.port.start(s.session)
	runID := e.automationRun(s.wb, "waiting")
	e.exec(`UPDATE automation_runs SET waiting_reason = 'ask' WHERE id = ?`, runID)
	askID := e.ask(db.OwnerAsk{WorkbenchID: s.wb, Kind: asks.KindQuestion, Payload: questions,
		AutomationRunID: sql.NullInt64{Int64: runID, Valid: true}})
	req := e.request("ask_answer", id(askID), map[string]any{"workbench_id": s.wb, "answer": yes})

	wantDelivery(t, e.h.askAnswer(context.Background(), req), deliveryAutomation)
	if st, _ := e.stored(askID); st != "answered" {
		t.Fatalf("status = %s", st)
	}
	wantDelivery(t, e.h.askAnswer(context.Background(), req), deliveryAutomation)
	if e.woken != 1 {
		t.Fatalf("woken = %d, want 1", e.woken)
	}
	if n := len(e.port.lines()); n != 0 {
		t.Fatalf("lines = %d, want none", n)
	}
}

// Every host outcome maps to its echo (testEveryOutcomeMapsToItsEcho).
func TestEveryOutcomeMapsToItsEcho(t *testing.T) {
	for host, want := range map[string]string{
		DeliverSubmitted: deliverySubmitted, DeliverTyped: deliveryTyped,
		DeliverHeld: deliveryHeld, DeliverNoSession: deliveryNoSession,
	} {
		e := newEnv(t)
		s := e.seedAsk(asks.KindQuestion, questions)
		e.port.start(s.session)
		e.port.result = DeliverResult{Outcome: host, Reason: "prompt_has_text"}
		wantDelivery(t, e.h.askAnswer(context.Background(), e.answerAction(s, yes)), want)
	}
}

func TestNoPasteModeIsCopiedOnADesktopHost(t *testing.T) {
	e := newEnv(t)
	e.desktop = true
	s := e.seedAsk(asks.KindQuestion, questions)
	e.port.start(s.session)
	e.port.result = DeliverResult{Outcome: DeliverNoPasteMode}

	wantDelivery(t, e.h.askAnswer(context.Background(), e.answerAction(s, yes)), deliveryCopied)
	if len(e.clip) != 1 || e.clip[0] != asks.DeliveryLine(s.ask, asks.KindQuestion, asks.Answer{}) {
		t.Fatalf("clipboard = %q", e.clip)
	}
}

func TestNoPasteModeIsCannotTypeOnACLIOnlyMac(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk(asks.KindQuestion, questions)
	e.port.start(s.session)
	e.port.result = DeliverResult{Outcome: DeliverNoPasteMode}

	req := e.answerAction(s, yes)

	got := e.h.askAnswer(context.Background(), req)

	wantOutcome(t, got, wire.StatusFailed, reasonCannotType)
	if got.Message != "Your answer was saved. This session can't take typed text right now" {
		t.Fatalf("message = %q", got.Message)
	}
	if len(e.clip) != 0 {
		t.Fatal("the clipboard is never used without a Desktop heartbeat")
	}
	if st, _ := e.stored(s.ask); st != "answered" {
		t.Fatal("the answer itself is stored")
	}
	// A re-run of the action says the same, never applied.
	wantOutcome(t, e.h.askAnswer(context.Background(), req), wire.StatusFailed, reasonCannotType)
}

// The guarded UPDATE … WHERE status='open' commits before Deliver is called;
// zero rows → ask_not_open and nothing delivered.
func TestAskAnswerIsStoredBeforeAnythingIsDelivered(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk(asks.KindQuestion, questions)
	e.port.start(s.session)
	var statusAtDeliver string
	e.port.onDeliver = func(DeliverRequest) {
		statusAtDeliver = e.scalar(`SELECT status FROM owner_asks WHERE id = ?`, s.ask)
	}
	wantDelivery(t, e.h.askAnswer(context.Background(), e.answerAction(s, yes)), deliverySubmitted)
	if statusAtDeliver != "answered" {
		t.Fatalf("status at Deliver = %q, want answered", statusAtDeliver)
	}

	// Open, but hidden in the spec review's author loop: the guarded write
	// changes nothing.
	hidden := e.seedAsk(asks.KindQuestion, questions)
	e.port.start(hidden.session)
	e.exec(`INSERT INTO spec_reviews (ask_id, status, queued_at, loop) VALUES (?, 'running', '2026-10-25T10:00:00Z', 'author')`, hidden.ask)
	before := len(e.port.lines())
	got := e.h.askAnswer(context.Background(), e.answerAction(hidden, yes))
	wantOutcome(t, got, wire.StatusFailed, reasonAskNotOpen)
	wantMessage(t, got, askNotOpenMessage)
	if len(e.port.lines()) != before {
		t.Fatal("nothing is delivered for an answer not stored")
	}
}

// MARK: - Not open

// The agent superseded the ask while the owner drafted on the phone.
func TestASupersededAskIsNotOpen(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk(asks.KindQuestion, questions)
	e.port.start(s.session)
	e.ask(db.OwnerAsk{WorkbenchID: s.wb, SessionID: sql.NullInt64{Int64: s.session, Valid: true}, Kind: asks.KindQuestion,
		Payload: questions, PreviousAskID: sql.NullInt64{Int64: s.ask, Valid: true}})

	got := e.h.askAnswer(context.Background(), e.answerAction(s, yes))

	wantOutcome(t, got, wire.StatusFailed, reasonAskNotOpen)
	wantMessage(t, got, askNotOpenMessage)
	if _, a := e.stored(s.ask); a != "" {
		t.Fatalf("answer = %q", a)
	}
	if len(e.port.lines()) != 0 {
		t.Fatal("nothing typed")
	}
}

func TestAnAskAnsweredOnTheMacIsNotOpen(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk(asks.KindQuestion, questions)
	e.port.start(s.session)
	mac := `{"answers":[{"id":"a","labels":["No"],"other":""}],"checklist":[],"comments":[],"note":"","verdict":""}`
	e.exec(`UPDATE owner_asks SET status = 'answered', answer = ? WHERE id = ?`, mac, s.ask)

	got := e.h.askAnswer(context.Background(), e.answerAction(s, yes))

	wantOutcome(t, got, wire.StatusFailed, reasonAskNotOpen)
	wantMessage(t, got, askNotOpenMessage)
	if _, a := e.stored(s.ask); a != mac {
		t.Fatal("the Mac's answer stays")
	}
	if len(e.port.lines()) != 0 {
		t.Fatal("nothing typed")
	}
}

// MARK: - Invalid

func TestAnUnknownLabelIsInvalidAnswer(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk(asks.KindQuestion, questions)
	e.port.start(s.session)
	maybe := map[string]any{"answers": []any{map[string]any{"id": "a", "labels": []string{"Maybe"}}}}

	got := e.h.askAnswer(context.Background(), e.answerAction(s, maybe))

	wantOutcome(t, got, wire.StatusFailed, reasonInvalidAnswer)
	if got.Message != `answers[0].labels: question "a" has no option "Maybe"` {
		t.Fatalf("message = %q", got.Message)
	}
	if st, _ := e.stored(s.ask); st != "open" || len(e.port.lines()) != 0 {
		t.Fatal("nothing written or typed")
	}
}

func TestAReviewWithoutAVerdictIsInvalidAnswer(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk(asks.KindReview, "{}")

	got := e.h.askAnswer(context.Background(), e.answerAction(s, review("")))

	wantOutcome(t, got, wire.StatusFailed, reasonInvalidAnswer)
	if got.Message != "verdict: required for a review" {
		t.Fatalf("message = %q", got.Message)
	}
	if st, _ := e.stored(s.ask); st != "open" {
		t.Fatal("still open")
	}
}

// seedReview is an open review ask over questions with the stored doc_type.
func (e *env) seedReview(docType string) seeded {
	e.t.Helper()
	s := e.seedAsk(asks.KindReview, questions)
	e.exec(`UPDATE owner_asks SET doc_type = ? WHERE id = ?`, docType, s.ask)
	return s
}

// A spec review with a question still needs its verdict from the phone.
func TestAVerdictlessAnswerToASpecReviewIsInvalidAnswer(t *testing.T) {
	e := newEnv(t)
	s := e.seedReview("spec")
	e.port.start(s.session)

	got := e.h.askAnswer(context.Background(), e.answerAction(s, yes))

	wantOutcome(t, got, wire.StatusFailed, reasonInvalidAnswer)
	if got.Message != "verdict: required for a review" {
		t.Fatalf("message = %q", got.Message)
	}
	if st, _ := e.stored(s.ask); st != "open" {
		t.Fatal("still open")
	}
}

// A review with questions and doc_type other is answered by its questions:
// the phone's answer with no verdict is stored as it is.
func TestAVerdictlessPhoneAnswerToAVerdictOptionalReviewIsStored(t *testing.T) {
	e := newEnv(t)
	s := e.seedReview("other")
	e.port.start(s.session)

	got := e.h.askAnswer(context.Background(), e.answerAction(s, yes))

	if got.Status != wire.StatusApplied {
		t.Fatalf("outcome = %+v, want applied", got)
	}
	st, a := e.stored(s.ask)
	if st == "open" {
		t.Fatal("the answer is stored")
	}
	if !strings.Contains(a, `"verdict":""`) {
		t.Fatalf("stored answer = %s, want no verdict", a)
	}
}

func TestAVerdictlessPhoneAnswerAfterTheMacsIsNotOpen(t *testing.T) {
	e := newEnv(t)
	s := e.seedReview("other")
	e.port.start(s.session)
	mac := `{"answers":[{"id":"a","labels":["No"],"other":""}],"checklist":[],"comments":[],"note":"","verdict":""}`
	e.exec(`UPDATE owner_asks SET status = 'answered', answer = ? WHERE id = ?`, mac, s.ask)

	got := e.h.askAnswer(context.Background(), e.answerAction(s, yes))

	wantOutcome(t, got, wire.StatusFailed, reasonAskNotOpen)
	wantMessage(t, got, askNotOpenMessage)
	if _, a := e.stored(s.ask); a != mac {
		t.Fatal("the Mac's answer stays")
	}
	if len(e.port.lines()) != 0 {
		t.Fatal("nothing typed")
	}
}

// A folder suggestion is listed on the phone but answered on the Mac only: a
// bare note would close it with nothing put on the bench, quieted or declined.
func TestAFolderAskIsAnsweredOnTheMac(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk(db.AskKindFolder, `{"path":"/code/app"}`)
	e.port.start(s.session)

	got := e.h.askAnswer(context.Background(), e.answerAction(s, map[string]any{"note": "yes"}))

	wantOutcome(t, got, wire.StatusFailed, reasonInvalidAnswer)
	if got.Message != "Answer this one on the Mac." {
		t.Fatalf("message = %q", got.Message)
	}
	if st, _ := e.stored(s.ask); st != "open" || len(e.port.lines()) != 0 {
		t.Fatal("nothing written or typed")
	}
}

// F5: the phone's answer to a review ask carries the spec review's comment
// marks, read from the database at answer time.
func TestAReviewAnswerFromThePhoneCarriesTheSpecReviewMarks(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk(asks.KindReview, "{}")
	e.exec(`UPDATE owner_asks SET doc_snapshot = ? WHERE id = ?`, "# Spec\nThe plan text\n", s.ask)
	e.exec(`INSERT INTO spec_reviews (ask_id, status, queued_at) VALUES (?, 'running', '2026-10-25T10:00:00Z')`, s.ask)
	e.exec(`INSERT INTO spec_review_marks (ask_id, item_key, state, body, about, updated_at)
		VALUES (?, 'ag:1', 'comment', 'say when', 'Mute lasts a day', '2026-10-25T10:00:00Z')`, s.ask)

	got := e.h.askAnswer(context.Background(), e.answerAction(s, review("changes")))

	st, raw := e.stored(s.ask)
	if st == "open" {
		t.Fatalf("not stored: %+v", got)
	}
	a, err := asks.ParseAnswer([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Comments) != 1 || a.Comments[0].Body != "From the previous run: Mute lasts a day — say when" {
		t.Fatalf("comments = %+v", a.Comments)
	}
	if a.Comments[0].Heading != "Spec" || a.Comments[0].Quote != "The plan text" {
		t.Fatalf("anchor = %+v", a.Comments[0])
	}
}

func TestAWhitespaceOnlyCommentIsInvalidAnswer(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk(asks.KindReview, "{}")
	blank := map[string]any{"quote": "migrate every row", "prefix": "Step 2: ", "suffix": ".", "heading": "Rollout", "body": "  \n\t "}

	got := e.h.askAnswer(context.Background(), e.answerAction(s, review("changes", blank)))

	wantOutcome(t, got, wire.StatusFailed, reasonInvalidAnswer)
	if got.Message != "comments[0].body: required" {
		t.Fatalf("message = %q", got.Message)
	}
	if st, _ := e.stored(s.ask); st != "open" {
		t.Fatal("still open")
	}
}

// A finished author loop whose ledger cannot be read is an error, never sent
// as plain review comments.
func TestAnUnreadableLoopLedgerIsWriteFailed(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk(asks.KindReview, "{}")
	e.exec(`INSERT INTO spec_reviews (ask_id, status, queued_at, loop, ledger) VALUES (?, 'done', '2026-10-25T10:00:00Z', 'owner', '{not json')`, s.ask)
	e.exec(`INSERT INTO spec_review_marks (ask_id, item_key, state, body, about, updated_at)
		VALUES (?, 'ag:1', 'comment', 'say when', 'Mute lasts a day', '2026-10-25T10:00:00Z')`, s.ask)

	got := e.h.askAnswer(context.Background(), e.answerAction(s, review("changes")))

	wantOutcome(t, got, wire.StatusFailed, reasonWriteFailed)
	if st, _ := e.stored(s.ask); st != "open" {
		t.Fatal("nothing stored")
	}
}

func TestAnUnreadableAnswerIsInvalidAnswer(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk(asks.KindReview, "{}")

	got := e.h.askAnswer(context.Background(), e.answerAction(s, review("maybe")))

	wantOutcome(t, got, wire.StatusFailed, reasonInvalidAnswer)
	if st, _ := e.stored(s.ask); st != "open" {
		t.Fatal("still open")
	}
}

// MARK: - Scope and params

func TestAnAskOfAnotherWorkbenchIsNotFound(t *testing.T) {
	e := newEnv(t)
	mine := e.seedAsk(asks.KindQuestion, questions)
	other := e.seedAsk(asks.KindQuestion, questions)
	e.port.start(other.session)

	crossed := e.h.askAnswer(context.Background(), e.answerAction(seeded{wb: mine.wb, ask: other.ask}, yes))
	missing := e.h.askAnswer(context.Background(), e.answerAction(seeded{wb: other.wb, ask: other.ask + 1000}, yes))

	wantOutcome(t, crossed, wire.StatusFailed, reasonNotFound)
	wantOutcome(t, missing, wire.StatusFailed, reasonNotFound)
	if st, _ := e.stored(other.ask); st != "open" || len(e.port.lines()) != 0 {
		t.Fatal("nothing written or typed")
	}
}

func TestMissingParamsAreInvalidParams(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk(asks.KindQuestion, questions)
	for _, req := range []actions.Request{
		e.request("ask_answer", id(s.ask), map[string]any{"answer": yes}),
		e.request("ask_answer", id(s.ask), map[string]any{"workbench_id": s.wb}),
		e.request("ask_answer", nil, map[string]any{"workbench_id": s.wb, "answer": yes}),
	} {
		wantOutcome(t, e.h.askAnswer(context.Background(), req), wire.StatusFailed, reasonInvalidParams)
	}
	if st, _ := e.stored(s.ask); st != "open" {
		t.Fatal("still open")
	}
}

func TestAFailedWriteIsWriteFailed(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk(asks.KindQuestion, questions)
	e.port.start(s.session)
	e.exec(`CREATE TRIGGER fail_ask_answer BEFORE UPDATE ON owner_asks BEGIN SELECT RAISE(ABORT, 'disk full'); END`)

	got := e.h.askAnswer(context.Background(), e.answerAction(s, yes))

	wantOutcome(t, got, wire.StatusFailed, reasonWriteFailed)
	// A sentence, never the database error's text (#2577).
	if got.Message == "" || strings.Contains(got.Message, "disk full") {
		t.Fatalf("message = %q", got.Message)
	}
	if len(e.port.lines()) != 0 {
		t.Fatal("nothing typed")
	}
}

// MARK: - Timeout

func TestAHungAnswerIsCutByTheHandlersTimeout(t *testing.T) {
	// The handler's 50 ms deadline runs out on a synctest bubble's clock.
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		e.h.d.Timeout = 50 * time.Millisecond
		s := e.seedAsk(asks.KindQuestion, questions)
		e.port.start(s.session)
		release := make(chan struct{})
		entered := make(chan struct{})
		e.port.onDeliver = func(DeliverRequest) {
			close(entered)
			<-release
		}

		got := e.h.askAnswer(context.Background(), e.answerAction(s, yes))

		if got.Status != wire.StatusFailed || got.Reason != reasonOutcomeUnknown || got.Message != askTimeoutMessage {
			t.Fatalf("outcome = %+v", got)
		}
		select {
		case <-entered:
		default:
			t.Fatal("the answer was not running when the timeout fired")
		}
		close(release)
	})
}

func TestAnAnswerFasterThanTheTimeoutIsItsOwnOutcome(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk(asks.KindQuestion, questions)
	e.port.start(s.session)
	e.port.result = DeliverResult{Outcome: DeliverTyped}

	wantDelivery(t, e.h.askAnswer(context.Background(), e.answerAction(s, yes)), deliveryTyped)
}
