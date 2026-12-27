package purge

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/secretstore/secretstoretest"
)

// seedSignIn saves value as the sign-in whose old file was at path, and as
// that file too: a purge must take both.
func seedSignIn(t *testing.T, path, value string) {
	t.Helper()
	secretstoretest.Save(t, path, value)
	if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The Slack token is deleted under the account's token lock, so a
// refresh in another process cannot write it back (plan B Task 8). A context
// that is already done makes a held lock fail at once instead of waiting.
func TestDeleteTokens_SlackWaitsForTheTokenLock(t *testing.T) {
	dir := t.TempDir()
	token := filepath.Join(dir, "slack_token_1.json")
	seedSignIn(t, token, `{"access_token":"xoxp-a"}`)
	unlock, ok, err := fsutil.TryLockFile(token + ".lock")
	if err != nil || !ok {
		t.Fatalf("taking the lock: ok=%v err=%v", ok, err)
	}
	done, cancel := context.WithCancel(context.Background())
	cancel()
	if err := deleteTokens(done, dir, "slack", 1); err == nil {
		t.Fatal("deleted while another process holds the token lock")
	}
	if !secretstoretest.Saved(t, token) {
		t.Fatal("the token must stay while the lock is held")
	}
	unlock()
	if err := deleteTokens(done, dir, "slack", 1); err != nil {
		t.Fatalf("delete after the lock is free: %v", err)
	}
	if secretstoretest.Saved(t, token) {
		t.Fatal("the token is still there")
	}
}

// A Google account's token and credentials are deleted under its token
// lock too (#2559): a login holding it for its check → save → ok is never
// cut between its save and its ok. A held lock keeps both.
func TestDeleteTokens_GoogleWaitsForTheTokenLock(t *testing.T) {
	dir := t.TempDir()
	token := filepath.Join(dir, "google_token_1.json")
	creds := filepath.Join(dir, "google_credentials_1.json")
	for _, f := range []string{token, creds} {
		seedSignIn(t, f, `{}`)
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
		if !secretstoretest.Saved(t, f) {
			t.Fatalf("%s must stay while the lock is held", filepath.Base(f))
		}
	}
	unlock()
	if err := deleteTokens(done, dir, "google", 1); err != nil {
		t.Fatalf("delete after the lock is free: %v", err)
	}
	for _, f := range []string{token, creds} {
		if secretstoretest.Saved(t, f) {
			t.Fatalf("%s is still there", filepath.Base(f))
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
	seedSignIn(t, token, `{"access_token":"xoxp-a"}`)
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
	if !secretstoretest.Saved(t, token) {
		t.Fatal("the token stays while the lock is held")
	}
	unlock()
	purgeLeft = (*db.DB).PurgeLeft
	done, err = Run(context.Background(), d, dir, open[0], setting(true), time.Minute)
	if err != nil || !done {
		t.Fatalf("next cycle = %v, %v; want done", done, err)
	}
	if secretstoretest.Saved(t, token) {
		t.Fatal("the token is still there")
	}
}

// C7 (#2559 review): whether access returned is read once the purge holds
// the account's token lock. A Re-login that lands while the purge waits for
// the lock (afterTokenLock stands in for that wait) keeps the sign-ins
// and the account — for every source.
func TestPurgeRun_AccessWhileWaitingForTokenLockKeepsFiles(t *testing.T) {
	cases := []struct {
		source string
		seed   string
		files  []string
	}{
		{"slack", `INSERT INTO slack_accounts (id, team_id, status) VALUES (1, 'T1', 'revoked')`,
			[]string{"slack_token_1.json"}},
		{"google", `INSERT INTO google_accounts (id, email, status, gmail_enabled, calendar_enabled) VALUES (1, 'a@example.com', 'revoked', 1, 1)`,
			[]string{"google_token_1.json", "google_credentials_1.json"}},
		{"jira", `INSERT INTO jira_accounts (id, cloud_id, status) VALUES (1, 'c1', 'revoked')`,
			[]string{"jira_token_1.json", "jira_client_1.json"}},
		{"linear", `INSERT INTO linear_accounts (id, org_id, status) VALUES (1, 'o1', 'revoked')`,
			[]string{"linear_token_1.json", "linear_client_1.json"}},
	}
	for _, c := range cases {
		t.Run(c.source, func(t *testing.T) {
			d := openPurgeDB(t)
			execAll(t, d, c.seed)
			dir := t.TempDir()
			for _, name := range c.files {
				seedSignIn(t, filepath.Join(dir, name), `{}`)
			}
			p := scheduledRow(t, d, c.source, 1)
			execAll(t, d, `UPDATE account_purges SET state = 'running', started_at = '2026-01-01T00:00:00Z'`)
			p.State = "running"
			afterTokenLock = func() {
				if err := d.MarkAccountAccessOK(c.source, 1); err != nil {
					t.Error(err)
				}
			}
			t.Cleanup(func() { afterTokenLock = func() {} })

			done, err := Run(context.Background(), d, dir, p, setting(true), time.Minute)
			if err != nil || !done {
				t.Fatalf("Run = %v, %v", done, err)
			}
			for _, name := range c.files {
				if !secretstoretest.Saved(t, filepath.Join(dir, name)) {
					t.Errorf("%s must stay", name)
				}
			}
			var status string
			if err := d.QueryRow(`SELECT status FROM ` + c.source + `_accounts WHERE id = 1`).Scan(&status); err != nil || status == "purged" {
				t.Fatalf("status = %q, %v; want the account kept", status, err)
			}
			all, err := d.ListAccountPurges(false)
			if err != nil || len(all) != 1 || all[0].State != "done" || all[0].Error == "" {
				t.Fatalf("ledger: %+v %v; want done with the access note", all, err)
			}
		})
	}
}
