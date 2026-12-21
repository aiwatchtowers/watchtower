package watchmanact

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"watchtower/internal/db"
)

// grantQuestion files a question of the armed session and records it as a
// browser grant ask.
func (e *twinEnv) grantQuestion() (askID, itemID int64) {
	e.t.Helper()
	askID, itemID = e.question("Open a browser on example.com?")
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		_, err := e.db.InsertBrowserGrantTx(tx, db.BrowserGrant{AskID: askID, InstanceKey: fmt.Sprintf("session:%d", e.session), InstanceID: "inst-a",
			Domains: []string{"example.com"}, CreatedAt: db.BrowserStamp(time.Now())})
		return err
	}))
	return askID, itemID
}

// BROWSER-04: the twin never decides a browser grant ask of an armed
// session: parked before any model call, the ask left open for the owner.
func TestBROWSER04_TwinParksGrant(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.grantQuestion()
	e.run()
	e.wantParkedUntouched(askID, itemID, "a browser grant is the owner's alone")
	if len(e.labelled) != 0 {
		t.Fatalf("label calls = %d, want none", len(e.labelled))
	}
	if n := e.run(); n != 0 {
		t.Fatal("a parked grant was leased again")
	}
}

// signinQuestion files a question of the armed session and records it as a
// browser_login sign-in ask.
func (e *twinEnv) signinQuestion() (askID, itemID int64) {
	e.t.Helper()
	askID, itemID = e.question("Sign in to example.com in the window, then press Done")
	e.must(e.db.WithTx(func(tx *sql.Tx) error { return e.db.InsertBrowserSigninTx(tx, askID, time.Now()) }))
	return askID, itemID
}

// BROWSER-04 / final review F6: a sign-in window's ask is the owner's alone
// like a grant ask: its Done saves a login. The twin parks it before any
// model call and leaves it open.
func TestBROWSER04_TwinParksSignin(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.signinQuestion()
	e.run()
	e.wantParkedUntouched(askID, itemID, "a browser grant is the owner's alone")
	if len(e.labelled) != 0 {
		t.Fatalf("label calls = %d, want none", len(e.labelled))
	}
	if n := e.run(); n != 0 {
		t.Fatal("a parked sign-in ask was leased again")
	}
}

// BROWSER-04 / final review F6: a sign-in check that fails (its table
// unreadable) fails the attempt and never reaches the decider.
func TestBROWSER04_SigninCheckErrorFailsClosed(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.signinQuestion()
	_, err := e.db.Exec(`ALTER TABLE browser_sign_ins RENAME TO browser_sign_ins_gone`)
	e.must(err)

	e.run()
	it := e.item(itemID)
	if it.State != "queued" || it.Attempts != 1 || !strings.Contains(it.Error, "browser grant") {
		t.Fatalf("after one failed check: %s, %d attempts, error %q; want queued for a retry", it.State, it.Attempts, it.Error)
	}
	for attempt := 2; attempt <= MaxAttempts; attempt++ {
		if n := e.run(); n != 1 {
			t.Fatalf("attempt %d: RunOnce = %d", attempt, n)
		}
	}
	e.wantParkedUntouched(askID, itemID, failedReason(it.Error))
	if len(e.labelled) != 0 {
		t.Fatalf("label calls = %d, want none", len(e.labelled))
	}
}

// BROWSER-04: a failed grant check fails the attempt (retried, then
// parked) and never reaches the decider; the ask stays open throughout.
func TestBROWSER04_CheckErrorFailsClosed(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.grantQuestion()
	_, err := e.db.Exec(`ALTER TABLE browser_grants RENAME TO browser_grants_gone`)
	e.must(err)

	e.run()
	it := e.item(itemID)
	if it.State != "queued" || it.Attempts != 1 || !strings.Contains(it.Error, "browser grant") {
		t.Fatalf("after one failed check: %s, %d attempts, error %q; want queued for a retry", it.State, it.Attempts, it.Error)
	}
	for attempt := 2; attempt <= MaxAttempts; attempt++ {
		if n := e.run(); n != 1 {
			t.Fatalf("attempt %d: RunOnce = %d", attempt, n)
		}
	}
	e.wantParkedUntouched(askID, itemID, failedReason(it.Error))
	if len(e.labelled) != 0 {
		t.Fatalf("label calls = %d, want none", len(e.labelled))
	}
}

// The owner answers the grant ask after the twin's lookup said "grant" and
// before its park commits: the park's transaction rechecks the ask open, so
// the twin journals owner_first (WATCHMAN-02) and the owner's answer stays.
func TestBROWSER04_OwnerAnswersBeforeGrantPark(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.grantQuestion()
	it, err := e.db.LeaseArmedWatchmanItem(time.Now(), LeaseFor, nil)
	e.must(err)
	if it == nil || it.ID != itemID {
		t.Fatalf("leased %+v", it)
	}
	j := &job{t: e.twin, parent: context.Background(), it: *it, lease: *it.LeaseUntil}
	ask, err := e.db.GetOwnerAskByID(askID)
	e.must(err)
	j.ask = ask // the lease's read: still open
	_, err = e.db.Exec(`UPDATE owner_asks SET status = 'answered', answer = '{"answers":[{"id":"a","labels":["Allow"],"other":""}]}',
		answered_at = '2026-12-12T08:00:00Z' WHERE id = ?`, askID)
	e.must(err)
	if j.notBrowserGrant(context.Background()) {
		t.Fatal("notBrowserGrant = true for a grant ask")
	}
	got := e.item(itemID)
	wantOutcome(t, got, OutcomeOwnerFirst)
	if got.ParkReason != "" {
		t.Fatalf("park reason = %q, want none", got.ParkReason)
	}
	status, ans := e.askAnswer(askID)
	if status != "answered" || len(ans.Answers) != 1 || len(ans.Answers[0].Labels) != 1 || ans.Answers[0].Labels[0] != "Allow" {
		t.Fatalf("ask = %s %+v, want the owner's answer", status, ans)
	}
	if e.decideCalls() != 0 || len(e.labelled) != 0 {
		t.Fatalf("decide %d, label %d calls; want none", e.decideCalls(), len(e.labelled))
	}
}

// A handover beside the twin's own earlier answer to a grant ask (answered
// before its grant row existed): the ask is closed by the twin, not the
// owner, so the handover parks for the grant without the open-ask recheck,
// never journalled owner_first (WATCHMAN-02), and the twin's answer stays.
func TestBROWSER04_HandoverBesideTwinAnswerParks(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.question("Open a browser on example.com?")
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeAnswered)
	_, before := e.askAnswer(askID)
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		_, err := e.db.InsertBrowserGrantTx(tx, db.BrowserGrant{AskID: askID, InstanceKey: fmt.Sprintf("session:%d", e.session), InstanceID: "inst-a",
			Domains: []string{"example.com"}, CreatedAt: db.BrowserStamp(time.Now())})
		return err
	}))
	calls := e.decideCalls()
	e.promoteHandover(askID, false)
	h, err := e.db.WatchmanItemByRef("ask", askID, "handover")
	e.must(err)
	if h == nil {
		t.Fatal("no handover row")
	}
	e.run()
	got := e.item(h.ID)
	wantOutcome(t, got, OutcomeParked)
	if got.ParkReason != reasonBrowserGrant {
		t.Fatalf("park reason = %q", got.ParkReason)
	}
	if _, after := e.askAnswer(askID); !reflect.DeepEqual(after, before) {
		t.Fatalf("ask answer = %+v, want the twin's earlier %+v", after, before)
	}
	if e.decideCalls() != calls {
		t.Fatalf("decide calls = %d, want %d", e.decideCalls(), calls)
	}
}
