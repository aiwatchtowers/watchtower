package askanswer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"testing"

	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/sessionhost"
)

// seedAskIn files one more open question from session sid of workbench wb.
func (e *env) seedAskIn(s seeded) seeded {
	e.t.Helper()
	var askID int64
	err := e.db.WithTx(func(tx *sql.Tx) error {
		var err error
		askID, _, err = e.db.InsertOwnerAsk(tx, db.OwnerAsk{
			WorkbenchID: s.wb, SessionID: sql.NullInt64{Int64: s.session, Valid: true}, Kind: asks.KindQuestion,
			Title: "Flag " + strconv.FormatInt(s.ask, 10) + "?", Payload: questions,
		})
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return seeded{s.wb, s.session, askID}
}

// heldThenReady answers s while the host holds the line, then lets the next
// try through (submitted).
func (e *env) heldThenReady(a *Answerer, s seeded) {
	e.t.Helper()
	e.port.start(s.session)
	e.hooksReport(s.session, "waiting")
	e.port.mu.Lock()
	e.port.result = DeliverResult{Outcome: DeliverHeld, Reason: sessionhost.HeldNativeBusy}
	e.port.mu.Unlock()
	wantDelivery(e.t, e.answer(a, s), DeliveryHeld)
	e.port.mu.Lock()
	e.port.result = DeliverResult{Outcome: DeliverSubmitted}
	e.port.mu.Unlock()
}

func (e *env) lineUnknown(ask int64) string {
	return e.scalar(`SELECT line_unknown FROM owner_asks WHERE id = ?`, ask)
}

type doneLog struct {
	mu   sync.Mutex
	done []HeldDone
}

func (d *doneLog) add(h HeldDone) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.done = append(d.done, h)
}

func (d *doneLog) all() []HeldDone {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]HeldDone(nil), d.done...)
}

// P17: an answer's line asks for the agent's own channel.
func TestAnswerLineAllowsNative(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk()
	e.port.start(s.session)
	e.hooksReport(s.session, "waiting")
	wantDelivery(t, e.answer(e.a, s), DeliverySubmitted)
	if lines := e.port.lines(); len(lines) != 1 || !lines[0].AllowNative {
		t.Fatalf("lines = %+v, want one native-eligible line", lines)
	}
}

// P25: unknown is its own delivery: not no_session, not held, sent once.
func TestAnswerUnknownIsItsOwnDelivery(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk()
	e.port.start(s.session)
	e.hooksReport(s.session, "waiting")
	e.port.result = DeliverResult{Outcome: DeliverUnknown}
	wantDelivery(t, e.answer(e.a, s), DeliveryUnknown)
	if heldCount(e.a) != 0 {
		t.Fatal("an unknown line is not held")
	}
	e.port.result = DeliverResult{Outcome: DeliverSubmitted}
	e.a.DeliverHeld(context.Background())
	if n := len(e.port.lines()); n != 1 {
		t.Fatalf("lines = %d, want the line sent once", n)
	}
}

// P17: only an answer's line and a round's line set AllowNative; every other
// line of the Answerer pastes.
func TestOnlyAnswerAndRoundLinesGoNative(t *testing.T) {
	cases := []struct {
		name   string
		native bool
		send   func(e *env, s seeded)
	}{
		{"answer", true, func(e *env, s seeded) { e.answer(e.a, s) }},
		{"round line", true, func(e *env, s seeded) { e.a.DeliverRoundLine(context.Background(), s.session, 7, "Round 7") }},
		{"DeliverLine", false, func(e *env, s seeded) { e.a.DeliverLine(context.Background(), s.session, "relevance") }},
		{"DeliverLineUnsure", false, func(e *env, s seeded) {
			e.a.DeliverLineUnsure(context.Background(), s.session, "merge", nil)
		}},
		{"DeliverLineOnce", false, func(e *env, s seeded) { e.a.DeliverLineOnce(context.Background(), s.session, "park") }},
		{"SubmitLineNow", false, func(e *env, s seeded) {
			// The stall ping goes only with no open ask.
			e.exec(`UPDATE owner_asks SET status = 'answered', answer = '{}' WHERE id = ?`, s.ask)
			e.a.SubmitLineNow(context.Background(), s.session, e.stopOf(s.session), "ping", nil)
		}},
	}
	for _, c := range cases {
		e := newEnv(t)
		s := e.seedAsk()
		e.port.start(s.session)
		e.hooksReport(s.session, "waiting")
		c.send(e, s)
		lines := e.port.lines()
		if len(lines) != 1 || lines[0].AllowNative != c.native {
			t.Fatalf("%s: lines = %+v, want one with AllowNative %v", c.name, lines, c.native)
		}
	}
}

// Every hold under AllowNative (native_busy, native_slow, and a moved
// conversation or a dialog: check_failed, cannot_submit) wrote nothing: the
// line is retried, native again.
func TestHeldNativeReasonIsRetried(t *testing.T) {
	for _, reason := range []string{sessionhost.HeldNativeBusy, sessionhost.HeldNativeSlow,
		sessionhost.TypedCheckFailed, sessionhost.TypedCannotSubmit} {
		e := newEnv(t)
		s := e.seedAsk()
		e.port.start(s.session)
		e.hooksReport(s.session, "waiting")
		e.port.result = DeliverResult{Outcome: DeliverHeld, Reason: reason}
		wantDelivery(t, e.answer(e.a, s), DeliveryHeld)
		if got := e.a.DeliverRoundLine(context.Background(), s.session, 3, "Round 3"); got != DeliveryHeld {
			t.Fatalf("%s: round line %q", reason, got)
		}
		e.port.result = DeliverResult{Outcome: DeliverSubmitted}
		e.a.DeliverHeld(context.Background())
		lines := e.port.lines()
		if len(lines) != 4 || !lines[2].AllowNative || !lines[3].AllowNative || heldCount(e.a) != 0 {
			t.Fatalf("%s: lines = %+v held = %d, want both retried natively", reason, lines, heldCount(e.a))
		}
	}
}

// P25: on a native line, an error after the request reached the host is
// unknown, never held, sent once; an error before it (ErrDeliverNotSent) is
// no_session; a paste line keeps today's results for both.
func TestAnswerErrorAfterTheRequestIsUnknown(t *testing.T) {
	sentErr := errors.New("connection reset")
	notSent := fmt.Errorf("%w: dial refused", ErrDeliverNotSent)
	type send func(e *env, s seeded) string
	answerLine := func(e *env, s seeded) string { return e.answer(e.a, s).Delivery }
	roundLine := func(e *env, s seeded) string {
		return e.a.DeliverRoundLine(context.Background(), s.session, 5, "Round 5")
	}
	pasteLine := func(e *env, s seeded) string { return e.a.DeliverLine(context.Background(), s.session, "line") }
	for _, c := range []struct {
		name string
		send send
		err  error
		want string
	}{
		{"answer, after", answerLine, sentErr, DeliveryUnknown},
		{"answer, not sent", answerLine, notSent, DeliveryNoSession},
		{"round, after", roundLine, sentErr, DeliveryUnknown},
		{"round, not sent", roundLine, notSent, DeliveryNoSession},
		{"paste, after", pasteLine, sentErr, DeliveryNoSession},
		{"paste, not sent", pasteLine, notSent, DeliveryNoSession},
	} {
		e := newEnv(t)
		s := e.seedAsk()
		e.port.start(s.session)
		e.hooksReport(s.session, "waiting")
		e.port.err = c.err
		if got := c.send(e, s); got != c.want {
			t.Fatalf("%s: delivery %q, want %q", c.name, got, c.want)
		}
		e.port.err = nil
		e.a.DeliverHeld(context.Background())
		if n := len(e.port.lines()); n != 1 || heldCount(e.a) != 0 {
			t.Fatalf("%s: lines = %d held = %d, want sent once, nothing held", c.name, n, heldCount(e.a))
		}
	}
	// The DeliverLineUnsure contract is unchanged: the paste may have gone.
	e := newEnv(t)
	s := e.seedAsk()
	e.port.start(s.session)
	e.hooksReport(s.session, "waiting")
	e.port.err = sentErr
	if got, unsure := e.a.DeliverLineUnsure(context.Background(), s.session, "merge", nil); got != DeliveryNoSession || !unsure {
		t.Fatalf("unsure paste: %q %v", got, unsure)
	}
}

// P17: a held answer reloaded by a new Answerer is still native.
func TestHeldAnswerIsNativeAfterARestart(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk()
	e.heldThenReady(e.a, s)
	restarted := e.restart()
	restarted.DeliverHeld(context.Background())
	lines := e.port.lines()
	if len(lines) != 2 || !lines[1].AllowNative {
		t.Fatalf("lines = %+v, want the reloaded line native", lines)
	}
}

// P23: one session's blocked delivery does not hold another's; two lines of
// one session go in order.
func TestHeldAnswersOfOneSessionDoNotHoldAnother(t *testing.T) {
	e := newEnv(t)
	slow := e.seedAsk()
	fast := e.seedAsk()
	e.heldThenReady(e.a, slow)
	e.heldThenReady(e.a, fast)
	release := make(chan struct{})
	fastDone := make(chan struct{})
	e.port.onDeliver = func(r DeliverRequest) {
		switch r.SessionID {
		case slow.session:
			<-release
		case fast.session:
			close(fastDone)
		}
	}
	done := make(chan struct{})
	go func() {
		e.a.DeliverHeld(context.Background())
		close(done)
	}()
	<-fastDone
	select {
	case <-done:
		t.Fatal("DeliverHeld returned while a session's delivery runs")
	default:
	}
	close(release)
	<-done
	if n := len(e.port.lines()); n != 4 {
		t.Fatalf("lines = %d", n)
	}

	// Order inside one session.
	e2 := newEnv(t)
	one := e2.seedAsk()
	two := e2.seedAskIn(one)
	e2.heldThenReady(e2.a, one)
	e2.heldThenReady(e2.a, two)
	e2.a.DeliverHeld(context.Background())
	lines := e2.port.lines()
	want := []string{
		asks.DeliveryLine(one.ask, asks.KindQuestion, asks.Answer{}),
		asks.DeliveryLine(two.ask, asks.KindQuestion, asks.Answer{}),
	}
	if len(lines) != 4 || lines[2].Text != want[0] || lines[3].Text != want[1] {
		t.Fatalf("lines = %+v, want %v in order", lines, want)
	}
}

// Two DeliverHeld calls at once send a held line once.
func TestOverlappingRetriesSendALineOnce(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk()
	e.heldThenReady(e.a, s)
	release := make(chan struct{})
	entered := make(chan struct{})
	var once sync.Once
	e.port.onDeliver = func(DeliverRequest) {
		once.Do(func() { close(entered) })
		<-release
	}
	done := make(chan struct{})
	go func() {
		e.a.DeliverHeld(context.Background())
		close(done)
	}()
	<-entered
	e.a.DeliverHeld(context.Background()) // the session is busy: nothing to do
	close(release)
	<-done
	if n := len(e.port.lines()); n != 2 {
		t.Fatalf("lines = %d, want the held line sent once", n)
	}
}

// P29: a retry's final outcome goes to OnHeldDone once; a line held again
// reports nothing; an answer the agent read meanwhile reports submitted,
// also after a restart.
func TestHeldRetryReportsItsOutcome(t *testing.T) {
	for _, c := range []struct {
		name    string
		restart bool
		setup   func(e *env, s seeded)
		want    string
	}{
		{"unknown", false, func(e *env, _ seeded) { e.port.result = DeliverResult{Outcome: DeliverUnknown} }, DeliveryUnknown},
		{"submitted", false, func(*env, seeded) {}, DeliverySubmitted},
		{"no_session", false, func(e *env, s seeded) { delete(e.port.live, s.session) }, DeliveryNoSession},
		{"held again", false, func(e *env, _ seeded) {
			e.port.result = DeliverResult{Outcome: DeliverHeld, Reason: sessionhost.HeldNativeSlow}
		}, ""},
		{"read meanwhile", false, func(e *env, s seeded) {
			e.exec(`UPDATE owner_asks SET status = 'delivered' WHERE id = ?`, s.ask)
		}, DeliverySubmitted},
		{"read meanwhile, restart", true, func(e *env, s seeded) {
			e.exec(`UPDATE owner_asks SET status = 'delivered' WHERE id = ?`, s.ask)
		}, DeliverySubmitted},
	} {
		e := newEnv(t)
		var log doneLog
		mk := func() *Answerer {
			return New(Deps{DB: e.db, Sessions: e.port, Held: e.held, OnHeldDone: log.add})
		}
		e.a = mk()
		s := e.seedAsk()
		e.heldThenReady(e.a, s)
		if got := e.a.DeliverRoundLine(context.Background(), s.session, 9, "Round 9"); got != DeliverySubmitted {
			t.Fatalf("%s: round line %q", c.name, got)
		}
		e.port.result = DeliverResult{Outcome: DeliverHeld, Reason: sessionhost.HeldNativeBusy}
		e.a.DeliverRoundLine(context.Background(), s.session, 9, "Round 9")
		e.port.result = DeliverResult{Outcome: DeliverSubmitted}
		a := e.a
		if c.restart {
			// A round line is never reloaded; only the answer comes back.
			a = mk()
		}
		c.setup(e, s)
		a.DeliverHeld(context.Background())
		var want []HeldDone
		if c.want != "" {
			want = append(want, HeldDone{AskID: s.ask, Delivery: c.want})
			if !c.restart {
				want = append(want, HeldDone{RoundID: 9, Delivery: c.want})
			}
		}
		got := log.all()
		if !slices.Equal(got, want) {
			t.Fatalf("%s: OnHeldDone = %+v, want %+v", c.name, got, want)
		}
		a.DeliverHeld(context.Background())
		if n := len(log.all()); n != len(want) {
			t.Fatalf("%s: reported %d times after a second retry", c.name, n)
		}
	}
}

// P29: unknown marks the ask, on the first try and on a retry; an ask the
// agent already read is not marked.
func TestUnknownAnswerMarksTheAsk(t *testing.T) {
	e := newEnv(t)
	first := e.seedAsk()
	e.port.start(first.session)
	e.hooksReport(first.session, "waiting")
	e.port.result = DeliverResult{Outcome: DeliverUnknown}
	wantDelivery(t, e.answer(e.a, first), DeliveryUnknown)
	if got := e.lineUnknown(first.ask); got != "1" {
		t.Fatalf("first try: line_unknown = %s", got)
	}

	retry := e.seedAsk()
	e.heldThenReady(e.a, retry)
	e.port.result = DeliverResult{Outcome: DeliverUnknown}
	e.a.DeliverHeld(context.Background())
	if got := e.lineUnknown(retry.ask); got != "1" {
		t.Fatalf("retry: line_unknown = %s", got)
	}

	read := e.seedAsk()
	e.heldThenReady(e.a, read)
	e.port.result = DeliverResult{Outcome: DeliverUnknown}
	e.port.onDeliver = func(DeliverRequest) {
		e.exec(`UPDATE owner_asks SET status = 'delivered' WHERE id = ?`, read.ask)
	}
	e.a.DeliverHeld(context.Background())
	if got := e.lineUnknown(read.ask); got != "0" {
		t.Fatalf("read by the agent: line_unknown = %s", got)
	}
}

// P29: a record a retry was sending when the process ended is never sent
// again; its ask, if still answered, is marked; the record is dropped.
func TestRestartInTheMiddleOfARetry(t *testing.T) {
	e := newEnv(t)
	answered := e.seedAsk()
	read := e.seedAsk()
	for _, s := range []seeded{answered, read} {
		e.heldThenReady(e.a, s)
	}
	e.exec(`UPDATE owner_asks SET status = 'delivered' WHERE id = ?`, read.ask)
	recs := fmt.Sprintf(`[{"ask":%d,"session":%d,"run":1,"pinned":true,"sending":true},{"ask":%d,"session":%d,"run":1,"pinned":true,"sending":true}]`,
		answered.ask, answered.session, read.ask, read.session)
	if err := e.held.SetMeta(HeldMetaKey, recs); err != nil {
		t.Fatal(err)
	}
	restarted := e.restart()
	restarted.DeliverHeld(context.Background())
	if n := len(e.port.lines()); n != 2 {
		t.Fatalf("lines = %d, want nothing sent after the restart", n)
	}
	if got := e.lineUnknown(answered.ask); got != "1" {
		t.Fatalf("answered ask: line_unknown = %s", got)
	}
	if got := e.lineUnknown(read.ask); got != "0" {
		t.Fatalf("read ask: line_unknown = %s", got)
	}
	if raw := e.held.raw(); raw != "[]" {
		t.Fatalf("held = %s, want the records dropped", raw)
	}
}

// A sending record whose line_unknown write fails at the restart is kept
// in Held, still sending (never sent again), and marked by a later retry
// pass, which drops it then (#3436).
func TestRestartKeepsASendingRecordWhoseMarkFailed(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk()
	e.heldThenReady(e.a, s)
	before := len(e.port.lines())
	recs := fmt.Sprintf(`[{"ask":%d,"session":%d,"run":1,"pinned":true,"sending":true}]`, s.ask, s.session)
	if err := e.held.SetMeta(HeldMetaKey, recs); err != nil {
		t.Fatal(err)
	}
	e.exec(`CREATE TRIGGER test_no_mark BEFORE UPDATE OF line_unknown ON owner_asks BEGIN SELECT RAISE(ABORT, 'disk full'); END`)

	restarted := e.restart()
	if raw := e.held.raw(); raw != recs {
		t.Fatalf("held = %s, want the sending record kept", raw)
	}
	restarted.DeliverHeld(context.Background())
	if n := len(e.port.lines()); n != before {
		t.Fatalf("lines = %d, want %d: a sending record is never sent again", n, before)
	}
	if got := e.lineUnknown(s.ask); got != "0" {
		t.Fatalf("line_unknown = %s while the write fails", got)
	}
	if raw := e.held.raw(); raw != recs {
		t.Fatalf("held = %s after a failed retry, want the record kept", raw)
	}

	e.exec(`DROP TRIGGER test_no_mark`)
	restarted.DeliverHeld(context.Background())
	if n := len(e.port.lines()); n != before {
		t.Fatalf("lines = %d, want %d", n, before)
	}
	if got := e.lineUnknown(s.ask); got != "1" {
		t.Fatalf("line_unknown = %s, want it marked by the later pass", got)
	}
	if raw := e.held.raw(); raw != "[]" {
		t.Fatalf("held = %s, want the record dropped once marked", raw)
	}
}

// P23: RetryHeld sends the paste lines in the caller and the native ones in
// the background; a call during the background retry starts no second one
// but gives one more pass after it; Wait returns after both.
func TestRetryHeldDoesNotWaitForNativeLines(t *testing.T) {
	e := newEnv(t)
	native := e.seedAsk()
	paste := e.seedAsk()
	e.heldThenReady(e.a, native)
	e.port.start(paste.session)
	e.hooksReport(paste.session, "approval")
	if got := e.a.DeliverLine(context.Background(), paste.session, "relevance"); got != DeliveryHeld {
		t.Fatalf("paste line %q", got)
	}
	e.hooksReport(paste.session, "waiting")

	release := make(chan struct{})
	entered := make(chan struct{}, 4)
	var mu sync.Mutex
	inFlight, maxInFlight, nativeTries := 0, 0, 0
	e.port.onDeliver = func(r DeliverRequest) {
		if r.SessionID != native.session {
			return
		}
		mu.Lock()
		inFlight++
		nativeTries++
		maxInFlight = max(maxInFlight, inFlight)
		mu.Unlock()
		entered <- struct{}{}
		<-release
		mu.Lock()
		inFlight--
		mu.Unlock()
	}
	// The first native pass is held again, so the second pass has a line.
	e.port.respond = func(r DeliverRequest) (DeliverResult, error) {
		mu.Lock()
		first := nativeTries == 1
		mu.Unlock()
		if r.SessionID == native.session && first {
			return DeliverResult{Outcome: DeliverHeld, Reason: sessionhost.HeldNativeBusy}, nil
		}
		return DeliverResult{Outcome: DeliverSubmitted}, nil
	}
	ctx := context.Background()
	e.a.RetryHeld(ctx)
	<-entered
	lines := e.port.lines()
	if len(lines) != 2 || lines[1].Text != "relevance" {
		t.Fatalf("lines = %+v, want the paste line sent by the call", lines)
	}
	e.a.RetryHeld(ctx) // during the first pass: one more after it
	close(release)
	e.a.Wait()
	mu.Lock()
	defer mu.Unlock()
	if maxInFlight != 1 || nativeTries != 2 {
		t.Fatalf("max in flight = %d, native tries = %d, want one at a time and two passes", maxInFlight, nativeTries)
	}
	if heldCount(e.a) != 0 {
		t.Fatal("the second pass sent the native line")
	}
}
