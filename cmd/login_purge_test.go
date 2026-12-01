package cmd

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/auth"
	"watchtower/internal/calendar"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/jira"
	"watchtower/internal/linear"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/purge"
	watchtowerslack "watchtower/internal/slack"
	"watchtower/internal/slackconnect"
)

// startRunningPurge gives the account a running purge. A lease row with a
// cutoff ahead of every access_ok_at starts whatever the account's status
// (purged aside), so the account row is left as the test made it.
func startRunningPurge(t *testing.T, database *db.DB, source string, id int64) {
	t.Helper()
	ok, err := database.ScheduleAccountPurge(source, id, "lease", "2026-10-24T12:00:00Z")
	require.NoError(t, err)
	require.True(t, ok)
	rows, err := database.ListAccountPurges(true)
	require.NoError(t, err)
	for _, r := range rows {
		if r.Source == source && r.AccountID == id {
			started, err := database.StartAccountPurge(r.ID, time.Now().Add(time.Hour), false)
			require.NoError(t, err)
			require.True(t, started)
		}
	}
}

// A login landing while the account's purge runs would write credentials
// the purge then deletes: it is refused and writes nothing.
func TestSlackLoginDuringPurge_Refused(t *testing.T) {
	stubSlackIdentityServer(t, "U0OWNER", "T0TEAM", "Acme Corp", "acme")
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test"}
	database := db.OpenTestDB(t)
	id, err := database.CreateSlackAccount(db.SlackAccount{})
	require.NoError(t, err)
	startRunningPurge(t, database, "slack", id)

	_, err = connectSlackAccount(context.Background(), cfg, database, id,
		&auth.OAuthResult{AccessToken: "xoxp-new"}, false, "", &bytes.Buffer{})
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.Contains(t, err.Error(), "watchtower accounts purges")
	assert.False(t, watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id).Exists())
	acct, err := database.GetSlackAccount(id)
	require.NoError(t, err)
	assert.Empty(t, acct.TeamID, "the row is not touched")
}

func TestGoogleLoginDuringPurge_Refused(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test"}
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700))
	database := db.OpenTestDB(t)
	id, err := database.CreateGoogleAccount(db.GoogleAccount{})
	require.NoError(t, err)
	startRunningPurge(t, database, "google", id)
	orig := googleOAuthLogin
	googleOAuthLogin = func(context.Context, calendar.GoogleOAuthConfig, io.Writer, ...calendar.LoginOptions) (*calendar.OAuthToken, error) {
		return &calendar.OAuthToken{AccessToken: "new", RefreshToken: "r"}, nil
	}
	t.Cleanup(func() { googleOAuthLogin = orig })

	cmd := &cobra.Command{}
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetContext(context.Background())
	_, _, err = loginAndSaveGoogleToken(cmd, cfg, database, id, calendar.GoogleOAuthConfig{}, false, nil, true, false, false)
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.False(t, calendar.NewAccountTokenStore(cfg.WorkspaceDir(), id).Exists())
}

func TestJiraLoginDuringPurge_Refused(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test"}
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700))
	database := db.OpenTestDB(t)
	id, err := database.CreateJiraAccount(db.JiraAccount{})
	require.NoError(t, err)
	startRunningPurge(t, database, "jira", id)

	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	_, err = connectJiraAccount(cmd, cfg, database, id, jira.JiraOAuthConfig{}, false, &jira.OAuthToken{AccessToken: "new"},
		jira.CloudResource{ID: "c1", URL: "https://acme.example.com", Name: "acme"}, false)
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.False(t, jira.NewTokenStore(cfg.WorkspaceDir(), id).Exists())
	acct, err := database.GetJiraAccount(id)
	require.NoError(t, err)
	assert.Empty(t, acct.CloudID, "the row is not touched")
}

func TestLinearLoginDuringPurge_Refused(t *testing.T) {
	cfg := linearTestEnv(t, &acmeViewer)
	database := db.OpenTestDB(t)
	id, _, err := connectLinearAccount(context.Background(), cfg, database, &linear.Token{AccessToken: "old"}, "", linearTie{})
	require.NoError(t, err)
	acct, err := database.GetLinearAccount(id)
	require.NoError(t, err)
	startRunningPurge(t, database, "linear", id)

	err = relinkLinearAccount(context.Background(), cfg, database, acct, &linear.Token{AccessToken: "fresh"}, nil)
	require.ErrorIs(t, err, errLoginDuringPurge)
	tok, err := linear.NewTokenStore(cfg.WorkspaceDir(), id).Load()
	require.NoError(t, err)
	assert.Equal(t, "old", tok.AccessToken, "the token is untouched")
}

// `linear add` of a removed workspace revives its account: refused too while
// that account's purge runs, and the scratch row is discarded.
func TestLinearAddDuringPurge_RevivalRefused(t *testing.T) {
	cfg := linearTestEnv(t, &acmeViewer)
	database := db.OpenTestDB(t)
	first, _, err := connectLinearAccount(context.Background(), cfg, database, &linear.Token{AccessToken: "a"}, "", linearTie{})
	require.NoError(t, err)
	require.NoError(t, linear.NewTokenStore(cfg.WorkspaceDir(), first).Delete())
	require.NoError(t, database.SetLinearAccountRemoved(first))
	startRunningPurge(t, database, "linear", first)

	_, _, err = connectLinearAccount(context.Background(), cfg, database, &linear.Token{AccessToken: "new"}, "", linearTie{})
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.False(t, linear.NewTokenStore(cfg.WorkspaceDir(), first).Exists())
	a, err := database.GetLinearAccount(first)
	require.NoError(t, err)
	assert.Equal(t, "removed", a.Status)
	accounts, err := database.ListLinearAccounts()
	require.NoError(t, err)
	require.Len(t, accounts, 2)
	assert.Equal(t, "removed", accounts[1].Status)
	assert.False(t, linear.NewTokenStore(cfg.WorkspaceDir(), accounts[1].ID).Exists())
}

// onLoginPurgeCheck runs fn right after the nth refuseLoginDuringPurge of
// the account that found no running purge: a purge starting (or running to
// its end) between the login's check and its ok write (#2521).
func onLoginPurgeCheck(t *testing.T, source string, id int64, nth int, fn func()) {
	t.Helper()
	orig := afterLoginPurgeCheck
	calls := 0
	afterLoginPurgeCheck = func(s string, a int64) {
		if s == source && a == id {
			if calls++; calls == nth {
				fn()
			}
		}
	}
	t.Cleanup(func() { afterLoginPurgeCheck = orig })
}

// accessOKAt is the account's access_ok_at; tables come from the tests.
func accessOKAt(t *testing.T, database *db.DB, table string, id int64) string {
	t.Helper()
	var at string
	require.NoError(t, database.QueryRow(`SELECT access_ok_at FROM `+table+` WHERE id = ?`, id).Scan(&at))
	return at
}

// openPurge is the account's open (scheduled or running) ledger row.
func openPurge(t *testing.T, database *db.DB, source string, id int64) db.AccountPurge {
	t.Helper()
	rows, err := database.ListAccountPurges(true)
	require.NoError(t, err)
	for _, r := range rows {
		if r.Source == source && r.AccountID == id {
			return r
		}
	}
	t.Fatalf("no open %s purge of account %d", source, id)
	return db.AccountPurge{}
}

// startAndFinishPurge starts the account's purge and runs it to done, as the
// daemon would.
func startAndFinishPurge(t *testing.T, database *db.DB, workspaceDir, source string, id int64) {
	t.Helper()
	startRunningPurge(t, database, source, id)
	done, err := purge.Run(context.Background(), database, workspaceDir, openPurge(t, database, source, id),
		purge.Rules(true, func(string) bool { return true }), time.Hour)
	require.NoError(t, err)
	require.True(t, done)
}

// rowStatus is the account row's status.
func rowStatus(t *testing.T, database *db.DB, table string, id int64) string {
	t.Helper()
	var status string
	require.NoError(t, database.QueryRow(`SELECT status FROM `+table+` WHERE id = ?`, id).Scan(&status))
	return status
}

// backdatePurge moves the account's newest purge to an earlier hour, as if
// it ran well before what comes next.
func backdatePurge(t *testing.T, database *db.DB, source string, id int64) {
	t.Helper()
	_, err := database.Exec(`UPDATE account_purges SET started_at = '2026-01-01T00:00:00Z', finished_at = '2026-01-01T00:00:01Z'
		WHERE id = (SELECT max(id) FROM account_purges WHERE source = ? AND account_id = ?)`, source, id)
	require.NoError(t, err)
}

// slackLoginEnv is an existing Slack row and the stubbed identity for
// connectSlackAccount.
func slackLoginEnv(t *testing.T) (*config.Config, *db.DB, int64) {
	t.Helper()
	stubSlackIdentityServer(t, "U0OWNER", "T0TEAM", "Acme Corp", "acme")
	t.Setenv("HOME", t.TempDir())
	database := db.OpenTestDB(t)
	id, err := database.CreateSlackAccount(db.SlackAccount{})
	require.NoError(t, err)
	return &config.Config{ActiveWorkspace: "test"}, database, id
}

// The purge reaches its token delete before the Slack login takes the token
// lock (purge.Run deletes the files before FinishAccountPurge): the login's
// check under the lock sees it running and writes nothing, so no token is
// left once the purge finishes (#2521).
func TestSlackLoginPurgeDeletesBeforeLogin_NoTokenLeft(t *testing.T) {
	cfg, database, id := slackLoginEnv(t)
	onLoginPurgeCheck(t, "slack", id, 1, func() {
		startRunningPurge(t, database, "slack", id)
		require.NoError(t, purge.DeleteSignInFiles(context.Background(), cfg.WorkspaceDir(), "slack", id, nil))
	})

	_, err := connectSlackAccount(context.Background(), cfg, database, id,
		&auth.OAuthResult{AccessToken: "xoxp-new"}, false, "", &bytes.Buffer{})
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.Empty(t, accessOKAt(t, database, "slack_accounts", id), "no access stamped")
	p := openPurge(t, database, "slack", id)
	_, err = database.FinishAccountPurge(p.ID, "slack", id)
	require.NoError(t, err)
	assert.False(t, watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id).Exists(), "no token left")
	assert.Equal(t, "purged", rowStatus(t, database, "slack_accounts", id))
}

// A purge that starts after the Slack login's check under the token lock:
// its ok is refused and the login deletes the token it saved under that
// lock; the purge then finishes and the account ends purged with no token.
func TestSlackLoginPurgeStartsAfterLockedCheck_Refused(t *testing.T) {
	cfg, database, id := slackLoginEnv(t)
	onLoginPurgeCheck(t, "slack", id, 2, func() { startRunningPurge(t, database, "slack", id) })

	_, err := connectSlackAccount(context.Background(), cfg, database, id,
		&auth.OAuthResult{AccessToken: "xoxp-new"}, false, "", &bytes.Buffer{})
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.False(t, watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id).Exists(), "the login dropped its token")
	assert.Empty(t, accessOKAt(t, database, "slack_accounts", id), "no access stamped")

	done, err := purge.Run(context.Background(), database, cfg.WorkspaceDir(), openPurge(t, database, "slack", id),
		purge.Rules(true, func(string) bool { return true }), time.Hour)
	require.NoError(t, err)
	require.True(t, done)
	assert.False(t, watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id).Exists())
	assert.Equal(t, "purged", rowStatus(t, database, "slack_accounts", id))
}

// A purge that ran to its end while the Slack login waited for the token
// lock deleted the token before the login's locked check: the login is a
// Re-login after a purge and revives the account with its new token.
func TestSlackLoginPurgeFinishedBeforeLockedCheck_Revives(t *testing.T) {
	cfg, database, id := slackLoginEnv(t)
	onLoginPurgeCheck(t, "slack", id, 1, func() {
		startAndFinishPurge(t, database, cfg.WorkspaceDir(), "slack", id)
		backdatePurge(t, database, "slack", id)
	})

	_, err := connectSlackAccount(context.Background(), cfg, database, id,
		&auth.OAuthResult{AccessToken: "xoxp-new"}, false, "", &bytes.Buffer{})
	require.NoError(t, err)
	tok, err := watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id).Load()
	require.NoError(t, err)
	require.NotNil(t, tok)
	assert.Equal(t, "xoxp-new", tok.AccessToken)
	assert.Equal(t, "ok", rowStatus(t, database, "slack_accounts", id))
}

// A stale Slack login (checked early, then waited) while a purge ran and a
// newer login revived the account: the stale one checks again under the
// lock, so it overwrites as a plain later login and succeeds — it never
// refuses itself after overwriting the newer token and then deletes it.
func TestSlackLoginStaleAfterNewerRevival_Succeeds(t *testing.T) {
	cfg, database, id := slackLoginEnv(t)
	onLoginPurgeCheck(t, "slack", id, 1, func() {
		startAndFinishPurge(t, database, cfg.WorkspaceDir(), "slack", id)
		backdatePurge(t, database, "slack", id)
		_, err := connectSlackAccount(context.Background(), cfg, database, id,
			&auth.OAuthResult{AccessToken: "xoxp-newer"}, false, "", &bytes.Buffer{})
		require.NoError(t, err)
	})

	_, err := connectSlackAccount(context.Background(), cfg, database, id,
		&auth.OAuthResult{AccessToken: "xoxp-stale"}, false, "", &bytes.Buffer{})
	require.NoError(t, err)
	tok, err := watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id).Load()
	require.NoError(t, err)
	require.NotNil(t, tok, "a token is left")
	assert.Equal(t, "xoxp-stale", tok.AccessToken)
	assert.Equal(t, "ok", rowStatus(t, database, "slack_accounts", id))
}

// The connect flow (PKCE connect, `slack add` restore, company chain) checks
// under the token lock; a purge started right after that check refuses the
// ok write with the connect's own refusal text, and the login drops the
// token it saved.
func TestWriteSlackGrantPurgeStartsAfterCheck_Refused(t *testing.T) {
	env := newTeamGuardEnv(t, "T_HOME", "Acme")
	onLoginPurgeCheck(t, "slack", env.id, 1, func() { startRunningPurge(t, env.db, "slack", env.id) })
	before := accessOKAt(t, env.db, "slack_accounts", env.id)

	_, err := writeSlackGrant(context.Background(), env.cfg, env.db, env.id,
		slackIdentity{TeamID: "T_HOME", TeamName: "Acme", UserID: "U_OWNER"},
		slackconnect.Grant{AccessToken: "xoxp-new", ClientID: "5555.6666", TeamID: "T_HOME", UserID: "U_OWNER"}, "", &bytes.Buffer{})
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.Contains(t, err.Error(), "is being deleted")
	assert.Equal(t, before, accessOKAt(t, env.db, "slack_accounts", env.id), "no access stamped")
	assert.Equal(t, "running", openPurge(t, env.db, "slack", env.id).State)
	assert.False(t, watchtowerslack.NewTokenStore(env.cfg.WorkspaceDir(), env.id).Exists(), "the login dropped its token")
}

// Jira OAuth: a purge that starts and finishes between the check and the ok
// (the /myself call runs there) refuses the login, which drops the token it
// saved after the purge's delete; the account stays purged and disabled.
func TestJiraLoginPurgeRunsToDoneAfterCheck_RefusedAndFilesDropped(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test"}
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700))
	database := db.OpenTestDB(t)
	id, err := database.CreateJiraAccount(db.JiraAccount{})
	require.NoError(t, err)
	orig := jiraConnectOwner
	jiraConnectOwner = func(context.Context, io.Writer, *db.DB, int64, myselfGetter) {}
	t.Cleanup(func() { jiraConnectOwner = orig })
	onLoginPurgeCheck(t, "jira", id, 1, func() { startAndFinishPurge(t, database, cfg.WorkspaceDir(), "jira", id) })

	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	_, err = connectJiraAccount(cmd, cfg, database, id, jira.JiraOAuthConfig{}, false, &jira.OAuthToken{AccessToken: "new"},
		jira.CloudResource{ID: "c1", URL: "https://acme.example.com", Name: "acme"}, false)
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.False(t, jira.NewTokenStore(cfg.WorkspaceDir(), id).Exists(), "the refused login dropped its token")
	acct, err := database.GetJiraAccount(id)
	require.NoError(t, err)
	assert.Equal(t, "purged", acct.Status)
	assert.False(t, acct.Enabled, "not revived")
}

// Jira API-token re-auth: a purge started after the check refuses the ok
// write in finishAPITokenConnect; the saved token goes.
func TestJiraAPITokenReauthPurgeStartsAfterCheck_Refused(t *testing.T) {
	h := newAPITokenHarness(t)
	a := addTokenAccount(t, h)
	withJiraAccountFlag(t, a.ID)
	h.scoped = true
	before := accessOKAt(t, h.database, "jira_accounts", a.ID)
	onLoginPurgeCheck(t, "jira", a.ID, 1, func() { startRunningPurge(t, h.database, "jira", a.ID) })

	cmd, out := newTokenCmd(t, jiraLoginCmd, map[string]string{"api-token-stdin": "true"}, "ATATT-next-token-not-real") // leak-check:allow
	err := runJiraLogin(cmd, nil)
	require.ErrorIs(t, err, errLoginDuringPurge, out.String())
	assert.False(t, jira.NewTokenStore(h.cfg.WorkspaceDir(), a.ID).Exists(), "the refused login dropped the token")
	assert.Equal(t, before, accessOKAt(t, h.database, "jira_accounts", a.ID), "no access stamped")
	assert.Equal(t, "running", openPurge(t, h.database, "jira", a.ID).State)
}

func TestLinearReloginPurgeStartsAfterCheck_RefusedAndFilesDropped(t *testing.T) {
	cfg := linearTestEnv(t, &acmeViewer)
	database := db.OpenTestDB(t)
	id, _, err := connectLinearAccount(context.Background(), cfg, database, &linear.Token{AccessToken: "old"}, "", linearTie{})
	require.NoError(t, err)
	acct, err := database.GetLinearAccount(id)
	require.NoError(t, err)
	before := accessOKAt(t, database, "linear_accounts", id)
	onLoginPurgeCheck(t, "linear", id, 1, func() { startRunningPurge(t, database, "linear", id) })

	err = relinkLinearAccount(context.Background(), cfg, database, acct, &linear.Token{AccessToken: "fresh"}, nil)
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.False(t, linear.NewTokenStore(cfg.WorkspaceDir(), id).Exists(), "the refused login dropped the token")
	assert.Equal(t, before, accessOKAt(t, database, "linear_accounts", id), "no access stamped")
	assert.Equal(t, "running", openPurge(t, database, "linear", id).State)
}

// `linear add` reviving a removed workspace: a purge started after the
// revive's check refuses its ok; the revived account's files go and it
// stays removed.
func TestLinearRevivePurgeStartsAfterCheck_Refused(t *testing.T) {
	cfg := linearTestEnv(t, &acmeViewer)
	database := db.OpenTestDB(t)
	first, _, err := connectLinearAccount(context.Background(), cfg, database, &linear.Token{AccessToken: "a"}, "", linearTie{})
	require.NoError(t, err)
	require.NoError(t, linear.NewTokenStore(cfg.WorkspaceDir(), first).Delete())
	require.NoError(t, database.SetLinearAccountRemoved(first))
	onLoginPurgeCheck(t, "linear", first, 1, func() { startRunningPurge(t, database, "linear", first) })

	_, _, err = connectLinearAccount(context.Background(), cfg, database, &linear.Token{AccessToken: "new"}, "", linearTie{})
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.False(t, linear.NewTokenStore(cfg.WorkspaceDir(), first).Exists(), "the refused revive dropped the token")
	assert.Equal(t, "removed", rowStatus(t, database, "linear_accounts", first))
	assert.Equal(t, "running", openPurge(t, database, "linear", first).State)
}

// Google through the real login path (consent → check → token save →
// address → ok): a purge that starts and finishes after the check refuses
// the ok and the saved token goes; the account stays purged.
func TestGoogleLoginPurgeRunsToDoneAfterCheck_RefusedAndFilesDropped(t *testing.T) {
	h := newGoogleAddHarness(t, "a@example.com")
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true, GmailEnabled: true})
	require.NoError(t, err)
	onLoginPurgeCheck(t, "google", id, 1, func() { startAndFinishPurge(t, h.database, h.cfg.WorkspaceDir(), "google", id) })
	cmd, _ := cmdWithFlags(t, googleLoginCmd, nil)

	err = connectGoogleAccount(cmd, h.cfg, h.database, id, true, true, false)
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.False(t, calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id).Exists(), "the refused login dropped its token")
	assert.Equal(t, "purged", rowStatus(t, h.database, "google_accounts", id), "not revived")
	acct, err := h.database.GetGoogleAccount(id)
	require.NoError(t, err)
	assert.False(t, acct.GmailEnabled || acct.CalendarEnabled, "the connection is not written over the purged row")
}

// `google add --client-id … --json`: a purge that starts after the grant's
// second check (inside recordGoogleCompanyGrant) is the same rejected /
// purge_running result line the preflight gives, not a command error.
func TestGoogleAddClientIDJSON_LatePurgeRefusalIsAResult(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	policytest.Set(t, nil)
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "bob@example.org", GmailEnabled: true, CalendarEnabled: true})
	require.NoError(t, err)
	onLoginPurgeCheck(t, "google", id, 2, func() { startRunningPurge(t, h.database, "google", id) })

	res, err := ownGoogleJSONResult(t)

	require.NoError(t, err)
	assert.Equal(t, checkRejected, res.Result)
	assert.Equal(t, "purge_running", res.Code)
	assert.False(t, calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id).Exists(), "the refused login dropped its token")
}

// `company check google`: the late purge refusal is a rejected result too.
func TestCompanyCheckGoogle_LatePurgeRefusalIsAResult(t *testing.T) {
	h := newGoogleAddHarness(t, "a@example.com")
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true, GmailEnabled: true})
	require.NoError(t, err)
	onLoginPurgeCheck(t, "google", id, 2, func() { startRunningPurge(t, h.database, "google", id) })

	res := runSignInCheck(t, h.cfg, h.database, "google", companyCheckInput{Company: "Acme", Google: checkGoogleBlock()}, false, "")

	assert.Equal(t, checkRejected, res.Result)
	assert.Equal(t, "purge_running", res.Code)
	assert.False(t, calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id).Exists(), "the refused login dropped its token")
}

// `google add --client-id … --json`: a purge that starts and finishes after
// the preflight's check is held against the grant's second check (since the
// first), which refuses before anything is written: a rejected result, the
// purged row untouched, no token.
func TestGoogleAddClientIDJSON_PurgeDoneSincePreflightRefusedBeforeWrites(t *testing.T) {
	h := newGoogleAddHarness(t, "bob@example.org")
	policytest.Set(t, nil)
	id, err := h.database.CreateGoogleAccount(db.GoogleAccount{Email: "bob@example.org", GmailEnabled: true, CalendarEnabled: true})
	require.NoError(t, err)
	onLoginPurgeCheck(t, "google", id, 1, func() { startAndFinishPurge(t, h.database, h.cfg.WorkspaceDir(), "google", id) })

	res, err := ownGoogleJSONResult(t)

	require.NoError(t, err)
	assert.Equal(t, checkRejected, res.Result)
	assert.Equal(t, "purge_running", res.Code)
	assert.False(t, calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id).Exists(), "no token written")
	acct, err := h.database.GetGoogleAccount(id)
	require.NoError(t, err)
	assert.Equal(t, "purged", acct.Status)
	assert.False(t, acct.GmailEnabled || acct.CalendarEnabled)
	assert.Empty(t, acct.CompanySlug, "not re-tied")
}

// `company check atlassian`: a purge that starts after the row's check
// refuses the ok inside connectJiraAccount; the check answers rejected /
// purge_running instead of failing without its result line.
func TestCompanyCheckAtlassian_LatePurgeRefusalIsAResult(t *testing.T) {
	h := newJiraAddHarness(t, nil)
	stubJiraMyself(t, "557058:aaaa")
	ws := h.cfg.WorkspaceDir()
	id, err := h.database.CreateJiraAccount(db.JiraAccount{CloudID: "cloud-acme", SiteURL: "https://acme.atlassian.net"})
	require.NoError(t, err)
	require.NoError(t, h.database.SetJiraAccountOwner(id, "557058:aaaa", "", ""))
	onLoginPurgeCheck(t, "jira", id, 2, func() { startRunningPurge(t, h.database, "jira", id) })
	plain := checkAtlassianBlock()
	plain.Confluence = false

	res := runSignInCheck(t, h.cfg, h.database, "atlassian", companyCheckInput{Company: "Acme", Atlassian: plain}, false, "")

	assert.Equal(t, checkRejected, res.Result, res.Message)
	assert.Equal(t, "purge_running", res.Code)
	assert.False(t, jira.NewTokenStore(ws, id).Exists(), "the refused login dropped its token")
}

// A refused login deletes a sign-in file only while it still holds what
// this login wrote: another login's file stays (#2521).
func TestRecordLoginOKOrDropFiles_ComparesBeforeDeleting(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test"}
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700))
	database := db.OpenTestDB(t)
	id, err := database.CreateJiraAccount(db.JiraAccount{})
	require.NoError(t, err)
	store := jira.NewTokenStore(cfg.WorkspaceDir(), id)
	require.NoError(t, store.Save(&jira.OAuthToken{AccessToken: "theirs"}))
	startRunningPurge(t, database, "jira", id)
	is := func(access string) func() bool {
		return func() bool {
			tok, err := store.Load()
			return err == nil && tok != nil && tok.AccessToken == access
		}
	}

	err = recordLoginOKOrDropFiles(context.Background(), cfg.WorkspaceDir(), database, "jira", id, "", is("mine"))
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.True(t, store.Exists(), "another login's token stays")

	err = recordLoginOKOrDropFiles(context.Background(), cfg.WorkspaceDir(), database, "jira", id, "", is("theirs"))
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.False(t, store.Exists(), "this login's own token goes")
}
