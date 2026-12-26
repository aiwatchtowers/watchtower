package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/calendar"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/gmail"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/secretstore/secretstoretest"
)

// Tests of the Google token lock's writers beside the login (#2559 review
// round 1): the early purge check of a row named or found by the grant,
// `google remove` and logout under the lock, the new-row rollback, a stop
// while a grant waits for the lock, and the legacy token migration.

// duringGoogleConsent runs fn once the consent of the harness's stubbed
// sign-in is open, then answers it with token access.
func duringGoogleConsent(t *testing.T, access string, fn func()) {
	t.Helper()
	orig := googleOAuthLogin
	t.Cleanup(func() { googleOAuthLogin = orig })
	googleOAuthLogin = func(context.Context, calendar.GoogleOAuthConfig, io.Writer, ...calendar.LoginOptions) (*calendar.OAuthToken, error) {
		fn()
		return &calendar.OAuthToken{AccessToken: access, RefreshToken: access + "-refresh",
			Scope: calendar.ScopeCalendarReadonly + " " + gmail.ScopeGmailReadonly}, nil
	}
}

// lastResult is the result line a --json command printed last.
func lastResult(t *testing.T, out string) companyCheckResult {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var res companyCheckResult
	require.NoError(t, json.Unmarshal([]byte(lines[len(lines)-1]), &res), out)
	return res
}

// holdGoogleTokenLock takes account id's token lock as another process
// would and returns its release.
func holdGoogleTokenLock(t *testing.T, workspaceDir string, id int64) func() {
	t.Helper()
	unlock, ok, err := fsutil.TryLockFile(filepath.Join(workspaceDir, fmt.Sprintf("google_token_%d.json.lock", id)))
	require.NoError(t, err)
	require.True(t, ok)
	t.Cleanup(unlock)
	return unlock
}

// doneCtx is a context already cancelled: a lock wait under it fails at
// once instead of waiting.
func doneCtx() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// A: `google add --client-id --account N` checks the named row before the
// consent opens. A purge that starts and runs to its end during the consent,
// after which a newer login revived the row, refuses this stale grant under
// the lock before it saves: the newer token and the ok row stay.
func TestGoogleAddClientIDAccount_PurgeDoneDuringConsentRefusedNewerKept(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	policytest.Set(t, nil)
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "bob@example.org", GmailEnabled: true, CalendarEnabled: true})
	require.NoError(t, err)
	store := calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id)
	// The first check is moved before the purge, which is backdated to
	// before now: the clock alone (a same-second tie) cannot refuse it.
	onLoginPurgeCheckAt(t, "google", id, 1, func(string) string { return earlierCheck })
	duringGoogleConsent(t, "stale", func() {
		startAndFinishPurge(t, h.database, h.cfg.WorkspaceDir(), "google", id)
		backdatePurge(t, h.database, "google", id)
		// A newer login revives the purged row meanwhile.
		require.NoError(t, store.Save(&calendar.OAuthToken{AccessToken: "newer", RefreshToken: "r"}))
		require.NoError(t, h.database.SetGoogleAccountLoginOK(id, "", "bob@example.org", true, true))
	})
	c, out := cmdWithFlags(t, googleAddCmd, map[string]string{
		"client-id": ownClientID, "client-secret-stdin": "true", "gmail": "true", "calendar": "true", "json": "true",
		"account": strconv.FormatInt(id, 10),
	})
	c.SetIn(strings.NewReader("own-secret\n"))

	require.NoError(t, runGoogleAdd(c, nil), out.String())
	res := lastResult(t, out.String())
	assert.Equal(t, checkRejected, res.Result)
	assert.Equal(t, "purge_running", res.Code)
	tok, err := store.Load()
	require.NoError(t, err, "the newer login's token stays")
	assert.Equal(t, "newer", tok.AccessToken)
	assert.Equal(t, "ok", rowStatus(t, h.database, "google_accounts", id))
}

// A: a row found only by the grant's address (`company check google`) holds
// every purge that started since the consent opened: one that runs to its
// end during the consent refuses the grant before anything is written.
func TestCompanyCheckGoogle_PurgeDoneDuringConsentRefused(t *testing.T) {
	h := newGoogleAddHarness(t, "a@example.com")
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true, GmailEnabled: true})
	require.NoError(t, err)
	// The consent opened before the purge, which is backdated to before
	// now: the clock alone (a same-second tie) cannot refuse it.
	orig := googleConsentOpened
	t.Cleanup(func() { googleConsentOpened = orig })
	googleConsentOpened = func() string { return earlierCheck }
	duringGoogleConsent(t, "a", func() {
		startAndFinishPurge(t, h.database, h.cfg.WorkspaceDir(), "google", id)
		backdatePurge(t, h.database, "google", id)
	})

	res := runSignInCheck(t, h.cfg, h.database, "google", companyCheckInput{Company: "Acme", Google: checkGoogleBlock()}, false, "")

	assert.Equal(t, checkRejected, res.Result)
	assert.Equal(t, "purge_running", res.Code)
	assert.False(t, secretstoretest.Has(t, calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id)), "no token written")
	assert.Equal(t, "purged", rowStatus(t, h.database, "google_accounts", id))
}

// B: `google remove` landing while a Re-login's consent is open: the login
// finds the row gone under the lock and writes nothing.
func TestGoogleLoginRowRemovedDuringConsent_WritesNothing(t *testing.T) {
	h, id, _ := googleReloginEnv(t, db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true, GmailEnabled: true})
	duringGoogleConsent(t, "a", func() {
		_, err := removeGoogleAccount(context.Background(), h.cfg, h.database, id, io.Discard)
		require.NoError(t, err)
	})
	cmd, _ := cmdWithFlags(t, googleLoginCmd, nil)

	err := connectGoogleAccount(cmd, h.cfg, h.database, id, true, true, false)
	require.ErrorIs(t, err, errGoogleAccountGone)
	assert.False(t, secretstoretest.Has(t, calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id)), "no token for the removed id")
	assert.False(t, secretstoretest.Has(t, calendar.NewCredentialStore(h.cfg.WorkspaceDir(), id)), "no credentials for the removed id")
	_, err = h.database.GetGoogleAccount(id)
	require.Error(t, err, "the row stays removed")
}

// googleFilesOf lists the workspace's per-account Google sign-in files.
func googleFilesOf(t *testing.T, workspaceDir string) []string {
	t.Helper()
	var files []string
	for _, pattern := range []string{"google_token_*.json", "google_credentials_*.json"} {
		m, err := filepath.Glob(filepath.Join(workspaceDir, pattern))
		require.NoError(t, err)
		files = append(files, m...)
	}
	return files
}

// failGoogleLoginOK makes every ok write on google_accounts fail, as a lock
// timeout would (a persistent trigger: the pool may run the write on
// another connection than a TEMP trigger's).
func failGoogleLoginOK(t *testing.T, database *db.DB) {
	t.Helper()
	_, err := database.Exec(`CREATE TRIGGER fail_google_login_ok BEFORE UPDATE OF access_ok_at ON google_accounts
		BEGIN SELECT RAISE(ABORT, 'database is locked'); END`)
	require.NoError(t, err)
}

// C: a new row (`google add --company`) whose ok write fails is rolled back
// in the lock hold with what its login saved: no row, no token, no
// credentials file.
func TestGoogleNewRowOKWriteFails_RolledBackNoFiles(t *testing.T) {
	h := newGoogleAddHarness(t, "a@example.com")
	saveCompany(t, h.cfg.WorkspaceDir(), companySample("Acme"))
	failGoogleLoginOK(t, h.database)
	cmd, out := cmdWithFlags(t, googleAddCmd, map[string]string{"company": "acme", "gmail": "true", "calendar": "true"})

	require.Error(t, runGoogleAdd(cmd, nil), out.String())
	accounts, err := h.database.ListGoogleAccounts()
	require.NoError(t, err)
	assert.Empty(t, accounts, "the new row is rolled back")
	assert.Empty(t, googleFilesOf(t, h.cfg.WorkspaceDir()), "no sign-in file left")
}

// C: a new row that something else confirmed meanwhile (its access_ok_at
// written) is not the creator's to roll back when the creator's ok write
// fails: the row stays.
func TestGoogleNewRowTouchedMeanwhile_NotRolledBack(t *testing.T) {
	h := newGoogleAddHarness(t, "a@example.com")
	saveCompany(t, h.cfg.WorkspaceDir(), companySample("Acme"))
	orig := afterLoginPurgeCheck
	t.Cleanup(func() { afterLoginPurgeCheck = orig })
	afterLoginPurgeCheck = func(source string, id int64, checkedAt string) string {
		if source == "google" {
			_, err := h.database.Exec(`UPDATE google_accounts SET access_ok_at = '2026-06-01T00:00:00Z' WHERE id = ?`, id)
			require.NoError(t, err)
			failGoogleLoginOK(t, h.database)
		}
		return checkedAt
	}
	cmd, out := cmdWithFlags(t, googleAddCmd, map[string]string{"company": "acme", "gmail": "true", "calendar": "true"})

	require.Error(t, runGoogleAdd(cmd, nil), out.String())
	accounts, err := h.database.ListGoogleAccounts()
	require.NoError(t, err)
	assert.Len(t, accounts, 1, "a row another writer confirmed stays")
}

// C1 (#2559 review): a new row whose consent fails is rolled back only while
// nothing else used it — another login that confirmed the row during the
// failing consent keeps the row and its token.
func TestGoogleNewRowConsentFails_AnotherLoginsConfirmedRowStays(t *testing.T) {
	h := newGoogleAddHarness(t, "a@example.com")
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{})
	require.NoError(t, err)
	calls := 0
	googleOAuthLogin = func(context.Context, calendar.GoogleOAuthConfig, io.Writer, ...calendar.LoginOptions) (*calendar.OAuthToken, error) {
		calls++
		if calls == 1 {
			// The other login runs whole while this consent is open.
			other, _ := cmdWithFlags(t, googleLoginCmd, nil)
			require.NoError(t, connectGoogleAccount(other, h.cfg, h.database, id, true, true, false))
			return nil, errors.New("consent closed")
		}
		return &calendar.OAuthToken{AccessToken: "other", RefreshToken: "other-refresh",
			Scope: calendar.ScopeCalendarReadonly + " " + gmail.ScopeGmailReadonly}, nil
	}
	cmd, _ := cmdWithFlags(t, googleLoginCmd, nil)

	_, _, err = googleLoginConsent(cmd, h.cfg, h.database, id, calendar.GoogleOAuthConfig{}, nil, true, false, true)
	require.Error(t, err)
	var okAt string
	require.NoError(t, h.database.QueryRow(`SELECT access_ok_at FROM google_accounts WHERE id = ?`, id).Scan(&okAt),
		"the row another login confirmed stays")
	assert.NotEmpty(t, okAt)
	tok, err := calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id).Load()
	require.NoError(t, err, "the other login's token stays")
	assert.Equal(t, "other", tok.AccessToken)
}

// C4 (#2559 review): service coverage is checked again in the lock hold. A
// login that turns Calendar on (with its broader token) after a Gmail-only
// grant's checks and before its locked save refuses the grant
// (grant_too_narrow); the broader token and calendar_enabled stay.
func TestCompanyCheckGoogle_CalendarEnabledBeforeLockedSave_TooNarrow(t *testing.T) {
	h := newGoogleAddHarness(t, "a@example.com")
	googleOAuthLogin = func(context.Context, calendar.GoogleOAuthConfig, io.Writer, ...calendar.LoginOptions) (*calendar.OAuthToken, error) {
		return &calendar.OAuthToken{AccessToken: "gmail-only", RefreshToken: "gmail-only-refresh", Scope: gmail.ScopeGmailReadonly}, nil
	}
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", GmailEnabled: true})
	require.NoError(t, err)
	store := calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id)
	// Check 2 is the last one before the lock.
	onLoginPurgeCheck(t, "google", id, 2, func() {
		require.NoError(t, store.Save(&calendar.OAuthToken{AccessToken: "broad", RefreshToken: "broad-refresh"}))
		_, err := h.database.Exec(`UPDATE google_accounts SET calendar_enabled = 1 WHERE id = ?`, id)
		require.NoError(t, err)
	})

	res := runSignInCheck(t, h.cfg, h.database, "google", companyCheckInput{Company: "Acme", Google: checkGoogleBlock()}, false, "")

	assert.Equal(t, checkRejected, res.Result)
	assert.Equal(t, "grant_too_narrow", res.Code)
	tok, err := store.Load()
	require.NoError(t, err)
	assert.Equal(t, "broad", tok.AccessToken, "the broader token stays")
	acct, err := h.database.GetGoogleAccount(id)
	require.NoError(t, err)
	assert.True(t, acct.CalendarEnabled, "calendar_enabled stays")
	assert.True(t, acct.GmailEnabled)
}

// C6 (#2559 review): a caller whose earlier lookup found no row passes no
// since; the row of the grant's address found by the second lookup still
// holds every purge started since the consent opened (grant.since) — one
// that started and finished in between refuses the grant.
func TestRecordGoogleCompanyGrant_NoSinceFallsBackToConsentClock(t *testing.T) {
	h := newGoogleAddHarness(t, "a@example.com")
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true, GmailEnabled: true})
	require.NoError(t, err)
	_, err = h.database.Exec(`INSERT INTO account_purges (source, account_id, reason, due_at, state, started_at, finished_at)
		VALUES ('google', ?, 'lease', '2026-01-01T00:00:00Z', 'done', '2026-01-01T00:00:00Z', '2026-01-01T00:00:01Z')`, id)
	require.NoError(t, err)
	grant := googleCompanyGrant{
		cfg:   calendar.GoogleOAuthConfig{ClientID: ownClientID},
		token: &calendar.OAuthToken{AccessToken: "new", RefreshToken: "new-refresh"},
		since: earlierCheck,
		result: googleConnectResult{wantCalendar: true, wantGmail: true, calEnabled: true, gmEnabled: true,
			email: "a@example.com"},
	}
	cmd, _ := cmdWithFlags(t, companyCheckCmd, nil)

	_, err = recordGoogleCompanyGrant(cmd, h.cfg, h.database, grant, "acme", "", 0, false, "")
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.False(t, secretstoretest.Has(t, calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id)), "nothing saved")
}

// logoutCmd is a command for disconnectGoogleService under ctx.
func logoutCmd(t *testing.T, ctx context.Context) *cobra.Command {
	t.Helper()
	cmd, _ := cmdWithFlags(t, googleLoginCmd, nil)
	cmd.SetContext(ctx)
	return cmd
}

// D: a logout cannot land inside a login's lock hold (between its save and
// its ok): tried there it fails and changes nothing, and the login lands
// whole. A logout after it turns the service off with its token; a login
// after that turns it back on with a token — never ok, on and tokenless.
func TestGoogleLogoutAndLogin_OneLockHoldEach(t *testing.T) {
	h, id, next := googleReloginEnv(t, db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true})
	store := calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id)
	var logoutErr error
	onLoginPurgeCheck(t, "google", id, 2, func() {
		_, logoutErr = disconnectGoogleService(logoutCmd(t, doneCtx()), h.cfg, h.database, "calendar")
	})
	cmd, _ := cmdWithFlags(t, googleLoginCmd, nil)
	require.NoError(t, connectGoogleAccount(cmd, h.cfg, h.database, id, true, false, false))
	require.Error(t, logoutErr, "the logout waits for the login's hold")
	acct, err := h.database.GetGoogleAccount(id)
	require.NoError(t, err)
	assert.True(t, acct.CalendarEnabled)
	assert.True(t, secretstoretest.Has(t, store))

	_, err = disconnectGoogleService(logoutCmd(t, context.Background()), h.cfg, h.database, "calendar")
	require.NoError(t, err)
	acct, err = h.database.GetGoogleAccount(id)
	require.NoError(t, err)
	assert.False(t, acct.CalendarEnabled)
	assert.False(t, secretstoretest.Has(t, store), "the logout took the login's token")

	*next = "again"
	cmd, _ = cmdWithFlags(t, googleLoginCmd, nil)
	require.NoError(t, connectGoogleAccount(cmd, h.cfg, h.database, id, true, false, false))
	acct, err = h.database.GetGoogleAccount(id)
	require.NoError(t, err)
	assert.True(t, acct.CalendarEnabled)
	tok, err := store.Load()
	require.NoError(t, err)
	assert.Equal(t, "again", tok.AccessToken)
}

// E: `google remove` and a logout fail closed while another process (a
// login) holds the account's token lock: nothing changes — row, flags and
// files stay — and once the lock is free they succeed.
func TestGoogleRemoveAndLogout_FailClosedWhileTokenLockHeld(t *testing.T) {
	setup := func(t *testing.T) (*googleAddHarness, int64, *calendar.TokenStore) {
		h := newGoogleAddHarness(t, "a@example.com")
		id, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true})
		require.NoError(t, err)
		store := calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id)
		// No refresh token: nothing is revoked at Google.
		require.NoError(t, store.Save(&calendar.OAuthToken{AccessToken: "a"}))
		require.NoError(t, calendar.NewCredentialStore(h.cfg.WorkspaceDir(), id).Save(&calendar.Credentials{ClientID: "c", ClientSecret: "s"}))
		return h, id, store
	}
	t.Run("remove", func(t *testing.T) {
		h, id, store := setup(t)
		unlock := holdGoogleTokenLock(t, h.cfg.WorkspaceDir(), id)
		_, err := removeGoogleAccount(doneCtx(), h.cfg, h.database, id, io.Discard)
		require.Error(t, err)
		_, err = h.database.GetGoogleAccount(id)
		require.NoError(t, err, "the row stays")
		assert.True(t, secretstoretest.Has(t, store))
		assert.True(t, secretstoretest.Has(t, calendar.NewCredentialStore(h.cfg.WorkspaceDir(), id)))

		unlock()
		_, err = removeGoogleAccount(context.Background(), h.cfg, h.database, id, io.Discard)
		require.NoError(t, err)
		_, err = h.database.GetGoogleAccount(id)
		require.Error(t, err, "removed")
		assert.Empty(t, googleFilesOf(t, h.cfg.WorkspaceDir()))
	})
	t.Run("logout", func(t *testing.T) {
		h, id, store := setup(t)
		unlock := holdGoogleTokenLock(t, h.cfg.WorkspaceDir(), id)
		_, err := disconnectGoogleService(logoutCmd(t, doneCtx()), h.cfg, h.database, "calendar")
		require.Error(t, err)
		acct, err := h.database.GetGoogleAccount(id)
		require.NoError(t, err)
		assert.True(t, acct.CalendarEnabled, "the flag stays")
		assert.True(t, secretstoretest.Has(t, store))

		unlock()
		_, err = disconnectGoogleService(logoutCmd(t, context.Background()), h.cfg, h.database, "calendar")
		require.NoError(t, err)
		acct, err = h.database.GetGoogleAccount(id)
		require.NoError(t, err)
		assert.False(t, acct.CalendarEnabled)
		assert.False(t, secretstoretest.Has(t, store))
	})
}

// F: a stop that lands while the grant waits for the row's token lock
// (another process holds it) is the `cancelled` result line, for `company
// check google` and for `google add --client-id --json`.
func TestGoogleGrantStoppedWaitingForTokenLock_IsCancelledResult(t *testing.T) {
	setup := func(t *testing.T) (*googleAddHarness, int64, context.Context) {
		h := newGoogleAddHarness(t, "a@example.com")
		policytest.Set(t, nil)
		id, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true, GmailEnabled: true})
		require.NoError(t, err)
		holdGoogleTokenLock(t, h.cfg.WorkspaceDir(), id)
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		// The second check comes after the last stop check, right before
		// the lock: the stop lands while the grant waits for it.
		onLoginPurgeCheck(t, "google", id, 2, cancel)
		return h, id, ctx
	}
	t.Run("company check", func(t *testing.T) {
		h, id, ctx := setup(t)
		cmd, _ := cmdWithFlags(t, companyCheckCmd, nil)
		cmd.SetContext(ctx)
		res, err := signInCheckCompany(cmd, h.cfg, h.database, "google", companyCheckInput{Company: "Acme", Google: checkGoogleBlock()}, false, "")
		require.NoError(t, err)
		assert.Equal(t, checkCancelled, res.Result)
		assert.False(t, secretstoretest.Has(t, calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id)))
	})
	t.Run("own project json", func(t *testing.T) {
		h, id, ctx := setup(t)
		c, out := cmdWithFlags(t, googleAddCmd, map[string]string{
			"client-id": ownClientID, "client-secret-stdin": "true", "gmail": "true", "calendar": "true", "json": "true",
		})
		c.SetIn(strings.NewReader("own-secret\n"))
		c.SetContext(ctx)
		require.NoError(t, runGoogleAdd(c, nil), out.String())
		assert.Equal(t, checkCancelled, lastResult(t, out.String()).Result)
		assert.False(t, secretstoretest.Has(t, calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id)))
	})
}

// H: the legacy token migration never lands a token on an account the
// purge holds (purged, or a purge running): the legacy file stays where it
// is and the account gets no token. An account not held gets it.
func TestEnsureLegacyGoogleAccount_NotOntoAHeldAccount(t *testing.T) {
	setup := func(t *testing.T) (*legacyEnv, int64) {
		stubGoogleAccountEmailFetcher(t, noEmailFetcher)
		t.Setenv("HOME", t.TempDir())
		c := &legacyEnv{database: db.OpenTestDB(t)}
		c.cfg.ActiveWorkspace = "test"
		id, err := c.database.CreateGoogleAccount(db.GoogleAccount{CalendarEnabled: true})
		require.NoError(t, err)
		require.NoError(t, writeLegacyToken(calendar.LegacyTokenFile(c.cfg.WorkspaceDir()), "r"))
		return c, id
	}
	for name, hold := range map[string]func(t *testing.T, c *legacyEnv, id int64){
		"purged": func(t *testing.T, c *legacyEnv, id int64) {
			_, err := c.database.Exec(`UPDATE google_accounts SET status = 'purged' WHERE id = ?`, id)
			require.NoError(t, err)
		},
		"purge running": func(t *testing.T, c *legacyEnv, id int64) { startRunningPurge(t, c.database, "google", id) },
	} {
		t.Run(name, func(t *testing.T) {
			c, id := setup(t)
			hold(t, c, id)
			got, err := ensureLegacyGoogleAccount(context.Background(), &c.cfg, c.database, quietTestLogger())
			require.NoError(t, err)
			assert.Equal(t, id, got)
			assert.False(t, secretstoretest.Has(t, calendar.NewAccountTokenStore(c.cfg.WorkspaceDir(), id)), "no token on a held account")
			assert.True(t, secretstoretest.Has(t, legacyFile(calendar.LegacyTokenFile(c.cfg.WorkspaceDir()))), "the legacy file stays")
		})
	}
	t.Run("not held", func(t *testing.T) {
		c, id := setup(t)
		_, err := ensureLegacyGoogleAccount(context.Background(), &c.cfg, c.database, quietTestLogger())
		require.NoError(t, err)
		tok, err := calendar.NewAccountTokenStore(c.cfg.WorkspaceDir(), id).Load()
		require.NoError(t, err)
		assert.Equal(t, "r", tok.RefreshToken)
	})
}

// The legacy migration counts a verify hold (a removed account whose purge
// failed its verify count with rows left) whatever the purge switch says:
// with the switch off the token still stays out of the held account. Access
// confirmed after the failure releases it.
func TestEnsureLegacyGoogleAccount_NotOntoAVerifyHeldAccount(t *testing.T) {
	stubGoogleAccountEmailFetcher(t, noEmailFetcher)
	t.Setenv("HOME", t.TempDir())
	c := &legacyEnv{database: db.OpenTestDB(t)}
	c.cfg.ActiveWorkspace = "test"
	off := false
	c.cfg.Privacy.PurgeRevokedData = &off
	id, err := c.database.CreateGoogleAccount(db.GoogleAccount{CalendarEnabled: true})
	require.NoError(t, err)
	_, err = c.database.Exec(`UPDATE google_accounts SET status = 'removed' WHERE id = ?`, id)
	require.NoError(t, err)
	_, err = c.database.Exec(`INSERT INTO account_purges (source, account_id, reason, due_at, state, finished_at, error)
		VALUES ('google', ?, 'lease', '2026-01-01T00:00:00Z', 'failed', '2026-01-04T00:00:00Z', 'left: calendar_events=1')`, id)
	require.NoError(t, err)
	legacy := legacyFile(calendar.LegacyTokenFile(c.cfg.WorkspaceDir()))
	require.NoError(t, writeLegacyToken(string(legacy), "r"))
	account := calendar.NewAccountTokenStore(c.cfg.WorkspaceDir(), id)

	_, err = ensureLegacyGoogleAccount(context.Background(), &c.cfg, c.database, quietTestLogger())
	require.NoError(t, err)
	assert.False(t, secretstoretest.Has(t, account), "no token on a verify-held account, purge switch off")
	assert.True(t, secretstoretest.Has(t, legacy), "the legacy file stays")

	require.NoError(t, c.database.MarkAccountAccessOK("google", id))
	_, err = ensureLegacyGoogleAccount(context.Background(), &c.cfg, c.database, quietTestLogger())
	require.NoError(t, err)
	assert.True(t, secretstoretest.Has(t, account), "access after the failure releases the hold")
}

// The legacy migration waits for the account's token lock: held by another
// process, a done context fails the move and nothing moves.
func TestEnsureLegacyGoogleAccount_HeldTokenLockMovesNothing(t *testing.T) {
	stubGoogleAccountEmailFetcher(t, noEmailFetcher)
	t.Setenv("HOME", t.TempDir())
	c := &legacyEnv{database: db.OpenTestDB(t)}
	c.cfg.ActiveWorkspace = "test"
	id, err := c.database.CreateGoogleAccount(db.GoogleAccount{CalendarEnabled: true})
	require.NoError(t, err)
	legacy := legacyFile(calendar.LegacyTokenFile(c.cfg.WorkspaceDir()))
	require.NoError(t, writeLegacyToken(string(legacy), "r"))
	holdGoogleTokenLock(t, c.cfg.WorkspaceDir(), id)

	_, err = ensureLegacyGoogleAccount(doneCtx(), &c.cfg, c.database, quietTestLogger())
	require.ErrorContains(t, err, "locking the google_token sign-in", "the move fails at the held lock")
	assert.False(t, secretstoretest.Has(t, calendar.NewAccountTokenStore(c.cfg.WorkspaceDir(), id)), "nothing moved")
	assert.True(t, secretstoretest.Has(t, legacy), "the legacy file stays")
}

// legacyEnv is a workspace and database for the legacy migration tests.
type legacyEnv struct {
	cfg      config.Config
	database *db.DB
}

// A row removed (`google remove`) after the grant's checks and before its
// lock hold is a rejected result line with its own code (account_gone) and
// the reason in its message, which the Desktop shows — for `company check google`.
func TestCompanyCheckGoogle_RowRemovedBeforeLockIsAResult(t *testing.T) {
	h := newGoogleAddHarness(t, "a@example.com")
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true, GmailEnabled: true})
	require.NoError(t, err)
	onLoginPurgeCheck(t, "google", id, 2, func() {
		_, err := removeGoogleAccount(context.Background(), h.cfg, h.database, id, io.Discard)
		require.NoError(t, err)
	})

	res := runSignInCheck(t, h.cfg, h.database, "google", companyCheckInput{Company: "Acme", Google: checkGoogleBlock()}, false, "")

	assert.Equal(t, checkRejected, res.Result)
	assert.Equal(t, "account_gone", res.Code)
	assert.Contains(t, res.Message, "removed during the sign-in")
	assert.False(t, secretstoretest.Has(t, calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id)), "nothing written")
}

// A row the grant matched by its address and that `google remove` deletes
// right after the grant's first check is not replaced by a new row: the
// grant is refused (rejected, account_gone) and nothing is written — for
// `company check google` and `google add --client-id --json`.
func TestGoogleGrantMatchedRowRemovedAfterFirstCheck_Refused(t *testing.T) {
	setup := func(t *testing.T) (*googleAddHarness, int64) {
		h := newGoogleAddHarness(t, "a@example.com")
		policytest.Set(t, nil)
		id, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true, GmailEnabled: true})
		require.NoError(t, err)
		onLoginPurgeCheck(t, "google", id, 1, func() {
			_, err := removeGoogleAccount(context.Background(), h.cfg, h.database, id, io.Discard)
			require.NoError(t, err)
		})
		return h, id
	}
	nothingWritten := func(t *testing.T, h *googleAddHarness) {
		t.Helper()
		accounts, err := h.database.ListGoogleAccounts()
		require.NoError(t, err)
		assert.Empty(t, accounts, "the removal stands: no new row")
		assert.Empty(t, googleFilesOf(t, h.cfg.WorkspaceDir()))
	}
	t.Run("company check", func(t *testing.T) {
		h, _ := setup(t)
		res := runSignInCheck(t, h.cfg, h.database, "google", companyCheckInput{Company: "Acme", Google: checkGoogleBlock()}, false, "")
		assert.Equal(t, checkRejected, res.Result)
		assert.Equal(t, "account_gone", res.Code)
		assert.Contains(t, res.Message, "removed during the sign-in")
		nothingWritten(t, h)
	})
	t.Run("own project json", func(t *testing.T) {
		h, _ := setup(t)
		res, err := ownGoogleJSONResult(t)
		require.NoError(t, err)
		assert.Equal(t, checkRejected, res.Result)
		assert.Equal(t, "account_gone", res.Code)
		assert.Contains(t, res.Message, "removed during the sign-in")
		nothingWritten(t, h)
	})
}

// `google add --client-id --account N --json` whose named row is removed
// during the consent answers a rejected result line, not a command error.
func TestGoogleAddClientIDAccountJSON_RowRemovedDuringConsentIsAResult(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	policytest.Set(t, nil)
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "bob@example.org", GmailEnabled: true, CalendarEnabled: true})
	require.NoError(t, err)
	duringGoogleConsent(t, "a", func() {
		_, err := removeGoogleAccount(context.Background(), h.cfg, h.database, id, io.Discard)
		require.NoError(t, err)
	})
	c, out := cmdWithFlags(t, googleAddCmd, map[string]string{
		"client-id": ownClientID, "client-secret-stdin": "true", "gmail": "true", "calendar": "true", "json": "true",
		"account": strconv.FormatInt(id, 10),
	})
	c.SetIn(strings.NewReader("own-secret\n"))

	require.NoError(t, runGoogleAdd(c, nil), out.String())
	res := lastResult(t, out.String())
	assert.Equal(t, checkRejected, res.Result)
	assert.Equal(t, "account_gone", res.Code)
	assert.Contains(t, res.Message, "removed during the sign-in")
	assert.Empty(t, googleFilesOf(t, h.cfg.WorkspaceDir()))
}

// A new row's rollback whose conditional delete fails (busy) under the
// token lock still deletes this login's token and credentials files: the
// row stays unconfirmed with no token and asks for a login.
func TestGoogleNewRowRollbackDeleteFails_FilesStillGo(t *testing.T) {
	h := newGoogleAddHarness(t, "a@example.com")
	saveCompany(t, h.cfg.WorkspaceDir(), companySample("Acme"))
	failGoogleLoginOK(t, h.database)
	_, err := h.database.Exec(`CREATE TRIGGER fail_google_delete BEFORE DELETE ON google_accounts
		BEGIN SELECT RAISE(ABORT, 'database is locked'); END`)
	require.NoError(t, err)
	cmd, out := cmdWithFlags(t, googleAddCmd, map[string]string{"company": "acme", "gmail": "true", "calendar": "true"})

	require.Error(t, runGoogleAdd(cmd, nil), out.String())
	assert.Empty(t, googleFilesOf(t, h.cfg.WorkspaceDir()), "the login's files go")
	accounts, err := h.database.ListGoogleAccounts()
	require.NoError(t, err)
	require.Len(t, accounts, 1, "the row the delete could not remove stays")
	var okAt string
	require.NoError(t, h.database.QueryRow(`SELECT access_ok_at FROM google_accounts WHERE id = ?`, accounts[0].ID).Scan(&okAt))
	assert.Empty(t, okAt, "unconfirmed")
}

// A row the grant matched by its address that signs in as another address
// right after the grant's first check (a concurrent `google login
// --account`) is not "removed": the grant is the other-login refusal and
// nothing is written.
func TestCompanyCheckGoogle_MatchedRowChangedAddress_OtherLogin(t *testing.T) {
	h := newGoogleAddHarness(t, "a@example.com")
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true, GmailEnabled: true})
	require.NoError(t, err)
	onLoginPurgeCheck(t, "google", id, 1, func() {
		_, err := h.database.Exec(`UPDATE google_accounts SET email = 'b@example.com' WHERE id = ?`, id)
		require.NoError(t, err)
	})

	res := runSignInCheck(t, h.cfg, h.database, "google", companyCheckInput{Company: "Acme", Google: checkGoogleBlock()}, false, "")

	assert.Equal(t, checkRejected, res.Result)
	assert.Equal(t, "other_login", res.Code)
	accounts, err := h.database.ListGoogleAccounts()
	require.NoError(t, err)
	assert.Len(t, accounts, 1, "no new row")
	assert.Empty(t, googleFilesOf(t, h.cfg.WorkspaceDir()))
}

// A new row's rollback whose delete fails while a fresh read shows the row
// confirmed keeps the login's files: the failed delete proved nothing.
func TestGoogleNewRowRollbackDeleteFails_ConfirmedRowKeepsFiles(t *testing.T) {
	h := newGoogleAddHarness(t, "a@example.com")
	saveCompany(t, h.cfg.WorkspaceDir(), companySample("Acme"))
	failGoogleLoginOK(t, h.database)
	orig := deleteUnconfirmedGoogleAccount
	t.Cleanup(func() { deleteUnconfirmedGoogleAccount = orig })
	deleteUnconfirmedGoogleAccount = func(d *db.DB, id int64) (bool, error) {
		// Confirmed by another writer, and the delete fails busy.
		_, err := d.Exec(`DROP TRIGGER fail_google_login_ok`)
		require.NoError(t, err)
		_, err = d.Exec(`UPDATE google_accounts SET access_ok_at = '2026-06-01T00:00:00Z' WHERE id = ?`, id)
		require.NoError(t, err)
		return false, errors.New("database is locked")
	}
	cmd, out := cmdWithFlags(t, googleAddCmd, map[string]string{"company": "acme", "gmail": "true", "calendar": "true"})

	require.Error(t, runGoogleAdd(cmd, nil), out.String())
	accounts, err := h.database.ListGoogleAccounts()
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	assert.True(t, secretstoretest.Has(t, calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), accounts[0].ID)), "the token stays")
	assert.True(t, secretstoretest.Has(t, calendar.NewCredentialStore(h.cfg.WorkspaceDir(), accounts[0].ID)), "the credentials stay")
}

// The row's identity is decided under the token lock, right before the
// save: a concurrent `google login --account` that moved the matched row to
// another address after every check before the lock (here, at the grant's
// locked purge check) refuses the stale grant as other_login, and that
// login's address and token stay.
func TestCompanyCheckGoogle_AddressChangedBeforeLockedSave_OtherLoginNewerKept(t *testing.T) {
	h := newGoogleAddHarness(t, "a@example.com")
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true, GmailEnabled: true})
	require.NoError(t, err)
	store := calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id)
	// Checks 1 and 2 are the grant's lookups before the lock; 3 is its
	// check in the lock hold.
	onLoginPurgeCheck(t, "google", id, 3, func() {
		_, err := h.database.Exec(`UPDATE google_accounts SET email = 'b@example.com' WHERE id = ?`, id)
		require.NoError(t, err)
		require.NoError(t, store.Save(&calendar.OAuthToken{AccessToken: "newer", RefreshToken: "r"}))
	})

	res := runSignInCheck(t, h.cfg, h.database, "google", companyCheckInput{Company: "Acme", Google: checkGoogleBlock()}, false, "")

	assert.Equal(t, checkRejected, res.Result)
	assert.Equal(t, "other_login", res.Code)
	tok, err := store.Load()
	require.NoError(t, err)
	assert.Equal(t, "newer", tok.AccessToken, "the newer login's token stays")
	acct, err := h.database.GetGoogleAccount(id)
	require.NoError(t, err)
	assert.Equal(t, "b@example.com", acct.Email, "the newer login's address stays")
}

// A row removed at that same last point before the save is the removed-row
// result line, not a command error, and nothing is written.
func TestCompanyCheckGoogle_RowRemovedBeforeLockedSave_IsAResult(t *testing.T) {
	h := newGoogleAddHarness(t, "a@example.com")
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true, GmailEnabled: true})
	require.NoError(t, err)
	onLoginPurgeCheck(t, "google", id, 3, func() {
		// The remove's own lock is held by the grant here: delete the row
		// as a remove that won the lock just before would have.
		require.NoError(t, h.database.DeleteGoogleAccount(id))
	})

	res := runSignInCheck(t, h.cfg, h.database, "google", companyCheckInput{Company: "Acme", Google: checkGoogleBlock()}, false, "")

	assert.Equal(t, checkRejected, res.Result)
	assert.Equal(t, "account_gone", res.Code)
	assert.Contains(t, res.Message, "removed during the sign-in")
	assert.Empty(t, googleFilesOf(t, h.cfg.WorkspaceDir()))
}

// Two rows of one address (an install can carry them, #2522): a grant
// matched to the first by its address lands on that row — the other row
// holding the address too is no refusal.
func TestCompanyCheckGoogle_DuplicateAddressRows_LandsOnMatchedRow(t *testing.T) {
	h := newGoogleAddHarness(t, "a@example.com")
	first, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true, GmailEnabled: true})
	require.NoError(t, err)
	second, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true, GmailEnabled: true})
	require.NoError(t, err)

	res := runSignInCheck(t, h.cfg, h.database, "google", companyCheckInput{Company: "Acme", Google: checkGoogleBlock()}, false, "")

	require.Equal(t, checkOK, res.Result, res.Message)
	assert.Equal(t, first, res.AccountID)
	assert.True(t, secretstoretest.Has(t, calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), first)), "landed on the first row")
	assert.False(t, secretstoretest.Has(t, calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), second)))
	accounts, err := h.database.ListGoogleAccounts()
	require.NoError(t, err)
	assert.Len(t, accounts, 2, "no row added")
}

// A row found by the grant's address must still hold that address under the
// lock: a concurrent `google login --account` that signed the row in to a
// Calendar-only account (clearing its address) after every check before the
// lock refuses the stale grant as other_login, and that login's token stays.
func TestCompanyCheckGoogle_AddressClearedBeforeLockedSave_OtherLoginNewerKept(t *testing.T) {
	h := newGoogleAddHarness(t, "a@example.com")
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true, GmailEnabled: true})
	require.NoError(t, err)
	store := calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id)
	onLoginPurgeCheck(t, "google", id, 3, func() {
		_, err := h.database.Exec(`UPDATE google_accounts SET email = '', gmail_enabled = 0 WHERE id = ?`, id)
		require.NoError(t, err)
		require.NoError(t, store.Save(&calendar.OAuthToken{AccessToken: "newer", RefreshToken: "r"}))
	})

	res := runSignInCheck(t, h.cfg, h.database, "google", companyCheckInput{Company: "Acme", Google: checkGoogleBlock()}, false, "")

	assert.Equal(t, checkRejected, res.Result)
	assert.Equal(t, "other_login", res.Code)
	tok, err := store.Load()
	require.NoError(t, err)
	assert.Equal(t, "newer", tok.AccessToken, "the newer login's token stays")
	acct, err := h.database.GetGoogleAccount(id)
	require.NoError(t, err)
	assert.Empty(t, acct.Email, "the newer login's row stays as it left it")
}

// Inside the hold the row's existence is checked before the purge check: a
// row removed (with a purge running on it) before the lock is the removed-row
// result line, not purge_running — the purge's ledger row outlives the row.
func TestCompanyCheckGoogle_RemovedRowWithRunningPurge_IsGone(t *testing.T) {
	h := newGoogleAddHarness(t, "a@example.com")
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true, GmailEnabled: true})
	require.NoError(t, err)
	// Check 2 is the last one before the lock.
	onLoginPurgeCheck(t, "google", id, 2, func() {
		startRunningPurge(t, h.database, "google", id)
		_, err := removeGoogleAccount(context.Background(), h.cfg, h.database, id, io.Discard)
		require.NoError(t, err)
	})

	res := runSignInCheck(t, h.cfg, h.database, "google", companyCheckInput{Company: "Acme", Google: checkGoogleBlock()}, false, "")

	assert.Equal(t, checkRejected, res.Result)
	assert.Equal(t, "account_gone", res.Code)
	assert.Contains(t, res.Message, "removed during the sign-in")
	assert.Empty(t, googleFilesOf(t, h.cfg.WorkspaceDir()))
}
