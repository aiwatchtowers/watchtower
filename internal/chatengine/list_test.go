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

	mustExec(t, d, `DELETE FROM agent_actions`)
	add("save_automation", `{"name":"`+strings.Repeat("x", 500)+`"}`, "2026-12-19T11:00:00Z")
	title := listRow(t, d, conv, now).PendingTitle
	assert.True(t, strings.HasPrefix(title, "Save automation xxx"), title)
	assert.True(t, strings.HasSuffix(title, "…"), "clipped")
	assert.Equal(t, maxLabel, utf8.RuneCountInString(title))

	// Broken or empty arguments still give a title: the tool's card title for the tool.
	for _, args := range []string{`{not json`, ``, `{}`} {
		mustExec(t, d, `DELETE FROM agent_actions`)
		add("save_automation", args, "2026-12-19T12:00:00Z")
		got := listRow(t, d, conv, now)
		assert.NotEmpty(t, got.PendingTitle, "args %q", args)
		assert.True(t, strings.HasPrefix(got.PendingTitle, "Save automation"), "args %q: %q", args, got.PendingTitle)
		assert.NotNil(t, got.PendingAt)
	}
}

// A pending built-in call (builtin_tool_call) is titled as the card in the chat
// is (Swift BuiltinCallProposal.title(kind:tool:)); the raw tool id never reaches
// the Waiting card, whatever the args. Args that do not decode as JSON give
// "Built-in call", while Swift's card may still find the tool by scanning the
// clipped text (clippedHeadline); stored args are always valid JSON, so that
// gap is accepted.
func TestReadList_PendingTitleBuiltinCall(t *testing.T) {
	d := openDB(t)
	now := time.Unix(1_000_000, 0)
	conv := newConversation(t, d)
	cases := map[string]string{
		`{"tool":"Bash","input":{"command":"ls"}}`: "Run a command",
		`{"tool":"BashOutput"}`:                    "Run a command",
		`{"tool":"KillShell"}`:                     "Run a command",
		`{"tool":"Edit"}`:                          "Edit a file",
		`{"tool":"Write"}`:                         "Edit a file",
		`{"tool":"NotebookEdit"}`:                  "Edit a file",
		`{"tool":"Read"}`:                          "Read outside this chat's folder",
		`{"tool":"Grep"}`:                          "Read outside this chat's folder",
		`{"tool":"Glob"}`:                          "Read outside this chat's folder",
		`{"tool":"LS"}`:                            "Read outside this chat's folder",
		`{"tool":"WebFetch"}`:                      "Fetch a web page",
		`{"tool":"Skill"}`:                         "Use a skill",
		`{"tool":"TodoWrite"}`:                     "Use TodoWrite",
		`{"tool":"Bash"`:                           "Built-in call",
		`{not json`:                                "Built-in call",
		``:                                         "Built-in call",
		`{}`:                                       "Built-in call",
		`{"tool":""}`:                              "Built-in call",
		"{\"tool\":\"Foo\\nBar\"}":                 "Use Foo Bar",
		`{"tool":5}`:                               "Built-in call",
	}
	for args, want := range cases {
		mustExec(t, d, `DELETE FROM agent_actions`)
		mustExec(t, d, `INSERT INTO agent_actions (tool, args_json, conversation_id, status, created_at) VALUES ('builtin_tool_call', ?, ?, 'pending', '2026-12-19T10:00:00Z')`,
			args, conv)
		got := listRow(t, d, conv, now).PendingTitle
		assert.Equal(t, want, got, "args %q", args)
		assert.NotContains(t, got, "builtin_tool_call", "args %q", args)
	}
}

// A tool with no title of its own is never named by its raw id: the title is
// empty and the Mac falls back to its own catalog or its generic waiting line.
func TestReadList_PendingTitleUnknownToolEmpty(t *testing.T) {
	d := openDB(t)
	conv := newConversation(t, d)
	mustExec(t, d, `INSERT INTO agent_actions (tool, args_json, conversation_id, status, created_at) VALUES ('made_up_tool', '{}', ?, 'pending', '2026-12-19T10:00:00Z')`, conv)
	row := listRow(t, d, conv, time.Unix(1_000_000, 0))
	assert.Empty(t, row.PendingTitle)
	assert.Equal(t, "made_up_tool", row.PendingTool)
	assert.NotNil(t, row.PendingAt)
}

// The list is read often: the counts are looked up by index, never scanned,
// and the cost does not grow with a chat's branch length or the pending text.
func TestReadList_NoScanOfArtifacts(t *testing.T) {
	d := openDB(t)
	rows, err := d.Query(`EXPLAIN QUERY PLAN `+chatListSQL, MaxListConversations, time.Now().UnixMilli()-db.ChatLeaseStaleMS)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	type step struct {
		parent int
		detail string
	}
	var plan []step
	for rows.Next() {
		var id, parent, unused int
		var detail string
		require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
		plan = append(plan, step{parent, detail})
	}
	require.NoError(t, rows.Err())
	require.NotEmpty(t, plan)
	artifactSearches, actionSearches, listScans := 0, 0, 0
	for i, st := range plan {
		// "listed" is stored, not run again for each of its readers: the chats
		// are sorted once ("c" is "listed" itself, "leaf" a lookup by id).
		if strings.HasPrefix(st.detail, "SCAN chat_conversations") || strings.HasPrefix(st.detail, "SEARCH chat_conversations") {
			listScans++
		}
		for _, table := range []string{"chat_artifacts", "chat_turn_helpers"} {
			assert.False(t, strings.HasPrefix(st.detail, "SCAN "+table), "plan scans %s: %s", table, st.detail)
		}
		if strings.HasPrefix(st.detail, "SEARCH chat_artifacts") {
			artifactSearches++
			// The chat's artifacts are read once per listed chat, never once per branch message.
			for j := i - 1; j >= 0; j-- {
				if plan[j].parent == st.parent {
					assert.False(t, strings.HasPrefix(plan[j].detail, "SCAN path"),
						"chat_artifacts is searched once per message of the path: %s", plan[j].detail)
					break
				}
			}
		}
		// The pending rows come through idx_agent_actions_status, never through the
		// per-chat index (it has no status: a chat of settled approvals would be
		// walked), and no window carries the arguments.
		assert.NotContains(t, st.detail, "idx_agent_actions_conversation")
		assert.NotContains(t, st.detail, "WINDOW")
		if strings.Contains(st.detail, "idx_agent_actions_status") {
			actionSearches++
		}
	}
	assert.Positive(t, artifactSearches)
	assert.Positive(t, actionSearches)
	assert.Equal(t, 1, listScans, "chat_conversations is read once")
	for _, st := range plan {
		t.Log(st.detail)
	}
}

// The oldest pending action of each listed chat wins by created_at, then id;
// another chat's rows, an unlisted chat's and a row with no chat never show.
func TestReadList_OldestPendingPerChat(t *testing.T) {
	d := openDB(t)
	now := time.Unix(1_000_000, 0)
	a, b := newConversation(t, d), newConversation(t, d)
	archived := newConversation(t, d)
	mustExec(t, d, `UPDATE chat_conversations SET archived_at = 1 WHERE id = ?`, archived)
	add := func(conv int64, tool, status, at string) {
		mustExec(t, d, `INSERT INTO agent_actions (tool, args_json, conversation_id, status, created_at) VALUES (?, '{}', ?, ?, ?)`, tool, conv, status, at)
	}
	add(a, "create_jira_issue", "pending", "2026-12-19T10:05:00Z")
	add(a, "send_slack_message", "pending", "2026-12-19T10:00:00Z") // oldest by time
	add(a, "remind_me", "pending", "2026-12-19T10:00:00Z")          // same time, later id
	add(a, "create_target", "applied", "2026-12-19T09:00:00Z")      // settled
	add(b, "create_target", "pending", "2026-12-19T11:00:00Z")
	add(archived, "remind_me", "pending", "2026-12-19T08:00:00Z")
	add(0, "remind_me", "pending", "2026-12-19T07:00:00Z")
	assert.Equal(t, "send_slack_message", listRow(t, d, a, now).PendingTool)
	assert.Equal(t, "create_target", listRow(t, d, b, now).PendingTool)
}
