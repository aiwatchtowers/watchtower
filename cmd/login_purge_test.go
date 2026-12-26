package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/auth"
	"watchtower/internal/calendar"
	"watchtower/internal/company"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/gmail"
	"watchtower/internal/jira"
	"watchtower/internal/linear"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/purge"
	"watchtower/internal/secretstore/secretstoretest"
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
	assert.False(t, secretstoretest.Has(t, watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id)))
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
	_, _, err = googleLoginConsent(cmd, cfg, database, id, calendar.GoogleOAuthConfig{}, nil, true, false, false)
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.False(t, secretstoretest.Has(t, calendar.NewAccountTokenStore(cfg.WorkspaceDir(), id)))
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
		jira.CloudResource{ID: "c1", URL: "https://acme.example.com", Name: "acme"}, false, "")
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.False(t, secretstoretest.Has(t, jira.NewTokenStore(cfg.WorkspaceDir(), id)))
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
	assert.False(t, secretstoretest.Has(t, linear.NewTokenStore(cfg.WorkspaceDir(), first)))
	a, err := database.GetLinearAccount(first)
	require.NoError(t, err)
	assert.Equal(t, "removed", a.Status)
	accounts, err := database.ListLinearAccounts()
	require.NoError(t, err)
	require.Len(t, accounts, 2)
	assert.Equal(t, "removed", accounts[1].Status)
	assert.False(t, secretstoretest.Has(t, linear.NewTokenStore(cfg.WorkspaceDir(), accounts[1].ID)))
}

// onLoginPurgeCheck runs fn right after the nth refuseLoginDuringPurge of
// the account that found no running purge: a purge starting (or running to
// its end) between the login's check and its ok write (#2521).
func onLoginPurgeCheck(t *testing.T, source string, id int64, nth int, fn func()) {
	t.Helper()
	onLoginPurgeCheckAt(t, source, id, nth, func(checkedAt string) string {
		fn()
		return checkedAt
	})
}

// onLoginPurgeCheckAt is onLoginPurgeCheck whose fn also returns the login's
// checkedAt: a test moves a check earlier than a purge it then runs, which
// the second-precision clock cannot show otherwise.
func onLoginPurgeCheckAt(t *testing.T, source string, id int64, nth int, fn func(checkedAt string) string) {
	t.Helper()
	orig := afterLoginPurgeCheck
	calls := 0
	afterLoginPurgeCheck = func(s string, a int64, checkedAt string) string {
		if s == source && a == id {
			if calls++; calls == nth {
				return fn(checkedAt)
			}
		}
		return checkedAt
	}
	t.Cleanup(func() { afterLoginPurgeCheck = orig })
}

// earlierCheck is a login check time before backdatePurge's purge.
const earlierCheck = "2025-12-31T23:59:59Z"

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
	// Access last proven long before: the purge deletes, never keeps.
	_, err := database.Exec(`UPDATE `+source+`_accounts SET access_ok_at = '2025-01-01T00:00:00Z' WHERE id = ?`, id)
	require.NoError(t, err)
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
		require.NoError(t, purge.DeleteSignInFiles(context.Background(), cfg.WorkspaceDir(), "slack", id))
	})

	_, err := connectSlackAccount(context.Background(), cfg, database, id,
		&auth.OAuthResult{AccessToken: "xoxp-new"}, false, "", &bytes.Buffer{})
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.Empty(t, accessOKAt(t, database, "slack_accounts", id), "no access stamped")
	p := openPurge(t, database, "slack", id)
	_, err = database.FinishAccountPurge(p.ID, "slack", id)
	require.NoError(t, err)
	assert.False(t, secretstoretest.Has(t, watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id)), "no token left")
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
	assert.False(t, secretstoretest.Has(t, watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id)), "the login dropped its token")
	assert.Empty(t, accessOKAt(t, database, "slack_accounts", id), "no access stamped")

	done, err := purge.Run(context.Background(), database, cfg.WorkspaceDir(), openPurge(t, database, "slack", id),
		purge.Rules(true, func(string) bool { return true }), time.Hour)
	require.NoError(t, err)
	require.True(t, done)
	assert.False(t, secretstoretest.Has(t, watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id)))
	assert.Equal(t, "purged", rowStatus(t, database, "slack_accounts", id))
}

// A purge that ran to its end after the Slack login's first check, while it
// waited for the token lock: the check under the lock holds it against the
// first check and refuses before anything is written (#2521).
func TestSlackLoginPurgeFinishedSinceFirstCheck_RefusedBeforeWrites(t *testing.T) {
	cfg, database, id := slackLoginEnv(t)
	onLoginPurgeCheckAt(t, "slack", id, 1, func(string) string {
		startAndFinishPurge(t, database, cfg.WorkspaceDir(), "slack", id)
		backdatePurge(t, database, "slack", id)
		return earlierCheck
	})

	_, err := connectSlackAccount(context.Background(), cfg, database, id,
		&auth.OAuthResult{AccessToken: "xoxp-new"}, false, "", &bytes.Buffer{})
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.False(t, secretstoretest.Has(t, watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id)), "nothing written")
	assert.Equal(t, "purged", rowStatus(t, database, "slack_accounts", id))
}

// A Slack login after a purge that ended before its first check is a
// Re-login after the purge: it revives the account with its token.
func TestSlackLoginAfterAnOlderPurge_Revives(t *testing.T) {
	cfg, database, id := slackLoginEnv(t)
	startAndFinishPurge(t, database, cfg.WorkspaceDir(), "slack", id)
	backdatePurge(t, database, "slack", id)

	_, err := connectSlackAccount(context.Background(), cfg, database, id,
		&auth.OAuthResult{AccessToken: "xoxp-new"}, false, "", &bytes.Buffer{})
	require.NoError(t, err)
	tok, err := watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id).Load()
	require.NoError(t, err)
	require.NotNil(t, tok)
	assert.Equal(t, "xoxp-new", tok.AccessToken)
	assert.Equal(t, "ok", rowStatus(t, database, "slack_accounts", id))
}

// A stale Slack login (checked, then waiting) while a purge ran and a newer
// login revived the account: the stale one is refused under the lock before
// it saves, so the newer login's token and the ok row stay.
func TestSlackLoginStaleAfterNewerRevival_RefusedNewerTokenKept(t *testing.T) {
	cfg, database, id := slackLoginEnv(t)
	onLoginPurgeCheckAt(t, "slack", id, 1, func(string) string {
		startAndFinishPurge(t, database, cfg.WorkspaceDir(), "slack", id)
		backdatePurge(t, database, "slack", id)
		_, err := connectSlackAccount(context.Background(), cfg, database, id,
			&auth.OAuthResult{AccessToken: "xoxp-newer"}, false, "", &bytes.Buffer{})
		require.NoError(t, err)
		return earlierCheck
	})

	_, err := connectSlackAccount(context.Background(), cfg, database, id,
		&auth.OAuthResult{AccessToken: "xoxp-stale"}, false, "", &bytes.Buffer{})
	require.ErrorIs(t, err, errLoginDuringPurge)
	tok, err := watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id).Load()
	require.NoError(t, err)
	require.NotNil(t, tok, "the newer login's token stays")
	assert.Equal(t, "xoxp-newer", tok.AccessToken)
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
		slackconnect.Grant{AccessToken: "xoxp-new", ClientID: "5555.6666", TeamID: "T_HOME", UserID: "U_OWNER"}, "", "", &bytes.Buffer{})
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.Contains(t, err.Error(), "is being deleted")
	assert.Equal(t, before, accessOKAt(t, env.db, "slack_accounts", env.id), "no access stamped")
	assert.Equal(t, "running", openPurge(t, env.db, "slack", env.id).State)
	assert.False(t, secretstoretest.Has(t, watchtowerslack.NewTokenStore(env.cfg.WorkspaceDir(), env.id)), "the login dropped its token")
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
	orig := jiraConnectIdentity
	jiraConnectIdentity = func(context.Context, io.Writer, string, string) (jira.Myself, bool) { return jira.Myself{}, false }
	t.Cleanup(func() { jiraConnectIdentity = orig })
	onLoginPurgeCheck(t, "jira", id, 1, func() { startAndFinishPurge(t, database, cfg.WorkspaceDir(), "jira", id) })

	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	_, err = connectJiraAccount(cmd, cfg, database, id, jira.JiraOAuthConfig{}, false, &jira.OAuthToken{AccessToken: "new"},
		jira.CloudResource{ID: "c1", URL: "https://acme.example.com", Name: "acme"}, false, "")
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.False(t, secretstoretest.Has(t, jira.NewTokenStore(cfg.WorkspaceDir(), id)), "the refused login dropped its token")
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
	onLoginPurgeCheck(t, "jira", a.ID, 2, func() { startRunningPurge(t, h.database, "jira", a.ID) })

	cmd, out := newTokenCmd(t, jiraLoginCmd, map[string]string{"api-token-stdin": "true"}, "ATATT-next-token-not-real") // leak-check:allow
	err := runJiraLogin(cmd, nil)
	require.ErrorIs(t, err, errLoginDuringPurge, out.String())
	assert.False(t, secretstoretest.Has(t, jira.NewTokenStore(h.cfg.WorkspaceDir(), a.ID)), "the refused login dropped the token")
	assert.Equal(t, before, accessOKAt(t, h.database, "jira_accounts", a.ID), "no access stamped")
	assert.Equal(t, "running", openPurge(t, h.database, "jira", a.ID).State)
}

func TestLinearReloginPurgeStartsAfterCheck_RefusedAndFilesDropped(t *testing.T) {
	viewer := acmeViewer
	cfg := linearTestEnv(t, &viewer)
	database := db.OpenTestDB(t)
	id, _, err := connectLinearAccount(context.Background(), cfg, database, &linear.Token{AccessToken: "old"}, "", linearTie{})
	require.NoError(t, err)
	acct, err := database.GetLinearAccount(id)
	require.NoError(t, err)
	before := accessOKAt(t, database, "linear_accounts", id)
	onLoginPurgeCheck(t, "linear", id, 2, func() { startRunningPurge(t, database, "linear", id) })
	// The re-login's viewer: a renamed workspace and another owner.
	viewer.OrgName, viewer.UserID = "Acme Renamed", "user-2"

	err = relinkLinearAccount(context.Background(), cfg, database, acct, &linear.Token{AccessToken: "fresh"}, nil)
	require.ErrorIs(t, err, errLoginDuringPurge)
	after, err := database.GetLinearAccount(id)
	require.NoError(t, err)
	assert.Equal(t, acct.OrgName, after.OrgName, "a refusal leaves the workspace")
	assert.Equal(t, acct.OwnerUserID, after.OwnerUserID, "a refusal leaves the owner")
	assert.False(t, secretstoretest.Has(t, linear.NewTokenStore(cfg.WorkspaceDir(), id)), "the refused login dropped the token")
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
	onLoginPurgeCheck(t, "linear", first, 2, func() { startRunningPurge(t, database, "linear", first) })

	_, _, err = connectLinearAccount(context.Background(), cfg, database, &linear.Token{AccessToken: "new"}, "", linearTie{})
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.False(t, secretstoretest.Has(t, linear.NewTokenStore(cfg.WorkspaceDir(), first)), "the refused revive dropped the token")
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
	assert.False(t, secretstoretest.Has(t, calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id)), "the refused login dropped its token")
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
	assert.False(t, secretstoretest.Has(t, calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id)), "the refused login dropped its token")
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
	assert.False(t, secretstoretest.Has(t, calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id)), "the refused login dropped its token")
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
	assert.False(t, secretstoretest.Has(t, calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id)), "no token written")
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
	assert.False(t, secretstoretest.Has(t, jira.NewTokenStore(ws, id)), "the refused login dropped its token")
}

// Jira API-token re-auth, stale order: login A checks; a purge runs to its
// end and login B revives the account; A's check under the token lock holds
// the purge against its first check and refuses before saving, so B's token
// and the ok row stay (#2521).
func TestJiraAPITokenStaleAfterNewerRevival_RefusedNewerTokenKept(t *testing.T) {
	h := newAPITokenHarness(t)
	a := addTokenAccount(t, h)
	withJiraAccountFlag(t, a.ID)
	h.scoped = true
	const newer = "ATATT-newer-token-not-real" // leak-check:allow
	onLoginPurgeCheckAt(t, "jira", a.ID, 1, func(string) string {
		startAndFinishPurge(t, h.database, h.cfg.WorkspaceDir(), "jira", a.ID)
		backdatePurge(t, h.database, "jira", a.ID)
		cmd, out := newTokenCmd(t, jiraLoginCmd, map[string]string{"api-token-stdin": "true", "email": "person@example.com"}, newer)
		require.NoError(t, runJiraLogin(cmd, nil), out.String())
		return earlierCheck
	})

	cmd, out := newTokenCmd(t, jiraLoginCmd, map[string]string{"api-token-stdin": "true"}, "ATATT-stale-token-not-real") // leak-check:allow
	err := runJiraLogin(cmd, nil)
	require.ErrorIs(t, err, errLoginDuringPurge, out.String())
	creds, err := jira.NewTokenStore(h.cfg.WorkspaceDir(), a.ID).LoadAPIToken()
	require.NoError(t, err, "the newer login's token stays")
	assert.Equal(t, newer, creds.Token)
	assert.Equal(t, "ok", rowStatus(t, h.database, "jira_accounts", a.ID))
}

// `company check atlassian`: a purge that runs to its end after the row's
// preflight check (companyJiraGrantRow) is held against that check by
// connectJiraAccount, which refuses before writing: rejected/purge_running.
func TestCompanyCheckAtlassian_PurgeDoneSincePreflightRefused(t *testing.T) {
	h := newJiraAddHarness(t, nil)
	stubJiraMyself(t, "557058:aaaa")
	ws := h.cfg.WorkspaceDir()
	id, err := h.database.CreateJiraAccount(db.JiraAccount{CloudID: "cloud-acme", SiteURL: "https://acme.atlassian.net"})
	require.NoError(t, err)
	require.NoError(t, h.database.SetJiraAccountOwner(id, "557058:aaaa", "", ""))
	onLoginPurgeCheckAt(t, "jira", id, 1, func(string) string {
		startAndFinishPurge(t, h.database, ws, "jira", id)
		backdatePurge(t, h.database, "jira", id)
		return earlierCheck
	})
	plain := checkAtlassianBlock()
	plain.Confluence = false

	res := runSignInCheck(t, h.cfg, h.database, "atlassian", companyCheckInput{Company: "Acme", Atlassian: plain}, false, "")

	assert.Equal(t, checkRejected, res.Result, res.Message)
	assert.Equal(t, "purge_running", res.Code)
	assert.False(t, secretstoretest.Has(t, jira.NewTokenStore(ws, id)), "nothing written")
	assert.Equal(t, "purged", rowStatus(t, h.database, "jira_accounts", id))
}

// A Jira OAuth connect asks /myself with the grant's token in memory, before
// it saves anything: no store-backed client can refresh and save a token
// ahead of the locked write (#2521).
func TestConnectJiraAccount_IdentityFromGrantBeforeSave(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test"}
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700))
	database := db.OpenTestDB(t)
	id, err := database.CreateJiraAccount(db.JiraAccount{})
	require.NoError(t, err)
	origMyself := jiraFetchMyself
	t.Cleanup(func() { jiraFetchMyself = origMyself })
	var askedWith string
	jiraFetchMyself = func(_ context.Context, token, _ string) (jira.Myself, error) {
		askedWith = token
		assert.False(t, secretstoretest.Has(t, jira.NewTokenStore(cfg.WorkspaceDir(), id)), "nothing saved before /myself")
		return jira.Myself{AccountID: "557058:bbbb"}, nil
	}

	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	_, err = connectJiraAccount(cmd, cfg, database, id, jira.JiraOAuthConfig{}, false, &jira.OAuthToken{AccessToken: "grant-access"},
		jira.CloudResource{ID: "c1", URL: "https://acme.example.com", Name: "acme"}, false, "")
	require.NoError(t, err)
	assert.Equal(t, "grant-access", askedWith)
	acct, err := database.GetJiraAccount(id)
	require.NoError(t, err)
	assert.Equal(t, "557058:bbbb", acct.OwnerAccountID)
	assert.Equal(t, "ok", acct.Status)
}

// A Jira connect refused by a purge that starts after its check, under the
// token lock, leaves the row's old owner: the owner is written only after
// the ok (#2521).
func TestConnectJiraAccount_RefusedKeepsOldOwner(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test"}
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700))
	database := db.OpenTestDB(t)
	id, err := database.CreateJiraAccount(db.JiraAccount{})
	require.NoError(t, err)
	require.NoError(t, database.SetJiraAccountOwner(id, "557058:old", "old@example.com", "Old"))
	orig := jiraFetchMyself
	t.Cleanup(func() { jiraFetchMyself = orig })
	jiraFetchMyself = func(context.Context, string, string) (jira.Myself, error) {
		return jira.Myself{AccountID: "557058:new", EmailAddress: "new@example.com"}, nil
	}
	onLoginPurgeCheck(t, "jira", id, 2, func() { startRunningPurge(t, database, "jira", id) })

	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	_, err = connectJiraAccount(cmd, cfg, database, id, jira.JiraOAuthConfig{}, false, &jira.OAuthToken{AccessToken: "new"},
		jira.CloudResource{ID: "c1", URL: "https://acme.example.com", Name: "acme"}, false, "")
	require.ErrorIs(t, err, errLoginDuringPurge)
	acct, err := database.GetJiraAccount(id)
	require.NoError(t, err)
	assert.Equal(t, "557058:old", acct.OwnerAccountID, "the old owner stays")
	assert.False(t, secretstoretest.Has(t, jira.NewTokenStore(cfg.WorkspaceDir(), id)), "the refused login dropped its token")
}

// The PKCE connect (Re-login, a connect link or code, the company chain):
// a purge that starts and finishes while the consent is open — after the
// flow's sign-in opened — refuses the account write; nothing is written.
func TestWriteConnectedAccount_PurgeDoneSinceSignInOpenedRefused(t *testing.T) {
	env := newConnectEnv(t)
	id := env.seedAccount(t, connTeam, connRetiredID)
	stubSlackIdentity(t, connUser, connTeam)
	opened := time.Date(2025, 12, 31, 23, 59, 59, 0, time.UTC)
	startAndFinishPurge(t, env.db, env.cfg.WorkspaceDir(), "slack", id)
	backdatePurge(t, env.db, "slack", id)
	tgt := connTarget(connNewID)
	tgt.AccountID = id

	_, _, err := writeConnectedAccount(context.Background(), env.cfg, env.db, tgt, connGrant(connNewID), connectSince("", opened), io.Discard)
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.False(t, secretstoretest.Has(t, env.store(id)), "nothing written after the purge's delete")
	assert.Equal(t, "purged", env.account(t, id).Status)

	// A sign-in opened after that purge is a Re-login after it: written.
	_, _, err = writeConnectedAccount(context.Background(), env.cfg, env.db, tgt, connGrant(connNewID), connectSince("", time.Now()), io.Discard)
	require.NoError(t, err)
	assert.Equal(t, "ok", env.account(t, id).Status)
}

// A refused Google login drops only what it saved (#2559; before the
// Google token lock, a compare of the token file): one refused under the
// lock before its save leaves another login's token; one refused after its
// save — a purge that starts right after the locked check — drops its own.
func TestRecordGoogleConnection_RefusedKeepsAnotherLoginsToken(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test"}
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700))
	database := db.OpenTestDB(t)
	id, err := database.CreateGoogleAccount(db.GoogleAccount{})
	require.NoError(t, err)
	store := calendar.NewAccountTokenStore(cfg.WorkspaceDir(), id)
	require.NoError(t, store.Save(&calendar.OAuthToken{AccessToken: "theirs", RefreshToken: "r"}))
	startRunningPurge(t, database, "google", id)
	r := googleConnectResult{wantGmail: true, gmEnabled: true, email: "owner@example.com"}

	err = recordGoogleConnection(context.Background(), io.Discard, io.Discard, "", cfg, database, id, "",
		googleLogin{token: &calendar.OAuthToken{AccessToken: "mine"}}, r)
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.True(t, secretstoretest.Has(t, store), "another login's token stays")
	acct, err := database.GetGoogleAccount(id)
	require.NoError(t, err)
	assert.Empty(t, acct.Email, "a refused login writes no connection")
	assert.False(t, acct.GmailEnabled)

	own, err := database.CreateGoogleAccount(db.GoogleAccount{})
	require.NoError(t, err)
	ownStore := calendar.NewAccountTokenStore(cfg.WorkspaceDir(), own)
	onLoginPurgeCheck(t, "google", own, 1, func() { startRunningPurge(t, database, "google", own) })
	err = recordGoogleConnection(context.Background(), io.Discard, io.Discard, "", cfg, database, own, "",
		googleLogin{token: &calendar.OAuthToken{AccessToken: "mine"}}, r)
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.False(t, secretstoretest.Has(t, ownStore), "this login's own token goes")
}

// googleReloginEnv is an existing Google row (Calendar and Gmail, address on
// record) and a consent whose access token is *next, for connectGoogleAccount.
func googleReloginEnv(t *testing.T, row db.GoogleAccount) (*googleAddHarness, int64, *string) {
	t.Helper()
	h := newGoogleAddHarness(t, "a@example.com")
	id, err := h.database.CreateGoogleAccount(row)
	require.NoError(t, err)
	next := "a"
	googleOAuthLogin = func(context.Context, calendar.GoogleOAuthConfig, io.Writer, ...calendar.LoginOptions) (*calendar.OAuthToken, error) {
		return &calendar.OAuthToken{AccessToken: next, RefreshToken: next + "-refresh",
			Scope: calendar.ScopeCalendarReadonly + " " + gmail.ScopeGmailReadonly}, nil
	}
	return h, id, &next
}

// A stale Google login (checked before its consent, then paused) while a
// purge ran to its end and a newer login revived the account: the stale one
// is refused under the token lock before it saves, so the newer login's
// token and the ok row stay (#2559).
func TestGoogleLoginStaleAfterNewerRevival_RefusedNewerTokenKept(t *testing.T) {
	h, id, next := googleReloginEnv(t, db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true, GmailEnabled: true})
	onLoginPurgeCheckAt(t, "google", id, 1, func(string) string {
		startAndFinishPurge(t, h.database, h.cfg.WorkspaceDir(), "google", id)
		backdatePurge(t, h.database, "google", id)
		*next = "newer"
		cmd, _ := cmdWithFlags(t, googleLoginCmd, nil)
		require.NoError(t, connectGoogleAccount(cmd, h.cfg, h.database, id, true, true, false))
		*next = "stale"
		return earlierCheck
	})
	cmd, _ := cmdWithFlags(t, googleLoginCmd, nil)

	err := connectGoogleAccount(cmd, h.cfg, h.database, id, true, true, false)
	require.ErrorIs(t, err, errLoginDuringPurge)
	tok, err := calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id).Load()
	require.NoError(t, err, "the newer login's token stays")
	assert.Equal(t, "newer", tok.AccessToken)
	assert.Equal(t, "ok", rowStatus(t, h.database, "google_accounts", id))
}

// A Google login holds its token lock from its locked check to its ok: a
// purge's delete of the account's files (purge.DeleteSignInFiles, as
// deleteTokens) cannot run in between — it waits, here with a context
// already done so the wait fails at once — and the login lands whole.
func TestGoogleLoginHoldsTokenLock_PurgeDeleteWaits(t *testing.T) {
	h, id, _ := googleReloginEnv(t, db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true, GmailEnabled: true})
	store := calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id)
	require.NoError(t, store.Save(&calendar.OAuthToken{AccessToken: "old", RefreshToken: "r"}))
	var deleteErr error
	onLoginPurgeCheck(t, "google", id, 2, func() {
		done, cancel := context.WithCancel(context.Background())
		cancel()
		deleteErr = purge.DeleteSignInFiles(done, h.cfg.WorkspaceDir(), "google", id)
	})
	cmd, _ := cmdWithFlags(t, googleLoginCmd, nil)

	require.NoError(t, connectGoogleAccount(cmd, h.cfg, h.database, id, true, true, false))
	require.Error(t, deleteErr, "the purge's delete waits for the login's lock")
	assert.Contains(t, deleteErr.Error(), "lock")
	tok, err := store.Load()
	require.NoError(t, err, "the login's token is in place")
	assert.Equal(t, "a", tok.AccessToken)
	assert.Equal(t, "ok", rowStatus(t, h.database, "google_accounts", id))

	require.NoError(t, purge.DeleteSignInFiles(context.Background(), h.cfg.WorkspaceDir(), "google", id))
	assert.False(t, secretstoretest.Has(t, store), "once the lock is free the delete runs")
}

// A refused Re-login of a legacy row not tied to a company drops the token
// it saved but keeps google_credentials_<id>.json: that login never wrote it
// (#2560).
func TestGoogleLegacyUntiedReloginRefused_KeepsCredentialsFile(t *testing.T) {
	h, id, _ := googleReloginEnv(t, db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true, GmailEnabled: true})
	creds := calendar.NewCredentialStore(h.cfg.WorkspaceDir(), id)
	own := &calendar.Credentials{ClientID: "own-client.apps.googleusercontent.com", ClientSecret: "own-secret"}
	require.NoError(t, creds.Save(own))
	onLoginPurgeCheck(t, "google", id, 2, func() { startRunningPurge(t, h.database, "google", id) })
	cmd, _ := cmdWithFlags(t, googleLoginCmd, nil)

	err := connectGoogleAccount(cmd, h.cfg, h.database, id, true, true, false)
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.False(t, secretstoretest.Has(t, calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), id)), "the login dropped its token")
	got, err := creds.Load()
	require.NoError(t, err, "the credentials file this login did not write stays")
	assert.Equal(t, own, got)
}

// The Calendar-only row a company grant moves (#2522) takes its first purge
// check before Google is asked which login it is: a purge that starts and
// runs to its end during that lookup refuses the grant before anything is
// written (#2559).
func TestGoogleGrantCalendarRowPurgedDuringLookup_Refused(t *testing.T) {
	h := newGoogleAddHarness(t, "a@example.com")
	policytest.Set(t, nil)
	row, err := h.database.CreateGoogleAccount(db.GoogleAccount{CalendarEnabled: true})
	require.NoError(t, err)
	require.NoError(t, calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), row).Save(&calendar.OAuthToken{AccessToken: "a", RefreshToken: "r"}))
	orig := googleAccountLogin
	t.Cleanup(func() { googleAccountLogin = orig })
	googleAccountLogin = func(context.Context, calendar.GoogleOAuthConfig, string) (string, error) {
		startAndFinishPurge(t, h.database, h.cfg.WorkspaceDir(), "google", row)
		return "a@example.com", nil
	}

	res, err := ownGoogleJSONResult(t)

	require.NoError(t, err)
	assert.Equal(t, checkRejected, res.Result)
	assert.Equal(t, "purge_running", res.Code)
	assert.False(t, secretstoretest.Has(t, calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), row)), "no token written")
	acct, err := h.database.GetGoogleAccount(row)
	require.NoError(t, err)
	assert.Equal(t, "purged", acct.Status)
	accounts, err := h.database.ListGoogleAccounts()
	require.NoError(t, err)
	assert.Len(t, accounts, 1, "no second row")
}

// A SIGTERM while the grant's Calendar-only row is looked up is the
// `cancelled` result line, for `company check google` and for
// `google add --client-id … --json`.
func TestGoogleGrantRowLookupCancelled_IsCancelledResult(t *testing.T) {
	setup := func(t *testing.T) (*googleAddHarness, context.Context) {
		h := newGoogleAddHarness(t, "a@example.com")
		policytest.Set(t, nil)
		// A Calendar-only row: the lookup asks its token which login it is.
		row, err := h.database.CreateGoogleAccount(db.GoogleAccount{CalendarEnabled: true})
		require.NoError(t, err)
		require.NoError(t, calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), row).Save(&calendar.OAuthToken{AccessToken: "a", RefreshToken: "r"}))
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		orig := googleAccountLogin
		t.Cleanup(func() { googleAccountLogin = orig })
		googleAccountLogin = func(context.Context, calendar.GoogleOAuthConfig, string) (string, error) {
			cancel()
			return "", ctx.Err()
		}
		return h, ctx
	}
	t.Run("company check", func(t *testing.T) {
		h, ctx := setup(t)
		cmd, _ := cmdWithFlags(t, companyCheckCmd, nil)
		cmd.SetContext(ctx)
		res, err := signInCheckCompany(cmd, h.cfg, h.database, "google", companyCheckInput{Company: "Acme", Google: checkGoogleBlock()}, false, "")
		require.NoError(t, err)
		assert.Equal(t, checkCancelled, res.Result)
	})
	t.Run("own project json", func(t *testing.T) {
		_, ctx := setup(t)
		c, out := cmdWithFlags(t, googleAddCmd, map[string]string{
			"client-id": ownClientID, "client-secret-stdin": "true", "gmail": "true", "calendar": "true", "json": "true",
		})
		c.SetIn(strings.NewReader("own-secret\n"))
		c.SetContext(ctx)
		require.NoError(t, runGoogleAdd(c, nil), out.String())
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		var res companyCheckResult
		require.NoError(t, json.Unmarshal([]byte(lines[len(lines)-1]), &res), out.String())
		assert.Equal(t, checkCancelled, res.Result)
	})
}

// `google add --client-id … --json` listens for SIGTERM itself (the
// Desktop's stop): a real signal during the Calendar-only row lookup ends as
// the cancelled result line, not a killed process or a raw error.
func TestGoogleAddClientIDJSON_SIGTERMIsCancelledResult(t *testing.T) {
	h := newGoogleAddHarness(t, "a@example.com")
	policytest.Set(t, nil)
	row, err := h.database.CreateGoogleAccount(db.GoogleAccount{CalendarEnabled: true})
	require.NoError(t, err)
	require.NoError(t, calendar.NewAccountTokenStore(h.cfg.WorkspaceDir(), row).Save(&calendar.OAuthToken{AccessToken: "a", RefreshToken: "r"}))
	orig := googleAccountLogin
	t.Cleanup(func() { googleAccountLogin = orig })
	googleAccountLogin = func(ctx context.Context, _ calendar.GoogleOAuthConfig, _ string) (string, error) {
		require.NoError(t, syscall.Kill(os.Getpid(), syscall.SIGTERM))
		<-ctx.Done()
		return "", ctx.Err()
	}

	res, err := ownGoogleJSONResult(t)

	require.NoError(t, err)
	assert.Equal(t, checkCancelled, res.Result)
}

// connectSince takes the earlier of the preflight check and the sign-in's
// opening, so `slack connect --account` / the connect Re-login hold a purge
// that started after the preflight — before the browser — against the
// write too (#2521).
func TestConnectSince_EarlierOfPreflightAndOpened(t *testing.T) {
	opened := time.Date(2026, 6, 1, 10, 0, 5, 0, time.UTC)
	assert.Equal(t, "2026-06-01T10:00:00Z", connectSince("2026-06-01T10:00:00Z", opened))
	assert.Equal(t, "2026-06-01T10:00:05Z", connectSince("2026-06-01T10:00:09Z", opened))
	assert.Equal(t, "2026-06-01T10:00:05Z", connectSince("", opened))
	assert.Equal(t, "2026-06-01T10:00:00Z", connectSince("2026-06-01T10:00:00Z", time.Time{}))

	// A purge that started between the preflight and the opening and ran to
	// its end while the consent was open refuses the write.
	env := newConnectEnv(t)
	id := env.seedAccount(t, connTeam, connRetiredID)
	stubSlackIdentity(t, connUser, connTeam)
	startAndFinishPurge(t, env.db, env.cfg.WorkspaceDir(), "slack", id)
	backdatePurge(t, env.db, "slack", id) // started 2026-01-01T00:00:00Z
	tgt := connTarget(connNewID)
	tgt.AccountID = id
	since := connectSince(earlierCheck, time.Date(2026, 1, 1, 0, 0, 30, 0, time.UTC))
	_, _, err := writeConnectedAccount(context.Background(), env.cfg, env.db, tgt, connGrant(connNewID), since, io.Discard)
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.Equal(t, "purged", env.account(t, id).Status)
}

// A stop that lands while the Google grant's row lookup still answers ends
// before the first write: `google add --client-id --json` and `company check
// google` give the cancelled result line and store nothing.
func TestGoogleGrantStoppedAfterLookup_CancelledBeforeWrites(t *testing.T) {
	setup := func(t *testing.T) (*googleAddHarness, context.Context) {
		h := newGoogleAddHarness(t, "a@example.com")
		policytest.Set(t, nil)
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		login := googleOAuthLogin
		googleOAuthLogin = func(c context.Context, cfg calendar.GoogleOAuthConfig, w io.Writer, o ...calendar.LoginOptions) (*calendar.OAuthToken, error) {
			tok, err := login(c, cfg, w, o...)
			cancel() // the stop lands once the consent is back
			return tok, err
		}
		return h, ctx
	}
	stored := func(t *testing.T, h *googleAddHarness) {
		t.Helper()
		entries, _, err := company.NewStore(h.cfg.WorkspaceDir()).LoadAll("")
		require.NoError(t, err)
		assert.Empty(t, entries, "no bundle stored")
		accounts, err := h.database.ListGoogleAccounts()
		require.NoError(t, err)
		assert.Empty(t, accounts, "no row")
	}
	t.Run("own project json", func(t *testing.T) {
		h, ctx := setup(t)
		c, out := cmdWithFlags(t, googleAddCmd, map[string]string{
			"client-id": ownClientID, "client-secret-stdin": "true", "gmail": "true", "calendar": "true", "json": "true",
		})
		c.SetIn(strings.NewReader("own-secret\n"))
		c.SetContext(ctx)
		require.NoError(t, runGoogleAdd(c, nil), out.String())
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		var res companyCheckResult
		require.NoError(t, json.Unmarshal([]byte(lines[len(lines)-1]), &res), out.String())
		assert.Equal(t, checkCancelled, res.Result)
		stored(t, h)
	})
	t.Run("company check", func(t *testing.T) {
		h, ctx := setup(t)
		cmd, _ := cmdWithFlags(t, companyCheckCmd, nil)
		cmd.SetContext(ctx)
		res, err := signInCheckCompany(cmd, h.cfg, h.database, "google", companyCheckInput{Company: "Acme", Google: checkGoogleBlock()}, false, "")
		require.NoError(t, err)
		assert.Equal(t, checkCancelled, res.Result)
		stored(t, h)
	})
}

// A Slack sign-in whose ok write fails for another reason than a purge
// (here a trigger standing in for a lock timeout) fails: without the ok's
// access_ok_at a due purge could still start, so it never reports success.
func TestSlackLoginOKWriteFails_LoginFails(t *testing.T) {
	cfg, database, id := slackLoginEnv(t)
	_, err := database.Exec(`CREATE TEMP TRIGGER fail_login_ok BEFORE UPDATE OF access_ok_at ON slack_accounts
		BEGIN SELECT RAISE(ABORT, 'database is locked'); END`)
	require.NoError(t, err)

	_, err = connectSlackAccount(context.Background(), cfg, database, id,
		&auth.OAuthResult{AccessToken: "xoxp-new"}, false, "", &bytes.Buffer{})
	require.Error(t, err)
	assert.NotErrorIs(t, err, errLoginDuringPurge)
	assert.Contains(t, err.Error(), "recording auth state")
	assert.Empty(t, accessOKAt(t, database, "slack_accounts", id))
}

// The same failure on a new row (`slack add`): the row is rolled back and
// keeps no token on disk.
func TestSlackLoginOKWriteFails_NewRowKeepsNoToken(t *testing.T) {
	cfg, database, id := slackLoginEnv(t)
	_, err := database.Exec(`CREATE TEMP TRIGGER fail_login_ok BEFORE UPDATE OF access_ok_at ON slack_accounts
		BEGIN SELECT RAISE(ABORT, 'database is locked'); END`)
	require.NoError(t, err)

	_, err = connectSlackAccount(context.Background(), cfg, database, id,
		&auth.OAuthResult{AccessToken: "xoxp-new"}, true, "", &bytes.Buffer{})
	require.Error(t, err)
	assert.False(t, secretstoretest.Has(t, watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id)), "no token left for the rolled-back row")
	assert.Equal(t, "removed", rowStatus(t, database, "slack_accounts", id))
}
