package db

import (
	"errors"
	"testing"
	"time"
)

type accessRow struct {
	Status, AccessOKAt, RevokedAt string
	Enabled                       int
}

func readAccess(t *testing.T, d *DB, table string, id int64) accessRow {
	t.Helper()
	var r accessRow
	enabledCol := "enabled"
	if table == "google_accounts" {
		enabledCol = "gmail_enabled"
	}
	// table and column come from the fixed test cases
	if err := d.QueryRow(`SELECT status, access_ok_at, revoked_at, `+enabledCol+` FROM `+table+` WHERE id = ?`, id).
		Scan(&r.Status, &r.AccessOKAt, &r.RevokedAt, &r.Enabled); err != nil {
		t.Fatalf("read %s %d: %v", table, id, err)
	}
	return r
}

func setAccessAuth(d *DB, source string, id int64, status string) error {
	switch source {
	case "slack":
		return d.SetSlackAccountAuthState(id, status, "msg-"+status)
	case "google":
		return d.SetGoogleAccountAuthState(id, status, "msg-"+status)
	case "jira":
		return d.SetJiraAccountAuthState(id, status, "msg-"+status)
	default:
		return d.SetLinearAccountAuthState(id, status, "msg-"+status)
	}
}

func seedAccessAccounts(t *testing.T, d *DB) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO slack_accounts (id, team_id) VALUES (1, 'T1')`,
		`INSERT INTO google_accounts (id, email, gmail_enabled) VALUES (1, 'a@example.com', 1)`,
		`INSERT INTO jira_accounts (id, cloud_id) VALUES (1, 'c1')`,
		`INSERT INTO linear_accounts (id, org_id) VALUES (1, 'o1')`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
}

var accessSources = []struct{ source, table string }{
	{"slack", "slack_accounts"}, {"google", "google_accounts"},
	{"jira", "jira_accounts"}, {"linear", "linear_accounts"},
}

func TestAuthState_AccessFacts(t *testing.T) {
	d := OpenTestDB(t)
	seedAccessAccounts(t, d)
	for _, s := range accessSources {
		t.Run(s.source, func(t *testing.T) {
			if err := setAccessAuth(d, s.source, 1, "revoked"); err != nil {
				t.Fatal(err)
			}
			first := readAccess(t, d, s.table, 1)
			if first.Status != "revoked" || first.RevokedAt == "" {
				t.Fatalf("revoked must stamp revoked_at: %+v", first)
			}
			// Make the stamp distinguishable, then repeat: kept.
			if _, err := d.Exec(`UPDATE ` + s.table + ` SET revoked_at = '2026-01-01T00:00:00Z', access_ok_at = '2026-01-01T00:00:00Z' WHERE id = 1`); err != nil {
				t.Fatal(err)
			}
			if err := setAccessAuth(d, s.source, 1, "revoked"); err != nil {
				t.Fatal(err)
			}
			if got := readAccess(t, d, s.table, 1); got.RevokedAt != "2026-01-01T00:00:00Z" {
				t.Fatalf("a repeated revoked must keep revoked_at, got %q", got.RevokedAt)
			}
			if err := setAccessAuth(d, s.source, 1, "error"); err != nil {
				t.Fatal(err)
			}
			if got := readAccess(t, d, s.table, 1); got.RevokedAt != "2026-01-01T00:00:00Z" || got.AccessOKAt != "2026-01-01T00:00:00Z" {
				t.Fatalf("error must keep both clocks: %+v", got)
			}
			if err := setAccessAuth(d, s.source, 1, "ok"); err != nil {
				t.Fatal(err)
			}
			got := readAccess(t, d, s.table, 1)
			if got.RevokedAt != "" || got.AccessOKAt == "" || got.AccessOKAt == "2026-01-01T00:00:00Z" {
				t.Fatalf("ok must clear revoked_at and stamp access_ok_at: %+v", got)
			}
		})
	}
}

func TestAuthState_MissingRowErrors(t *testing.T) {
	d := OpenTestDB(t)
	for _, s := range accessSources {
		if err := setAccessAuth(d, s.source, 99, "ok"); err == nil {
			t.Errorf("%s: missing row must error", s.source)
		}
	}
}

func TestPurge01_PurgedRowAcceptsOnlyOK(t *testing.T) {
	d := OpenTestDB(t)
	seedAccessAccounts(t, d)
	for _, s := range accessSources {
		t.Run(s.source, func(t *testing.T) {
			enabledCol := "enabled = 0"
			if s.table == "google_accounts" {
				enabledCol = "gmail_enabled = 0"
			}
			if _, err := d.Exec(`UPDATE ` + s.table + ` SET status = 'purged', error = '', ` + enabledCol + ` WHERE id = 1`); err != nil {
				t.Fatal(err)
			}
			for _, st := range []string{"error", "revoked"} {
				if err := setAccessAuth(d, s.source, 1, st); err != nil {
					t.Fatalf("a refused write over purged is not an error: %v", err)
				}
				if got := readAccess(t, d, s.table, 1); got.Status != "purged" || got.RevokedAt != "" {
					t.Fatalf("%s over purged must be refused: %+v", st, got)
				}
			}
			if err := d.MarkAccountAccessOK(s.source, 1); err != nil {
				t.Fatal(err)
			}
			// The fresh row's access_ok_at is empty; a mark on a purged row
			// must not stamp it.
			if got := readAccess(t, d, s.table, 1); got.AccessOKAt != "" {
				t.Fatalf("MarkAccountAccessOK must leave a purged row alone: %+v", got)
			}
			if err := setAccessAuth(d, s.source, 1, "ok"); err != nil {
				t.Fatal(err)
			}
			got := readAccess(t, d, s.table, 1)
			if got.Status != "ok" || got.AccessOKAt == "" {
				t.Fatalf("ok over purged must revive the row: %+v", got)
			}
			wantEnabled := 1
			if s.table == "google_accounts" {
				wantEnabled = 0 // the Google switches stay as the login path sets them
			}
			if got.Enabled != wantEnabled {
				t.Fatalf("enabled after revive = %d, want %d", got.Enabled, wantEnabled)
			}
		})
	}
}

func TestMarkAccountAccessOK(t *testing.T) {
	d := OpenTestDB(t)
	seedAccessAccounts(t, d)
	if _, err := d.Exec(`UPDATE linear_accounts SET status = 'revoked', error = 'x'`); err != nil {
		t.Fatal(err)
	}
	if err := d.MarkAccountAccessOK("linear", 1); err != nil {
		t.Fatal(err)
	}
	got := readAccess(t, d, "linear_accounts", 1)
	if got.Status != "revoked" || got.AccessOKAt == "" {
		t.Fatalf("mark must stamp access_ok_at and leave status: %+v", got)
	}
	if err := d.MarkAccountAccessOK("imap", 1); err == nil {
		t.Fatal("unknown source must error")
	}
	if err := d.MarkAccountAccessOK("jira", 42); err != nil {
		t.Fatalf("missing row is not an error: %v", err)
	}
}

// A revocation after confirmed access is a new revocation (review #601):
// Jira and Linear passes stamp access_ok_at without clearing revoked_at, so
// a later revoked must move revoked_at past that access, or the scheduler
// would read the account as reconnected forever.
func TestAuthState_RevokedAfterAccessRestamps(t *testing.T) {
	d := OpenTestDB(t)
	seedAccessAccounts(t, d)
	for _, s := range accessSources {
		t.Run(s.source, func(t *testing.T) {
			if _, err := d.Exec(`UPDATE ` + s.table + ` SET status = 'revoked', revoked_at = '2026-01-01T00:00:00Z', access_ok_at = '2026-01-02T00:00:00Z' WHERE id = 1`); err != nil {
				t.Fatal(err)
			}
			if err := setAccessAuth(d, s.source, 1, "revoked"); err != nil {
				t.Fatal(err)
			}
			got := readAccess(t, d, s.table, 1)
			if got.RevokedAt <= got.AccessOKAt {
				t.Fatalf("revoked after access must restamp revoked_at past access_ok_at, got %+v", got)
			}
		})
	}
}

// scheduleRevokedPurge gives source's account 1 (revoked) a scheduled
// revoked purge and returns its ledger id.
func scheduleRevokedPurge(t *testing.T, d *DB, source string) int64 {
	t.Helper()
	if _, err := d.ScheduleAccountPurge(source, 1, "revoked", "2026-10-24T12:00:00Z"); err != nil {
		t.Fatal(err)
	}
	rows, err := d.ListAccountPurges(true)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Source == source && r.AccountID == 1 {
			return r.ID
		}
	}
	t.Fatalf("no %s purge row", source)
	return 0
}

// A login's ok lands only while the account has no running purge (#2521):
// a running purge refuses it and the row stays as it was; the same id of
// another source is not blocked.
func TestSetAccountLoginOK_RunningPurgeRefuses(t *testing.T) {
	for _, src := range accessSources {
		t.Run(src.source, func(t *testing.T) {
			d := OpenTestDB(t)
			seedAccessAccounts(t, d)
			for _, s := range accessSources {
				if err := setAccessAuth(d, s.source, 1, "revoked"); err != nil {
					t.Fatal(err)
				}
			}
			id := scheduleRevokedPurge(t, d, src.source)
			if ok, err := d.StartAccountPurge(id, time.Now(), false); err != nil || !ok {
				t.Fatalf("start: %v %v", ok, err)
			}
			before := readAccess(t, d, src.table, 1)

			err := d.SetAccountLoginOK(src.source, 1, "")
			if !errors.Is(err, ErrLoginDuringPurge) {
				t.Fatalf("SetAccountLoginOK = %v, want ErrLoginDuringPurge", err)
			}
			if got := readAccess(t, d, src.table, 1); got != before {
				t.Fatalf("refused write changed the row: %+v -> %+v", before, got)
			}
			for _, s := range accessSources {
				if s.source == src.source {
					continue
				}
				if err := d.SetAccountLoginOK(s.source, 1, ""); err != nil {
					t.Fatalf("%s account 1 has no purge: %v", s.source, err)
				}
				if got := readAccess(t, d, s.table, 1); got.Status != "ok" || got.AccessOKAt == "" || got.RevokedAt != "" {
					t.Fatalf("%s account 1 = %+v, want ok with access stamped", s.source, got)
				}
			}
		})
	}
}

// With only a scheduled purge the login's ok is written — and then the
// start's own re-check refuses that purge: whichever statement runs first
// wins (#2521).
func TestSetAccountLoginOK_ScheduledPurgeWritesAndStartRefuses(t *testing.T) {
	for _, src := range accessSources {
		t.Run(src.source, func(t *testing.T) {
			d := OpenTestDB(t)
			seedAccessAccounts(t, d)
			if err := setAccessAuth(d, src.source, 1, "revoked"); err != nil {
				t.Fatal(err)
			}
			id := scheduleRevokedPurge(t, d, src.source)

			if err := d.SetAccountLoginOK(src.source, 1, ""); err != nil {
				t.Fatal(err)
			}
			if got := readAccess(t, d, src.table, 1); got.Status != "ok" || got.AccessOKAt == "" || got.RevokedAt != "" {
				t.Fatalf("row = %+v, want ok with access stamped", got)
			}
			if ok, err := d.StartAccountPurge(id, time.Now(), false); err != nil || ok {
				t.Fatalf("start after the login = %v %v, want refused", ok, err)
			}
		})
	}
}

// A purged row is revived by a login's ok like by Set*AccountAuthState;
// a missing row or an unknown source is an error.
func TestSetAccountLoginOK_RevivesPurgedAndErrors(t *testing.T) {
	d := OpenTestDB(t)
	seedAccessAccounts(t, d)
	mustExecAll(t, d, `UPDATE slack_accounts SET status = 'purged', enabled = 0 WHERE id = 1`)
	if err := d.SetAccountLoginOK("slack", 1, ""); err != nil {
		t.Fatal(err)
	}
	if got := readAccess(t, d, "slack_accounts", 1); got.Status != "ok" || got.Enabled != 1 {
		t.Fatalf("purged row after login = %+v, want ok and enabled", got)
	}
	if err := d.SetAccountLoginOK("slack", 99, ""); err == nil || errors.Is(err, ErrLoginDuringPurge) {
		t.Fatalf("missing row = %v, want a plain error", err)
	}
	if err := d.SetAccountLoginOK("imap", 1, ""); err == nil {
		t.Fatal("unknown source must be an error")
	}
}

// A purge that started at or after the login's check refuses its ok even
// once it is no longer running (done or failed; a tie refuses), while one
// that started before the check does not: a Re-login after a purge revives
// the account (#2521).
func TestSetAccountLoginOK_PurgeSinceCheckRefuses(t *testing.T) {
	const checkedAt = "2026-06-01T10:00:00Z"
	cases := []struct {
		name, state, startedAt string
		refused                bool
	}{
		{"done after the check", "done", "2026-06-01T10:00:05Z", true},
		{"done in the check's second", "done", checkedAt, true},
		{"failed after the check", "failed", "2026-06-01T10:00:05Z", true},
		{"done before the check", "done", "2026-06-01T09:59:59Z", false},
		{"failed before the check", "failed", "2026-05-01T00:00:00Z", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := OpenTestDB(t)
			seedAccessAccounts(t, d)
			mustExecAll(t, d, `UPDATE jira_accounts SET status = 'purged', enabled = 0 WHERE id = 1`,
				`INSERT INTO account_purges (source, account_id, reason, state, scheduled_at, due_at, started_at, finished_at)
				 VALUES ('jira', 1, 'revoked', '`+tc.state+`', '2026-05-01T00:00:00Z', '2026-05-01T00:00:00Z', '`+tc.startedAt+`', '`+tc.startedAt+`')`)

			// The pre-write re-check since the first check agrees with the write.
			if refused, _, err := d.LoginPurgeCheck("jira", 1, checkedAt); err != nil || refused != tc.refused {
				t.Fatalf("LoginPurgeCheck since the check = %v %v, want %v", refused, err, tc.refused)
			}
			err := d.SetAccountLoginOK("jira", 1, checkedAt)
			got := readAccess(t, d, "jira_accounts", 1)
			if tc.refused {
				if !errors.Is(err, ErrLoginDuringPurge) {
					t.Fatalf("SetAccountLoginOK = %v, want ErrLoginDuringPurge", err)
				}
				if got.Status != "purged" || got.Enabled != 0 || got.AccessOKAt != "" {
					t.Fatalf("refused write changed the row: %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != "ok" || got.Enabled != 1 || got.AccessOKAt == "" {
				t.Fatalf("row = %+v, want revived", got)
			}
		})
	}
}

// LoginPurgeCheck reads the running flag and the database's clock in the
// format started_at is written with.
func TestLoginPurgeCheck_ClockAndRunning(t *testing.T) {
	d := OpenTestDB(t)
	seedAccessAccounts(t, d)
	running, at, err := d.LoginPurgeCheck("slack", 1, "")
	if err != nil || running {
		t.Fatalf("LoginPurgeCheck = %v %q %v", running, at, err)
	}
	if _, err := time.Parse(time.RFC3339, at); err != nil || len(at) != len("2026-01-01T00:00:00Z") {
		t.Fatalf("checkedAt %q is not RFC 3339 UTC seconds: %v", at, err)
	}
	if err := setAccessAuth(d, "slack", 1, "revoked"); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.StartAccountPurge(scheduleRevokedPurge(t, d, "slack"), time.Now(), false); err != nil || !ok {
		t.Fatalf("start: %v %v", ok, err)
	}
	if running, _, err := d.LoginPurgeCheck("slack", 1, ""); err != nil || !running {
		t.Fatalf("LoginPurgeCheck after the start = %v %v, want running", running, err)
	}
}

// A Google login's ok and its connection are one statement: refused, none
// of it is written; written, all of it (#2521).
func TestSetGoogleAccountLoginOK_OneStatement(t *testing.T) {
	d := OpenTestDB(t)
	mustExecAll(t, d, `INSERT INTO google_accounts (id, email, status, gmail_enabled, calendar_enabled) VALUES (1, '', 'purged', 0, 0)`)
	id := scheduleRevokedPurge(t, d, "google")
	mustExecAll(t, d, `UPDATE account_purges SET state = 'running', started_at = '2026-06-01T00:00:00Z' WHERE id = `+itoa(id))

	err := d.SetGoogleAccountLoginOK(1, "", "a@example.com", true, true)
	if !errors.Is(err, ErrLoginDuringPurge) {
		t.Fatalf("SetGoogleAccountLoginOK = %v, want ErrLoginDuringPurge", err)
	}
	a, err := d.GetGoogleAccount(1)
	if err != nil {
		t.Fatal(err)
	}
	if a.Status != "purged" || a.Email != "" || a.GmailEnabled || a.CalendarEnabled {
		t.Fatalf("refused write changed the row: %+v", a)
	}

	mustExecAll(t, d, `UPDATE account_purges SET state = 'done' WHERE id = `+itoa(id))
	if err := d.SetGoogleAccountLoginOK(1, "2026-06-02T00:00:00Z", "a@example.com", true, false); err != nil {
		t.Fatal(err)
	}
	if a, err = d.GetGoogleAccount(1); err != nil {
		t.Fatal(err)
	}
	if a.Status != "ok" || a.Email != "a@example.com" || !a.CalendarEnabled || a.GmailEnabled {
		t.Fatalf("row = %+v, want ok with the connection", a)
	}
}

// ApplyPeerAccessStamp (AOH P12, Task 19): forward only, capped at now,
// never on a purged or removed row, never over a live local revocation.
func TestApplyPeerAccessStamp(t *testing.T) {
	ctx := t.Context()
	old := "2026-01-01T00:00:00Z"
	stamp := time.Date(2026, 2, 1, 12, 30, 45, 600_000_000, time.FixedZone("x", 3600))
	want := "2026-02-01T11:30:45Z" // UTC, second precision: the column's format

	type tc struct {
		name, status, access, revoked string
		at                            time.Time
		moved                         bool
		access2                       string // access_ok_at after; "" = unchanged
	}
	cases := []tc{
		{name: "moves forward", status: "ok", access: old, at: stamp, moved: true, access2: want},
		{name: "empty clock takes the stamp", status: "error", at: stamp, moved: true, access2: want},
		{name: "never backward", status: "ok", access: "2026-03-01T00:00:00Z", at: stamp},
		{name: "equal is no move", status: "ok", access: want, at: stamp},
		{name: "purged refused", status: "purged", access: old, at: stamp},
		{name: "removed refused", status: "removed", access: old, at: stamp},
		{name: "revoked refused", status: "revoked", access: old, revoked: "2026-01-02T00:00:00Z", at: stamp},
		{name: "revoked status without revoked_at refused", status: "revoked", access: old, at: stamp},
		{name: "live revoked_at under error refused", status: "error", access: old, revoked: "2026-01-02T00:00:00Z", at: stamp},
		{name: "revocation equal to access is live", status: "error", access: old, revoked: old, at: stamp},
		{name: "revocation older than access is over", status: "error", access: "2026-01-03T00:00:00Z", revoked: "2026-01-02T00:00:00Z", at: stamp, moved: true, access2: want},
		{name: "zero stamp is no evidence", status: "ok", access: old},
	}
	for _, s := range accessSources {
		for _, c := range cases {
			t.Run(s.source+"/"+c.name, func(t *testing.T) {
				d := OpenTestDB(t)
				seedAccessAccounts(t, d)
				if _, err := d.Exec(`UPDATE `+s.table+` SET status = ?, access_ok_at = ?, revoked_at = ? WHERE id = 1`, c.status, c.access, c.revoked); err != nil {
					t.Fatal(err)
				}
				moved, err := ApplyPeerAccessStamp(ctx, d, s.source, 1, c.at)
				if err != nil {
					t.Fatal(err)
				}
				got := readAccess(t, d, s.table, 1)
				wantAccess := c.access
				if c.access2 != "" {
					wantAccess = c.access2
				}
				if moved != c.moved || got.AccessOKAt != wantAccess || got.RevokedAt != c.revoked || got.Status != c.status {
					t.Fatalf("moved %v (want %v), row %+v, want access_ok_at %q", moved, c.moved, got, wantAccess)
				}
			})
		}
	}
}

func TestApplyPeerAccessStampCappedAtNow(t *testing.T) {
	d := OpenTestDB(t)
	seedAccessAccounts(t, d)
	if _, err := ApplyPeerAccessStamp(t.Context(), d, "slack", 1, time.Now().Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, err := time.Parse(time.RFC3339, readAccess(t, d, "slack_accounts", 1).AccessOKAt)
	if err != nil {
		t.Fatal(err)
	}
	if got.After(time.Now().Add(time.Second)) {
		t.Fatalf("a stamp from the future must be capped at now, got %s", got)
	}
}

func TestApplyPeerAccessStampErrors(t *testing.T) {
	d := OpenTestDB(t)
	if _, err := ApplyPeerAccessStamp(t.Context(), d, "imap", 1, time.Now()); !errors.Is(err, ErrUnknownAccountSource) {
		t.Fatalf("unknown source: %v", err)
	}
	moved, err := ApplyPeerAccessStamp(t.Context(), d, "jira", 42, time.Now())
	if err != nil || moved {
		t.Fatalf("a missing row is no error and no move: %v %v", moved, err)
	}
}
