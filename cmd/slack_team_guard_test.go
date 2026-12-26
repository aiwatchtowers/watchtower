package cmd

import (
	"bytes"
	"context"
	"io"
	"log"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/auth"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/secretstore/secretstoretest"
	watchtowerslack "watchtower/internal/slack"
	"watchtower/internal/slackconnect"
	"watchtower/internal/sync"
)

// teamGuardEnv is an install whose account #1 holds the home team's data
// (the legacy workspace row names it) and has a token file for it.
type teamGuardEnv struct {
	cfg *config.Config
	db  *db.DB
	id  int64
}

func newTeamGuardEnv(t *testing.T, rowTeamID, rowTeamName string) teamGuardEnv {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test"}
	database := db.OpenTestDB(t)
	require.NoError(t, database.UpsertWorkspace(db.Workspace{ID: "T_HOME", Name: "Acme"}))
	id, err := database.CreateSlackAccount(db.SlackAccount{Label: "Acme"})
	require.NoError(t, err)
	require.NoError(t, database.UpdateSlackAccountConnection(id, rowTeamID, rowTeamName, "", "1:U_OWNER"))
	require.NoError(t, watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id).Save(
		&watchtowerslack.Token{AccessToken: "xoxp-old", TeamID: rowTeamID}))
	return teamGuardEnv{cfg: cfg, db: database, id: id}
}

func (e teamGuardEnv) connect(t *testing.T) (slackIdentity, error) {
	t.Helper()
	identity, _, err := e.connectWarnings(t)
	return identity, err
}

// connectWarnings is connect returning what it printed as warnings.
func (e teamGuardEnv) connectWarnings(t *testing.T) (slackIdentity, string, error) {
	t.Helper()
	var warn bytes.Buffer
	identity, err := connectSlackAccount(context.Background(), e.cfg, e.db, e.id,
		&auth.OAuthResult{AccessToken: "xoxp-new", Scope: "chat:write"}, false, "", &warn)
	return identity, warn.String(), err
}

func (e teamGuardEnv) token(t *testing.T) *watchtowerslack.Token {
	t.Helper()
	tok, err := watchtowerslack.NewTokenStore(e.cfg.WorkspaceDir(), e.id).Load()
	require.NoError(t, err)
	require.NotNil(t, tok)
	return tok
}

func (e teamGuardEnv) addMessage(t *testing.T, at time.Time) {
	t.Helper()
	_, err := e.db.Exec(`INSERT INTO messages (channel_id, ts, text) VALUES (?, ?, '')`,
		watchtowerslack.Namespace(e.id, "C001"), strconv.FormatInt(at.Unix(), 10)+".000100")
	require.NoError(t, err)
}

func TestConnectSlackAccount_RefusesAnotherTeam(t *testing.T) {
	env := newTeamGuardEnv(t, "T_HOME", "Acme")
	require.NoError(t, env.db.SetSlackAccountSearchWatermark(env.id, "2026-03-01"))
	stubSlackIdentityServer(t, "U_OTHER", "T_OTHER", "Dev Sandbox", "dev")

	_, err := env.connect(t)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Dev Sandbox")
	assert.Contains(t, err.Error(), "Acme")
	assert.Equal(t, `sign in to "Acme", this account's Slack workspace (you chose "Dev Sandbox"); `+
		"to also connect the one you chose, use Add Slack Workspace (`watchtower slack add`)", err.Error(),
		"docs/guide/troubleshooting/account-needs-attention.md quotes this text")
	assert.Less(t, len(err.Error()), 200, "the Desktop shows only stderr's first 200 characters under Re-login")

	acct, err := env.db.GetSlackAccount(env.id)
	require.NoError(t, err)
	assert.Equal(t, "T_HOME", acct.TeamID, "nothing is written before the refusal")
	assert.Equal(t, "Acme", acct.TeamName)
	assert.Equal(t, "1:U_OWNER", acct.CurrentUserID)
	assert.Equal(t, "2026-03-01", acct.SearchLastDate)
	assert.Equal(t, "xoxp-old", env.token(t).AccessToken, "the token file is untouched")
}

func TestConnectSlackAccount_AcceptsTheSameTeam(t *testing.T) {
	env := newTeamGuardEnv(t, "T_HOME", "Acme")
	require.NoError(t, env.db.SetSlackAccountSearchWatermark(env.id, "2026-03-01"))
	env.addMessage(t, time.Date(2026, 2, 1, 12, 0, 0, 0, time.Local))
	stubSlackIdentityServer(t, "U_OWNER", "T_HOME", "Acme", "acme")

	_, err := env.connect(t)
	require.NoError(t, err)
	assert.Equal(t, "xoxp-new", env.token(t).AccessToken)
	acct, err := env.db.GetSlackAccount(env.id)
	require.NoError(t, err)
	assert.Equal(t, "ok", acct.Status)
	assert.Equal(t, "2026-03-01", acct.SearchLastDate, "a plain re-consent never rewinds the watermark")
}

func TestConnectSlackAccount_NoTeamYetAcceptsAnyTeam(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test"}
	database := db.OpenTestDB(t)
	// A legacy row seeded offline: no team, and no legacy workspace row.
	id, err := database.CreateSlackAccount(db.SlackAccount{})
	require.NoError(t, err)
	stubSlackIdentityServer(t, "U_OWNER", "T_ANY", "Any Team", "any")

	_, err = connectSlackAccount(context.Background(), cfg, database, id,
		&auth.OAuthResult{AccessToken: "xoxp-new"}, false, "", &bytes.Buffer{})
	require.NoError(t, err)
	acct, err := database.GetSlackAccount(id)
	require.NoError(t, err)
	assert.Equal(t, "T_ANY", acct.TeamID)
}

// A row a pre-#915 Re-login moved to another team is repaired by a sign-in
// into the home team: the row gets its team back, the status is ok, and the
// search watermark goes back to the newest stored message so the next search
// fetches the days the wrong team's empty searches skipped.
func TestConnectSlackAccount_RepairsMovedAccountAndRewindsWatermark(t *testing.T) {
	env := newTeamGuardEnv(t, "T_OTHER", "Dev Sandbox")
	require.NoError(t, env.db.SetSlackAccountAuthState(env.id, "error", "Signed in to a different Slack workspace"))
	today := time.Now()
	require.NoError(t, env.db.SetSlackAccountSearchWatermark(env.id, today.Format("2006-01-02")))
	newest := time.Date(today.Year(), today.Month(), today.Day(), 12, 0, 0, 0, time.Local).AddDate(0, 0, -9)
	env.addMessage(t, newest.AddDate(0, 0, -3))
	env.addMessage(t, newest)
	stubSlackIdentityServer(t, "U_OWNER", "T_HOME", "Acme", "acme")

	_, warn, err := env.connectWarnings(t)
	require.NoError(t, err)
	assert.NotContains(t, warn, "slack backfill", "the rewind covers the missed days")
	acct, err := env.db.GetSlackAccount(env.id)
	require.NoError(t, err)
	assert.Equal(t, "T_HOME", acct.TeamID)
	assert.Equal(t, "Acme", acct.TeamName)
	assert.Equal(t, "ok", acct.Status)
	assert.Empty(t, acct.Error)
	assert.Equal(t, newest.Format("2006-01-02"), acct.SearchLastDate)
	assert.Equal(t, "T_HOME", env.token(t).TeamID)
}

func TestConnectSlackAccount_RepairKeepsAnOlderWatermark(t *testing.T) {
	env := newTeamGuardEnv(t, "T_OTHER", "Dev Sandbox")
	require.NoError(t, env.db.SetSlackAccountSearchWatermark(env.id, "2026-03-01"))
	env.addMessage(t, time.Date(2026, 3, 5, 12, 0, 0, 0, time.Local))
	stubSlackIdentityServer(t, "U_OWNER", "T_HOME", "Acme", "acme")

	_, warn, err := env.connectWarnings(t)
	require.NoError(t, err)
	assert.Empty(t, warn, "the next sync searches from the older watermark: nothing to warn about")
	acct, err := env.db.GetSlackAccount(env.id)
	require.NoError(t, err)
	assert.Equal(t, "T_HOME", acct.TeamID)
	assert.Equal(t, "2026-03-01", acct.SearchLastDate, "a watermark older than the newest message stays")
}

// The newest stored message sits on the watermark's own day (the other
// team's messages may be stored under the account): no rewind, one warning
// pointing at the backfill.
func TestConnectSlackAccount_RepairOnTheWatermarkDayWarnsOnce(t *testing.T) {
	env := newTeamGuardEnv(t, "T_OTHER", "Dev Sandbox")
	require.NoError(t, env.db.SetSlackAccountSearchWatermark(env.id, "2026-03-05"))
	env.addMessage(t, time.Date(2026, 3, 5, 12, 0, 0, 0, time.Local))
	stubSlackIdentityServer(t, "U_OWNER", "T_HOME", "Acme", "acme")

	_, warn, err := env.connectWarnings(t)
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(warn, "watchtower slack backfill --account 1"), warn)
	acct, err := env.db.GetSlackAccount(env.id)
	require.NoError(t, err)
	assert.Equal(t, "2026-03-05", acct.SearchLastDate)
}

// The connect flow's write repairs a moved account the same way and warns
// with the same backfill pointer (review m7).
func TestWriteSlackGrant_RepairOnTheWatermarkDayWarnsWithBackfill(t *testing.T) {
	env := newTeamGuardEnv(t, "T_OTHER", "Dev Sandbox")
	require.NoError(t, env.db.SetSlackAccountSearchWatermark(env.id, "2026-03-05"))
	env.addMessage(t, time.Date(2026, 3, 5, 12, 0, 0, 0, time.Local))

	var warn bytes.Buffer
	_, err := writeSlackGrant(context.Background(), env.cfg, env.db, env.id,
		slackIdentity{TeamID: "T_HOME", TeamName: "Acme", UserID: "U_OWNER"},
		slackconnect.Grant{AccessToken: "xoxp-new", ClientID: "5555.6666", TeamID: "T_HOME", UserID: "U_OWNER"}, "", "", &warn)
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(warn.String(), "watchtower slack backfill --account 1"), warn.String())
	acct, err := env.db.GetSlackAccount(env.id)
	require.NoError(t, err)
	assert.Equal(t, "T_HOME", acct.TeamID)
}

// `slack add` of a team another live account already holds would sync the
// same team twice under two namespaces: refused, the new row rolled back.
func TestConnectSlackAccount_NewRowRefusesATeamAlreadyConnected(t *testing.T) {
	env := newTeamGuardEnv(t, "T_HOME", "Acme")
	id, err := env.db.CreateSlackAccount(db.SlackAccount{})
	require.NoError(t, err)
	stubSlackIdentityServer(t, "U_OWNER", "T_HOME", "Acme", "acme")

	_, err = connectSlackAccount(context.Background(), env.cfg, env.db, id,
		&auth.OAuthResult{AccessToken: "xoxp-dup"}, true, "", &bytes.Buffer{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already connected")
	added, err := env.db.GetSlackAccount(id)
	require.NoError(t, err)
	assert.Equal(t, "removed", added.Status)
	assert.Empty(t, added.TeamID)
	assert.False(t, secretstoretest.Has(t, watchtowerslack.NewTokenStore(env.cfg.WorkspaceDir(), id)))
}

// `auth login` decides its workspace on the home team too, so the auth
// login path can repair a moved account #1 and still refuses the other team.
func TestReusableSlackWorkspace_UsesTheHomeTeam(t *testing.T) {
	_, configPath := workspaceInitHome(t)
	_, err := initWorkspace(configPath, "", "default", false)
	require.NoError(t, err)
	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	database, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	require.NoError(t, database.UpsertWorkspace(db.Workspace{ID: "T_HOME", Name: "Acme"}))
	id, err := database.CreateSlackAccount(db.SlackAccount{})
	require.NoError(t, err)
	require.NoError(t, database.UpdateSlackAccountConnection(id, "T_OTHER", "Dev Sandbox", "", ""))
	require.NoError(t, database.Close())

	ws, err := reusableSlackWorkspace(cfg, "T_HOME", false)
	require.NoError(t, err)
	assert.Equal(t, "default", ws)

	_, err = reusableSlackWorkspace(cfg, "T_OTHER", false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Acme")
}

func TestConnectSlackAccount_RefusalFitsTheDesktopLineWithLongNames(t *testing.T) {
	env := newTeamGuardEnv(t, "T_HOME", "Acme")
	_, err := env.db.Exec(`UPDATE workspace SET name = 'Acme Engineering Worldwide'`)
	require.NoError(t, err)
	stubSlackIdentityServer(t, "U_OTHER", "T_OTHER", "Acme Dev Sandbox Workspace", "dev")

	_, err = env.connect(t)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "watchtower slack add")
	assert.Less(t, len(err.Error()), 200, err.Error())
}

// A removed account keeps its row but no longer holds the team: adding the
// team again is allowed. So is the other team a moved account #1 was signed
// in to, because duplicates compare home teams.
func TestConnectSlackAccount_NewRowAllowsRemovedOrMovedTeams(t *testing.T) {
	env := newTeamGuardEnv(t, "T_OTHER", "Dev Sandbox") // moved: home T_HOME
	gone, err := env.db.CreateSlackAccount(db.SlackAccount{})
	require.NoError(t, err)
	require.NoError(t, env.db.UpdateSlackAccountConnection(gone, "T_THIRD", "Third", "", ""))
	require.NoError(t, env.db.SetSlackAccountRemoved(gone))

	for _, team := range []string{"T_OTHER", "T_THIRD"} {
		id, err := env.db.CreateSlackAccount(db.SlackAccount{})
		require.NoError(t, err)
		stubSlackIdentityServer(t, "U_OWNER", team, "Team "+team, "t")
		_, err = connectSlackAccount(context.Background(), env.cfg, env.db, id,
			&auth.OAuthResult{AccessToken: "xoxp-" + team}, true, "", &bytes.Buffer{})
		require.NoError(t, err, team)
	}
}

func TestConnectSlackAccount_RepairWithoutMessagesOrWatermarkLeavesItAlone(t *testing.T) {
	env := newTeamGuardEnv(t, "T_OTHER", "Dev Sandbox")
	require.NoError(t, env.db.SetSlackAccountSearchWatermark(env.id, "2026-03-01"))
	stubSlackIdentityServer(t, "U_OWNER", "T_HOME", "Acme", "acme")
	_, warn, err := env.connectWarnings(t)
	require.NoError(t, err)
	assert.Contains(t, warn, "watchtower slack backfill --account 1")
	acct, err := env.db.GetSlackAccount(env.id)
	require.NoError(t, err)
	assert.Equal(t, "2026-03-01", acct.SearchLastDate, "no stored message: nothing to rewind to")

	env2 := newTeamGuardEnv(t, "T_OTHER", "Dev Sandbox")
	env2.addMessage(t, time.Date(2026, 2, 1, 12, 0, 0, 0, time.Local))
	_, warn, err = env2.connectWarnings(t)
	require.NoError(t, err)
	assert.Empty(t, warn, "a first sync fetches everything: no warning")
	acct, err = env2.db.GetSlackAccount(env2.id)
	require.NoError(t, err)
	assert.Empty(t, acct.SearchLastDate, "no watermark stays a first run")
}

// wireSlackSyncers hands each orchestrator its token file's team: the row is
// on the home team but the token names another one, so the daemon's sync of
// the account is refused before anything is written.
func TestWireSlackSyncers_PassesTheTokenTeam(t *testing.T) {
	database, _ := slackBackfillEnv(t, "T_HOME")
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	require.NoError(t, watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), 1).Save(
		&watchtowerslack.Token{AccessToken: "xoxp-test", TeamID: "T_OTHER"}))

	orchs, _ := wireSlackSyncers(context.Background(), database, cfg, legacyImport{}, log.New(io.Discard, "", 0))
	require.Len(t, orchs, 1)
	err = orchs[0].Run(context.Background(), sync.SyncOptions{})
	require.ErrorIs(t, err, sync.ErrSlackTeamMismatch)
	has, herr := database.SlackAccountHasMessages(1)
	require.NoError(t, herr)
	assert.False(t, has, "nothing is synced for another team's token")
}

// A sign-in through the build's app never replaces the token of the row it
// resolved to when that row is on a company app (connect) or the retired
// shared app (move): whatever account `auth login` or `slack login` landed
// on, the credential stays (verify round 1).
func TestConnectSlackAccount_BuiltinSignInRefusedOnACompanyAppRow(t *testing.T) {
	for _, tc := range []struct{ name, rowClient, want string }{
		{name: "company app", rowClient: "4000.0004", want: "watchtower slack login --account 1"},
		{name: "retired shared app", rowClient: "1000.0001", want: "retired shared Slack app"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setSlackBuild(t, "2000.0002", "test-secret", "1000.0001")
			env := newTeamGuardEnv(t, "T_HOME", "Acme")
			require.NoError(t, env.db.SetSlackAccountClientID(env.id, tc.rowClient))
			stubSlackIdentityServer(t, "U_OWNER", "T_HOME", "Acme", "acme")

			_, err := connectSlackAccount(context.Background(), env.cfg, env.db, env.id,
				&auth.OAuthResult{AccessToken: "xoxp-builtin"}, false, "2000.0002", &bytes.Buffer{})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.Equal(t, "xoxp-old", env.token(t).AccessToken, "the credential is not replaced")
			acct, err := env.db.GetSlackAccount(env.id)
			require.NoError(t, err)
			assert.Equal(t, tc.rowClient, acct.ClientID)
		})
	}
}

// The build's own app re-consenting its own row still works.
func TestConnectSlackAccount_BuiltinSignInOnItsOwnRow(t *testing.T) {
	setSlackBuild(t, "2000.0002", "test-secret", "1000.0001")
	env := newTeamGuardEnv(t, "T_HOME", "Acme")
	require.NoError(t, env.db.SetSlackAccountClientID(env.id, "2000.0002"))
	stubSlackIdentityServer(t, "U_OWNER", "T_HOME", "Acme", "acme")
	_, err := connectSlackAccount(context.Background(), env.cfg, env.db, env.id,
		&auth.OAuthResult{AccessToken: "xoxp-builtin"}, false, "2000.0002", &bytes.Buffer{})
	require.NoError(t, err)
	assert.Equal(t, "xoxp-builtin", env.token(t).AccessToken)
}

// A connect that saved the company app's token file and stopped before the
// row update leaves the row naming the build's app: the token file's
// client_id wins, so a builtin sign-in still does not replace the rotating
// company credential (verify round 2, A6).
func TestConnectSlackAccount_BuiltinSignInReadsTheTokenFilesApp(t *testing.T) {
	setSlackBuild(t, "2000.0002", "test-secret", "1000.0001")
	env := newTeamGuardEnv(t, "T_HOME", "Acme")
	require.NoError(t, env.db.SetSlackAccountClientID(env.id, "2000.0002"))
	require.NoError(t, watchtowerslack.NewTokenStore(env.cfg.WorkspaceDir(), env.id).Save(&watchtowerslack.Token{
		AccessToken: "xoxe.xoxp-company", TeamID: "T_HOME", RefreshToken: "xoxe-1-company", ClientID: "4000.0004",
	}))
	stubSlackIdentityServer(t, "U_OWNER", "T_HOME", "Acme", "acme")

	_, err := connectSlackAccount(context.Background(), env.cfg, env.db, env.id,
		&auth.OAuthResult{AccessToken: "xoxp-builtin"}, false, "2000.0002", &bytes.Buffer{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "watchtower slack login --account 1")
	assert.Equal(t, "xoxe.xoxp-company", env.token(t).AccessToken, "the company credential stays")
}

// A refused builtin sign-in changes nothing: not the connection columns,
// not the search watermark of a moved account (verify round 2).
func TestConnectSlackAccount_RefusedSignInWritesNothing(t *testing.T) {
	setSlackBuild(t, "2000.0002", "test-secret", "1000.0001")
	env := newTeamGuardEnv(t, "T_OTHER", "Dev Sandbox")
	require.NoError(t, env.db.SetSlackAccountClientID(env.id, "4000.0004"))
	require.NoError(t, env.db.SetSlackAccountSearchWatermark(env.id, "2026-03-09"))
	env.addMessage(t, time.Date(2026, 3, 5, 12, 0, 0, 0, time.Local))
	before, err := env.db.GetSlackAccount(env.id)
	require.NoError(t, err)
	stubSlackIdentityServer(t, "U_OWNER", "T_HOME", "Acme", "acme")

	_, err = connectSlackAccount(context.Background(), env.cfg, env.db, env.id,
		&auth.OAuthResult{AccessToken: "xoxp-builtin"}, false, "2000.0002", &bytes.Buffer{})
	require.Error(t, err)
	after, err := env.db.GetSlackAccount(env.id)
	require.NoError(t, err)
	assert.Equal(t, before, after, "team, user and watermark unchanged")
	assert.Equal(t, "xoxp-old", env.token(t).AccessToken)
}
