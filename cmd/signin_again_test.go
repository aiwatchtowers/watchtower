package cmd

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/auth"
	"watchtower/internal/calendar"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/dbkey"
	"watchtower/internal/dbkey/dbkeytest"
	"watchtower/internal/externalmcp"
	"watchtower/internal/imap"
	"watchtower/internal/jira"
	"watchtower/internal/linear"
	"watchtower/internal/mcpoauth"
	"watchtower/internal/oauthclient"
	"watchtower/internal/secretstore"
)

// spoilSignIns are the two ways a saved sign-in stops opening for good. Each
// prepares the workspace of cfg, which has its database file, for sign-ins to
// be saved, and returns what spoils them all.
var spoilSignIns = map[string]func(t *testing.T, cfg *config.Config) (spoil func()){
	"damaged row": func(t *testing.T, cfg *config.Config) func() {
		return func() {
			database, err := db.Open(cfg.DBPath())
			require.NoError(t, err)
			defer database.Close()
			_, err = database.Exec(`UPDATE account_secrets SET sealed = x'01'`)
			require.NoError(t, err)
		}
	},
	"lost key": func(t *testing.T, cfg *config.Config) func() {
		withTestKeyStore(t, dbkey.NewStore(dbkeytest.NoEntitlement()))
		return func() {
			require.NoError(t, os.Remove(filepath.Join(cfg.WorkspaceDir(), dbkey.DevKeyFile)))
			// A new store: the old one still has the key in memory.
			withTestKeyStore(t, dbkey.NewStore(dbkeytest.NoEntitlement()))
		}
	},
}

// F10, F12: a new sign-in replaces an MCP secret that never opens again.
func TestConnectionsOAuth_ReplacesASecretThatDoesNotOpen(t *testing.T) {
	for name, prepare := range spoilSignIns {
		t.Run(name, func(t *testing.T) {
			cfg := writeConnectionsConfig(t)
			as := newConnectionsFakeOAuthServer(t)
			captureConnectionsAuthorizeCallback(t)
			conn := addHTTPConnection(t, cfg, "Web-Tool", as.server.URL)
			store := externalmcp.NewSecretStore(cfg.WorkspaceDir(), conn.ID)
			spoil := prepare(t, cfg)
			require.NoError(t, store.Save(&externalmcp.Secret{Headers: map[string]string{"X-Extra": "1"}}))
			spoil()
			_, err := store.Load()
			require.ErrorIs(t, err, secretstore.ErrSignInAgain)

			out, err := runConnections(t, "", "oauth", strconv.FormatInt(conn.ID, 10))
			require.NoError(t, err, out)
			secret, err := store.Load()
			require.NoError(t, err)
			require.NotNil(t, secret)
			assert.NotNil(t, secret.OAuth)
			assert.Empty(t, secret.Headers)
		})
	}
}

// While the key is only locked the secret is fine: the sign-in stops before
// the browser and leaves it alone.
func TestConnectionsOAuth_LockedKeyStopsBeforeTheBrowser(t *testing.T) {
	cfg := writeConnectionsConfig(t)
	as := newConnectionsFakeOAuthServer(t)
	prev := mcpoauth.OpenBrowser
	t.Cleanup(func() { mcpoauth.OpenBrowser = prev })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	opened := false
	mcpoauth.OpenBrowser = func(string) { opened = true; cancel() } // nobody answers: end the wait
	conn := addHTTPConnection(t, cfg, "Web-Tool", as.server.URL)
	store := externalmcp.NewSecretStore(cfg.WorkspaceDir(), conn.ID)
	require.NoError(t, store.Save(&externalmcp.Secret{Headers: map[string]string{"X-Extra": "1"}}))
	unlock := lockTestKey(t)

	c, _ := quietCommand()
	c.SetContext(ctx)
	err := runConnectionsOAuth(c, []string{strconv.FormatInt(conn.ID, 10)})
	require.ErrorIs(t, err, secretstore.ErrUnavailable)
	assert.False(t, opened, "the browser opened for a sign-in that cannot be saved")
	unlock()
	secret, err := store.Load()
	require.NoError(t, err)
	require.NotNil(t, secret)
	assert.Equal(t, "1", secret.Headers["X-Extra"])
	assert.Nil(t, secret.OAuth)
}

// F10, F12 for the other services: a sign-in replaces the account's token and
// its client record when neither opens any more.
func TestNewSignInReplacesOneThatDoesNotOpen(t *testing.T) {
	ctx := context.Background()
	client := oauthclient.Client{ClientID: "acme-client", ClientSecret: "acme-secret"}
	for _, tc := range []struct {
		name   string
		kinds  []secretstore.Kind
		add    func(d *db.DB) (int64, error)
		signIn func(cfg *config.Config, d *db.DB, id int64) error
	}{
		{"slack", []secretstore.Kind{secretstore.SlackToken},
			func(d *db.DB) (int64, error) {
				return d.CreateSlackAccount(db.SlackAccount{TeamID: "T1", ClientID: client.ClientID, Enabled: true})
			},
			func(cfg *config.Config, d *db.DB, id int64) error {
				return signInSlackAccount(ctx, cfg, d, id, &auth.OAuthResult{AccessToken: "acme-new"},
					slackIdentity{TeamID: "T1", UserID: "U1"}, false, client.ClientID, io.Discard)
			}},
		{"google", []secretstore.Kind{secretstore.GoogleToken, secretstore.GoogleCredentials},
			func(d *db.DB) (int64, error) {
				return d.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true})
			},
			func(cfg *config.Config, _ *db.DB, id int64) error {
				return saveGoogleGrant(cfg.WorkspaceDir(), id,
					calendar.GoogleOAuthConfig{ClientID: client.ClientID, ClientSecret: client.ClientSecret}, true,
					&calendar.OAuthToken{RefreshToken: "acme-new"})
			}},
		{"jira", []secretstore.Kind{secretstore.JiraToken, secretstore.JiraClient},
			func(d *db.DB) (int64, error) { return d.CreateJiraAccount(db.JiraAccount{CloudID: "cloud-acme"}) },
			func(cfg *config.Config, _ *db.DB, id int64) error {
				return saveJiraToken(jira.NewTokenStore(cfg.WorkspaceDir(), id), &jira.OAuthToken{AccessToken: "acme-new"},
					func() (func(), error) {
						return replaceJiraAccountClient(cfg.WorkspaceDir(), id,
							jira.JiraOAuthConfig{ClientID: client.ClientID, ClientSecret: client.ClientSecret})
					})
			}},
		{"linear", []secretstore.Kind{secretstore.LinearToken, secretstore.LinearClient},
			func(d *db.DB) (int64, error) { return d.CreateLinearAccount("acme") },
			func(cfg *config.Config, _ *db.DB, id int64) error {
				return saveLinearTokenLocked(ctx, cfg.WorkspaceDir(), id, &linear.Token{AccessToken: "acme-new"}, &client, nil)
			}},
		{"outlook", []secretstore.Kind{secretstore.IMAPCredentials, secretstore.OutlookClient},
			func(d *db.DB) (int64, error) {
				return d.CreateEmailAccount(db.EmailAccount{Provider: "outlook", EmailAddress: "a@example.com", Security: "ssl"})
			},
			func(cfg *config.Config, d *db.DB, id int64) error {
				return saveEmailSignIn(ctx, d, cfg.WorkspaceDir(), id, &imap.Credentials{RefreshToken: "acme-new"}, &client, io.Discard)
			}},
	} {
		for how, prepare := range spoilSignIns {
			t.Run(tc.name+", "+how, func(t *testing.T) {
				cfg, database := tableFixture(t)
				id, err := tc.add(database)
				require.NoError(t, err)
				item := func(k secretstore.Kind) secretstore.Item {
					return secretstore.Item{Dir: cfg.WorkspaceDir(), Kind: k, AccountID: id}
				}
				spoil := prepare(t, cfg)
				for _, k := range tc.kinds {
					require.NoError(t, item(k).Save([]byte(signInValue(k, ""))))
				}
				spoil()
				for _, k := range tc.kinds {
					_, err := item(k).Load()
					require.ErrorIs(t, err, secretstore.ErrSignInAgain, k)
				}

				require.NoError(t, tc.signIn(cfg, database, id))
				for n, want := range []string{"acme-new", client.ClientID}[:len(tc.kinds)] {
					got, err := item(tc.kinds[n]).Load()
					require.NoError(t, err, tc.kinds[n])
					assert.Contains(t, string(got), want)
				}
			})
		}
	}
}
