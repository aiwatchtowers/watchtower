package sync

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	gosync "sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/freshstart"
	"watchtower/internal/inbox"
)

// inboxRace is a real search sync, a real clearing (freshstart.Run) on
// another handle and the real detectors after both.
type inboxRace struct {
	*clearing
	mu     gosync.Mutex
	pages  [][]string // the messages of each search page
	onPage func(page string)
	done   chan error // the clearing's result
}

func newInboxRace(t *testing.T, pages ...[]string) *inboxRace {
	t.Helper()
	r := &inboxRace{clearing: newClearing(t, nil), pages: pages, done: make(chan error, 1)}
	// The clearing needs the handle's one connection, with the wait db.Open gives it.
	_, err := r.other.ExecContext(context.Background(), `PRAGMA busy_timeout = 5000`)
	require.NoError(t, err)
	require.NoError(t, r.other.Close())
	r.search = r.answer
	require.NoError(t, r.d.SetSlackFirstCycleAtOnce(r.acct, syncedAtStart.AddDate(0, 0, -30)))
	require.NoError(t, r.d.SetSlackAccountSearchWatermark(r.acct, "2026-11-14"))
	require.NoError(t, r.d.SetInboxLastProcessedTS(float64(syncedAtStart.Add(-30*time.Minute).Unix())))
	_, err = r.d.Exec(`UPDATE inbox_setup SET fresh_start = 'pending' WHERE id = 1`)
	require.NoError(t, err)
	return r
}

// answer is search.messages: page N of r.pages, mentions of the owner.
func (r *inboxRace) answer(w http.ResponseWriter, req *http.Request) {
	page := req.FormValue("page")
	r.mu.Lock()
	onPage, pages := r.onPage, r.pages
	r.mu.Unlock()
	if onPage != nil {
		onPage(page)
	}
	n := 1
	if page == "2" {
		n = 2
	}
	matches := []map[string]any{}
	if n <= len(pages) {
		for _, ts := range pages[n-1] {
			matches = append(matches, map[string]any{"user": "U002", "username": "bob", "ts": ts, "text": "<@U001> ping",
				"channel": map[string]any{"id": "C001", "name": "general"}})
		}
	}
	jsonOK(w, map[string]any{"ok": true, "messages": map[string]any{"matches": matches,
		"paging": map[string]any{"count": 100, "total": len(pages), "page": n, "pages": len(pages)}, "total": len(pages)}})
}

// clearNow starts the clearing at T on the other handle. underLock runs once
// it holds the write lock, before it takes its moment.
func (r *inboxRace) clearNow(underLock func()) {
	go func() {
		done, err := freshstart.Run(context.Background(), r.otherDB, freshstart.Options{Now: func() time.Time {
			if underLock != nil {
				underLock()
			}
			r.setNow(r.clearedAt())
			return r.clearedAt()
		}})
		if err == nil {
			assert.True(r.t, done, "the Inbox was cleared")
		}
		r.done <- err
	}()
}

func (r *inboxRace) setNow(at time.Time) {
	r.clearing.mu.Lock()
	defer r.clearing.mu.Unlock()
	r.now = at
}

func (r *inboxRace) sync() {
	r.t.Helper()
	require.NoError(r.t, r.orch.Run(context.Background(), SyncOptions{}))
}

// waitsFor reports whether d comes to use its one connection. While the
// other handle holds the write lock, a write of d keeps it in its Begin.
func waitsFor(d *db.DB) bool {
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if d.Stats().InUse == 1 {
			return true
		}
	}
	return false
}

// inInbox runs the detectors and returns the messages the Inbox lists.
func (r *inboxRace) inInbox() []string {
	r.t.Helper()
	p := inbox.New(r.d, &config.Config{Inbox: config.InboxConfig{Enabled: true}}, nil, log.New(io.Discard, "", 0))
	p.HoldWatermark()
	_, _, err := p.Run(context.Background())
	require.NoError(r.t, err)
	rows, err := r.d.Query(`SELECT mentions FROM inbox_items ORDER BY id`)
	require.NoError(r.t, err)
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var raw string
		require.NoError(r.t, rows.Scan(&raw))
		var mentions []struct {
			TS string `json:"ts"`
		}
		require.NoError(r.t, json.Unmarshal([]byte(raw), &mentions), raw)
		for _, m := range mentions {
			out = append(out, m.TS)
		}
	}
	require.NoError(r.t, rows.Err())
	return out
}

// The Inbox is cleared while a search sync runs in another process: what the
// sync stored before the clearing makes no card, what it stores after makes
// its card, whatever moment the page was fetched.
func TestFreshStart_WhileASearchSyncRuns(t *testing.T) {
	first, second := slackTS(syncedAtStart.Add(-2*time.Hour)), slackTS(syncedAtStart.Add(-time.Hour))

	t.Run("control: no clearing", func(t *testing.T) {
		r := newInboxRace(t, []string{first}, []string{second})
		r.sync()
		assert.Equal(t, []string{first, second}, r.inInbox())
	})

	t.Run("the second page is fetched before the clearing and waits for it", func(t *testing.T) {
		r := newInboxRace(t, []string{first}, []string{second})
		r.onPage = func(page string) {
			if page != "2" {
				return
			}
			locked := make(chan struct{})
			r.clearNow(func() {
				close(locked)
				assert.True(t, waitsFor(r.d), "the page never waited for the clearing")
			})
			<-locked // the page is answered, and so written, while the clearing holds the lock
		}
		r.sync()
		require.NoError(t, <-r.done)
		assert.Equal(t, []string{second}, r.inInbox())
	})

	t.Run("the clearing waits while the second page is written", func(t *testing.T) {
		r := newInboxRace(t, []string{first}, []string{second})
		var writing, once gosync.Once
		r.onPage = func(page string) {
			if page != "2" {
				return
			}
			writing.Do(func() {
				r.clearing.mu.Lock()
				defer r.clearing.mu.Unlock()
				r.orch.now = func() time.Time { // read by the page's stamp, under its lock
					at := r.clock()
					once.Do(func() {
						r.clearNow(nil)
						assert.True(t, waitsFor(r.otherDB), "the clearing never came")
					})
					return at
				}
			})
		}
		r.sync()
		require.NoError(t, <-r.done)
		assert.Empty(t, r.inInbox(), "both pages were stored before the clearing")

		// The next sync brings both again, and a message nobody had stored.
		third := slackTS(syncedAtStart.Add(-90 * time.Minute))
		r.mu.Lock()
		r.pages, r.onPage = [][]string{{first, third, second}}, nil
		r.mu.Unlock()
		r.sync()
		assert.Equal(t, []string{third}, r.inInbox())
	})
}
