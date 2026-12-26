package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"testing"

	"watchtower/internal/caldav"
	"watchtower/internal/calendar"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/gmail"
	"watchtower/internal/imap"
	"watchtower/internal/jira"
	"watchtower/internal/linear"
	"watchtower/internal/media"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/secretstore"
	"watchtower/internal/secretstore/secretstoretest"
	watchtowerslack "watchtower/internal/slack"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// errKeyLocked is what the store says while the Mac's Keychain is locked.
var errKeyLocked = fmt.Errorf("%w: the key cannot be read", secretstore.ErrUnavailable)

func fileText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

func TestLegacyGoogleTokenMovesIntoTheRow(t *testing.T) {
	ctx := context.Background()
	fixture := func(t *testing.T) (*config.Config, *db.DB, int64, string) {
		stubGoogleAccountEmailFetcher(t, noEmailFetcher)
		secretstoretest.Install(t)
		cfg := wiringTestConfig(t)
		database := db.OpenTestDB(t)
		id := newGoogleAccount(t, database, cfg, "legacy", "")
		path := calendar.LegacyTokenFile(cfg.WorkspaceDir())
		require.NoError(t, writeLegacyToken(path, "old"))
		return cfg, database, id, path
	}

	t.Run("moves, and a second run changes nothing", func(t *testing.T) {
		cfg, database, id, path := fixture(t)
		old := fileText(t, path)
		store := calendar.NewAccountTokenStore(cfg.WorkspaceDir(), id)
		for range 2 {
			got, err := ensureLegacyGoogleAccount(ctx, cfg, database, quietTestLogger())
			require.NoError(t, err)
			assert.Equal(t, id, got)
			value, err := store.Item.Load()
			require.NoError(t, err)
			assert.JSONEq(t, old, string(value))
			assert.NoFileExists(t, path)
			secretstoretest.NoFiles(t, cfg.WorkspaceDir())
		}
	})
	t.Run("the account's own token wins", func(t *testing.T) {
		cfg, database, id, path := fixture(t)
		store := calendar.NewAccountTokenStore(cfg.WorkspaceDir(), id)
		require.NoError(t, store.Save(&calendar.OAuthToken{RefreshToken: "own"}))
		_, err := ensureLegacyGoogleAccount(ctx, cfg, database, quietTestLogger())
		require.NoError(t, err)
		token, err := store.Load()
		require.NoError(t, err)
		assert.Equal(t, "own", token.RefreshToken)
		assert.FileExists(t, path)
	})
	t.Run("a purge holds the file", func(t *testing.T) {
		cfg, database, id, path := fixture(t)
		startRunningPurge(t, database, "google", id)
		_, err := ensureLegacyGoogleAccount(ctx, cfg, database, quietTestLogger())
		require.NoError(t, err)
		assert.False(t, secretstoretest.Has(t, calendar.NewAccountTokenStore(cfg.WorkspaceDir(), id)))
		assert.FileExists(t, path)
	})
}

func TestLegacyJiraTokenMovesIntoTheRow(t *testing.T) {
	fixture := func(t *testing.T) (*config.Config, *db.DB, int64, string) {
		secretstoretest.Install(t)
		cfg, database, wsDir := legacyJiraFixture(t)
		id, err := database.CreateJiraAccount(db.JiraAccount{CloudID: "cloud-legacy"})
		require.NoError(t, err)
		return cfg, database, id, writeLegacyJiraToken(t, wsDir)
	}

	t.Run("moves, and a second run changes nothing", func(t *testing.T) {
		cfg, database, id, path := fixture(t)
		old := fileText(t, path)
		for range 2 {
			_, err := ensureLegacyJiraAccount(cfg, database, quietTestLogger())
			require.NoError(t, err)
			value, err := jira.NewTokenStore(cfg.WorkspaceDir(), id).Item.Load()
			require.NoError(t, err)
			assert.JSONEq(t, old, string(value))
			assert.NoFileExists(t, path)
			secretstoretest.NoFiles(t, cfg.WorkspaceDir())
		}
	})
	t.Run("the account's own token wins", func(t *testing.T) {
		cfg, database, id, path := fixture(t)
		store := jira.NewTokenStore(cfg.WorkspaceDir(), id)
		require.NoError(t, store.Save(&jira.OAuthToken{AccessToken: "own"}))
		_, err := ensureLegacyJiraAccount(cfg, database, quietTestLogger())
		require.NoError(t, err)
		token, err := store.Load()
		require.NoError(t, err)
		assert.Equal(t, "own", token.AccessToken)
		assert.FileExists(t, path)
	})
	t.Run("a purge holds the file", func(t *testing.T) {
		cfg, database, id, path := fixture(t)
		startRunningPurge(t, database, "jira", id)
		_, err := ensureLegacyJiraAccount(cfg, database, quietTestLogger())
		require.NoError(t, err)
		assert.False(t, secretstoretest.Has(t, jira.NewTokenStore(cfg.WorkspaceDir(), id)))
		assert.FileExists(t, path)
	})
}

// A store that cannot say whether the account has a sign-in must not be read
// as "it has none": the old token stays where it is until a run can tell.
func TestLegacyMoveStopsWhenExistsFails(t *testing.T) {
	ctx := context.Background()

	t.Run("google", func(t *testing.T) {
		stubGoogleAccountEmailFetcher(t, noEmailFetcher)
		mem := secretstoretest.Install(t)
		cfg := wiringTestConfig(t)
		database := db.OpenTestDB(t)
		id := newGoogleAccount(t, database, cfg, "legacy", "")
		path := calendar.LegacyTokenFile(cfg.WorkspaceDir())
		require.NoError(t, writeLegacyToken(path, "old"))
		store := calendar.NewAccountTokenStore(cfg.WorkspaceDir(), id)

		failing := secretstoretest.InstallFailing(t)
		failing.HasErr = errKeyLocked
		_, err := ensureLegacyGoogleAccount(ctx, cfg, database, quietTestLogger())
		require.ErrorIs(t, err, secretstore.ErrUnavailable)
		assert.FileExists(t, path)
		has, err := mem.Has(store.Dir, store.Kind, id)
		require.NoError(t, err)
		assert.False(t, has)

		failing.HasErr = nil
		_, err = ensureLegacyGoogleAccount(ctx, cfg, database, quietTestLogger())
		require.NoError(t, err)
		token, err := store.Load()
		require.NoError(t, err)
		assert.Equal(t, "old", token.RefreshToken)
		assert.NoFileExists(t, path)
	})
	t.Run("jira", func(t *testing.T) {
		mem := secretstoretest.Install(t)
		cfg, database, wsDir := legacyJiraFixture(t)
		id, err := database.CreateJiraAccount(db.JiraAccount{CloudID: "cloud-legacy"})
		require.NoError(t, err)
		path := writeLegacyJiraToken(t, wsDir)
		store := jira.NewTokenStore(cfg.WorkspaceDir(), id)

		failing := secretstoretest.InstallFailing(t)
		failing.HasErr = errKeyLocked
		_, err = ensureLegacyJiraAccount(cfg, database, quietTestLogger())
		require.ErrorIs(t, err, secretstore.ErrUnavailable)
		assert.FileExists(t, path)
		has, err := mem.Has(store.Dir, store.Kind, id)
		require.NoError(t, err)
		assert.False(t, has)

		failing.HasErr = nil
		_, err = ensureLegacyJiraAccount(cfg, database, quietTestLogger())
		require.NoError(t, err)
		token, err := store.Load()
		require.NoError(t, err)
		assert.Equal(t, "legacy", token.AccessToken)
		assert.NoFileExists(t, path)
	})
	t.Run("slack out of config.yaml", func(t *testing.T) {
		stubSlackIdentityServer(t, "U0OWNER", "T0TEAM", "Acme Corp", "acme")
		mem := secretstoretest.Install(t)
		cfg := wiringTestConfig(t)
		cfg.Workspaces["test"].SlackToken = "xoxp-legacy-token"
		configPath := writeLegacyConfig(t, "xoxp-legacy-token")
		database := db.OpenTestDB(t)
		id, err := database.CreateSlackAccount(db.SlackAccount{})
		require.NoError(t, err)
		store := watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id)

		failing := secretstoretest.InstallFailing(t)
		failing.HasErr = errKeyLocked
		_, err = ensureLegacySlackAccount(ctx, cfg, database, quietTestLogger())
		require.ErrorIs(t, err, secretstore.ErrUnavailable)
		assert.Contains(t, fileText(t, configPath), "xoxp-legacy-token")
		has, err := mem.Has(store.Dir, store.Kind, id)
		require.NoError(t, err)
		assert.False(t, has)

		failing.HasErr = nil
		_, err = ensureLegacySlackAccount(ctx, cfg, database, quietTestLogger())
		require.NoError(t, err)
		token, err := store.Load()
		require.NoError(t, err)
		require.NotNil(t, token)
		assert.Equal(t, "xoxp-legacy-token", token.AccessToken)
		assert.NotContains(t, fileText(t, configPath), "xoxp-legacy-token")
	})
}

// The daemon's start moves every old sign-in file, the Slack token of an old
// config.yaml included, also of an account whose source is switched off.
func TestDaemonStartMovesOldSignIns(t *testing.T) {
	stubSlackIdentityServer(t, "U0OWNER", "T0TEAM", "Acme Corp", "acme")
	secretstoretest.Install(t)
	cfg := wiringTestConfig(t)
	cfg.Workspaces["test"].SlackToken = "xoxp-legacy-token"
	configPath := writeLegacyConfig(t, "xoxp-legacy-token")
	database := db.OpenTestDB(t)
	dir := cfg.WorkspaceDir()
	require.NoError(t, os.MkdirAll(dir, 0o700))
	old := map[secretstore.Kind]string{}
	for _, k := range secretstore.Kinds() {
		old[k] = fmt.Sprintf(`{"value":"old %s"}`, k)
		require.NoError(t, os.WriteFile(filepath.Join(dir, k.FileName(7)), []byte(old[k]), 0o600))
	}

	var logged bytes.Buffer
	prepareSignIns(context.Background(), cfg, database, log.New(&logged, "", 0))

	secretstoretest.NoFiles(t, dir)
	for k, want := range old {
		value, err := secretstore.Item{Dir: dir, Kind: k, AccountID: 7}.Load()
		require.NoError(t, err, k)
		assert.Equal(t, want, string(value), k)
	}
	accounts, err := database.ListSlackAccounts()
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	token, err := watchtowerslack.NewTokenStore(dir, accounts[0].ID).Load()
	require.NoError(t, err)
	require.NotNil(t, token)
	assert.Equal(t, "xoxp-legacy-token", token.AccessToken)
	assert.NotContains(t, fileText(t, configPath), "xoxp-legacy-token")
	assert.NotContains(t, logged.String(), "xoxp-legacy-token")
	assert.NotContains(t, logged.String(), "old ")
}

// signInCase is one signed-in account and what the daemon does with it.
type signInCase struct {
	name string
	// setup creates the account signed in; state reads its auth state, use is
	// the daemon's wiring and then, when it wires the account, one use of it.
	setup func(t *testing.T, cfg *config.Config, database *db.DB) (state func() (string, string), use func(*log.Logger) (wired bool, err error))
	wired bool // while the key is not available
}

func signInCases() []signInCase {
	ctx := context.Background()
	jiraCase := func(kind string, save func(*jira.TokenStore) error) func(*testing.T, *config.Config, *db.DB) (func() (string, string), func(*log.Logger) (bool, error)) {
		return func(t *testing.T, cfg *config.Config, database *db.DB) (func() (string, string), func(*log.Logger) (bool, error)) {
			t.Setenv("WATCHTOWER_JIRA_CLIENT_ID", "test-client")
			id, err := database.CreateJiraAccount(db.JiraAccount{CloudID: "cloud-a", SiteURL: "https://acme.atlassian.net", AuthKind: kind})
			require.NoError(t, err)
			require.NoError(t, save(jira.NewTokenStore(cfg.WorkspaceDir(), id)))
			return func() (string, string) {
					a, err := database.GetJiraAccount(id)
					require.NoError(t, err)
					return a.Status, a.Error
				}, func(logger *log.Logger) (bool, error) {
					_, clients := buildAtlassianClients(cfg, database, logger)
					if clients[id] == nil {
						return false, nil
					}
					_, err := clients[id].GetMyself(ctx)
					return true, err
				}
		}
	}
	return []signInCase{
		{name: "slack", setup: func(t *testing.T, cfg *config.Config, database *db.DB) (func() (string, string), func(*log.Logger) (bool, error)) {
			id, err := database.CreateSlackAccount(db.SlackAccount{TeamID: "T0TEAM"})
			require.NoError(t, err)
			require.NoError(t, watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id).Save(&watchtowerslack.Token{AccessToken: "xoxp-a", TeamID: "T0TEAM"}))
			return func() (string, string) {
					a, err := database.GetSlackAccount(id)
					require.NoError(t, err)
					return a.Status, a.Error
				}, func(logger *log.Logger) (bool, error) {
					return len(wireSlackSyncers(ctx, database, cfg, logger)) > 0, nil
				}
		}},
		{name: "google", setup: func(t *testing.T, cfg *config.Config, database *db.DB) (func() (string, string), func(*log.Logger) (bool, error)) {
			stubGoogleClients(t, nil, nil)
			id := newGoogleAccount(t, database, cfg, "a", "rt-a")
			return func() (string, string) { return googleStatus(t, database, id) },
				func(logger *log.Logger) (bool, error) {
					cal, gm, _ := wireGoogleSyncers(ctx, cfg, database, logger)
					return len(cal)+len(gm) > 0, nil
				}
		}},
		{name: "jira oauth", wired: true, setup: jiraCase("", func(s *jira.TokenStore) error {
			return s.Save(&jira.OAuthToken{AccessToken: "a", RefreshToken: "r"})
		})},
		{name: "jira api token", wired: true, setup: jiraCase(jira.AuthKindAPIToken, func(s *jira.TokenStore) error {
			return s.SaveAPIToken(jira.APITokenCreds{Email: "a@example.com", Token: "t"})
		})},
		{name: "linear", wired: true, setup: func(t *testing.T, cfg *config.Config, database *db.DB) (func() (string, string), func(*log.Logger) (bool, error)) {
			id, err := database.CreateLinearAccount("acme")
			require.NoError(t, err)
			require.NoError(t, linear.NewTokenStore(cfg.WorkspaceDir(), id).Save(&linear.Token{AccessToken: "a", RefreshToken: "r"}))
			return func() (string, string) {
					a, err := database.GetLinearAccount(id)
					require.NoError(t, err)
					return a.Status, a.Error
				}, func(logger *log.Logger) (bool, error) {
					syncers := buildLinearSyncers(cfg, database, logger)
					if len(syncers) == 0 {
						return false, nil
					}
					_, err := syncers[0].Sync(ctx)
					return true, err
				}
		}},
		{name: "imap", setup: mailCase("imap", imap.Credentials{Password: "p"})},
		{name: "outlook", wired: true, setup: mailCase("outlook", imap.Credentials{RefreshToken: "r"})},
		{name: "caldav", setup: func(t *testing.T, cfg *config.Config, database *db.DB) (func() (string, string), func(*log.Logger) (bool, error)) {
			id, err := database.CreateCalendarAccount(db.CalendarAccount{Provider: "caldav", Username: "a@example.com", URL: "https://caldav.example.com"})
			require.NoError(t, err)
			require.NoError(t, caldav.NewCredentialStore(cfg.WorkspaceDir(), id).Save(&caldav.Credentials{Password: "p"}))
			return func() (string, string) {
					a, err := database.GetCalendarAccount(id)
					require.NoError(t, err)
					return a.Status, a.Error
				}, func(logger *log.Logger) (bool, error) {
					return len(wireCalDAVSyncers(cfg, database, logger)) > 0, nil
				}
		}},
	}
}

func mailCase(provider string, creds imap.Credentials) func(*testing.T, *config.Config, *db.DB) (func() (string, string), func(*log.Logger) (bool, error)) {
	return func(t *testing.T, cfg *config.Config, database *db.DB) (func() (string, string), func(*log.Logger) (bool, error)) {
		id, err := database.CreateEmailAccount(db.EmailAccount{
			Provider: provider, EmailAddress: "a@example.com", Host: "imap.example.com", Port: 993, Security: "ssl", Folder: "INBOX",
		})
		require.NoError(t, err)
		require.NoError(t, imap.NewCredentialStore(cfg.WorkspaceDir(), id).Save(&creds))
		return func() (string, string) {
				a, err := database.GetEmailAccount(id)
				require.NoError(t, err)
				return a.Status, a.Error
			}, func(logger *log.Logger) (bool, error) {
				syncers := wireImapSyncers(cfg, database, logger)
				if len(syncers) == 0 {
					return false, nil
				}
				if provider != "outlook" {
					return true, nil
				}
				acct, err := database.GetEmailAccount(id)
				require.NoError(t, err)
				auth, ok := outlookAuthenticator(cfg, database, acct, logger).(imap.RefreshingXOAUTH2Auth)
				require.True(t, ok)
				_, err = auth.RefreshFunc(context.Background())
				return true, err
			}
	}
}

func signInFixture(t *testing.T) (*config.Config, *db.DB) {
	t.Helper()
	secretstoretest.Install(t)
	cfg := wiringTestConfig(t)
	cfg.Calendar.Enabled, cfg.Gmail.Enabled, cfg.Linear.Enabled = true, true, true
	orig := newSlackClientForToken
	t.Cleanup(func() { newSlackClientForToken = orig })
	newSlackClientForToken = func(token string) *watchtowerslack.Client {
		return watchtowerslack.NewClientWithAPIURLUnlimited(token, "://offline/")
	}
	return cfg, db.OpenTestDB(t)
}

// F9: while the key cannot be read no account is marked, whatever the
// service: its sign-in is fine and works again once the key is back.
func TestLockedKeychainDoesNotMarkTheAccount(t *testing.T) {
	for _, tc := range signInCases() {
		t.Run(tc.name, func(t *testing.T) {
			cfg, database := signInFixture(t)
			state, use := tc.setup(t, cfg, database)
			failing := secretstoretest.InstallFailing(t)
			failing.GetErr = errKeyLocked

			var logged bytes.Buffer
			wired, err := use(log.New(&logged, "", 0))

			assert.Equal(t, tc.wired, wired)
			text := logged.String()
			if wired {
				require.ErrorIs(t, err, secretstore.ErrUnavailable)
				text = err.Error()
			}
			assert.Contains(t, text, "not available now")
			status, msg := state()
			assert.Equal(t, "ok", status)
			assert.Empty(t, msg)
		})
	}

	// Google's client is read again at each pass of a wired account.
	t.Run("google, wired before", func(t *testing.T) {
		cfg, database := signInFixture(t)
		stubGoogleClients(t, nil, nil)
		id := newGoogleAccount(t, database, cfg, "a", "rt-a")
		cal, gm, skipped := wireGoogleSyncers(context.Background(), cfg, database, quietTestLogger())
		require.Len(t, cal, 1)
		require.Len(t, gm, 1)
		require.Empty(t, skipped)
		secretstoretest.InstallFailing(t).GetErr = errKeyLocked

		_, err := cal[0].Sync(context.Background())
		require.ErrorIs(t, err, secretstore.ErrUnavailable)
		_, err = gm[0].Sync(context.Background())
		require.ErrorIs(t, err, secretstore.ErrUnavailable)
		status, msg := googleStatus(t, database, id)
		assert.Equal(t, "ok", status)
		assert.Empty(t, msg)
	})
}

// "Cannot tell whether there is a sign-in" is never "there is none".
func TestExistsErrorIsNotSignedOut(t *testing.T) {
	ctx := context.Background()

	// lock makes every question to the store fail from here on.
	lock := func(t *testing.T) *secretstoretest.Failing {
		f := secretstoretest.InstallFailing(t)
		f.HasErr, f.GetErr = errKeyLocked, errKeyLocked
		return f
	}

	for _, tc := range signInCases() {
		if !tc.wired || tc.name == "outlook" {
			continue // jira and linear: wired anyway
		}
		t.Run("sync start, "+tc.name, func(t *testing.T) {
			cfg, database := signInFixture(t)
			state, _ := tc.setup(t, cfg, database)
			secretstoretest.InstallFailing(t).HasErr = errKeyLocked
			var logged bytes.Buffer
			if tc.name == "linear" {
				assert.Len(t, buildLinearSyncers(cfg, database, log.New(&logged, "", 0)), 1)
			} else {
				_, clients := buildAtlassianClients(cfg, database, log.New(&logged, "", 0))
				assert.Len(t, clients, 1)
			}
			assert.Contains(t, logged.String(), "not available now")
			status, msg := state()
			assert.Equal(t, "ok", status)
			assert.Empty(t, msg)
		})
	}

	t.Run("sync start, google", func(t *testing.T) {
		cfg, database := signInFixture(t)
		calSeen, _ := stubGoogleClients(t, nil, nil)
		id := newGoogleAccount(t, database, cfg, "a", "rt-a")
		// Under this policy the wiring asks whether the account has a client.
		policytest.Set(t, map[string]any{"AllowOwnGoogleProject": false})
		secretstoretest.InstallFailing(t).HasErr = errKeyLocked
		var logged bytes.Buffer
		cal, gm, skipped := wireGoogleSyncers(ctx, cfg, database, log.New(&logged, "", 0))
		assert.Empty(t, cal)
		assert.Empty(t, gm)
		assert.Empty(t, *calSeen)
		assert.Equal(t, []int64{id}, skipped)
		assert.Contains(t, logged.String(), "not available now")
		status, _ := googleStatus(t, database, id)
		assert.Equal(t, "ok", status)
	})

	t.Run("rollback of a new google row", func(t *testing.T) {
		cfg, database := signInFixture(t)
		id := newGoogleAccount(t, database, cfg, "a", "rt-a")
		failing := lock(t)
		var warn bytes.Buffer
		rollbackNewGoogleRow(database, cfg.WorkspaceDir(), id, false, true, &warn)
		assert.Contains(t, warn.String(), "warning: keeping account")
		_, err := database.GetGoogleAccount(id)
		require.NoError(t, err)
		failing.HasErr, failing.GetErr = nil, nil
		assert.True(t, secretstoretest.Has(t, calendar.NewAccountTokenStore(cfg.WorkspaceDir(), id)))
	})

	t.Run("google client", func(t *testing.T) {
		cfg, database := signInFixture(t)
		id := newGoogleAccount(t, database, cfg, "a", "rt-a")
		creds := calendar.NewCredentialStore(cfg.WorkspaceDir(), id)
		require.NoError(t, creds.Save(&calendar.Credentials{ClientID: "own", ClientSecret: "s"}))
		acct, err := database.GetGoogleAccount(id)
		require.NoError(t, err)
		failing := lock(t)

		_, _, err = googleCredentialsFile(cfg.WorkspaceDir(), id)()
		require.ErrorIs(t, err, secretstore.ErrUnavailable)
		got, _, err := resolveGoogleOAuthConfigForAccount(cfg.WorkspaceDir(), acct)
		require.ErrorIs(t, err, secretstore.ErrUnavailable)
		assert.Empty(t, got.ClientID, "never another client")

		_, err = replaceGoogleCredentials(cfg.WorkspaceDir(), id, calendar.GoogleOAuthConfig{ClientID: "new", ClientSecret: "s"})
		require.ErrorIs(t, err, secretstore.ErrUnavailable)
		failing.HasErr, failing.GetErr = nil, nil
		kept, err := creds.Load()
		require.NoError(t, err)
		assert.Equal(t, "own", kept.ClientID)
	})

	t.Run("own google project", func(t *testing.T) {
		cfg, database := signInFixture(t)
		id := newGoogleAccount(t, database, cfg, "a", "rt-a")
		acct, err := database.GetGoogleAccount(id)
		require.NoError(t, err)
		policytest.Set(t, map[string]any{"AllowOwnGoogleProject": false})
		lock(t)
		require.ErrorIs(t, refuseStoppedOwnProject(cfg.WorkspaceDir(), acct), secretstore.ErrUnavailable)
		require.ErrorIs(t, writeGoogleAccountsJSON(&bytes.Buffer{}, cfg.WorkspaceDir(), []db.GoogleAccount{acct}), secretstore.ErrUnavailable)
	})

	t.Run("delete", func(t *testing.T) {
		cfg, database := signInFixture(t)
		id := newGoogleAccount(t, database, cfg, "a", "rt-a")
		store := calendar.NewAccountTokenStore(cfg.WorkspaceDir(), id)
		failing := lock(t)
		deleted, err := deleteFileStore(store)
		require.ErrorIs(t, err, secretstore.ErrUnavailable)
		assert.False(t, deleted)
		failing.HasErr, failing.GetErr = nil, nil
		assert.True(t, secretstoretest.Has(t, store))
	})

	t.Run("mail images", func(t *testing.T) {
		cfg, database := signInFixture(t)
		id := newGoogleAccount(t, database, cfg, "a", "rt-a")
		mailID, err := database.CreateEmailAccount(db.EmailAccount{
			Provider: "imap", EmailAddress: "a@example.com", Host: "imap.example.com", Port: 993, Security: "ssl", Folder: "INBOX",
		})
		require.NoError(t, err)
		lock(t)
		_, err = gmailMediaOpener(cfg, database).Client(ctx, id)
		require.ErrorIs(t, err, secretstore.ErrUnavailable)
		require.NotErrorIs(t, err, media.ErrSourceOff)
		_, _, err = imapMediaOpener(cfg, database, quietTestLogger()).Dial(ctx, mailID)
		require.ErrorIs(t, err, secretstore.ErrUnavailable)
		require.NotErrorIs(t, err, media.ErrSourceOff)
	})

	t.Run("jira, confluence and linear", func(t *testing.T) {
		cfg, database := signInFixture(t)
		lock(t)
		_, err := jiraAccountClient(cfg, db.JiraAccount{ID: 1, CloudID: "cloud-a"})
		require.ErrorIs(t, err, secretstore.ErrUnavailable)
		assert.NotContains(t, err.Error(), "login")
		_, err = linearWriteClientFactory(cfg, database)(db.LinearAccount{ID: 1})
		require.ErrorIs(t, err, secretstore.ErrUnavailable)
		assert.NotContains(t, err.Error(), "login")

		withCommandWorkspace(t, func(d *db.DB, _ string) {
			_, err := d.CreateJiraAccount(db.JiraAccount{CloudID: "cloud-a", SiteName: "acme"})
			require.NoError(t, err)
		})
		_, err = openConfluenceSession()
		require.ErrorIs(t, err, secretstore.ErrUnavailable)
		assert.NotContains(t, err.Error(), "login")
	})

	t.Run("calendar and gmail commands", func(t *testing.T) {
		secretstoretest.Install(t)
		withCommandWorkspace(t, func(d *db.DB, wsDir string) {
			id, err := d.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true, GmailEnabled: true})
			require.NoError(t, err)
			require.NoError(t, calendar.NewAccountTokenStore(wsDir, id).Save(&calendar.OAuthToken{RefreshToken: "rt"}))
		})
		lock(t)
		for name, run := range map[string]func(*cobra.Command, []string) error{"calendar": runCalendarSync, "gmail": runGmailSync} {
			c, _ := quietCommand()
			err := run(c, nil)
			require.ErrorIs(t, err, secretstore.ErrUnavailable, name)
			assert.NotContains(t, err.Error(), "login", name)
		}
		for name, run := range map[string]func(*cobra.Command, []string) error{"calendar": runCalendarStatus, "gmail": runGmailStatus} {
			c, out := quietCommand()
			require.NoError(t, run(c, nil), name)
			assert.Contains(t, out.String(), "(unknown)", name)
			assert.NotContains(t, out.String(), "connected", name)
			assert.NotContains(t, out.String(), "missing", name)
		}
	})
}

func quietCommand() (*cobra.Command, *bytes.Buffer) {
	c := &cobra.Command{}
	c.SetContext(context.Background())
	var out bytes.Buffer
	c.SetOut(&out)
	c.SetErr(&out)
	return c, &out
}

// withCommandWorkspace is setupTempWorkspace with rows seeded into it.
func withCommandWorkspace(t *testing.T, seed func(d *db.DB, wsDir string)) {
	t.Helper()
	wsDir := setupTempWorkspace(t)
	database, err := db.Open(filepath.Join(wsDir, "watchtower.db"))
	require.NoError(t, err)
	seed(database, wsDir)
	require.NoError(t, database.Close())
}

// The daemon's retry (TestGoogleSkippedAtStartIsWiredNextCycle in
// internal/daemon drives its cycles) wires only the accounts that start
// skipped, each once, and forgets one that is gone or stopped meanwhile.
func TestGoogleRetryWiresOnlyTheSkipped(t *testing.T) {
	ctx := context.Background()
	stubGoogleAccountEmailFetcher(t, noEmailFetcher)
	cfg, database := signInFixture(t)
	calSeen, gmSeen := stubGoogleClients(t, nil, nil)
	first := newGoogleAccount(t, database, cfg, "first", "rt-first")
	removed := newGoogleAccount(t, database, cfg, "removed", "rt-removed")
	own := newGoogleAccount(t, database, cfg, "own project", "rt-own")
	require.NoError(t, calendar.NewCredentialStore(cfg.WorkspaceDir(), own).Save(&calendar.Credentials{ClientID: "own", ClientSecret: "s"}))

	failing := secretstoretest.InstallFailing(t)
	failing.GetErr = errKeyLocked
	cal, gm, skipped := wireGoogleSyncers(ctx, cfg, database, quietTestLogger())
	require.Empty(t, cal)
	require.Empty(t, gm)
	require.Equal(t, []int64{first, removed, own}, skipped)
	later := newGoogleAccount(t, database, cfg, "connected later", "rt-later")

	retry := &googleRetry{cfg: cfg, database: database, logger: quietTestLogger()}
	cal, gm, left := retry.wire(ctx, skipped)
	assert.Empty(t, cal)
	assert.Empty(t, gm)
	assert.Equal(t, skipped, left, "still locked")
	for _, id := range []int64{first, removed, own, later} {
		status, _ := googleStatus(t, database, id)
		assert.Equal(t, "ok", status)
	}

	require.NoError(t, database.DeleteGoogleAccount(removed))
	policytest.Set(t, map[string]any{"AllowOwnGoogleProject": false})
	failing.GetErr = nil
	cal, gm, left = retry.wire(ctx, left)
	assert.Len(t, cal, 1)
	require.Len(t, gm, 1)
	assert.Equal(t, first, gm[0].AccountID())
	assert.Empty(t, left)
	assert.Equal(t, []string{"rt-first"}, *calSeen)
	assert.Equal(t, []string{"rt-first"}, *gmSeen)

	allowed := retry.allowed(func(string, int64) bool { return true })
	assert.True(t, allowed("google", first))
	assert.False(t, allowed("google", own), "dropped by the policy: stays stopped")
	assert.True(t, allowed("jira", own))
}

// A legacy file the store cannot take at start is taken by the retry.
func TestGoogleRetryMovesTheLegacyToken(t *testing.T) {
	ctx := context.Background()
	stubGoogleAccountEmailFetcher(t, noEmailFetcher)
	cfg, database := signInFixture(t)
	stubGoogleClients(t, nil, nil)
	id := newGoogleAccount(t, database, cfg, "legacy", "")
	path := gmail.LegacyTokenFile(cfg.WorkspaceDir())
	require.NoError(t, writeLegacyToken(path, "old"))
	failing := secretstoretest.InstallFailing(t)
	failing.HasErr, failing.GetErr = errKeyLocked, errKeyLocked

	_, err := ensureLegacyGoogleAccount(ctx, cfg, database, quietTestLogger())
	require.ErrorIs(t, err, secretstore.ErrUnavailable)
	_, _, skipped := wireGoogleSyncers(ctx, cfg, database, quietTestLogger())
	require.Equal(t, []int64{id}, skipped)

	failing.HasErr, failing.GetErr = nil, nil
	retry := &googleRetry{cfg: cfg, database: database, logger: quietTestLogger()}
	cal, gm, left := retry.wire(ctx, skipped)
	assert.Len(t, cal, 1)
	assert.Len(t, gm, 1)
	assert.Empty(t, left)
	_, err = os.Stat(path)
	assert.True(t, errors.Is(err, os.ErrNotExist))
}
