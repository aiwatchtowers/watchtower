package sync

import (
	"context"
	"database/sql"
	"io"
	"log"
	"net/http"
	"path/filepath"
	gosync "sync"
	"testing"
	"time"

	goslack "github.com/slack-go/slack"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/freshstart"
)

// clearing is a workspace database with a Slack sync on one handle and the
// clearing of the Inbox (the fresh start) on another, as two processes hold
// it. The clearing's moment T is one minute after the run's start.
type clearing struct {
	t     *testing.T
	orch  *Orchestrator
	d     *db.DB
	other *sql.Conn // never waits for the write lock
	// otherDB is the handle of other, whose one connection other holds.
	otherDB *db.DB
	search  http.HandlerFunc // answers the searches when set

	mu       gosync.Mutex
	now      time.Time
	atStamp  bool // the clearing tries to run whenever the sync reads the clock
	acct     int64
	postedTS string
}

func newClearing(t *testing.T, onFetch func(c *clearing)) *clearing {
	t.Helper()
	c := &clearing{t: t, now: syncedAtStart, postedTS: slackTS(syncedAtStart.Add(-2 * time.Hour))}
	var mu gosync.Mutex
	tss := []string{c.postedTS}
	answer := mentionSearch(&mu, &tss)
	setup := newTestSetup(t, searchAuditMux(func(w http.ResponseWriter, r *http.Request) {
		if onFetch != nil {
			onFetch(c)
		}
		if c.search != nil {
			c.search(w, r)
			return
		}
		answer(w, r)
	}))

	path := filepath.Join(t.TempDir(), "watchtower.db")
	open := func() *db.DB {
		d, err := db.Open(path)
		require.NoError(t, err)
		t.Cleanup(func() { d.Close() })
		return d
	}
	c.d = open()
	var err error
	c.acct, err = c.d.CreateSlackAccount(db.SlackAccount{})
	require.NoError(t, err)
	c.otherDB = open()
	c.other, err = c.otherDB.Conn(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.other.Close() })
	_, err = c.other.ExecContext(context.Background(), `PRAGMA busy_timeout = 0`)
	require.NoError(t, err)

	c.orch = NewOrchestrator(c.d, setup.orch.slackClient, setup.orch.config, c.acct)
	c.orch.logger = log.New(io.Discard, "", 0)
	c.orch.now = c.clock
	c.orch.runStart, c.orch.windowStart = syncedAtStart, syncedAtStart
	c.orch.firstCycleAt = syncedAtStart.AddDate(0, 0, -30)
	return c
}

func (c *clearing) clearedAt() time.Time { return syncedAtStart.Add(time.Minute) }

// clock is the sync's clock. With atStamp the clearing gets in right after
// the time was read, unless the write lock keeps it out.
func (c *clearing) clock() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	read := c.now
	if c.atStamp {
		if tx, err := c.other.BeginTx(context.Background(), nil); err == nil {
			c.clearLocked(tx)
		}
	}
	return read
}

// clearLocked clears in tx at T and moves the clock past it. c.mu is held.
func (c *clearing) clearLocked(tx *sql.Tx) {
	_, err := tx.Exec(`UPDATE inbox_setup SET fresh_start = 'done', fresh_start_at = ? WHERE id = 1`, c.clearedAt().Unix())
	assert.NoError(c.t, err)
	assert.NoError(c.t, tx.Commit())
	c.now = c.clearedAt().Add(30 * time.Second)
}

func (c *clearing) begin() *sql.Tx {
	tx, err := c.other.BeginTx(context.Background(), nil)
	assert.NoError(c.t, err)
	return tx
}

// clear runs the clearing now.
func (c *clearing) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clearLocked(c.begin())
}

// seen reports whether the stored message passes for one stored before T.
func (c *clearing) seen() bool {
	c.t.Helper()
	snap, err := freshstart.Load(context.Background(), c.d)
	require.NoError(c.t, err)
	require.Equal(c.t, c.clearedAt().Unix(), snap.T, "the Inbox was cleared")
	var syncedAt, tsUnix float64
	require.NoError(c.t, c.d.QueryRow(`SELECT synced_at, ts_unix FROM messages WHERE ts = ?`, c.postedTS).Scan(&syncedAt, &tsUnix))
	return snap.MessageSeen(syncedAt, tsUnix)
}

// searchPage fetches and stores the page through the search path.
func (c *clearing) searchPage() error {
	_, _, _, err := c.orch.searchAndSave(context.Background(), "after:2026-11-14", true, nil)
	return err
}

// ensureParents stores the page's channel and user.
func (c *clearing) ensureParents() (channelID, userID string) {
	ts := &testSetup{accountID: c.acct}
	require.NoError(c.t, c.d.EnsureChannel(ts.ns("C001"), "general", "public", ""))
	require.NoError(c.t, c.d.EnsureUser(ts.ns("U002"), "bob"))
	return ts.ns("C001"), ts.ns("U002")
}

// whileTheLockIsHeld runs write while the clearing holds the write lock, and
// ends the clearing, past T, once write waits for it. write's first use of
// the database must be its Begin: the sync's handle then has a connection in
// use only from that Begin on, and Begin cannot return before the clearing
// ends. So whatever write did before Begin is done when the wait is seen.
func (c *clearing) whileTheLockIsHeld(write func() error) {
	c.t.Helper()
	require.Zero(c.t, c.d.Stats().InUse, "the sync's handle is idle before the write")
	tx := c.begin()
	done := make(chan error, 1)
	go func() { done <- write() }()
	assert.Eventually(c.t, func() bool { return c.d.Stats().InUse == 1 }, 4*time.Second, time.Millisecond,
		"the write never waited for the lock")
	c.mu.Lock()
	c.clearLocked(tx)
	c.mu.Unlock()
	require.NoError(c.t, <-done)
}

// A search page gets its storing time under the write lock (C142): one
// written after the Inbox was cleared never passes for stored before it,
// whatever moment it was fetched, so none of its messages is lost.
func TestSearchPage_StampedUnderTheLock(t *testing.T) {
	t.Run("cleared while the page is fetched", func(t *testing.T) {
		c := newClearing(t, (*clearing).clear)
		require.NoError(t, c.searchPage())
		assert.False(t, c.seen())
	})
	t.Run("the clearing tries to run between the stamp and the write", func(t *testing.T) {
		c := newClearing(t, nil)
		c.atStamp = true
		require.NoError(t, c.searchPage())
		c.atStamp = false
		var at int64
		require.NoError(t, c.d.QueryRow(`SELECT fresh_start_at FROM inbox_setup WHERE id = 1`).Scan(&at))
		assert.Zero(t, at, "the write lock keeps the clearing out")
		if at == 0 {
			c.clear()
			assert.True(t, c.seen(), "the clearing then runs after the write: the message is old")
		}
	})
	t.Run("the write waits while the clearing holds the lock", func(t *testing.T) {
		c := newClearing(t, nil)
		channelID, userID := c.ensureParents()
		c.whileTheLockIsHeld(func() error {
			_, err := c.orch.upsertSearchPage(context.Background(),
				[]db.Message{{ChannelID: channelID, UserID: userID, TS: c.postedTS, Text: "ping"}}, nil)
			return err
		})
		assert.False(t, c.seen())
	})
}

// A history page is stamped under the write lock too.
func TestHistoryPage_StampedUnderTheLock(t *testing.T) {
	page := func(c *clearing, channelID string) func() error {
		return func() error {
			_, err := c.orch.upsertMessagePage(context.Background(), channelID,
				[]goslack.Message{{Msg: goslack.Msg{User: "U002", Timestamp: c.postedTS, Text: "ping"}}})
			return err
		}
	}
	t.Run("the clearing tries to run between the stamp and the write", func(t *testing.T) {
		c := newClearing(t, nil)
		channelID, _ := c.ensureParents()
		c.atStamp = true
		require.NoError(t, page(c, channelID)())
		c.atStamp = false
		var at int64
		require.NoError(t, c.d.QueryRow(`SELECT fresh_start_at FROM inbox_setup WHERE id = 1`).Scan(&at))
		assert.Zero(t, at, "the write lock keeps the clearing out")
	})
	t.Run("the write waits while the clearing holds the lock", func(t *testing.T) {
		c := newClearing(t, nil)
		channelID, _ := c.ensureParents()
		c.orch.mediaPlan() // read once per run, before the page's Begin
		c.whileTheLockIsHeld(page(c, channelID))
		assert.False(t, c.seen())
	})
}

// A message stored before the Inbox was cleared and synced again after it
// keeps its storing time: it does not become new.
func TestSearchPage_OldMessageSyncedAgain(t *testing.T) {
	c := newClearing(t, nil)
	require.NoError(t, c.searchPage())
	c.clear()
	require.True(t, c.seen())
	require.NoError(t, c.searchPage())
	assert.True(t, c.seen())
}
