package daemon

import (
	"context"
	"fmt"
	"testing"

	"watchtower/internal/calendar"
	"watchtower/internal/db"
	"watchtower/internal/gmail"
	"watchtower/internal/secretstore"
	"watchtower/internal/secretstore/secretstoretest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A Google account skipped at daemon start because the Keychain was locked
// is wired by the first cycle that can read its sign-in, and only once.
func TestGoogleSkippedAtStartIsWiredNextCycle(t *testing.T) {
	d, database, _ := newBackfillDaemon(t)
	secretstoretest.Install(t)
	id, err := database.CreateGoogleAccount(db.GoogleAccount{CalendarEnabled: true, GmailEnabled: true})
	require.NoError(t, err)
	store := calendar.NewAccountTokenStore(d.config.WorkspaceDir(), id)
	require.NoError(t, store.Save(&calendar.OAuthToken{RefreshToken: "rt"}))
	failing := secretstoretest.InstallFailing(t)
	failing.GetErr = fmt.Errorf("%w: the key cannot be read", secretstore.ErrUnavailable)

	// A pass counts itself and stops there: no network.
	var calSyncs, gmSyncs, asked int
	pass := func(n *int) func() error {
		return func() error { *n++; return fmt.Errorf("%w: end of the test pass", secretstore.ErrUnavailable) }
	}
	d.SetGoogleRetry([]int64{id}, func(_ context.Context, ids []int64) (cal []*calendar.Syncer, gm []*gmail.Syncer, left []int64) {
		asked++
		require.Equal(t, []int64{id}, ids)
		if _, err := store.Load(); err != nil {
			require.ErrorIs(t, err, secretstore.ErrUnavailable)
			return nil, nil, ids
		}
		c := calendar.NewSyncer(&calendar.Client{}, database, d.config, d.logger, id)
		c.SetClientCheck(pass(&calSyncs))
		g := gmail.NewSyncer(&gmail.Client{}, database, d.config, d.logger, id)
		g.SetClientCheck(pass(&gmSyncs))
		return []*calendar.Syncer{c}, []*gmail.Syncer{g}, nil
	})
	status := func() string {
		acct, err := database.GetGoogleAccount(id)
		require.NoError(t, err)
		return acct.Status
	}
	cycle := func() { d.runSync(context.Background(), context.Background()) }

	cycle()
	assert.Equal(t, []int{1, 0, 0}, []int{asked, calSyncs, gmSyncs})
	assert.Equal(t, "ok", status())

	failing.GetErr = nil
	cycle()
	assert.Equal(t, []int{2, 1, 1}, []int{asked, calSyncs, gmSyncs}, "wired before this cycle's calendar phase")
	assert.Len(t, d.wiredGmailSyncers(), 1, "the history backfill sees it too")

	cycle()
	assert.Equal(t, []int{2, 2, 2}, []int{asked, calSyncs, gmSyncs}, "one pass a cycle: no second syncer")
	assert.Equal(t, "ok", status())
}
