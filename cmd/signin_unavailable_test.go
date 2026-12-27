package cmd

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/calendar"
	"watchtower/internal/chatengine"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/jira"
	"watchtower/internal/macload"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/secretstore"
	"watchtower/internal/secretstore/secretstoretest"
	watchtowerslack "watchtower/internal/slack"
	"watchtower/internal/tower"
)

// legacySignIn is an account whose only sign-in is the old single-account
// one, and the start of the daemon for its source.
type legacySignIn struct {
	state func() (status, msg string)
	wire  func() (wired bool)
	kept  func() bool // the old sign-in is still there
}

func legacySignIns() map[string]func(t *testing.T, cfg *config.Config, database *db.DB) legacySignIn {
	ctx := context.Background()
	return map[string]func(t *testing.T, cfg *config.Config, database *db.DB) legacySignIn{
		"google": func(t *testing.T, cfg *config.Config, database *db.DB) legacySignIn {
			stubGoogleAccountEmailFetcher(t, noEmailFetcher)
			stubGoogleClients(t, nil, nil)
			id := newGoogleAccount(t, database, cfg, "legacy", "")
			path := calendar.LegacyTokenFile(cfg.WorkspaceDir())
			require.NoError(t, writeLegacyToken(path, "old"))
			return legacySignIn{
				state: func() (string, string) { return googleStatus(t, database, id) },
				wire: func() bool {
					var imported legacyImport
					imported.accountID, imported.err = ensureLegacyGoogleAccount(ctx, cfg, database, quietTestLogger())
					cal, gm := wireGoogleSyncers(ctx, cfg, database, imported, quietTestLogger())
					return len(cal)+len(gm) > 0
				},
				kept: func() bool { return fileIsThere(t, path) },
			}
		},
		"jira": func(t *testing.T, cfg *config.Config, database *db.DB) legacySignIn {
			t.Setenv("WATCHTOWER_JIRA_CLIENT_ID", "test-client")
			id, err := database.CreateJiraAccount(db.JiraAccount{CloudID: "cloud-legacy", SiteURL: "https://acme.atlassian.net"})
			require.NoError(t, err)
			path := writeLegacyJiraToken(t, cfg.WorkspaceDir())
			return legacySignIn{
				state: func() (string, string) {
					a, err := database.GetJiraAccount(id)
					require.NoError(t, err)
					return a.Status, a.Error
				},
				wire: func() bool {
					var imported legacyImport
					imported.accountID, imported.err = ensureLegacyJiraAccount(cfg, database, quietTestLogger())
					_, clients := buildAtlassianClients(cfg, database, imported, quietTestLogger())
					return clients[id] != nil
				},
				kept: func() bool { return fileIsThere(t, path) },
			}
		},
		"slack": func(t *testing.T, cfg *config.Config, database *db.DB) legacySignIn {
			stubSlackIdentityServer(t, "U0OWNER", "T0TEAM", "Acme Corp", "acme")
			cfg.Workspaces["test"].SlackToken = "xoxp-legacy-token"
			configPath := writeLegacyConfig(t, "xoxp-legacy-token")
			id, err := database.CreateSlackAccount(db.SlackAccount{})
			require.NoError(t, err)
			return legacySignIn{
				state: func() (string, string) {
					a, err := database.GetSlackAccount(id)
					require.NoError(t, err)
					return a.Status, a.Error
				},
				wire: func() bool {
					imported := prepareSignIns(ctx, cfg, database, quietTestLogger())
					orchs, unavailable := wireSlackSyncers(ctx, database, cfg, imported, quietTestLogger())
					assert.Equal(t, len(orchs) == 0, unavailable.of(id) != nil)
					return len(orchs) > 0
				},
				kept: func() bool { return legacyTokenInConfig(t, configPath) },
			}
		},
	}
}

func fileIsThere(t *testing.T, path string) bool {
	t.Helper()
	there, err := legacyFile(path).Exists()
	require.NoError(t, err)
	return there
}

func legacyTokenInConfig(t *testing.T, configPath string) bool {
	t.Helper()
	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	return legacySlackConfigToken(cfg) != ""
}

// An old sign-in the store cannot take now is no sign-in missing: the account
// is not wired, its row stays as it was, and the next start signs it in.
func TestLegacyImportUnavailableLeavesTheRow(t *testing.T) {
	for name, setup := range legacySignIns() {
		t.Run(name, func(t *testing.T) {
			cfg, database := tableFixture(t)
			s := setup(t, cfg, database)
			unlock := lockTestKey(t)

			assert.False(t, s.wire())
			status, msg := s.state()
			assert.Equal(t, "ok", status)
			assert.Empty(t, msg)
			assert.True(t, s.kept())

			unlock()
			assert.True(t, s.wire())
			status, msg = s.state()
			assert.Equal(t, "ok", status)
			assert.Empty(t, msg)
			assert.False(t, s.kept())
		})
	}
}

// The control: an account with no old sign-in at all is still marked, and an
// import that failed says nothing about another account.
func TestLegacyImportUnavailableIsForItsAccountOnly(t *testing.T) {
	cfg, database := tableFixture(t)
	stubGoogleClients(t, nil, nil)
	t.Setenv("WATCHTOWER_JIRA_CLIENT_ID", "test-client")
	gID := newGoogleAccount(t, database, cfg, "a", "")
	jID, err := database.CreateJiraAccount(db.JiraAccount{CloudID: "cloud-a"})
	require.NoError(t, err)
	sID, err := database.CreateSlackAccount(db.SlackAccount{TeamID: "T0TEAM"})
	require.NoError(t, err)
	other := legacyImport{accountID: 99, err: errKeyLocked}

	wireGoogleSyncers(context.Background(), cfg, database, other, quietTestLogger())
	buildAtlassianClients(cfg, database, other, quietTestLogger())
	_, unavailable := wireSlackSyncers(context.Background(), database, cfg, other, quietTestLogger())

	require.NoError(t, unavailable.first())
	status, _ := googleStatus(t, database, gID)
	assert.Equal(t, "error", status)
	j, err := database.GetJiraAccount(jID)
	require.NoError(t, err)
	assert.Equal(t, "error", j.Status)
	s, err := database.GetSlackAccount(sID)
	require.NoError(t, err)
	assert.Equal(t, "error", s.Status)
}

// The daemon hands what its import came to on to the wiring.
func TestSyncDaemon_LegacyImportUnavailableLeavesTheRows(t *testing.T) {
	policytest.Set(t, nil)
	cfg, database := tableFixture(t)
	cfg.Jira.Enabled = true
	google := legacySignIns()["google"](t, cfg, database)
	atlassian := legacySignIns()["jira"](t, cfg, database)
	lockTestKey(t)

	origChat, origHub := startChatEngineFn, startGoHubFn
	t.Cleanup(func() { startChatEngineFn, startGoHubFn = origChat, origHub })
	startChatEngineFn = func(context.Context, *config.Config, func() bool, *log.Logger) (*chatengine.Engine, func()) {
		return nil, func() {}
	}
	startGoHubFn = func(context.Context, *config.Config, *db.DB, *tower.Tower, notifyPhones, *macload.Service, *chatengine.Engine, *log.Logger) func() {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.NoError(t, runSyncDaemon(ctx, cfg, database, quietTestLogger(), nil))

	for name, s := range map[string]legacySignIn{"google": google, "jira": atlassian} {
		status, msg := s.state()
		assert.Equal(t, "ok", status, name)
		assert.Empty(t, msg, name)
		assert.True(t, s.kept(), name)
	}
}

// `sync` and `sync --users-only` name the sign-in that cannot be read now;
// "not connected, log in first" would send the owner to a needless login.
func TestSyncSaysTheSignInIsUnavailable(t *testing.T) {
	lines := map[string][]string{
		"sync":                          {"sync"},
		"sync --users-only":             {"sync", "--users-only", "--progress-json"},
		"sync --users-only --account 1": {"sync", "--users-only", "--account", "1", "--progress-json"},
	}
	for name, args := range lines {
		t.Run(name, func(t *testing.T) {
			stubUsersOnlySlack(t)
			configPath, _ := usersOnlyWorkspace(t, "alpha", "beta")
			lockTestKey(t)

			stdout, _, err := runRootCmd(t, []*cobra.Command{syncCmd}, append(args, "--config", configPath)...)
			require.ErrorIs(t, err, secretstore.ErrUnavailable)
			assert.Contains(t, err.Error(), "slack account 1")
			assert.NotContains(t, err.Error(), "not connected")
			assert.NotContains(t, err.Error(), "login")
			if len(args) > 1 {
				assert.Contains(t, lastProgressLine(t, stdout).Error, "not available now")
			}
			accounts, err := usersOnlyDB(t, configPath).ListSlackAccounts()
			require.NoError(t, err)
			for _, a := range accounts {
				assert.Equal(t, "ok", a.Status)
			}
		})
	}

	t.Run("sync, the token still in config.yaml", func(t *testing.T) {
		stubUsersOnlySlack(t)
		stubSlackIdentityServer(t, "U0OWNER", "T0TEAM", "Acme Corp", "acme")
		configPath, _ := usersOnlyWorkspace(t)
		require.NoError(t, os.WriteFile(configPath,
			[]byte("active_workspace: default\nworkspaces:\n  default:\n    slack_token: xoxp-legacy-token\n"), 0o600))
		lockTestKey(t)

		_, _, err := runRootCmd(t, []*cobra.Command{syncCmd}, "sync", "--config", configPath)
		require.ErrorIs(t, err, secretstore.ErrUnavailable)
		assert.NotContains(t, err.Error(), "login")
		assert.True(t, legacyTokenInConfig(t, configPath))
	})
}

// A refused own project whose client cannot be read is no missing login.
func TestGoogleSyncCommandsSayTheClientIsUnavailable(t *testing.T) {
	withCommandWorkspace(t, func(d *db.DB, wsDir string) {
		id, err := d.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true, GmailEnabled: true})
		require.NoError(t, err)
		require.NoError(t, calendar.NewCredentialStore(wsDir, id).Save(&calendar.Credentials{ClientID: "own", ClientSecret: "s"}))
	})
	policytest.Set(t, map[string]any{"AllowOwnGoogleProject": false})
	secretstoretest.InstallFailing(t).HasErr = errKeyLocked
	for name, run := range map[string]func(*cobra.Command, []string) error{"calendar": runCalendarSync, "gmail": runGmailSync} {
		c, out := quietCommand()
		err := run(c, nil)
		require.ErrorIs(t, err, secretstore.ErrUnavailable, "%s: %s", name, out)
		assert.NotContains(t, err.Error(), "login", name)
	}
}

// interruptedMove is an account whose old sign-in was saved and then not
// deleted: the process stopped between the two.
type interruptedMove struct {
	ensure func() error
	remove func() error
	path   string
	item   secretstore.Item
	left   func() bool
	other  string // the old file with another grant
}

const otherGrant = `{"access_token":"other","refresh_token":"other"}`

func interruptedMoves() map[string]func(t *testing.T) interruptedMove {
	ctx := context.Background()
	return map[string]func(t *testing.T) interruptedMove{
		"google": func(t *testing.T) interruptedMove {
			stubGoogleAccountEmailFetcher(t, noEmailFetcher)
			cfg, database := tableFixture(t)
			id := newGoogleAccount(t, database, cfg, "legacy", "")
			store := calendar.NewAccountTokenStore(cfg.WorkspaceDir(), id)
			path := calendar.LegacyTokenFile(cfg.WorkspaceDir())
			require.NoError(t, writeLegacyToken(path, "old"))
			require.NoError(t, store.Item.Save([]byte(fileText(t, path))))
			return interruptedMove{
				ensure: func() error {
					_, err := ensureLegacyGoogleAccount(ctx, cfg, database, quietTestLogger())
					return err
				},
				remove: func() error {
					srv := httptest.NewServer(http.NotFoundHandler())
					defer srv.Close()
					defer calendar.SetGoogleRevokeEndpointForTest(srv.URL)()
					c, _ := quietCommand()
					for _, service := range []string{"calendar", "gmail"} {
						if _, err := disconnectGoogleService(c, cfg, database, service); err != nil {
							return err
						}
					}
					return nil
				},
				path: path, item: store.Item, other: otherGrant,
			}
		},
		"jira": func(t *testing.T) interruptedMove {
			cfg, database := tableFixture(t)
			id, err := database.CreateJiraAccount(db.JiraAccount{CloudID: "cloud-legacy"})
			require.NoError(t, err)
			store := jira.NewTokenStore(cfg.WorkspaceDir(), id)
			path := writeLegacyJiraToken(t, cfg.WorkspaceDir())
			require.NoError(t, store.Item.Save([]byte(fileText(t, path))))
			return interruptedMove{
				ensure: func() error {
					_, err := ensureLegacyJiraAccount(cfg, database, quietTestLogger())
					return err
				},
				remove: func() error { return removeJiraAccount(ctx, cfg, database, id) },
				path:   path, item: store.Item, other: otherGrant,
			}
		},
		"slack": func(t *testing.T) interruptedMove {
			stubSlackIdentityServer(t, "U0OWNER", "T0TEAM", "Acme Corp", "acme")
			cfg, database := tableFixture(t)
			cfg.Workspaces["test"].SlackToken = "xoxp-legacy-token"
			configPath := writeLegacyConfig(t, "xoxp-legacy-token")
			id, err := database.CreateSlackAccount(db.SlackAccount{TeamID: "T0TEAM"})
			require.NoError(t, err)
			store := watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id)
			require.NoError(t, store.Save(&watchtowerslack.Token{AccessToken: "xoxp-legacy-token"}))
			reload := func() {
				fresh, err := config.Load(configPath)
				require.NoError(t, err)
				cfg.Workspaces["test"].SlackToken = legacySlackConfigToken(fresh)
			}
			return interruptedMove{
				ensure: func() error {
					reload()
					_, err := ensureLegacySlackAccount(ctx, cfg, database, quietTestLogger())
					return err
				},
				remove: func() error {
					orig := slackRevokeAPIURL
					defer func() { slackRevokeAPIURL = orig }()
					slackRevokeAPIURL = "://offline/"
					return removeSlackAccount(ctx, cfg, database, id, false, io.Discard, io.Discard)
				},
				path: configPath, item: store.Item,
				left:  func() bool { return legacyTokenInConfig(t, configPath) },
				other: "active_workspace: test\nworkspaces:\n  test:\n    slack_token: xoxp-other\n",
			}
		},
	}
}

func (m interruptedMove) fileLeft(t *testing.T) bool {
	t.Helper()
	if m.left != nil {
		return m.left()
	}
	return fileIsThere(t, m.path)
}

// A move stopped between its save and its delete is finished by the next
// run, and the sign-in does not come back after the account is signed out.
func TestInterruptedLegacyMove(t *testing.T) {
	for name, setup := range interruptedMoves() {
		t.Run(name+", the next run finishes it", func(t *testing.T) {
			m := setup(t)
			before, err := m.item.Load()
			require.NoError(t, err)

			require.NoError(t, m.ensure())
			assert.False(t, m.fileLeft(t))
			after, err := m.item.Load()
			require.NoError(t, err)
			assert.Equal(t, string(before), string(after))

			require.NoError(t, m.item.Delete())
			require.NoError(t, m.ensure())
			assertSignedOut(t, m.item)
		})
		t.Run(name+", a removal takes the old file too", func(t *testing.T) {
			m := setup(t)
			require.NoError(t, m.remove())
			assert.False(t, m.fileLeft(t))
			require.NoError(t, m.ensure())
			assertSignedOut(t, m.item)
		})
		t.Run(name+", another grant's file stays", func(t *testing.T) {
			m := setup(t)
			require.NoError(t, os.WriteFile(m.path, []byte(m.other), 0o600))
			before, err := m.item.Load()
			require.NoError(t, err)
			require.NoError(t, m.ensure())
			assert.True(t, m.fileLeft(t))
			after, err := m.item.Load()
			require.NoError(t, err)
			assert.Equal(t, string(before), string(after))
		})
		t.Run(name+", a locked key deletes nothing", func(t *testing.T) {
			m := setup(t)
			lockTestKey(t)
			require.NoError(t, m.ensure())
			assert.True(t, m.fileLeft(t))
		})
	}
}

func assertSignedOut(t *testing.T, item secretstore.Item) {
	t.Helper()
	has, err := item.Exists()
	require.NoError(t, err)
	assert.False(t, has, "the old sign-in came back")
}

func TestSameGrant(t *testing.T) {
	for name, tc := range map[string]struct {
		a, b string
		want bool
	}{
		"equal bytes":                 {`{"access_token":"a"}`, `{"access_token":"a"}`, true},
		"refreshed access token":      {`{"access_token":"a","refresh_token":"r"}`, `{"access_token":"b","refresh_token":"r"}`, true},
		"another refresh token":       {`{"access_token":"a","refresh_token":"r"}`, `{"access_token":"a","refresh_token":"s"}`, false},
		"no refresh token, different": {`{"access_token":"a"}`, `{"access_token":"b"}`, false},
		"not JSON":                    {`x`, `y`, false},
	} {
		assert.Equal(t, tc.want, sameGrant([]byte(tc.a), []byte(tc.b)), name)
	}
}
