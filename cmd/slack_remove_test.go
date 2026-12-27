package cmd

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/secretstore/secretstoretest"
	watchtowerslack "watchtower/internal/slack"
	"watchtower/internal/slackauth"
)

// revokeFake is a Slack server that records auth.revoke calls and whether the
// token still existed when each one arrived.
type revokeFake struct {
	mu           sync.Mutex
	auths        []string
	tokenExisted []bool
}

func (f *revokeFake) serve(t *testing.T, store *watchtowerslack.TokenStore, status int, body string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		existed := secretstoretest.Has(t, store)
		f.mu.Lock()
		if r.URL.Path == "/auth.revoke" {
			f.auths = append(f.auths, r.Header.Get("Authorization"))
			f.tokenExisted = append(f.tokenExisted, existed)
		}
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	old := slackRevokeAPIURL
	slackRevokeAPIURL = srv.URL + "/"
	t.Cleanup(func() { slackRevokeAPIURL = old })
}

func setupSlackRemove(t *testing.T) (*config.Config, *watchtowerslack.TokenStore, int64) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	writeLegacyConfig(t, "")
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	database, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	id, err := database.CreateSlackAccount(db.SlackAccount{TeamID: "T1", Label: "Acme", CurrentUserID: "1:U1", Enabled: true})
	require.NoError(t, err)
	require.NoError(t, database.Close())
	store := watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id)
	require.NoError(t, store.Save(&watchtowerslack.Token{AccessToken: "xoxp-acme", TeamID: "T1"}))
	return cfg, store, id
}

func accountStatus(t *testing.T, cfg *config.Config, id int64) string {
	t.Helper()
	database, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	defer database.Close()
	a, err := database.GetSlackAccount(id)
	require.NoError(t, err)
	return a.Status
}

func TestSlackRemove_RevokesBeforeDelete(t *testing.T) {
	cfg, store, id := setupSlackRemove(t)
	fake := &revokeFake{}
	fake.serve(t, store, http.StatusOK, `{"ok":true,"revoked":true}`)

	out := &bytes.Buffer{}
	cmd := &cobra.Command{}
	cmd.SetOut(out)
	require.NoError(t, runSlackRemove(cmd, []string{"1"}))

	assert.Equal(t, []string{"Bearer xoxp-acme"}, fake.auths, "exactly one auth.revoke with the account's token")
	assert.Equal(t, []bool{true}, fake.tokenExisted, "the token was still there when Slack was called")
	assert.False(t, secretstoretest.Has(t, store))
	assert.Equal(t, "removed", accountStatus(t, cfg, id))
	assert.NotContains(t, out.String(), "did not confirm")
}

func TestSlackRemove_RevokeFailureStillRemoves(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
	}{
		"server error": {http.StatusInternalServerError, `{}`},
		"not revoked":  {http.StatusOK, `{"ok":true,"revoked":false}`},
		"invalid_auth": {http.StatusOK, `{"ok":false,"error":"invalid_auth"}`},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, store, id := setupSlackRemove(t)
			fake := &revokeFake{}
			fake.serve(t, store, tc.status, tc.body)

			out := &bytes.Buffer{}
			cmd := &cobra.Command{}
			cmd.SetOut(out)
			require.NoError(t, runSlackRemove(cmd, []string{"1"}))

			assert.Len(t, fake.auths, 1)
			assert.False(t, secretstoretest.Has(t, store))
			assert.Equal(t, "removed", accountStatus(t, cfg, id))
			assert.Contains(t, out.String(), "Slack did not confirm the token was revoked; it may stay valid until a workspace admin removes the app")
		})
	}
}

func TestSlackRemove_UnreadableTokenFileWarnsAndRemoves(t *testing.T) {
	cfg, store, id := setupSlackRemove(t)
	require.NoError(t, store.Item.Save([]byte("{not json")))

	out := &bytes.Buffer{}
	cmd := &cobra.Command{}
	cmd.SetOut(out)
	require.NoError(t, runSlackRemove(cmd, []string{"1"}))

	assert.False(t, secretstoretest.Has(t, store))
	assert.Equal(t, "removed", accountStatus(t, cfg, id))
	assert.Contains(t, out.String(), "Slack did not confirm the token was revoked")
}

func TestSlackRemove_NoTokenFileIsSilent(t *testing.T) {
	cfg, store, id := setupSlackRemove(t)
	require.NoError(t, store.Delete())

	out := &bytes.Buffer{}
	cmd := &cobra.Command{}
	cmd.SetOut(out)
	require.NoError(t, runSlackRemove(cmd, []string{"1"}))

	assert.Equal(t, "removed", accountStatus(t, cfg, id))
	assert.NotContains(t, out.String(), "did not confirm")
}

// #1769 final review: a remove cancels a lease row scheduled while the
// workspace was live, so the purge gives the full 72 h notice from the pass
// that sees the remove instead of running at the old due date.
func TestSlackRemove_CancelsScheduledPurge(t *testing.T) {
	cfg, store, id := setupSlackRemove(t)
	fake := &revokeFake{}
	fake.serve(t, store, http.StatusOK, `{"ok":true,"revoked":true}`)
	database, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	_, err = database.ScheduleAccountPurge("slack", id, "lease", "2026-10-24T12:00:00Z")
	require.NoError(t, err)
	require.NoError(t, database.Close())

	cmd := &cobra.Command{}
	cmd.SetOut(&bytes.Buffer{})
	require.NoError(t, runSlackRemove(cmd, []string{"1"}))

	database, err = db.Open(cfg.DBPath())
	require.NoError(t, err)
	defer database.Close()
	open, err := database.ListAccountPurges(true)
	require.NoError(t, err)
	assert.Empty(t, open, "the live lease row is cancelled by the remove")
}

// #1769 final review: the output says when the kept data goes, and a failed
// revoke is also logged (to stderr, with the cause).
func TestSlackRemove_SaysWhenDataGoesAndLogsRevokeFailure(t *testing.T) {
	_, store, _ := setupSlackRemove(t)
	fake := &revokeFake{}
	fake.serve(t, store, http.StatusOK, `{"ok":true,"revoked":false}`)

	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	cmd := &cobra.Command{}
	cmd.SetOut(out)
	cmd.SetErr(errOut)
	require.NoError(t, runSlackRemove(cmd, []string{"1"}))

	assert.Contains(t, out.String(), "Removed account 1. Its synced data was kept. "+
		"With account data deletion on, it is deleted 72 hours after Watchtower's next pass.")
	assert.Contains(t, errOut.String(), "revoking slack account 1")
	assert.Contains(t, errOut.String(), "did not revoke the token")
}

// The remove line follows the managed notice (purge.EffectiveGrace): a
// PurgeGraceHours of 0 deletes at the next pass, another value names it.
func TestSlackRemovedDataDeletion_FollowsTheManagedGrace(t *testing.T) {
	policytest.Set(t, map[string]any{"PurgeGraceHours": int64(0)})
	assert.Equal(t, "With account data deletion on, it is deleted after a later Watchtower sync.", slackRemovedDataDeletion())
	policytest.Set(t, map[string]any{"PurgeGraceHours": int64(24)})
	assert.Equal(t, "With account data deletion on, it is deleted 24 hours after Watchtower's next pass.",
		slackRemovedDataDeletion())
}

// The Desktop finds the warning in the CLI output by its exact text
// (SlackRevokeNotice.cliWarning); the two must not drift apart.
func TestSlackRevokeWarning_MatchesDesktopModel(t *testing.T) {
	src, err := os.ReadFile("../WatchtowerDesktop/Sources/WatchtowerCore/Models/SlackRevokeNotice.swift")
	require.NoError(t, err)
	assert.Contains(t, string(src), `"`+slackRevokeWarning+`"`)
}

// #1769 re-review: a retry on an already-removed workspace keeps its
// zero-lease row and due date — only the live → removed transition cancels,
// or repeated removes would postpone the deletion forever.
func TestSlackRemove_RetryKeepsTheRemovedAccountsPurgeRow(t *testing.T) {
	cfg, store, id := setupSlackRemove(t)
	fake := &revokeFake{}
	fake.serve(t, store, http.StatusOK, `{"ok":true,"revoked":true}`)
	cmd := &cobra.Command{}
	cmd.SetOut(&bytes.Buffer{})
	require.NoError(t, runSlackRemove(cmd, []string{"1"}))

	database, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	_, err = database.ScheduleAccountPurge("slack", id, "lease", "2026-10-24T12:00:00Z")
	require.NoError(t, err)
	require.NoError(t, database.Close())

	require.NoError(t, runSlackRemove(cmd, []string{"1"}))

	database, err = db.Open(cfg.DBPath())
	require.NoError(t, err)
	defer database.Close()
	open, err := database.ListAccountPurges(true)
	require.NoError(t, err)
	require.Len(t, open, 1, "the retry keeps the scheduled row")
	assert.Equal(t, "scheduled", open[0].State)
	assert.Equal(t, "2026-10-24T12:00:00Z", open[0].DueAt)
}

// A remove that dies in its network calls (a crash, a spent hub tick) leaves
// no purge at the old due date: the schedule is cancelled before them.
func TestSlackRemove_CancelsThePurgeBeforeTheRevoke(t *testing.T) {
	cfg, _, id := setupSlackRemove(t)
	database, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	defer database.Close()
	_, err = database.ScheduleAccountPurge("slack", id, "lease", "2026-10-24T12:00:00Z")
	require.NoError(t, err)

	open := -1
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		purges, err := database.ListAccountPurges(true)
		assert.NoError(t, err)
		open = len(purges)
		_, _ = w.Write([]byte(`{"ok":true,"revoked":true}`))
	}))
	defer srv.Close()
	old := slackRevokeAPIURL
	slackRevokeAPIURL = srv.URL + "/"
	defer func() { slackRevokeAPIURL = old }()

	require.NoError(t, removeSlackAccount(context.Background(), cfg, database, id, false, &bytes.Buffer{}, &bytes.Buffer{}))
	assert.Zero(t, open, "purges scheduled when the revoke was sent (-1: none was sent)")
}

// Another remove that ends while this one is about to take the lock counts:
// the due date its account got since stays.
func TestSlackRemove_ReadsTheStatusUnderTheLock(t *testing.T) {
	cfg, store, id := setupSlackRemove(t)
	fake := &revokeFake{}
	fake.serve(t, store, http.StatusOK, `{"ok":true,"revoked":true}`)
	database, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	defer database.Close()
	remove := func(ctx context.Context) error {
		return removeSlackAccount(ctx, cfg, database, id, false, &bytes.Buffer{}, &bytes.Buffer{})
	}
	ctx := &hookedContext{Context: context.Background()}
	other := func() {
		assert.NoError(t, remove(context.Background()))
		_, err := database.ScheduleAccountPurge("slack", id, "lease", "2026-10-24T12:00:00Z")
		assert.NoError(t, err)
	}
	ctx.hook.Store(&other)
	require.NoError(t, remove(ctx))

	open, err := database.ListAccountPurges(true)
	require.NoError(t, err)
	assert.Len(t, open, 1, "the removed account's own purge")
	assert.Len(t, fake.auths, 1)
}

// A rotating token whose access token is due is refreshed inside the remove's
// locked section before the revoke, so Slack revokes a token it still
// accepts (review m8); a failed refresh still revokes what the file holds.
func TestSlackRemove_RefreshesADueTokenBeforeRevoke(t *testing.T) {
	for _, tc := range []struct {
		name        string
		refreshErr  error
		wantRevoked string
	}{
		{name: "refreshed", wantRevoked: "Bearer xoxe.xoxp-new"},
		{name: "refresh failed", refreshErr: errors.New("dial tcp: network is unreachable"), wantRevoked: "Bearer xoxe.xoxp-old"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, store, id := setupSlackRemove(t)
			require.NoError(t, store.Save(&watchtowerslack.Token{
				AccessToken: "xoxe.xoxp-old", TeamID: "T1", RefreshToken: "xoxe-1-old",
				ExpiresAt: time.Now().Add(-time.Minute), ClientID: "111.222",
			}))
			fake := &revokeFake{}
			fake.serve(t, store, http.StatusOK, `{"ok":true,"revoked":true}`)
			original := slackTokenRefresher
			slackTokenRefresher = func() slackauth.Refresher {
				return func(context.Context, string, string) (slackauth.Refreshed, error) {
					if tc.refreshErr != nil {
						return slackauth.Refreshed{}, tc.refreshErr
					}
					return slackauth.Refreshed{AccessToken: "xoxe.xoxp-new", RefreshToken: "xoxe-1-new", ExpiresIn: 43200}, nil
				}
			}
			t.Cleanup(func() { slackTokenRefresher = original })

			database, err := db.Open(cfg.DBPath())
			require.NoError(t, err)
			defer database.Close()
			require.NoError(t, removeSlackAccount(context.Background(), cfg, database, id, false, &bytes.Buffer{}, &bytes.Buffer{}))
			assert.Equal(t, []string{tc.wantRevoked}, fake.auths)
			assert.False(t, secretstoretest.Has(t, store), "the token file is deleted")
		})
	}
}
