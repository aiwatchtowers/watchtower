package cmd

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/auth"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/purge"
	"watchtower/internal/secretstore/secretstoretest"
	watchtowerslack "watchtower/internal/slack"
)

// addEnv is a database with the build's Slack app and a stubbed identity
// (team T0TEAM, user U0OWNER) for addSlackAccount.
func addEnv(t *testing.T) (*config.Config, *db.DB) {
	t.Helper()
	setSlackBuild(t, "111.222", "test-secret", "")
	stubSlackIdentityServer(t, "U0OWNER", "T0TEAM", "Acme Corp", "acme")
	t.Setenv("HOME", t.TempDir())
	return &config.Config{ActiveWorkspace: "test"}, db.OpenTestDB(t)
}

// hiddenSlackRow makes a row of team T0TEAM signed in as user, connected
// once (access_ok_at stamped), then given status (removed or purged).
func hiddenSlackRow(t *testing.T, database *db.DB, user, status, clientID string) int64 {
	t.Helper()
	id, err := database.CreateSlackAccount(db.SlackAccount{Label: "old"})
	require.NoError(t, err)
	require.NoError(t, database.UpdateSlackAccountConnection(id, "T0TEAM", "Acme Corp", "acme", watchtowerslack.Namespace(id, user)))
	if clientID != "" {
		require.NoError(t, database.SetSlackAccountClientID(id, clientID))
	}
	require.NoError(t, database.SetSlackAccountAuthState(id, "ok", ""))
	require.NoError(t, database.SetSlackAccountRemoved(id))
	if status == "purged" {
		_, err := database.Exec(`UPDATE slack_accounts SET status = 'purged' WHERE id = ?`, id)
		require.NoError(t, err)
	}
	return id
}

func slackAccountCount(t *testing.T, database *db.DB) int {
	t.Helper()
	all, err := database.ListSlackAccounts()
	require.NoError(t, err)
	return len(all)
}

// Add Slack Workspace for the team of a removed row, as the same Slack user,
// brings that row back (#2519): the same id, `ok`, enabled, the new token,
// no second row, and its scheduled purge is cancelled on the next pass.
func TestAddSlackAccount_RestoresRemovedRowAndCancelsPurge(t *testing.T) {
	cfg, database := addEnv(t)
	hidden := hiddenSlackRow(t, database, "U0OWNER", "removed", "")
	// Its last access an hour ago: the pass schedules its zero-lease purge.
	_, err := database.Exec(`UPDATE slack_accounts SET access_ok_at = ? WHERE id = ?`,
		time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), hidden)
	require.NoError(t, err)
	rules := purge.Rules(true, func(string) bool { return true })
	_, err = purge.Apply(database, rules, true, time.Now())
	require.NoError(t, err)
	open, err := database.ListAccountPurges(true)
	require.NoError(t, err)
	require.Len(t, open, 1, "the removed row has its zero-lease purge scheduled")

	var warn bytes.Buffer
	id, identity, restored, err := addSlackAccount(context.Background(), cfg, database,
		&auth.OAuthResult{AccessToken: "xoxp-new"}, "111.222", "", &warn)
	require.NoError(t, err)
	assert.True(t, restored)
	assert.Equal(t, hidden, id)
	assert.Equal(t, "T0TEAM", identity.TeamID)
	assert.Equal(t, 1, slackAccountCount(t, database), "no new row")

	acct, err := database.GetSlackAccount(id)
	require.NoError(t, err)
	assert.Equal(t, "ok", acct.Status)
	assert.True(t, acct.Enabled)
	assert.Equal(t, "old", acct.Label, "no --label keeps the name")
	tok, err := watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id).Load()
	require.NoError(t, err)
	require.NotNil(t, tok)
	assert.Equal(t, "xoxp-new", tok.AccessToken)

	got, err := purge.Apply(database, rules, true, time.Now())
	require.NoError(t, err)
	assert.Equal(t, []int64{open[0].ID}, got.Cancel, "adding it back cancels its purge")
}

// A purged row on a company's app comes back through the build's app too:
// its token is gone, so there is nothing of the company app to protect.
func TestAddSlackAccount_RestoresPurgedRowOfCompanyApp(t *testing.T) {
	cfg, database := addEnv(t)
	hidden := hiddenSlackRow(t, database, "U0OWNER", "purged", "999.company")
	require.NoError(t, database.SetAccountCompany("slack", hidden, "acme"))

	var warn bytes.Buffer
	id, _, restored, err := addSlackAccount(context.Background(), cfg, database,
		&auth.OAuthResult{AccessToken: "xoxp-new", Scope: "channels:read"}, "111.222", "Work", &warn)
	require.NoError(t, err)
	assert.True(t, restored)
	assert.Equal(t, hidden, id)
	acct, err := database.GetSlackAccount(id)
	require.NoError(t, err)
	assert.Equal(t, "ok", acct.Status)
	assert.True(t, acct.Enabled)
	assert.Equal(t, "111.222", acct.ClientID)
	assert.Equal(t, "Work", acct.Label, "--label renames the restored row")
	assert.Empty(t, acct.CompanySlug, "the build's app is not the company's: the tie goes")
	assert.Contains(t, warn.String(), "did not grant chat:write", "a restore warns about the send scope as an add does")
}

// A restore whose `ok` write fails is an error, never a restore: the row
// stays hidden and disabled, so its scheduled purge is not cancelled behind
// a success message.
func TestAddSlackAccount_RestoreOKWriteFailureIsAnError(t *testing.T) {
	cfg, database := addEnv(t)
	hidden := hiddenSlackRow(t, database, "U0OWNER", "removed", "")
	_, err := database.Exec(`CREATE TRIGGER fail_ok BEFORE UPDATE OF status ON slack_accounts
        WHEN NEW.status = 'ok' BEGIN SELECT RAISE(ABORT, 'ok write refused'); END`)
	require.NoError(t, err)

	_, _, restored, err := addSlackAccount(context.Background(), cfg, database,
		&auth.OAuthResult{AccessToken: "xoxp-new"}, "111.222", "", &bytes.Buffer{})
	require.ErrorContains(t, err, "ok write refused")
	assert.False(t, restored)
	acct, err := database.GetSlackAccount(hidden)
	require.NoError(t, err)
	assert.Equal(t, "removed", acct.Status)
	assert.False(t, acct.Enabled)
	assert.Equal(t, 1, slackAccountCount(t, database))
}

// A hidden row of another Slack user is never taken over: a new row is added
// and the hidden one is left as it was.
func TestAddSlackAccount_OtherUsersHiddenRowLeftAlone(t *testing.T) {
	cfg, database := addEnv(t)
	hidden := hiddenSlackRow(t, database, "U0SOMEONE", "removed", "")

	id, _, restored, err := addSlackAccount(context.Background(), cfg, database,
		&auth.OAuthResult{AccessToken: "xoxp-new"}, "111.222", "", &bytes.Buffer{})
	require.NoError(t, err)
	assert.False(t, restored)
	assert.NotEqual(t, hidden, id)
	assert.Equal(t, 2, slackAccountCount(t, database))
	old, err := database.GetSlackAccount(hidden)
	require.NoError(t, err)
	assert.Equal(t, "removed", old.Status)
	assert.False(t, old.Enabled)
}

// A visible row of the team still refuses the add, naming that row.
func TestAddSlackAccount_VisibleRowRefuses(t *testing.T) {
	cfg, database := addEnv(t)
	live, err := database.CreateSlackAccount(db.SlackAccount{})
	require.NoError(t, err)
	require.NoError(t, database.UpdateSlackAccountConnection(live, "T0TEAM", "Acme Corp", "acme", watchtowerslack.Namespace(live, "U0OWNER")))

	_, _, _, err = addSlackAccount(context.Background(), cfg, database,
		&auth.OAuthResult{AccessToken: "xoxp-new"}, "111.222", "", &bytes.Buffer{})
	require.ErrorContains(t, err, "already connected as account")
	assert.Equal(t, 1, slackAccountCount(t, database), "the refused add leaves no row")
}

// While the hidden row's purge runs, the add is refused and writes nothing:
// no token, no new row, the row still hidden.
func TestAddSlackAccount_RefusedWhilePurgeRuns(t *testing.T) {
	cfg, database := addEnv(t)
	hidden := hiddenSlackRow(t, database, "U0OWNER", "removed", "")
	startRunningPurge(t, database, "slack", hidden)

	_, _, _, err := addSlackAccount(context.Background(), cfg, database,
		&auth.OAuthResult{AccessToken: "xoxp-new"}, "111.222", "", &bytes.Buffer{})
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.Equal(t, 1, slackAccountCount(t, database))
	assert.False(t, secretstoretest.Has(t, watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), hidden)))
	acct, err := database.GetSlackAccount(hidden)
	require.NoError(t, err)
	assert.Equal(t, "removed", acct.Status)
}
