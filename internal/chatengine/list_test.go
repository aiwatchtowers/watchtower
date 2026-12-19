package chatengine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/inboxfeed"
)

// liveLease is the claim's complement and Swift's ChatLease.isLive: a
// heartbeat exactly db.ChatLeaseStaleMS old is still held.
func TestChatLease_LiveUntilStale(t *testing.T) {
	now := time.UnixMilli(1_000_000)
	if !liveLease(now.UnixMilli()-db.ChatLeaseStaleMS, now) {
		t.Error("exactly 60 s old: still held")
	}
	if liveLease(now.UnixMilli()-db.ChatLeaseStaleMS-1, now) {
		t.Error("60.001 s old: stale")
	}
}

// listRow reads the one chat's row of the list.
func listRow(t *testing.T, d *db.DB, conv int64, now time.Time) ListConversation {
	t.Helper()
	list, err := ReadList(context.Background(), d, now)
	require.NoError(t, err)
	for _, c := range list.Conversations {
		if c.ID == conv {
			return c
		}
	}
	t.Fatalf("conversation %d is not in the list", conv)
	return ListConversation{}
}

// The list's count is the artifact reader's: every case of the shared file
// (also read by the db package and the Desktop) gives the number of keys that
// have a current version.
func TestReadList_ArtifactCountFollowsBranch(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "db", "testdata", "current_artifacts_cases.json"))
	require.NoError(t, err)
	var cases []struct {
		Name     string `json:"name"`
		Messages []struct {
			ID     int64  `json:"id"`
			Parent *int64 `json:"parent"`
			Role   string `json:"role"`
		} `json:"messages"`
		Leaf      *int64 `json:"leaf"`
		Artifacts []struct {
			Key     string `json:"key"`
			Version int    `json:"version"`
			Message int64  `json:"message"`
			Edited  bool   `json:"edited"`
		} `json:"artifacts"`
		Want []struct {
			Key string `json:"key"`
		} `json:"want"`
	}
	require.NoError(t, json.Unmarshal(raw, &cases))
	require.NotEmpty(t, cases)
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			d := openDB(t)
			conv := newConversation(t, d)
			for _, m := range tc.Messages {
				mustExec(t, d, `INSERT INTO chat_messages (id, conversation_id, parent_id, role, text, created_at) VALUES (?, ?, ?, ?, 'x', 1)`,
					m.ID, conv, m.Parent, m.Role)
			}
			mustExec(t, d, `UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, tc.Leaf, conv)
			for i, a := range tc.Artifacts {
				mustExec(t, d, `INSERT INTO chat_artifacts (conversation_id, message_id, artifact_key, version, kind, title, content, edited, created_at)
					VALUES (?, ?, ?, ?, 'document', 'T', 'body', ?, ?)`, conv, a.Message, a.Key, a.Version, a.Edited, i+1)
			}
			heads, err := db.CurrentChatArtifacts(context.Background(), d, conv)
			require.NoError(t, err)
			assert.Len(t, heads, len(tc.Want))
			assert.Equal(t, len(tc.Want), listRow(t, d, conv, time.Unix(10, 0)).ArtifactCount)
		})
	}
}

// A helper counts while its row runs and its turn holds a live lease; a row a
// failed final write left running does not.
func TestReadList_AgentsRunningNeedsLiveLease(t *testing.T) {
	d := openDB(t)
	now := time.UnixMilli(10_000_000)
	conv := newConversation(t, d)
	reply := mustExec(t, d, `INSERT INTO chat_messages (conversation_id, role, text, turn_id, created_at) VALUES (?, 'assistant', '', 't1', 1)`, conv)
	for i, status := range []string{"running", "running", "done", "failed"} {
		mustExec(t, d, `INSERT INTO chat_turn_helpers (message_id, seq, tool_id, status, started_at) VALUES (?, ?, ?, ?, 1)`,
			reply, i+1, fmt.Sprintf("h%d", i), status)
	}
	setLease := func(turn string, heartbeat int64) {
		mustExec(t, d, `DELETE FROM chat_turn_leases`)
		mustExec(t, d, `INSERT INTO chat_turn_leases (conversation_id, owner, owner_id, turn_id, started_at_ms, heartbeat_at_ms)
			VALUES (?, 'hub', 'h', ?, 1, ?)`, conv, turn, heartbeat)
	}

	assert.Zero(t, listRow(t, d, conv, now).AgentsRunning, "no lease")
	setLease("t1", now.UnixMilli()-1000)
	assert.Equal(t, 2, listRow(t, d, conv, now).AgentsRunning)
	setLease("t1", now.UnixMilli()-db.ChatLeaseStaleMS)
	assert.Equal(t, 2, listRow(t, d, conv, now).AgentsRunning, "exactly 60 s old is still live")
	setLease("t1", now.UnixMilli()-db.ChatLeaseStaleMS-1)
	assert.Zero(t, listRow(t, d, conv, now).AgentsRunning, "stale heartbeat")
	setLease("t2", now.UnixMilli())
	assert.Zero(t, listRow(t, d, conv, now).AgentsRunning, "the lease of another turn")

	raw, err := json.Marshal(listRow(t, d, conv, now))
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "agents_running")
	assert.NotContains(t, string(raw), "artifact_count")
	assert.NotContains(t, string(raw), "pending_")
}

func TestReadList_PendingTitle(t *testing.T) {
	d := openDB(t)
	now := time.Unix(1_000_000, 0)
	conv := newConversation(t, d)
	add := func(tool, args, at string) int64 {
		return mustExec(t, d, `INSERT INTO agent_actions (tool, args_json, conversation_id, status, created_at) VALUES (?, ?, ?, 'pending', ?)`,
			tool, args, conv, at)
	}
	assert.Nil(t, listRow(t, d, conv, now).PendingAt)
	assert.Empty(t, listRow(t, d, conv, now).PendingTitle)

	second := add("create_jira_issue", `{}`, "2026-12-19T10:05:00Z")
	first := add("save_automation", `{"name":"Weekly\n   report"}`, "2026-12-19T10:00:00Z")
	row := listRow(t, d, conv, now)
	assert.Equal(t, "Save automation Weekly report", row.PendingTitle, "one line, the oldest first")
	assert.Equal(t, "save_automation", row.PendingTool)
	require.NotNil(t, row.PendingAt)
	assert.Equal(t, time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC), row.PendingAt.Time)

	mustExec(t, d, `UPDATE agent_actions SET status = 'applied' WHERE id = ?`, first)
	row = listRow(t, d, conv, now)
	assert.Equal(t, inboxfeed.ToolTitle("create_jira_issue"), row.PendingTitle, "a tool without a text: its title")
	assert.Equal(t, time.Date(2026, 12, 19, 10, 5, 0, 0, time.UTC), row.PendingAt.Time)

	mustExec(t, d, `UPDATE agent_actions SET status = 'rejected' WHERE id = ?`, second)
	row = listRow(t, d, conv, now)
	assert.Nil(t, row.PendingAt)
	assert.Empty(t, row.PendingTitle)

	long := add("save_automation", `{"name":"`+strings.Repeat("x", 500)+`"}`, "2026-12-19T11:00:00Z")
	_ = long
	assert.LessOrEqual(t, utf8.RuneCountInString(listRow(t, d, conv, now).PendingTitle), maxLabel)
}

// The list is read often: the counts are looked up by index, never scanned.
func TestReadList_NoScanOfArtifacts(t *testing.T) {
	d := openDB(t)
	conv := newConversation(t, d)
	mustExec(t, d, `UPDATE chat_conversations SET active_leaf_message_id = 1 WHERE id = ?`, conv)
	rows, err := d.Query(`EXPLAIN QUERY PLAN `+chatListSQL, MaxListConversations, time.Now().UnixMilli()-db.ChatLeaseStaleMS)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
		plan = append(plan, detail)
	}
	require.NoError(t, rows.Err())
	require.NotEmpty(t, plan)
	for _, line := range plan {
		for _, table := range []string{"chat_artifacts", "chat_turn_helpers"} {
			assert.False(t, strings.HasPrefix(line, "SCAN "+table), "plan scans %s: %s", table, line)
		}
	}
	t.Log(strings.Join(plan, "\n"))
}
