package repl

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/freshstart"
	"watchtower/internal/inbox"
	watchtowerslack "watchtower/internal/slack"
)

// /sync takes no lock against the daemon, so the daemon may clear the Inbox
// (freshstart.Run) while /sync has a page in hand. The page stored before the
// clearing makes no card; the one fetched before it and stored after does.
// /sync reads the real clock, so the clearing's second is the one after the
// first page was stored.
func TestSyncCommand_WhileTheInboxIsCleared(t *testing.T) {
	for _, cleared := range []bool{false, true} {
		t.Run(fmt.Sprintf("cleared %v", cleared), func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			path := filepath.Join(t.TempDir(), "watchtower.db")
			open := func() *db.DB {
				d, err := db.Open(path)
				require.NoError(t, err)
				t.Cleanup(func() { _ = d.Close() })
				return d
			}
			deps := testDeps(t)
			deps.DB, deps.DBPath = open(), path
			deps.Config.Inbox = config.InboxConfig{Enabled: true}
			daemonDB := open()

			start := time.Now()
			acct, err := deps.DB.CreateSlackAccount(db.SlackAccount{})
			require.NoError(t, err)
			require.NoError(t, watchtowerslack.NewTokenStore(deps.Config.WorkspaceDir(), acct).Save(&watchtowerslack.Token{AccessToken: "xoxp-test"}))
			require.NoError(t, deps.DB.SetSlackFirstCycleAtOnce(acct, start.AddDate(0, 0, -30)))
			require.NoError(t, deps.DB.SetSlackAccountSearchWatermark(acct, start.AddDate(0, 0, -1).UTC().Format(time.DateOnly)))
			require.NoError(t, deps.DB.SetInboxLastProcessedTS(float64(start.Add(-30*time.Minute).Unix())))
			_, err = deps.DB.Exec(`UPDATE inbox_setup SET fresh_start = 'pending' WHERE id = 1`)
			require.NoError(t, err)

			ts := func(at time.Time) string { return fmt.Sprintf("%d.000100", at.Unix()) }
			posted := map[string]string{"1": ts(start.Add(-2 * time.Hour)), "2": ts(start.Add(-time.Hour))}
			result := make(chan error, 1)
			clearInbox := func() {
				locked := make(chan struct{})
				go func() {
					_, err := freshstart.Run(context.Background(), daemonDB, freshstart.Options{Now: func() time.Time {
						close(locked)
						// The first page is stored: the second after now is after its
						// stamp. /sync waits in the second page's Begin until then.
						next := time.Now().Truncate(time.Second).Add(time.Second)
						assert.Eventually(t, func() bool { return deps.DB.Stats().InUse == 1 && !time.Now().Before(next) },
							3*time.Second, time.Millisecond, "the page never waited for the clearing")
						return next
					}})
					result <- err
				}()
				<-locked
			}
			srv := fakeSlack(t, posted, func(page string) {
				if cleared && page == "2" {
					clearInbox()
				}
			})
			old := newSlackClient
			newSlackClient = func(token string) *watchtowerslack.Client {
				return watchtowerslack.NewClientWithAPIURLUnlimited(token, srv.URL+"/")
			}
			t.Cleanup(func() { newSlackClient = old })

			require.Contains(t, runSyncCommand(context.Background(), deps), "Sync complete")
			want := []string{posted["1"], posted["2"]}
			if cleared {
				require.NoError(t, <-result)
				want = want[1:]
			}

			p := inbox.New(deps.DB, deps.Config, nil, log.New(io.Discard, "", 0))
			_, _, err = p.Run(context.Background())
			require.NoError(t, err)
			var raw string
			require.NoError(t, deps.DB.QueryRow(`SELECT mentions FROM inbox_items`).Scan(&raw), "one item, the channel's")
			var mentions []struct {
				TS string `json:"ts"`
			}
			require.NoError(t, json.Unmarshal([]byte(raw), &mentions), raw)
			got := []string{}
			for _, m := range mentions {
				got = append(got, m.TS)
			}
			assert.Equal(t, want, got)
		})
	}
}

// fakeSlack is a Slack whose search has two pages, each one mention of the
// owner; onPage runs before a page is answered.
func fakeSlack(t *testing.T, posted map[string]string, onPage func(page string)) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	answer := func(path string, body map[string]any) {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			body["ok"] = true
			assert.NoError(t, json.NewEncoder(w).Encode(body))
		})
	}
	answer("/team.info", map[string]any{"team": map[string]any{"id": "T001", "name": "test", "domain": "test"}})
	answer("/auth.test", map[string]any{"user_id": "U001", "user": "alice", "team_id": "T001"})
	answer("/emoji.list", map[string]any{"emoji": map[string]string{}})
	answer("/users.list", map[string]any{"members": []any{}, "response_metadata": map[string]any{"next_cursor": ""}})
	answer("/conversations.info", map[string]any{"channel": map[string]any{"id": "C001", "last_read": ""}})
	mux.HandleFunc("/search.messages", func(w http.ResponseWriter, r *http.Request) {
		page := r.FormValue("page")
		onPage(page)
		n := 1
		if page == "2" {
			n = 2
		}
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"ok": true, "messages": map[string]any{
			"matches": []map[string]any{{"user": "U002", "username": "bob", "ts": posted[page], "text": "<@U001> ping",
				"channel": map[string]any{"id": "C001", "name": "general"}}},
			"paging": map[string]any{"count": 100, "total": 2, "page": n, "pages": 2}, "total": 2,
		}}))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}
