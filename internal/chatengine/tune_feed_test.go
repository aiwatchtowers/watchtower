package chatengine

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/providers"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTuneFeed_SiblingsOnTheActivePath: a Watchman goal chat's tune feed
// reads its active path, not the newest rows, and each row carries its
// siblings (#3014 D6b): a regenerated reply its parent's other children, an
// edited first message the chat's other roots; rows an older binary
// appended with no parent read as chained (1/1) and are no roots.
func TestTuneFeed_SiblingsOnTheActivePath(t *testing.T) {
	ctx := context.Background()
	d := openDB(t)
	res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at) VALUES ('', ?, '7', 1, 1)`,
		db.WatchmanGoalContextType)
	require.NoError(t, err)
	conv, err := res.LastInsertId()
	require.NoError(t, err)
	row := func(role string, parent int64) int64 {
		t.Helper()
		p := sql.NullInt64{Int64: parent, Valid: parent != 0}
		res, err := d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, parent_id, created_at) VALUES (?, ?, 'x', ?, 1)`, conv, role, p)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	o1 := row("user", 0)
	r1 := row("assistant", o1)
	r2 := row("assistant", o1) // a regenerate
	o2 := row("user", r2)
	a2 := row("assistant", o2)
	o1b := row("user", 0) // an edit of the first message
	a1b := row("assistant", o1b)
	_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, a2, conv)
	require.NoError(t, err)

	read := func() map[int64]FeedSiblings {
		t.Helper()
		f, err := ReadTuneFeed(ctx, d, conv, 5, time.Unix(100, 0))
		require.NoError(t, err)
		out := map[int64]FeedSiblings{}
		var ids []int64
		for _, m := range f.Feed.Messages {
			ids = append(ids, m.ID)
			out[m.ID] = m.Siblings
		}
		require.Len(t, ids, len(out))
		return out
	}
	got := read()
	assert.Equal(t, map[int64]FeedSiblings{
		o1: {Index: 1, Count: 2, IDs: []int64{o1, o1b}},
		r2: {Index: 2, Count: 2, IDs: []int64{r1, r2}},
		o2: {Index: 1, Count: 1},
		a2: {Index: 1, Count: 1},
	}, got, "the active path only, a1b and r1 off it")

	// An older binary appends two rows with no parent: they chain under the
	// leaf, 1/1 each, and are not counted as roots.
	t1, t2 := row("user", 0), row("assistant", 0)
	got = read()
	assert.Equal(t, FeedSiblings{Index: 1, Count: 2, IDs: []int64{o1, o1b}}, got[o1])
	assert.Equal(t, FeedSiblings{Index: 1, Count: 1}, got[t1])
	assert.Equal(t, FeedSiblings{Index: 1, Count: 1}, got[t2])
	assert.Len(t, got, 6)

	// The other branch: the edit's path.
	_, err = d.Exec(`UPDATE chat_messages SET parent_id = ? WHERE id = ?`, a2, t1)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE chat_messages SET parent_id = ? WHERE id = ?`, t1, t2)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, a1b, conv)
	require.NoError(t, err)
	assert.Equal(t, map[int64]FeedSiblings{
		o1b: {Index: 2, Count: 2, IDs: []int64{o1, o1b}},
		a1b: {Index: 1, Count: 1},
	}, read())
}

// TestTuneFeed_GoalWindowIsTheNewestPage: a long goal chat path is read as
// its newest PageSize rows with more set, like an Inbox Tune chat's window.
func TestTuneFeed_GoalWindowIsTheNewestPage(t *testing.T) {
	d := openDB(t)
	res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at) VALUES ('', ?, '7', 1, 1)`,
		db.WatchmanGoalContextType)
	require.NoError(t, err)
	conv, err := res.LastInsertId()
	require.NoError(t, err)
	var last int64
	for i := range PageSize + 3 {
		p := sql.NullInt64{Int64: last, Valid: last != 0}
		res, err := d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, parent_id, created_at) VALUES (?, ?, 'x', ?, 1)`,
			conv, []string{"user", "assistant"}[i%2], p)
		require.NoError(t, err)
		last, err = res.LastInsertId()
		require.NoError(t, err)
	}
	_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, last, conv)
	require.NoError(t, err)
	f, err := ReadTuneFeed(context.Background(), d, conv, 5, time.Unix(100, 0))
	require.NoError(t, err)
	require.Len(t, f.Feed.Messages, PageSize)
	assert.True(t, f.Feed.HasMore)
	assert.Equal(t, last, f.Feed.Messages[PageSize-1].ID)
}

// TestGoalSiblingsSQL_UsesTheParentIndex: the sibling read finds the path's
// parents' children through idx_chat_messages_parent, not by walking the
// whole goal chat through idx_chat_messages_conversation (codex P2, #3014);
// only the roots branch reads by conversation.
func TestGoalSiblingsSQL_UsesTheParentIndex(t *testing.T) {
	d := openDB(t)
	plan := func(parents []int64, roots bool) []string {
		t.Helper()
		q, args := goalSiblingsSQL(7, parents, roots)
		rows, err := d.Query(`EXPLAIN QUERY PLAN `+q, args...)
		require.NoError(t, err)
		defer func() { _ = rows.Close() }()
		var out []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
			if strings.HasPrefix(detail, "SEARCH") || strings.HasPrefix(detail, "SCAN") {
				out = append(out, detail)
			}
		}
		require.NoError(t, rows.Err())
		return out
	}
	children := plan([]int64{1, 2}, false)
	require.Len(t, children, 1)
	assert.Contains(t, children[0], "USING INDEX idx_chat_messages_parent (parent_id=?)")
	both := plan([]int64{1, 2}, true)
	require.Len(t, both, 2, "%q", both)
	assert.Contains(t, both[0], "USING INDEX idx_chat_messages_parent (parent_id=?)")
	assert.Contains(t, both[1], "USING INDEX idx_chat_messages_conversation (conversation_id=?)")
	assert.Len(t, plan(nil, true), 1)
}

// TestReadTuneFeed_DropsCheckinTrigger: a Watchman check-in's trigger row is
// the tower's note, so the phone's feed leaves it out while its reply stays,
// and the page (HasMore, the rows around it) is the one the feed has without
// the filter: a hidden row still takes its place in the window.
func TestReadTuneFeed_DropsCheckinTrigger(t *testing.T) {
	d := openDB(t)
	res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at) VALUES ('', ?, '7', 1, 1)`,
		db.WatchmanGoalContextType)
	require.NoError(t, err)
	conv, err := res.LastInsertId()
	require.NoError(t, err)
	var last, trigger, reply int64
	add := func(role string, key any) int64 {
		p := sql.NullInt64{Int64: last, Valid: last != 0}
		res, err := d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, parent_id, client_key, created_at) VALUES (?, ?, 'x', ?, ?, 1)`,
			conv, role, p, key)
		require.NoError(t, err)
		last, err = res.LastInsertId()
		require.NoError(t, err)
		return last
	}
	// The trigger is the oldest row of a window that is exactly full.
	// Its sibling count, page edge and HasMore are those of the same chat
	// without the filter (the hidden row still takes its place).
	trigger = add("user", db.CheckinTriggerKey(7, time.Unix(100, 0)))
	reply = add("assistant", nil)
	for i := range PageSize - 2 {
		add([]string{"user", "assistant"}[i%2], nil)
	}
	_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, last, conv)
	require.NoError(t, err)

	ids := func(f TuneFeed) []int64 {
		var out []int64
		for _, m := range f.Feed.Messages {
			out = append(out, m.ID)
		}
		return out
	}
	f, err := ReadTuneFeed(context.Background(), d, conv, 5, time.Unix(100, 0))
	require.NoError(t, err)
	assert.NotContains(t, ids(f), trigger)
	assert.Equal(t, reply, ids(f)[0])
	assert.Len(t, f.Feed.Messages, PageSize-1)
	assert.False(t, f.Feed.HasMore)

	// One more row: the trigger leaves the window, the reply is the oldest.
	add("user", nil)
	_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, last, conv)
	require.NoError(t, err)
	f, err = ReadTuneFeed(context.Background(), d, conv, 5, time.Unix(100, 0))
	require.NoError(t, err)
	assert.Equal(t, reply, ids(f)[0])
	assert.Len(t, f.Feed.Messages, PageSize)
	assert.True(t, f.Feed.HasMore)
}

// TestTuneFeed_CarriesRoutingAndModels: a Watchman goal chat's feed carries
// its pick (auto, pinned, a dropped provider read as auto) and the models it
// may pick, only from providers that run a child (#3014 D-M5); an Inbox
// Tune chat's feed carries neither.
func TestTuneFeed_CarriesRoutingAndModels(t *testing.T) {
	ctx := context.Background()
	d := openDB(t)
	_, err := d.Exec(`INSERT INTO chat_conversations (id, title, context_type, context_id, provider, model, created_at, updated_at) VALUES
		(1, '', 'watchman_goal', '7', NULL, '', 1, 1),
		(2, '', 'watchman_goal', '8', 'codex', 'gpt-x', 1, 1),
		(3, '', 'watchman_goal', '9', 'ollama', 'llama', 1, 1),
		(4, '', 'inbox_tuning', '3', NULL, '', 1, 1)`)
	require.NoError(t, err)
	read := func(conv int64) TuneFeed {
		t.Helper()
		f, err := ReadTuneFeed(ctx, d, conv, 5, time.Unix(100, 0))
		require.NoError(t, err)
		return f
	}
	codex, gpt := "codex", "gpt-x"
	assert.Equal(t, &FeedRouting{Mode: "auto"}, read(1).Routing)
	assert.Equal(t, &FeedRouting{Mode: "pinned", Provider: &codex, Model: &gpt}, read(2).Routing)
	assert.Equal(t, &FeedRouting{Mode: "auto"}, read(3).Routing, "a provider that runs no child reads as auto")

	models := read(1).Models
	require.NotEmpty(t, models)
	seen := map[string]bool{}
	for _, m := range models {
		seen[m.Provider] = true
		assert.True(t, providers.RunsChild(m.Provider), "%s runs a child", m.Provider)
	}
	assert.True(t, seen["claude"] && seen["codex"], "%v", seen)
	assert.False(t, seen["ollama"])

	inbox := read(4)
	assert.Nil(t, inbox.Routing)
	assert.Nil(t, inbox.Models)
}
