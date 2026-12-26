package cmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/caldav"
	"watchtower/internal/calendar"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/externalmcp"
	"watchtower/internal/imap"
	"watchtower/internal/jira"
	"watchtower/internal/linear"
	"watchtower/internal/oauthclient"
	"watchtower/internal/secretstore"
	"watchtower/internal/secretstore/secretstoretest"
	"watchtower/internal/slack"
)

// refreshFixture is a removalFixture whose sign-in is due for a refresh; the
// service answers with the grant "rt-new" and runs during inside the request.
type refreshFixture struct {
	*removalFixture
	refresh  func() error
	ctx      context.Context // of the Outlook refresh; the others take none
	requests atomic.Int64
	during   func()
}

// refreshers are the removal commands of the sources that refresh in cmd or
// through a client a removal must win over.
var refreshers = []string{"jira remove", "outlook logout", "connections remove"}

func newRefreshFixture(t *testing.T, command string) *refreshFixture {
	t.Helper()
	f := &refreshFixture{removalFixture: newRemovalFixture(t, command), ctx: context.Background()}
	requested := func() {
		f.requests.Add(1)
		if f.during != nil {
			f.during()
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.Contains(r.URL.Path, "/token") {
			_, _ = io.WriteString(w, `{}`)
			return
		}
		requested()
		_, _ = io.WriteString(w, `{"access_token":"at-new","refresh_token":"rt-new","expires_in":3600}`)
	}))
	t.Cleanup(srv.Close)
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	database := f.database()
	expired := time.Now().Add(-time.Hour)

	switch f.command.source {
	case "jira":
		target, err := url.Parse(srv.URL)
		require.NoError(t, err)
		prev := http.DefaultTransport
		http.DefaultTransport = redirectTransport{target: target, base: prev}
		t.Cleanup(func() { http.DefaultTransport = prev })
		store := jira.NewTokenStore(f.wsDir, f.id)
		require.NoError(t, store.Save(&jira.OAuthToken{AccessToken: "at-old", RefreshToken: "rt-old", Expiry: expired.Format(time.RFC3339)}))
		client := jira.NewClient("cloud-acme", jira.JiraOAuthConfig{ClientID: "c", ClientSecret: "s"}, store)
		f.refresh = func() error {
			_, err := client.SearchIssues(context.Background(), "project = ACME", 1, "")
			return err
		}
	case "imap":
		require.NoError(t, imap.NewCredentialStore(f.wsDir, f.id).Save(&imap.Credentials{RefreshToken: "rt-old"}))
		require.NoError(t, oauthclient.NewStore(f.wsDir, outlookClientVendor, f.id).Save(oauthclient.Client{ClientID: "acme", TenantID: "acme"}))
		stubOutlookRefresh(t, func(string) (string, string, error) {
			requested()
			return "at-new", "rt-new", nil
		})
		acct, err := database.GetEmailAccount(f.id)
		require.NoError(t, err)
		auth, ok := outlookAuthenticator(cfg, database, acct, log.Default()).(imap.RefreshingXOAUTH2Auth)
		require.True(t, ok)
		f.refresh = func() error {
			_, err := auth.RefreshFunc(f.ctx)
			return err
		}
	case "mcp":
		cacheReadOnlyTool(t, database, f.id)
		require.NoError(t, externalmcp.NewSecretStore(f.wsDir, f.id).Save(&externalmcp.Secret{OAuth: &externalmcp.OAuthGrant{
			AccessToken: "at-old", RefreshToken: "rt-old", ExpiresAt: expired, TokenEndpoint: srv.URL + "/token", ClientID: "c",
		}}))
		f.refresh = func() error {
			if len(loadExternalMCPServers(cfg, cfg.DBPath())) == 0 {
				return errors.New("not mounted")
			}
			return nil
		}
	}
	require.NotNil(t, f.refresh, command)
	return f
}

func (f *refreshFixture) value() string {
	f.t.Helper()
	value, err := f.signIn().Load()
	require.NoError(f.t, err)
	return string(value)
}

// assertLocked fails when the sign-in's lock is free, and leaves it so.
func (f *refreshFixture) assertLocked(msg string) {
	f.t.Helper()
	unlock, err := f.signIn().Lock(doneCtx())
	if err == nil {
		unlock()
	}
	assert.Error(f.t, err, msg)
}

// captureLog collects the standard logger until the test ends.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &buf
}

// F8: a store that cannot save is found before the request, so the one-use
// refresh token is not spent.
func TestRefreshNotSentWhenItCannotBeSaved(t *testing.T) {
	for _, command := range refreshers {
		t.Run(command, func(t *testing.T) {
			f := newRefreshFixture(t, command)
			before := f.value()
			secretstoretest.InstallFailing(t).PutErr = errors.New("disk is full")
			require.Error(t, f.refresh())
			assert.Zero(t, f.requests.Load(), "the refresh token was spent")
			assert.Equal(t, before, f.value())
			if f.command.source == "mcp" {
				conn, err := f.database().GetExternalConnection(f.id)
				require.NoError(t, err)
				assert.Equal(t, "error", conn.Status)
			}
		})
	}
}

// A connection whose grant is fresh mounts whether or not the store can save.
func TestFreshConnectionNeedsNoWritableStore(t *testing.T) {
	f := newRefreshFixture(t, "connections remove")
	require.NoError(t, f.refresh())
	secretstoretest.InstallFailing(t).PutErr = errors.New("disk is full")
	require.NoError(t, f.refresh())
	assert.EqualValues(t, 1, f.requests.Load())
}

func TestRefreshSaveIsTriedTwice(t *testing.T) {
	for _, command := range refreshers {
		t.Run(command, func(t *testing.T) {
			f := newRefreshFixture(t, command)
			secretstoretest.InstallFailing(t).Saves = []error{errors.New("busy")}
			require.NoError(t, f.refresh())
			assert.EqualValues(t, 1, f.requests.Load())
			assert.Contains(t, f.value(), "rt-new")
		})
	}
}

// Both saves failed: the access token still serves this sync, and the log
// says the rotated token was lost.
func TestOutlookRefreshSaveFailedTwice(t *testing.T) {
	f := newRefreshFixture(t, "outlook logout")
	logged := captureLog(t)
	secretstoretest.InstallFailing(t).Saves = []error{errors.New("busy"), errors.New("disk is full")}
	require.NoError(t, f.refresh())
	assert.Regexp(t, "failed to persist rotated refresh token: .*disk is full", logged.String(), "the second save's error")
	assert.Contains(t, f.value(), "rt-old")
}

// F17: a sign-in during a refresh waits for it, and is what stays.
func TestOutlookRefreshDoesNotOverwriteANewSignIn(t *testing.T) {
	f := newRefreshFixture(t, "outlook logout")
	database := f.database()
	signedIn := make(chan error, 1)
	f.during = func() {
		f.assertLocked("the refresh does not hold the sign-in's lock")
		go func() {
			signedIn <- saveEmailSignIn(context.Background(), database, f.wsDir, f.id,
				&imap.Credentials{RefreshToken: "rt-signed-in"}, nil, io.Discard)
		}()
	}
	require.NoError(t, f.refresh())
	require.NoError(t, <-signedIn)
	assert.Contains(t, f.value(), "rt-signed-in")
}

// F17: the save itself is under the lock.
func TestOutlookSignInWaitsForTheLock(t *testing.T) {
	f := newRefreshFixture(t, "outlook logout")
	unlock, err := f.signIn().Lock(context.Background())
	require.NoError(t, err)
	defer unlock()
	require.Error(t, saveEmailSignIn(doneCtx(), f.database(), f.wsDir, f.id, &imap.Credentials{RefreshToken: "rt-signed-in"}, nil, io.Discard))
	assert.Contains(t, f.value(), "rt-old")
}

// A sign-in that ends after its account was removed leaves nothing behind.
func TestSignInOfARemovedAccountSavesNothing(t *testing.T) {
	f := newRefreshFixture(t, "outlook logout")
	require.NoError(t, f.run(context.Background()))
	require.Error(t, saveEmailSignIn(context.Background(), f.database(), f.wsDir, f.id,
		&imap.Credentials{RefreshToken: "rt-signed-in"}, &oauthclient.Client{ClientID: "acme"}, io.Discard))
	f.assertRemoved()

	f = newRefreshFixture(t, "connections remove")
	require.NoError(t, f.run(context.Background()))
	require.Error(t, saveConnectionGrant(context.Background(), f.database(), f.wsDir, f.id, &externalmcp.OAuthGrant{AccessToken: "at"}))
	f.assertRemoved()
}

// F19: the removal is the last word, whichever of the two came first.
func TestRemovalWinsOverARefreshInFlight(t *testing.T) {
	for _, command := range refreshers {
		t.Run(command+" during a refresh", func(t *testing.T) {
			f := newRefreshFixture(t, command)
			removed := make(chan error, 1)
			f.during = func() {
				f.assertLocked("the refresh does not hold the sign-in's lock")
				go func() { removed <- f.run(context.Background()) }()
			}
			_ = f.refresh() // the request after it may find the account gone
			require.EqualValues(t, 1, f.requests.Load())
			require.NoError(t, <-removed)
			f.assertRemoved()
		})
		// The whole removal runs right before the refresh takes the lock.
		t.Run(command+" before a refresh", func(t *testing.T) {
			f := newRefreshFixture(t, command)
			hooks := hookBackend(t)
			removals := 0
			remove := func() {
				hooks.beforeDelete = func() {
					f.assertLocked("the removal does not hold the sign-in's lock")
				}
				removals++
				assert.NoError(t, f.run(context.Background()))
			}
			if f.command.source == "imap" {
				ctx := &hookedContext{Context: context.Background()}
				ctx.hook.Store(&remove)
				f.ctx = ctx
			} else {
				hooks.afterGet = remove // it has read the old token, without the lock
			}
			require.Error(t, f.refresh())
			require.Equal(t, 1, removals)
			assert.Zero(t, f.requests.Load(), "a refresh of a removed account")
			f.assertRemoved()
		})
	}
}

// loadSignIn reads the kind's sign-in as its connector does.
func loadSignIn(kind secretstore.Kind, wsDir string, id int64) error {
	var err error
	switch kind {
	case secretstore.SlackToken:
		_, err = slack.NewTokenStore(wsDir, id).Load()
	case secretstore.GoogleToken:
		_, err = calendar.NewAccountTokenStore(wsDir, id).Load()
	case secretstore.GoogleCredentials:
		_, err = calendar.NewCredentialStore(wsDir, id).Load()
	case secretstore.JiraToken:
		_, err = jira.NewTokenStore(wsDir, id).Load()
	case secretstore.LinearToken:
		_, err = linear.NewTokenStore(wsDir, id).Load()
	case secretstore.IMAPCredentials:
		_, err = imap.NewCredentialStore(wsDir, id).Load()
	case secretstore.CalDAVCredentials:
		_, err = caldav.NewCredentialStore(wsDir, id).Load()
	case secretstore.MCPSecret:
		_, err = externalmcp.NewSecretStore(wsDir, id).Load()
	case secretstore.JiraClient:
		_, _, err = oauthclient.NewStore(wsDir, jiraClientVendor, id).Load()
	case secretstore.LinearClient:
		_, _, err = oauthclient.NewStore(wsDir, linearClientVendor, id).Load()
	case secretstore.OutlookClient:
		_, _, err = oauthclient.NewStore(wsDir, outlookClientVendor, id).Load()
	default:
		return errors.New("no store for " + string(kind))
	}
	return err
}

// misreadBackend reads every value back one byte longer.
type misreadBackend struct{ secretstore.Backend }

func (m misreadBackend) Get(dir string, k secretstore.Kind, id int64) ([]byte, time.Time, error) {
	value, at, err := m.Backend.Get(dir, k, id)
	return append(value, ' '), at, err
}

// P1: a value of a sign-in is in no error, no log line and no command
// output, whatever fails.
func TestMarkerNeverInErrorsOrLogs(t *testing.T) {
	const marker = "MARKER-7f3a"
	commands := map[string]string{
		"slack": "slack remove", "google": "google remove", "jira": "jira remove", "linear": "linear remove",
		"imap": "outlook logout", "calendar": "caldav remove", "mcp": "connections remove",
	}
	covered := 0
	for source, kinds := range signInKinds {
		covered += len(kinds)
		for _, kind := range kinds {
			t.Run(string(kind), func(t *testing.T) {
				f := newRemovalFixture(t, commands[source])
				logged := captureLog(t)
				item := f.item(kind)
				value := strings.NewReplacer(`"at"`, `"`+marker+`"`, `"rt"`, `"`+marker+`"`, `"cs"`, `"`+marker+`"`, `"pw"`, `"`+marker+`"`).
					Replace(signInValue(kind, "https://example.com"))
				require.Contains(t, value, marker)
				require.NoError(t, item.Save([]byte(value)))

				var texts []string
				failed := func(step string, err error) {
					t.Helper()
					if assert.Error(t, err, step) {
						texts = append(texts, step+": "+err.Error())
					}
				}

				unlock := lockTestKey(t)
				failed("load, key", loadSignIn(kind, f.wsDir, f.id))
				failed("save, key", item.Save([]byte(value)))
				failed("check, key", item.CheckWritable())
				unlock()

				f.exec(`CREATE TRIGGER no_insert BEFORE INSERT ON account_secrets BEGIN SELECT RAISE(ABORT, 'full'); END`)
				failed("save, insert", item.Save([]byte(value)))
				failed("check, insert", item.CheckWritable())
				f.exec(`DROP TRIGGER no_insert`)

				spoil := ` ON account_secrets WHEN NEW.sealed != x'00' BEGIN UPDATE account_secrets SET sealed = x'00' WHERE kind = NEW.kind; END`
				f.exec(`CREATE TRIGGER spoil_insert AFTER INSERT` + spoil)
				f.exec(`CREATE TRIGGER spoil_update AFTER UPDATE` + spoil)
				require.NoError(t, item.Save([]byte(value)))
				failed("load, seal", loadSignIn(kind, f.wsDir, f.id))
				f.exec(`DROP TRIGGER spoil_insert`)
				f.exec(`DROP TRIGGER spoil_update`)

				// The move of an old file reads the row back.
				require.NoError(t, item.Delete())
				oldFile := filepath.Join(f.wsDir, kind.FileName(f.id))
				require.NoError(t, os.WriteFile(oldFile, []byte(value), 0o600))
				under := secretstore.SetBackend(nil)
				secretstore.SetBackend(misreadBackend{under})
				before := logged.Len()
				_, err := item.Load()
				secretstore.SetBackend(under)
				require.NoError(t, err)
				assert.Contains(t, logged.String()[before:], "reads back differently")
				require.FileExists(t, oldFile)
				require.NoError(t, item.Save([]byte(value)))

				f.exec(`CREATE TRIGGER no_delete BEFORE DELETE ON account_secrets BEGIN SELECT RAISE(ABORT, 'full'); END`)
				failed("delete", item.Delete())
				failed("removal, delete", f.run(context.Background()))
				f.exec(`DROP TRIGGER no_delete`)

				for _, damaged := range []string{
					marker, `"` + marker + `"`, value[:len(value)-1],
					strings.ReplaceAll(value, `"`+marker+`"`, `{"`+marker+`":1}`),
				} {
					require.NoError(t, item.Save([]byte(damaged)))
					failed("load, damaged", loadSignIn(kind, f.wsDir, f.id))
				}

				// A database file that is none.
				brokenDir := t.TempDir()
				require.NoError(t, os.WriteFile(filepath.Join(brokenDir, "watchtower.db"), bytes.Repeat([]byte(value), 100), 0o600))
				_, err = db.NewSecretBackend(fixedTestKey{}).Put(brokenDir, kind, f.id, []byte(value), time.Time{})
				failed("save, open", err)

				if err := f.run(context.Background()); err != nil {
					texts = append(texts, "removal: "+err.Error())
				}
				for _, text := range append(texts, logged.String(), f.out.String()) {
					assert.NotContains(t, text, marker)
				}
			})
		}
	}
	assert.Equal(t, len(secretstore.Kinds()), covered, "a kind is not covered")
}
