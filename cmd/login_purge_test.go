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
	_, err = loginAndSaveGoogleToken(cmd, cfg, database, id, calendar.GoogleOAuthConfig{}, false, nil, true, false, false)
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

// startPurgeAfterLoginCheck starts the account's purge right after the
// login's refuseLoginDuringPurge found none running: the daemon's start
// landing between the login's check and its ok write (#2521).
func startPurgeAfterLoginCheck(t *testing.T, database *db.DB, source string, id int64) {
	t.Helper()
	orig := afterLoginPurgeCheck
	started := false
	afterLoginPurgeCheck = func(s string, a int64) {
		if !started && s == source && a == id {
			started = true
			startRunningPurge(t, database, source, id)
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

// runningPurge is the account's running ledger row.
func runningPurge(t *testing.T, database *db.DB, source string, id int64) db.AccountPurge {
	t.Helper()
	rows, err := database.ListAccountPurges(true)
	require.NoError(t, err)
	for _, r := range rows {
		if r.Source == source && r.AccountID == id {
			require.Equal(t, "running", r.State)
			return r
		}
	}
	t.Fatalf("no open %s purge of account %d", source, id)
	return db.AccountPurge{}
}

// finishPurge runs the account's running purge to its end, as the daemon would.
func finishPurge(t *testing.T, database *db.DB, workspaceDir, source string, id int64) {
	t.Helper()
	done, err := purge.Run(context.Background(), database, workspaceDir, runningPurge(t, database, source, id),
		purge.Rules(true, func(string) bool { return true }), time.Hour)
	require.NoError(t, err)
	require.True(t, done)
}

// A purge that starts between the Slack login's check and its ok write
// refuses the ok (#2521): the login fails with the purge refusal and stamps
// no access, the purge row stays running, and the token file the login
// saved under the token lock goes with the purge's delete, which takes the
// same lock — the account ends purged.
func TestSlackLoginPurgeStartsAfterCheck_Refused(t *testing.T) {
	stubSlackIdentityServer(t, "U0OWNER", "T0TEAM", "Acme Corp", "acme")
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test"}
	database := db.OpenTestDB(t)
	id, err := database.CreateSlackAccount(db.SlackAccount{})
	require.NoError(t, err)
	startPurgeAfterLoginCheck(t, database, "slack", id)

	_, err = connectSlackAccount(context.Background(), cfg, database, id,
		&auth.OAuthResult{AccessToken: "xoxp-new"}, false, "", &bytes.Buffer{})
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.Empty(t, accessOKAt(t, database, "slack_accounts", id), "no access stamped")
	runningPurge(t, database, "slack", id)

	finishPurge(t, database, cfg.WorkspaceDir(), "slack", id)
	assert.False(t, watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id).Exists(), "the purge deleted the token")
	acct, err := database.GetSlackAccount(id)
	require.NoError(t, err)
	assert.Equal(t, "purged", acct.Status)
}

// The connect flow (PKCE connect, `slack add` restore, company chain) checks
// under the token lock; a purge started right after that check refuses the
// ok write with the connect's own refusal text.
func TestWriteSlackGrantPurgeStartsAfterCheck_Refused(t *testing.T) {
	env := newTeamGuardEnv(t, "T_HOME", "Acme")
	startPurgeAfterLoginCheck(t, env.db, "slack", env.id)
	before := accessOKAt(t, env.db, "slack_accounts", env.id)

	_, err := writeSlackGrant(context.Background(), env.cfg, env.db, env.id,
		slackIdentity{TeamID: "T_HOME", TeamName: "Acme", UserID: "U_OWNER"},
		slackconnect.Grant{AccessToken: "xoxp-new", ClientID: "5555.6666", TeamID: "T_HOME", UserID: "U_OWNER"}, "", &bytes.Buffer{})
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.Contains(t, err.Error(), "is being deleted")
	assert.Equal(t, before, accessOKAt(t, env.db, "slack_accounts", env.id), "no access stamped")
	runningPurge(t, env.db, "slack", env.id)

	finishPurge(t, env.db, env.cfg.WorkspaceDir(), "slack", env.id)
	assert.False(t, watchtowerslack.NewTokenStore(env.cfg.WorkspaceDir(), env.id).Exists(), "the purge deleted the token")
}

// Jira saves its token outside the ok write's statement and lock: a refused
// ok deletes the sign-in files itself, since they may have landed after the
// purge's own delete.
func TestJiraLoginPurgeStartsAfterCheck_RefusedAndFilesDropped(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test"}
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700))
	database := db.OpenTestDB(t)
	id, err := database.CreateJiraAccount(db.JiraAccount{})
	require.NoError(t, err)
	orig := jiraConnectOwner
	jiraConnectOwner = func(context.Context, io.Writer, *db.DB, int64, myselfGetter) {}
	t.Cleanup(func() { jiraConnectOwner = orig })
	startPurgeAfterLoginCheck(t, database, "jira", id)

	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	_, err = connectJiraAccount(cmd, cfg, database, id, jira.JiraOAuthConfig{}, false, &jira.OAuthToken{AccessToken: "new"},
		jira.CloudResource{ID: "c1", URL: "https://acme.example.com", Name: "acme"}, false)
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.False(t, jira.NewTokenStore(cfg.WorkspaceDir(), id).Exists(), "the refused login dropped its token")
	assert.Empty(t, accessOKAt(t, database, "jira_accounts", id), "no access stamped")
	runningPurge(t, database, "jira", id)
}

func TestLinearReloginPurgeStartsAfterCheck_RefusedAndFilesDropped(t *testing.T) {
	cfg := linearTestEnv(t, &acmeViewer)
	database := db.OpenTestDB(t)
	id, _, err := connectLinearAccount(context.Background(), cfg, database, &linear.Token{AccessToken: "old"}, "", linearTie{})
	require.NoError(t, err)
	acct, err := database.GetLinearAccount(id)
	require.NoError(t, err)
	before := accessOKAt(t, database, "linear_accounts", id)
	startPurgeAfterLoginCheck(t, database, "linear", id)

	err = relinkLinearAccount(context.Background(), cfg, database, acct, &linear.Token{AccessToken: "fresh"}, nil)
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.False(t, linear.NewTokenStore(cfg.WorkspaceDir(), id).Exists(), "the refused login dropped the token")
	assert.Equal(t, before, accessOKAt(t, database, "linear_accounts", id), "no access stamped")
	runningPurge(t, database, "linear", id)
}

// Google's ok write comes after the consent, the token save and the
// connection row: a purge that started since is refused there and the
// saved token is dropped.
func TestGoogleConnectionPurgeStartedSinceCheck_RefusedAndFilesDropped(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test"}
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700))
	database := db.OpenTestDB(t)
	id, err := database.CreateGoogleAccount(db.GoogleAccount{})
	require.NoError(t, err)
	store := calendar.NewAccountTokenStore(cfg.WorkspaceDir(), id)
	require.NoError(t, store.Save(&calendar.OAuthToken{AccessToken: "new", RefreshToken: "r"}))
	startRunningPurge(t, database, "google", id)

	err = recordGoogleConnection(io.Discard, io.Discard, "", cfg, database, id,
		googleConnectResult{wantGmail: true, gmEnabled: true, email: "owner@example.com"})
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.False(t, store.Exists(), "the refused login dropped the token")
	assert.Empty(t, accessOKAt(t, database, "google_accounts", id), "no access stamped")
	runningPurge(t, database, "google", id)
}
