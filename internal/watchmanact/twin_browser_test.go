package watchmanact

import (
	"database/sql"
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
		return e.db.InsertBrowserGrant(tx, db.BrowserGrant{AskID: askID, SessionID: e.session, ServerInstance: "inst-a",
			Domains: []string{"example.com"}, CreatedAt: time.Now()})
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
