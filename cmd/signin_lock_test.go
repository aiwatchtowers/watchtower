package cmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/calendar"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/gmail"
	"watchtower/internal/secretstore"
	"watchtower/internal/secretstore/secretstoretest"
	watchtowerslack "watchtower/internal/slack"
)

// signInKinds are each source's sign-in, whose lock its removal takes, then
// what is deleted with it.
var signInKinds = map[string][]secretstore.Kind{
	"slack":    {secretstore.SlackToken},
	"google":   {secretstore.GoogleToken, secretstore.GoogleCredentials},
	"jira":     {secretstore.JiraToken, secretstore.JiraClient},
	"linear":   {secretstore.LinearToken, secretstore.LinearClient},
	"imap":     {secretstore.IMAPCredentials, secretstore.OutlookClient},
	"calendar": {secretstore.CalDAVCredentials},
	"mcp":      {secretstore.MCPSecret},
}

// removalCommand is a command, or an always-on step, that deletes a sign-in;
// run gets the account's id.
type removalCommand struct {
	name, source string
	run          func(c *cobra.Command, id string) error
	// logout keeps the row, and turns its service off.
	logout bool
}

var removalCommands = []removalCommand{
	{name: "slack remove", source: "slack", run: idCommand(runSlackRemove)},
	{name: "auth logout", source: "slack", run: bareCommand(runAuthLogout)},
	{name: "hub slack", source: "slack", run: hubRemoval("slack")},
	{name: "google remove", source: "google", run: idCommand(runGoogleRemove)},
	{name: "calendar logout", source: "google", run: bareCommand(runCalendarLogout), logout: true},
	{name: "gmail logout", source: "google", run: bareCommand(runGmailLogout), logout: true},
	{name: "hub google", source: "google", run: hubRemoval("google")},
	{name: "jira remove", source: "jira", run: idCommand(runJiraRemove)},
	{name: "jira logout", source: "jira", run: bareCommand(runJiraLogout)},
	{name: "hub jira", source: "jira", run: hubRemoval("jira")},
	{name: "linear remove", source: "linear", run: idCommand(runLinearRemove)},
	{name: "hub linear", source: "linear", run: hubRemoval("linear")},
	{name: "imap remove", source: "imap", run: idCommand(runImapRemove)},
	{name: "outlook logout", source: "imap", run: idCommand(runOutlookLogout)},
	{name: "hub imap", source: "imap", run: hubRemoval("imap")},
	{name: "caldav remove", source: "calendar", run: idCommand(runCalDAVRemove)},
	{name: "hub calendar", source: "calendar", run: hubRemoval("calendar")},
	{name: "connections remove", source: "mcp", run: idCommand(runConnectionsRemove)},
	{name: "hub connection", source: "mcp", run: hubRemoval("mcp")},
}

func idCommand(run func(*cobra.Command, []string) error) func(*cobra.Command, string) error {
	return func(c *cobra.Command, id string) error { return run(c, []string{id}) }
}

func bareCommand(run func(*cobra.Command, []string) error) func(*cobra.Command, string) error {
	return func(c *cobra.Command, _ string) error { return run(c, nil) }
}

func hubRemoval(source string) func(*cobra.Command, string) error {
	return func(c *cobra.Command, arg string) error {
		cfg, err := config.Load(flagConfig)
		if err != nil {
			return err
		}
		database, err := db.Open(cfg.DBPath())
		if err != nil {
			return err
		}
		defer database.Close()
		id, err := strconv.ParseInt(arg, 10, 64)
		if err != nil {
			return err
		}
		if source == "mcp" {
			return aohRemoveConnection(c.Context(), cfg, database, id, c.ErrOrStderr())
		}
		return aohRemoveAccount(c.Context(), cfg, database, source, id, c.ErrOrStderr())
	}
}

// removalFixture is a workspace with one signed-in account of the command's
// source, whose service counts the revocations it is asked for.
type removalFixture struct {
	t       *testing.T
	command removalCommand
	kinds   []secretstore.Kind // what the command deletes, the sign-in first
	wsDir   string
	id      int64
	revoked atomic.Int64
	out     bytes.Buffer
}

func newRemovalFixture(t *testing.T, name string) *removalFixture {
	t.Helper()
	f := &removalFixture{t: t}
	for _, r := range removalCommands {
		if r.name == name {
			f.command = r
		}
	}
	require.NotEmpty(t, f.command.source, name)
	f.kinds = signInKinds[f.command.source]
	if f.command.logout {
		f.kinds = f.kinds[:1] // the account keeps its own client
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		f.revoked.Add(1)
		_, _ = io.WriteString(w, `{"ok":true,"revoked":true}`)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(calendar.SetGoogleRevokeEndpointForTest(srv.URL))
	prevSlack, prevLinear := slackRevokeAPIURL, linearRevoke
	t.Cleanup(func() { slackRevokeAPIURL, linearRevoke = prevSlack, prevLinear })
	slackRevokeAPIURL = srv.URL + "/"
	linearRevoke = func(context.Context, string) error { f.revoked.Add(1); return nil }

	withCommandWorkspace(t, func(d *db.DB, wsDir string) {
		f.wsDir = wsDir
		f.id = f.addAccount(d)
		for _, kind := range f.kinds {
			require.NoError(t, f.item(kind).Save([]byte(signInValue(kind, srv.URL))))
		}
	})
	return f
}

// signInValue is a sign-in of kind as its store saves one.
func signInValue(kind secretstore.Kind, revokeURL string) string {
	if kind == secretstore.MCPSecret {
		return `{"oauth":{"access_token":"at","client_id":"c","token_endpoint":"` + revokeURL +
			`","revocation_endpoint":"` + revokeURL + `"}}`
	}
	return `{"access_token":"at","refresh_token":"rt","client_id":"c","client_secret":"cs","password":"pw"}`
}

func (f *removalFixture) run(ctx context.Context) error {
	c := &cobra.Command{}
	c.SetContext(ctx)
	c.SetOut(&f.out)
	c.SetErr(&f.out)
	return f.command.run(c, strconv.FormatInt(f.id, 10))
}

func (f *removalFixture) addAccount(d *db.DB) int64 {
	f.t.Helper()
	var id int64
	var err error
	switch f.command.source {
	case "slack":
		id, err = d.CreateSlackAccount(db.SlackAccount{TeamID: "T1", Enabled: true})
	case "google":
		id, err = d.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com",
			CalendarEnabled: f.command.name != "gmail logout", GmailEnabled: f.command.name != "calendar logout"})
	case "jira":
		id, err = d.CreateJiraAccount(db.JiraAccount{CloudID: "cloud-acme"})
	case "linear":
		id, err = d.CreateLinearAccount("acme")
	case "imap":
		id, err = d.CreateEmailAccount(db.EmailAccount{Provider: "outlook", EmailAddress: "a@example.com", Security: "ssl"})
	case "calendar":
		id, err = d.CreateCalendarAccount(db.CalendarAccount{Provider: "ics"})
	case "mcp":
		id, err = d.InsertExternalConnection(db.ExternalConnection{Name: "acme", Kind: "http", URL: "https://example.com/mcp", Enabled: true})
	}
	require.NoError(f.t, err)
	return id
}

func (f *removalFixture) item(kind secretstore.Kind) secretstore.Item {
	return secretstore.Item{Dir: f.wsDir, Kind: kind, AccountID: f.id}
}

func (f *removalFixture) signIn() secretstore.Item { return f.item(f.kinds[0]) }

func (f *removalFixture) database() *db.DB {
	f.t.Helper()
	d, err := db.Open(filepath.Join(f.wsDir, "watchtower.db"))
	require.NoError(f.t, err)
	f.t.Cleanup(func() { _ = d.Close() })
	return d
}

func (f *removalFixture) exec(sql string) {
	f.t.Helper()
	_, err := f.database().Exec(sql)
	require.NoError(f.t, err)
}

// connected says whether the account is still there or, after a logout,
// still has its service on.
func (f *removalFixture) connected() bool {
	f.t.Helper()
	d := f.database()
	var err error
	switch f.command.source {
	case "slack":
		a, err := d.GetSlackAccount(f.id)
		require.NoError(f.t, err)
		return a.Status != "removed"
	case "jira":
		a, err := d.GetJiraAccount(f.id)
		require.NoError(f.t, err)
		return a.Status != "removed"
	case "linear":
		a, err := d.GetLinearAccount(f.id)
		require.NoError(f.t, err)
		return a.Status != "removed"
	case "google":
		a, err := d.GetGoogleAccount(f.id)
		return err == nil && (a.CalendarEnabled || a.GmailEnabled)
	case "imap":
		_, err = d.GetEmailAccount(f.id)
	case "calendar":
		_, err = d.GetCalendarAccount(f.id)
	case "mcp":
		_, err = d.GetExternalConnection(f.id)
	}
	return err == nil
}

// saved are the fixture's kinds that are still there.
func (f *removalFixture) saved() []secretstore.Kind {
	f.t.Helper()
	var kinds []secretstore.Kind
	for _, kind := range f.kinds {
		if secretstoretest.Has(f.t, f.item(kind)) {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

func (f *removalFixture) assertUntouched() {
	f.t.Helper()
	assert.True(f.t, f.connected(), "the account")
	assert.Equal(f.t, f.kinds, f.saved(), "its sign-in")
	assert.Zero(f.t, f.revoked.Load(), "revocations")
}

func (f *removalFixture) assertRemoved() {
	f.t.Helper()
	assert.False(f.t, f.connected(), "the account")
	assert.Empty(f.t, f.saved(), "its sign-in")
	secretstoretest.NoFiles(f.t, f.wsDir)
}

// F17, F19: a removal that cannot get the account's lock changes nothing.
func TestRemovalWithABusyLockDeletesNothing(t *testing.T) {
	for _, r := range removalCommands {
		t.Run(r.name, func(t *testing.T) {
			f := newRemovalFixture(t, r.name)
			unlock, err := f.signIn().Lock(context.Background())
			require.NoError(t, err)
			release := sync1(unlock)
			defer release()
			require.Error(t, f.run(doneCtx()))
			f.assertUntouched()

			prev := signInLockTimeout
			t.Cleanup(func() { signInLockTimeout = prev })
			signInLockTimeout = time.Nanosecond
			require.ErrorIs(t, f.run(context.Background()), context.DeadlineExceeded)
			f.assertUntouched()

			signInLockTimeout = prev
			release()
			require.NoError(t, f.run(context.Background()), f.out.String())
			f.assertRemoved()
		})
	}
}

// sync1 is unlock that may be called again.
func sync1(unlock func()) func() {
	return func() {
		if unlock != nil {
			unlock()
			unlock = nil
		}
	}
}

func TestRemoveSignInDeletesNothingWithoutTheLock(t *testing.T) {
	busy := errors.New("busy")
	err := removeSignIn(context.Background(), func(context.Context) (func(), error) { return nil, busy },
		func() error { t.Error("deleted without the lock"); return nil })
	require.ErrorIs(t, err, busy)
}

// Decision 7: whatever part of a sign-in cannot be deleted, the account
// stays, and the next run removes the rest.
func TestRemovalKeepsTheRowWhenTheSignInStays(t *testing.T) {
	for _, r := range removalCommands {
		kinds := signInKinds[r.source]
		if r.logout {
			kinds = kinds[:1]
		}
		for _, kind := range kinds {
			t.Run(r.name+", "+string(kind), func(t *testing.T) {
				f := newRemovalFixture(t, r.name)
				failing := secretstoretest.InstallFailing(t)
				failing.DeleteErr, failing.Only = errors.New("disk is full"), kind
				err := f.run(context.Background())
				require.ErrorIs(t, err, failing.DeleteErr)
				assert.True(t, f.connected(), "the account")
				assert.Contains(t, f.saved(), kind)
				// There is no file any more to name.
				for _, old := range []string{"token file", "credentials file", "secret file", "client file"} {
					assert.NotContains(t, err.Error()+f.out.String(), old)
				}

				failing.DeleteErr = nil
				require.NoError(t, f.run(context.Background()), f.out.String())
				f.assertRemoved()
			})
		}
	}
}

// Google's removal revokes the grant, and an always-on removal must not lose
// a grant it could have revoked: while the store cannot be read, neither
// changes anything.
func TestRemovalWaitsForAStoreItCanRevokeFrom(t *testing.T) {
	for _, command := range []string{"google remove", "calendar logout", "hub google", "hub slack", "hub linear", "hub connection"} {
		t.Run(command, func(t *testing.T) {
			f := newRemovalFixture(t, command)
			google := f.command.source == "google"
			legacy := calendar.LegacyTokenFile(f.wsDir)
			if google {
				require.NoError(t, writeLegacyToken(legacy, "old"))
			}
			failing := secretstoretest.InstallFailing(t)
			failing.GetErr = errKeyLocked
			require.ErrorIs(t, f.run(context.Background()), secretstore.ErrUnavailable)
			f.assertUntouched()
			assert.Equal(t, google, fileIsThere(t, legacy))

			failing.GetErr = nil
			require.NoError(t, f.run(context.Background()), f.out.String())
			f.assertRemoved()
			assert.EqualValues(t, 1, f.revoked.Load())
		})
	}
}

// unreadableUnderLock cannot read item while its lock is taken.
type unreadableUnderLock struct {
	secretstore.Backend
	item secretstore.Item
}

func (b unreadableUnderLock) Get(dir string, k secretstore.Kind, id int64) ([]byte, time.Time, error) {
	unlock, err := b.item.Lock(doneCtx())
	if err != nil {
		return nil, time.Time{}, errKeyLocked
	}
	unlock()
	return b.Backend.Get(dir, k, id)
}

// The always-on removal decides by what it reads under the lock: a store
// that stops answering in between still changes nothing.
func TestHubRemovalReadsTheGrantUnderTheLock(t *testing.T) {
	for _, command := range []string{"hub google", "hub slack", "hub linear", "hub connection"} {
		t.Run(command, func(t *testing.T) {
			f := newRemovalFixture(t, command)
			slack := f.command.source == "slack"
			if slack {
				require.NoError(t, os.WriteFile(flagConfig, []byte(slackTokenConfig), 0o600))
				_, err := f.database().ScheduleAccountPurge("slack", f.id, "lease", "2026-10-24T12:00:00Z")
				require.NoError(t, err)
			}
			under := secretstore.SetBackend(nil)
			t.Cleanup(func() { secretstore.SetBackend(under) })
			secretstore.SetBackend(unreadableUnderLock{under, f.signIn()})
			require.ErrorIs(t, f.run(context.Background()), secretstore.ErrUnavailable)
			f.assertUntouched()
			if slack {
				assert.True(t, legacyTokenInConfig(t, flagConfig))
				open, err := f.database().ListAccountPurges(true)
				require.NoError(t, err)
				assert.Len(t, open, 1, "the scheduled purge")
			}

			secretstore.SetBackend(under)
			require.NoError(t, f.run(context.Background()), f.out.String())
			f.assertRemoved()
			assert.EqualValues(t, 1, f.revoked.Load())
		})
	}
}

// A run out context (the hub's tick, Ctrl-C) does not leave the grant alive
// once its token is deleted: no later run has a token to revoke it with.
func TestGoogleRemovalRevokesAfterItsContextEnds(t *testing.T) {
	for _, command := range []string{"google remove", "calendar logout", "gmail logout", "hub google"} {
		t.Run(command, func(t *testing.T) {
			f := newRemovalFixture(t, command)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			hookBackend(t).beforeDelete = cancel
			require.NoError(t, f.run(ctx), f.out.String())
			require.Error(t, ctx.Err())
			assert.EqualValues(t, 1, f.revoked.Load(), f.out.String())
			f.assertRemoved()
		})
	}
}

// A connection whose removal stops part-way is never mounted without its
// secret, and one that keeps its secret is as it was.
func TestConnectionRemovalThatStopsPartWay(t *testing.T) {
	t.Run("the row stays", func(t *testing.T) {
		f := newRefreshFixture(t, "connections remove")
		f.exec(`CREATE TRIGGER keep_row BEFORE DELETE ON external_connections BEGIN SELECT RAISE(ABORT, 'kept'); END`)
		require.Error(t, f.run(context.Background()))
		assert.Empty(t, f.saved())
		require.Error(t, f.refresh(), "a connection without its secret was mounted")
		f.exec(`DROP TRIGGER keep_row`)
		require.NoError(t, f.run(context.Background()), f.out.String())
		f.assertRemoved()
	})
	for _, enabled := range []bool{true, false} {
		t.Run("the secret stays, enabled "+strconv.FormatBool(enabled), func(t *testing.T) {
			f := newRemovalFixture(t, "connections remove")
			require.NoError(t, f.database().SetExternalConnectionEnabled(f.id, enabled))
			failing := secretstoretest.InstallFailing(t)
			failing.DeleteErr = errors.New("disk is full")
			require.ErrorIs(t, f.run(context.Background()), failing.DeleteErr)
			conn, err := f.database().GetExternalConnection(f.id)
			require.NoError(t, err)
			assert.Equal(t, enabled, conn.Enabled)
		})
	}
	t.Run("off before the secret goes", func(t *testing.T) {
		f := newRemovalFixture(t, "connections remove")
		hookBackend(t).beforeDelete = func() {
			conn, err := f.database().GetExternalConnection(f.id)
			assert.NoError(t, err)
			assert.False(t, conn.Enabled)
		}
		require.NoError(t, f.run(context.Background()), f.out.String())
		f.assertRemoved()
	})
}

// A server that does not answer the revoke holds the secret's lock, and a
// chat launch waiting for it, for a bounded time.
func TestConnectionRemovalBoundsItsRevoke(t *testing.T) {
	f := newRemovalFixture(t, "connections remove")
	prev := mcpRevoke
	t.Cleanup(func() { mcpRevoke = prev })
	calls := 0
	mcpRevoke = func(ctx context.Context, _, _, _, _ string) error {
		calls++
		deadline, ok := ctx.Deadline()
		assert.True(t, ok, "no deadline")
		assert.LessOrEqual(t, time.Until(deadline), signInRevokeTimeout)
		return nil
	}
	require.NoError(t, f.run(context.Background()), f.out.String())
	assert.Equal(t, 1, calls)
}

// A move that saved the calendar's token and could not delete Gmail's file
// keeps both files: the calendar's says the move is unfinished, and the next
// start deletes the two.
func TestGoogleMoveDeletesTheCalendarFileLast(t *testing.T) {
	stubGoogleAccountEmailFetcher(t, noEmailFetcher)
	cfg, database := tableFixture(t)
	calFile, gmFile := calendar.LegacyTokenFile(cfg.WorkspaceDir()), gmail.LegacyTokenFile(cfg.WorkspaceDir())
	require.NoError(t, writeLegacyToken(calFile, "old"))
	require.NoError(t, os.MkdirAll(filepath.Join(gmFile, "x"), 0o700)) // cannot be deleted
	id, err := ensureLegacyGoogleAccount(context.Background(), cfg, database, quietTestLogger())
	require.NoError(t, err)
	token, err := calendar.NewAccountTokenStore(cfg.WorkspaceDir(), id).Load()
	require.NoError(t, err)
	assert.Equal(t, "old", token.RefreshToken)
	assert.True(t, fileIsThere(t, calFile), "the calendar's file went first")
	assert.True(t, fileIsThere(t, gmFile))

	require.NoError(t, os.RemoveAll(gmFile))
	require.NoError(t, os.WriteFile(gmFile, []byte(otherGrant), 0o600))
	_, err = ensureLegacyGoogleAccount(context.Background(), cfg, database, quietTestLogger())
	require.NoError(t, err)
	assert.False(t, fileIsThere(t, calFile))
	assert.False(t, fileIsThere(t, gmFile))
}

// The calendar's file changed after it was compared: it is not known to be
// moved, so Gmail's stays with it.
func TestInterruptedGoogleMoveRechecksBeforeTheFirstDelete(t *testing.T) {
	m := interruptedMoves()["google"](t)
	gmFile := gmail.LegacyTokenFile(filepath.Dir(m.path))
	require.NoError(t, os.WriteFile(gmFile, []byte(otherGrant), 0o600))
	hookBackend(t).beforeGet = func() { require.NoError(t, os.WriteFile(m.path, []byte(m.other), 0o600)) }
	require.NoError(t, m.ensure())
	assert.Equal(t, m.other, fileText(t, m.path))
	assert.True(t, fileIsThere(t, gmFile), "Gmail's file was deleted before the recheck")
}

// The owner's own removal of the other sources works while the key is locked.
func TestRemovalWithALockedKey(t *testing.T) {
	for _, command := range []string{"slack remove", "jira remove", "linear remove", "imap remove", "caldav remove", "connections remove"} {
		t.Run(command, func(t *testing.T) {
			f := newRemovalFixture(t, command)
			secretstoretest.InstallFailing(t).GetErr = errKeyLocked
			require.NoError(t, f.run(context.Background()), f.out.String())
			f.assertRemoved()
		})
	}
}

// A store that cannot say whether a part is there fails the removal too.
func TestRemovalKeepsTheGoogleRowWhenLookingFails(t *testing.T) {
	for _, kind := range signInKinds["google"] {
		t.Run(string(kind), func(t *testing.T) {
			f := newRemovalFixture(t, "google remove")
			failing := secretstoretest.InstallFailing(t)
			failing.HasErr, failing.Only = errKeyLocked, kind
			require.ErrorIs(t, f.run(context.Background()), errKeyLocked)
			assert.True(t, f.connected())
			failing.HasErr = nil
			require.NoError(t, f.run(context.Background()))
			f.assertRemoved()
		})
	}
}

// The grant is revoked once its token is deleted, whatever failed after
// that: a second run has no token left to revoke with.
func TestGoogleRemovalRevokesOnceTheTokenIsGone(t *testing.T) {
	for name, breakIt := range map[string]func(t *testing.T, f *removalFixture) (mend func()){
		"the credentials stay": func(t *testing.T, _ *removalFixture) func() {
			failing := secretstoretest.InstallFailing(t)
			failing.DeleteErr, failing.Only = errors.New("disk is full"), secretstore.GoogleCredentials
			return func() { failing.DeleteErr = nil }
		},
		"the row stays": func(_ *testing.T, f *removalFixture) func() {
			f.exec(`CREATE TRIGGER keep_row BEFORE DELETE ON google_accounts BEGIN SELECT RAISE(ABORT, 'kept'); END`)
			return func() { f.exec(`DROP TRIGGER keep_row`) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRemovalFixture(t, "google remove")
			mend := breakIt(t, f)
			require.Error(t, f.run(context.Background()))
			assert.EqualValues(t, 1, f.revoked.Load())
			assert.True(t, f.connected())
			mend()
			require.NoError(t, f.run(context.Background()), f.out.String())
			f.assertRemoved()
			assert.EqualValues(t, 1, f.revoked.Load())
		})
	}
	t.Run("the token stays", func(t *testing.T) {
		f := newRemovalFixture(t, "google remove")
		failing := secretstoretest.InstallFailing(t)
		failing.DeleteErr, failing.Only = errors.New("disk is full"), secretstore.GoogleToken
		require.Error(t, f.run(context.Background()))
		assert.Zero(t, f.revoked.Load())
	})
	t.Run("a logout's flags stay on", func(t *testing.T) {
		f := newRemovalFixture(t, "calendar logout")
		f.exec(`CREATE TRIGGER keep_row BEFORE UPDATE ON google_accounts BEGIN SELECT RAISE(ABORT, 'kept'); END`)
		require.Error(t, f.run(context.Background()))
		assert.EqualValues(t, 1, f.revoked.Load())
		acct, err := f.database().GetGoogleAccount(f.id)
		require.NoError(t, err)
		assert.True(t, acct.CalendarEnabled, "the service is off, although the logout failed")
		assert.Empty(t, f.saved())

		f.exec(`DROP TRIGGER keep_row`)
		require.NoError(t, f.run(context.Background()), f.out.String())
		f.assertRemoved()
		assert.EqualValues(t, 1, f.revoked.Load())
	})
}

// legacySource is where a source kept its sign-in before there were
// accounts, and the commands that remove the account it would become.
type legacySource struct {
	commands []string
	files    []string // in the workspace folder; none: the token in config.yaml
	ensure   func(cfg *config.Config, database *db.DB) error
}

func legacySources() map[string]legacySource {
	ctx := context.Background()
	return map[string]legacySource{
		"google": {
			commands: []string{"google remove", "calendar logout", "gmail logout", "hub google"},
			files:    []string{filepath.Base(calendar.LegacyTokenFile("")), filepath.Base(gmail.LegacyTokenFile(""))},
			ensure: func(cfg *config.Config, database *db.DB) error {
				_, err := ensureLegacyGoogleAccount(ctx, cfg, database, quietTestLogger())
				return err
			},
		},
		"jira": {
			commands: []string{"jira remove", "jira logout", "hub jira"},
			files:    []string{"jira_token.json"},
			ensure: func(cfg *config.Config, database *db.DB) error {
				_, err := ensureLegacyJiraAccount(cfg, database, quietTestLogger())
				return err
			},
		},
		"slack": {
			commands: []string{"slack remove", "auth logout", "hub slack"},
			ensure: func(cfg *config.Config, database *db.DB) error {
				_, err := ensureLegacySlackAccount(ctx, cfg, database, quietTestLogger())
				return err
			},
		},
	}
}

const (
	slackTokenConfig   = "active_workspace: test\nworkspaces:\n  test:\n    slack_token: xoxp-old\n"
	noSlackTokenConfig = "active_workspace: test\nworkspaces:\n  test:\n    slack_token: \"\"\n"
)

// write leaves an old sign-in of another grant than the account's.
func (l legacySource) write(t *testing.T, wsDir string) {
	t.Helper()
	if len(l.files) == 0 {
		require.NoError(t, os.WriteFile(flagConfig, []byte(slackTokenConfig), 0o600))
	}
	for _, name := range l.files {
		require.NoError(t, os.WriteFile(filepath.Join(wsDir, name), []byte(otherGrant), 0o600))
	}
}

func (l legacySource) left(t *testing.T, wsDir string) bool {
	t.Helper()
	if len(l.files) == 0 {
		return legacyTokenInConfig(t, flagConfig)
	}
	there := 0
	for _, name := range l.files {
		if fileIsThere(t, filepath.Join(wsDir, name)) {
			there++
		}
	}
	require.Contains(t, []int{0, len(l.files)}, there, "only some of the old files are there")
	return there > 0
}

// block makes the deletion of the old sign-in fail, until unblock.
func (l legacySource) block(t *testing.T, wsDir string) (unblock func()) {
	t.Helper()
	if len(l.files) == 0 {
		if os.Geteuid() == 0 {
			t.Skip("root writes into a read-only folder")
		}
		dir := filepath.Dir(flagConfig)
		require.NoError(t, os.Chmod(dir, 0o500))
		unblock = func() { require.NoError(t, os.Chmod(dir, 0o700)) }
		t.Cleanup(unblock)
		return unblock
	}
	for _, name := range l.files {
		path := filepath.Join(wsDir, name)
		require.NoError(t, os.Remove(path))
		require.NoError(t, os.MkdirAll(filepath.Join(path, "x"), 0o700))
	}
	return func() {
		for _, name := range l.files {
			require.NoError(t, os.RemoveAll(filepath.Join(wsDir, name)))
		}
	}
}

// The owner removes the account the old one-account sign-in would become:
// the old one goes too, whatever grant it holds, or it would sign the
// account in again.
func TestRemovalTakesTheOldOneAccountSignIn(t *testing.T) {
	setup := func(t *testing.T, command string, legacy legacySource) *removalFixture {
		stubGoogleAccountEmailFetcher(t, noEmailFetcher)
		stubSlackIdentityServer(t, "U0OWNER", "T1", "Acme Corp", "acme")
		f := newRemovalFixture(t, command)
		legacy.write(t, f.wsDir)
		return f
	}
	for source, legacy := range legacySources() {
		for _, command := range legacy.commands {
			t.Run(command, func(t *testing.T) {
				f := setup(t, command, legacy)
				require.NoError(t, f.run(context.Background()), f.out.String())
				assert.False(t, legacy.left(t, f.wsDir))
				cfg, err := config.Load(flagConfig)
				require.NoError(t, err)
				require.NoError(t, legacy.ensure(cfg, f.database()))
				assertSignedOut(t, f.signIn())
			})
			t.Run(command+", busy lock", func(t *testing.T) {
				f := setup(t, command, legacy)
				unlock, err := f.signIn().Lock(context.Background())
				require.NoError(t, err)
				defer unlock()
				require.Error(t, f.run(doneCtx()))
				assert.True(t, legacy.left(t, f.wsDir))
			})
			t.Run(command+", it cannot be deleted", func(t *testing.T) {
				f := setup(t, command, legacy)
				unblock := legacy.block(t, f.wsDir)
				err := f.run(context.Background())
				require.Error(t, err)
				assert.True(t, f.connected())
				assert.Contains(t, f.saved(), signInKinds[source][0])
				assert.Zero(t, f.revoked.Load(), "the grant was revoked, although the account stays")
				if source == "slack" {
					assert.ErrorContains(t, err, "config.yaml")
					assert.ErrorContains(t, err, "make the file writable")
				}
				unblock()
				require.NoError(t, f.run(context.Background()), f.out.String())
				f.assertRemoved()
			})
		}
		t.Run(source+", another account's removal leaves it", func(t *testing.T) {
			f := setup(t, legacy.commands[0], legacy)
			second := f.addAccount(f.database())
			require.Greater(t, second, f.id)
			f.id = second
			require.NoError(t, f.run(context.Background()), f.out.String())
			assert.True(t, legacy.left(t, f.wsDir))
		})
	}
	for _, command := range []string{"slack remove", "jira remove"} {
		t.Run(command+", locked key", func(t *testing.T) {
			legacy := legacySources()[command[:len(command)-len(" remove")]]
			f := setup(t, command, legacy)
			secretstoretest.InstallFailing(t).GetErr = errKeyLocked
			require.NoError(t, f.run(context.Background()), f.out.String())
			assert.False(t, legacy.left(t, f.wsDir))
			f.assertRemoved()
		})
	}
}

// hookedBackend runs each hook once, at the first such call.
type hookedBackend struct {
	secretstore.Backend
	beforeGet, afterGet, beforePut, beforeDelete func()
}

func hookBackend(t *testing.T) *hookedBackend {
	t.Helper()
	under := secretstore.SetBackend(nil)
	t.Cleanup(func() { secretstore.SetBackend(under) })
	h := &hookedBackend{Backend: under}
	secretstore.SetBackend(h)
	return h
}

func once(hook *func()) {
	if run := *hook; run != nil {
		*hook = nil
		run()
	}
}

func (h *hookedBackend) Get(dir string, k secretstore.Kind, id int64) ([]byte, time.Time, error) {
	once(&h.beforeGet)
	value, at, err := h.Backend.Get(dir, k, id)
	once(&h.afterGet)
	return value, at, err
}

func (h *hookedBackend) Put(dir string, k secretstore.Kind, id int64, value []byte, at time.Time) (bool, error) {
	once(&h.beforePut)
	return h.Backend.Put(dir, k, id, value, at)
}

func (h *hookedBackend) Delete(dir string, k secretstore.Kind, id int64) error {
	once(&h.beforeDelete)
	return h.Backend.Delete(dir, k, id)
}

// The import's clean-up deletes what it compared, not what an older
// Watchtower wrote there meanwhile.
func TestInterruptedMoveCleanUpKeepsANewerSignIn(t *testing.T) {
	for name, setup := range interruptedMoves() {
		t.Run(name, func(t *testing.T) {
			m := setup(t)
			hookBackend(t).beforeGet = func() { require.NoError(t, os.WriteFile(m.path, []byte(m.other), 0o600)) }
			require.NoError(t, m.ensure())
			assert.Equal(t, m.other, fileText(t, m.path))
		})
	}
}

// The calendar's old file wins over Gmail's, which goes with it; a move
// stopped after its save ends the same way.
func TestInterruptedGoogleMoveTakesTheGmailFileToo(t *testing.T) {
	m := interruptedMoves()["google"](t)
	gmailFile := gmail.LegacyTokenFile(filepath.Dir(m.path))
	require.NoError(t, os.WriteFile(gmailFile, []byte(otherGrant), 0o600))
	require.NoError(t, m.ensure())
	assert.False(t, m.fileLeft(t))
	assert.False(t, fileIsThere(t, gmailFile))
}

// hookedContext runs its hook once, when a deadline is first put on it after
// the hook was set: lockSignIn does that right before it takes the lock.
type hookedContext struct {
	context.Context
	hook atomic.Pointer[func()]
}

func (c *hookedContext) Deadline() (time.Time, bool) {
	if hook := c.hook.Swap(nil); hook != nil {
		(*hook)()
	}
	return c.Context.Deadline()
}

// An old Slack token the owner removes while the import resolves who it
// belongs to is not saved again.
func TestRemovalWinsOverTheSlackImport(t *testing.T) {
	f := newRemovalFixture(t, "slack remove")
	require.NoError(t, f.signIn().Delete())
	require.NoError(t, os.WriteFile(flagConfig, []byte(slackTokenConfig), 0o600))
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)

	ctx := &hookedContext{Context: context.Background()}
	removals := 0
	remove := func() {
		removals++
		assert.NoError(t, f.run(context.Background()))
	}
	// Both answers of the import's network step; the hook is set by the last.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/team.info" {
			_, _ = io.WriteString(w, `{"ok":true,"user_id":"U0OWNER","team_id":"T1"}`)
			return
		}
		ctx.hook.Store(&remove)
		_, _ = io.WriteString(w, `{"ok":true,"team":{"id":"T1","name":"Acme Corp"}}`)
	}))
	t.Cleanup(srv.Close)
	prev := newSlackClientForToken
	t.Cleanup(func() { newSlackClientForToken = prev })
	newSlackClientForToken = func(token string) *watchtowerslack.Client {
		return watchtowerslack.NewClientWithAPIURLUnlimited(token, srv.URL+"/")
	}

	_, err = ensureLegacySlackAccount(ctx, cfg, f.database(), quietTestLogger())
	require.NoError(t, err)
	require.Equal(t, 1, removals)
	assertSignedOut(t, f.signIn())
	f.assertRemoved()
}

// A token from the environment is not in the file, and no removal cleared it.
func TestSlackImportTakesATokenFromTheEnvironment(t *testing.T) {
	stubSlackIdentityServer(t, "U0OWNER", "T1", "Acme Corp", "acme")
	cfg, database := tableFixture(t)
	t.Setenv("WATCHTOWER_SLACK_TOKEN", "xoxp-env")
	cfg.Workspaces[cfg.ActiveWorkspace] = &config.WorkspaceConfig{SlackToken: "xoxp-env"}
	path := writeLegacyConfig(t, "xoxp-old")
	require.NoError(t, os.WriteFile(path, []byte(noSlackTokenConfig), 0o600))

	id, err := ensureLegacySlackAccount(context.Background(), cfg, database, quietTestLogger())
	require.NoError(t, err)
	token, err := watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id).Load()
	require.NoError(t, err)
	require.NotNil(t, token, "the token was not imported")
	assert.Equal(t, "xoxp-env", token.AccessToken)
}

// The Outlook client record is under the lock of the sign-in it serves: a
// removal during the move of its old file waits, and leaves neither row nor
// file.
func TestRemovalDuringTheMoveOfAnOutlookClientFile(t *testing.T) {
	f := newRemovalFixture(t, "outlook logout")
	client := f.item(secretstore.OutlookClient)
	require.NoError(t, client.Delete())
	file := filepath.Join(f.wsDir, client.Kind.FileName(f.id))
	require.NoError(t, os.WriteFile(file, []byte(`{"client_id":"acme"}`), 0o600))

	removed := make(chan error, 1)
	hookBackend(t).beforePut = func() {
		// Free, the removal goes through before the save; held, it waits.
		if unlock, err := f.signIn().Lock(doneCtx()); err == nil {
			unlock()
			removed <- f.run(context.Background())
			return
		}
		go func() { removed <- f.run(context.Background()) }()
	}
	_, err := client.Load()
	require.NoError(t, err)
	require.NoError(t, <-removed)
	assert.False(t, fileIsThere(t, file))
	f.assertRemoved()
}

// A token that cannot be read is not revoked: the removal goes on and says so.
func TestLinearRemovalWarnsWhenItCannotRevoke(t *testing.T) {
	f := newRemovalFixture(t, "linear remove")
	secretstoretest.InstallFailing(t).GetErr = errKeyLocked
	require.NoError(t, f.run(context.Background()))
	assert.Contains(t, f.out.String(), "Warning: revoking token: ")
	f.assertRemoved()
}
