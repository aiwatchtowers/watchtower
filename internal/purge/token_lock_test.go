package purge

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/fsutil"
)

// The Slack token file is deleted under the account's token lock, so a
// refresh in another process cannot write it back (plan B Task 8). A context
// that is already done makes a held lock fail at once instead of waiting.
func TestDeleteTokens_SlackWaitsForTheTokenLock(t *testing.T) {
	dir := t.TempDir()
	token := filepath.Join(dir, "slack_token_1.json")
	if err := os.WriteFile(token, []byte(`{"access_token":"xoxp-a"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	unlock, ok, err := fsutil.TryLockFile(token + ".lock")
	if err != nil || !ok {
		t.Fatalf("taking the lock: ok=%v err=%v", ok, err)
	}
	done, cancel := context.WithCancel(context.Background())
	cancel()
	if err := deleteTokens(done, dir, "slack", 1); err == nil {
		t.Fatal("deleted while another process holds the token lock")
	}
	if _, err := os.Stat(token); err != nil {
		t.Fatalf("the token file must stay while the lock is held: %v", err)
	}
	unlock()
	if err := deleteTokens(done, dir, "slack", 1); err != nil {
		t.Fatalf("delete after the lock is free: %v", err)
	}
	if _, err := os.Stat(token); !os.IsNotExist(err) {
		t.Fatalf("the token file is still there: %v", err)
	}
}

// A Google account's token and credentials files are deleted under its token
// lock too (#2559): a login holding it for its check → save → ok is never
// cut between its save and its ok. A held lock keeps both files.
func TestDeleteTokens_GoogleWaitsForTheTokenLock(t *testing.T) {
	dir := t.TempDir()
	token := filepath.Join(dir, "google_token_1.json")
	creds := filepath.Join(dir, "google_credentials_1.json")
	for _, f := range []string{token, creds} {
		if err := os.WriteFile(f, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	unlock, ok, err := fsutil.TryLockFile(token + ".lock")
	if err != nil || !ok {
		t.Fatalf("taking the lock: ok=%v err=%v", ok, err)
	}
	done, cancel := context.WithCancel(context.Background())
	cancel()
	if err := deleteTokens(done, dir, "google", 1); err == nil {
		t.Fatal("deleted while a login holds the token lock")
	}
	for _, f := range []string{token, creds} {
		if _, err := os.Stat(f); err != nil {
			t.Fatalf("%s must stay while the lock is held: %v", filepath.Base(f), err)
		}
	}
	unlock()
	if err := deleteTokens(done, dir, "google", 1); err != nil {
		t.Fatalf("delete after the lock is free: %v", err)
	}
	for _, f := range []string{token, creds} {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Fatalf("%s is still there: %v", filepath.Base(f), err)
		}
	}
}

// A daemon stop while the purge waits for a token lock (here held by another
// process, a login or a refresh) is a pause, as in the chunk and verify
// steps: the row stays running with no failure counted, the token stays,
// and the next cycle finishes it.
func TestPurgeRun_StopWhileWaitingForTokenLockPauses(t *testing.T) {
	d := openPurgeDB(t)
	execAll(t, d, `INSERT INTO slack_accounts (id, team_id, status) VALUES (1, 'T1', 'revoked')`)
	dir := t.TempDir()
	token := filepath.Join(dir, "slack_token_1.json")
	if err := os.WriteFile(token, []byte(`{"access_token":"xoxp-a"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	unlock, ok, err := fsutil.TryLockFile(token + ".lock")
	if err != nil || !ok {
		t.Fatalf("taking the lock: ok=%v err=%v", ok, err)
	}
	t.Cleanup(unlock) // released below too; a second release is a no-op
	p := scheduledRow(t, d, "slack", 1)
	ctx, stop := context.WithCancel(context.Background())
	purgeLeft = func(d *db.DB, c context.Context, steps []db.PurgeStep) (map[string]int64, error) {
		left, err := d.PurgeLeft(c, steps)
		stop() // the daemon stops once the verify passed, before the token delete
		return left, err
	}
	t.Cleanup(func() { purgeLeft = (*db.DB).PurgeLeft })

	done, err := Run(ctx, d, dir, p, setting(true), time.Minute)
	if done || err != nil {
		t.Fatalf("Run = %v, %v; want a pause", done, err)
	}
	open, err := d.ListAccountPurges(true)
	if err != nil || len(open) != 1 || open[0].State != "running" || open[0].Error != "" {
		t.Fatalf("after the stop: %+v %v; want running, no failure", open, err)
	}
	var failures int
	if err := d.QueryRow(`SELECT failures FROM account_purges WHERE id = ?`, open[0].ID).Scan(&failures); err != nil || failures != 0 {
		t.Fatalf("failures = %d %v; want 0", failures, err)
	}
	if _, err := os.Stat(token); err != nil {
		t.Fatalf("the token stays while the lock is held: %v", err)
	}
	unlock()
	purgeLeft = (*db.DB).PurgeLeft
	done, err = Run(context.Background(), d, dir, open[0], setting(true), time.Minute)
	if err != nil || !done {
		t.Fatalf("next cycle = %v, %v; want done", done, err)
	}
	if _, err := os.Stat(token); !os.IsNotExist(err) {
		t.Fatalf("the token file is still there: %v", err)
	}
}
