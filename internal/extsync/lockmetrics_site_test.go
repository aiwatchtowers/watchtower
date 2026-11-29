package extsync

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/db/lockmetrics"
)

// holdWriteLock holds d's write lock for hold through the engine's withTx:
// a named caller, since the test body runs in a synctest closure.
func holdWriteLock(d *db.DB, hold time.Duration) error {
	return New(d, Options{}).withTx(context.Background(), func(Queryer) error { time.Sleep(hold); return nil })
}

// A Confluence-sync transaction's lock-metrics site names the engine
// withTx's caller, not the helper alone: the helper is in lockmetrics'
// genericHelpers.
// In a synctest bubble (the handle opens inside it), on whose clock the
// measuring driver reads the hold: the sleep takes no real time.
func TestEngineWithTx_LockMetricsSiteNamesTheCaller(t *testing.T) {
	if v := os.Getenv("WATCHTOWER_DBLOCK_THRESHOLD_MS"); v != "" {
		t.Skipf("WATCHTOWER_DBLOCK_THRESHOLD_MS=%q overrides the default threshold", v)
	}
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "watchtower.db")
		d, err := db.Open(path)
		require.NoError(t, err)
		t.Cleanup(func() { _ = d.Close() })

		hold := lockmetrics.DefaultThreshold + 50*time.Millisecond
		require.NoError(t, holdWriteLock(d, hold))

		raw, err := os.ReadFile(filepath.Join(filepath.Dir(path), lockmetrics.FileName))
		require.NoError(t, err)
		const site = "internal/extsync.(*Engine).withTx <- internal/extsync.holdWriteLock"
		var sites []string
		for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
			var e lockmetrics.Event
			require.NoError(t, json.Unmarshal([]byte(line), &e), line)
			if e.Kind == lockmetrics.KindTx && e.Site == site {
				return
			}
			sites = append(sites, e.Kind+" "+e.Site)
		}
		t.Fatalf("no tx event with site %q; got %v", site, sites)
	})
}
