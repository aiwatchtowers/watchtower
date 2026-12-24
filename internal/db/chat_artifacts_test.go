package db

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// currentArtifactsCase is one case of testdata/current_artifacts_cases.json,
// read by the Desktop's and the chat engine's tests too.
type currentArtifactsCase struct {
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
		// 0: one second after the artifact before it.
		CreatedAt float64 `json:"created_at"`
	} `json:"artifacts"`
	// In the list's order.
	Want []keyVersion `json:"want"`
}

type keyVersion struct {
	Key     string `json:"key"`
	Version int    `json:"version"`
}

// seedArtifactTree inserts a user message (1) with two answers (2 and 3), 3
// shown, into a new conversation and returns its id.
func seedArtifactTree(t *testing.T, d *DB) int64 {
	t.Helper()
	conv := insertChatConversation(t, d, "", "")
	for _, m := range []struct {
		id     int64
		parent any
		role   string
	}{{1, nil, "user"}, {2, 1, "assistant"}, {3, 1, "assistant"}} {
		_, err := d.Exec(`INSERT INTO chat_messages (id, conversation_id, parent_id, role, text, created_at) VALUES (?, ?, ?, ?, 'x', 1)`,
			m.id, conv, m.parent, m.role)
		require.NoError(t, err)
	}
	_, err := d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = 3 WHERE id = ?`, conv)
	require.NoError(t, err)
	return conv
}

func insertArtifact(t *testing.T, d *DB, conv, message int64, key string, version int, edited bool, createdAt float64) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO chat_artifacts
		(conversation_id, message_id, artifact_key, version, kind, title, content, meta_json, edited, created_at)
		VALUES (?, ?, ?, ?, 'document', 'Plan', 'body', '{"a":"b"}', ?, ?)`, conv, message, key, version, edited, createdAt)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func TestCurrentChatArtifacts_Cases(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "current_artifacts_cases.json"))
	require.NoError(t, err)
	var cases []currentArtifactsCase
	require.NoError(t, json.Unmarshal(raw, &cases))
	require.Len(t, cases, 10)
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			d := openTestDB(t)
			conv := insertChatConversation(t, d, "", "")
			for _, m := range tc.Messages {
				_, err := d.Exec(`INSERT INTO chat_messages (id, conversation_id, parent_id, role, text, created_at) VALUES (?, ?, ?, ?, 'x', 1)`,
					m.ID, conv, m.Parent, m.Role)
				require.NoError(t, err)
			}
			_, err := d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, tc.Leaf, conv)
			require.NoError(t, err)
			keys := map[string]bool{}
			for i, a := range tc.Artifacts {
				created := a.CreatedAt
				if created == 0 {
					created = float64(i + 1)
				}
				insertArtifact(t, d, conv, a.Message, a.Key, a.Version, a.Edited, created)
				keys[a.Key] = true
			}

			heads, err := CurrentChatArtifacts(ctx, d, conv)
			require.NoError(t, err)
			want := map[string]int{}
			for _, w := range tc.Want {
				want[w.Key] = w.Version
			}
			got := []keyVersion{}
			for _, h := range heads {
				got = append(got, keyVersion{h.Key, h.Version})
			}
			assert.Equal(t, tc.Want, got, "one row per key, in the list's order")

			for key := range keys {
				a, err := CurrentChatArtifact(ctx, d, conv, key)
				require.NoError(t, err)
				version, listed := want[key]
				if !listed {
					assert.Nil(t, a, key)
					continue
				}
				require.NotNil(t, a, key)
				assert.Equal(t, version, a.Version, key)
				i := slices.IndexFunc(heads, func(h ChatArtifactHead) bool { return h.Key == key })
				assert.Equal(t, heads[i], a.ChatArtifactHead, "the list and the single read agree")
			}
		})
	}
}

// The list is newest first, ties by id; the fields come through; another
// conversation's artifacts and branch never do.
func TestCurrentChatArtifacts_OrderAndFields(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := openTestDB(t)
	conv := seedArtifactTree(t, d)
	insertArtifact(t, d, conv, 3, "old", 1, false, 1)
	insertArtifact(t, d, conv, 3, "tie-a", 1, false, 5)
	insertArtifact(t, d, conv, 3, "tie-b", 1, true, 5)
	edited := insertArtifact(t, d, conv, 3, "new", 1, false, 9)
	_, err := d.Exec(`UPDATE chat_artifacts SET edit_passages = 2, edit_request = 'abc' WHERE id = ?`, edited)
	require.NoError(t, err)
	other := insertChatConversation(t, d, "", "")
	foreign := insertChatMessage(t, d, other, "assistant", "x", 1)
	insertArtifact(t, d, other, foreign, "foreign", 1, false, 99)

	heads, err := CurrentChatArtifacts(ctx, d, conv)
	require.NoError(t, err)
	var keys []string
	for _, h := range heads {
		keys = append(keys, h.Key)
	}
	assert.Equal(t, []string{"new", "tie-a", "tie-b", "old"}, keys)
	passages, request := 2, "abc"
	assert.Equal(t, ChatArtifactHead{ID: edited, MessageID: 3, Key: "new", Kind: "document", Title: "Plan",
		Version: 1, EditPassages: &passages, CreatedAt: 9}, heads[0])
	assert.True(t, heads[2].Edited)
	assert.Nil(t, heads[1].EditPassages)

	a, err := CurrentChatArtifact(ctx, d, conv, "new")
	require.NoError(t, err)
	assert.Equal(t, &ChatArtifact{ChatArtifactHead: heads[0], Content: "body", MetaJSON: `{"a":"b"}`, EditRequest: &request}, a)
	a, err = CurrentChatArtifact(ctx, d, conv, "foreign")
	require.NoError(t, err)
	assert.Nil(t, a)

	empty, err := CurrentChatArtifacts(ctx, d, 999)
	require.NoError(t, err)
	assert.Empty(t, empty)
}

func TestMessageOnVisibleBranch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := openTestDB(t)
	conv := seedArtifactTree(t, d)
	other := insertChatConversation(t, d, "", "")
	foreign := insertChatMessage(t, d, other, "assistant", "x", 1)
	on := func(conv, message int64) bool {
		ok, err := MessageOnVisibleBranch(ctx, d, conv, message)
		require.NoError(t, err)
		return ok
	}
	assert.True(t, on(conv, 1))
	assert.False(t, on(conv, 2), "the hidden sibling")
	assert.True(t, on(conv, 3))
	assert.False(t, on(conv, foreign), "another chat's message")
	assert.False(t, on(conv, 999), "a message that is gone")
	assert.True(t, on(other, foreign), "no leaf: every message")
	_, err := d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = 999 WHERE id = ?`, conv)
	require.NoError(t, err)
	assert.True(t, on(conv, 2), "a leaf that is gone: every message")
}

func TestCanReplaceChatArtifact(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, tc := range map[string]struct {
		change string // run with the conversation id as ?1
		answer int64
		want   bool
	}{
		"all five conditions":                {answer: 3, want: true},
		"a higher version on another branch": {answer: 3, change: `INSERT INTO chat_artifacts (conversation_id, message_id, artifact_key, version, kind, content, created_at) VALUES (?1, 2, 'plan', 3, 'document', 'x', 1)`},
		"another answer":                     {answer: 2},
		"edited by the owner":                {answer: 3, change: `UPDATE chat_artifacts SET edited = 1 WHERE conversation_id = ?1 AND version = 2`},
		"a comment on the version":           {answer: 3, change: `INSERT INTO chat_artifact_comments (conversation_id, artifact_key, artifact_version, body, anchor_quote, status, created_at) VALUES (?1, 'plan', 2, 'b', 'q', 'resolved', 1)`},
		"kept in knowledge":                  {answer: 3, change: `INSERT INTO chat_knowledge_artifacts (conversation_id, artifact_key, version, kept_at) VALUES (?1, 'plan', 2, '2026-01-01T00:00:00Z')`},

		"a comment on an older version":     {answer: 3, want: true, change: `INSERT INTO chat_artifact_comments (conversation_id, artifact_key, artifact_version, body, anchor_quote, created_at) VALUES (?1, 'plan', 1, 'b', 'q', 1)`},
		"an older version kept":             {answer: 3, want: true, change: `INSERT INTO chat_knowledge_artifacts (conversation_id, artifact_key, version, kept_at) VALUES (?1, 'plan', 1, '2026-01-01T00:00:00Z')`},
		"another key's comment and version": {answer: 3, want: true, change: `INSERT INTO chat_artifact_comments (conversation_id, artifact_key, artifact_version, body, anchor_quote, created_at) VALUES (?1, 'other', 2, 'b', 'q', 1)`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := openTestDB(t)
			conv := seedArtifactTree(t, d)
			insertArtifact(t, d, conv, 2, "plan", 1, false, 1)
			insertArtifact(t, d, conv, 3, "plan", 2, false, 2)
			a, err := CurrentChatArtifact(ctx, d, conv, "plan")
			require.NoError(t, err)
			require.NotNil(t, a)
			if tc.change != "" {
				_, err = d.Exec(tc.change, conv)
				require.NoError(t, err)
			}
			got, err := CanReplaceChatArtifact(ctx, d, a, tc.answer)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

const (
	// editReason is a reason that quotes the artifact.
	editReason   = "secret a is out of date"
	editArgs     = `{"key":"q4","base_version":3,"edits":[{"old_text":"secret a","new_text":"b"},{"old_text":"c","new_text":"d"}],"title":"T","attributes":{"to":"x"}}`
	editArgsDone = `{"key":"q4","base_version":3,"edit_count":2}`
)

func insertActionRow(t *testing.T, d *DB, tool, args, status, createdAt, decidedAt string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO agent_actions (tool, args_json, reason, status, created_at, decided_at, conversation_id) VALUES (?, ?, ?, ?, ?, ?, 1)`,
		tool, args, editReason, status, createdAt, decidedAt)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func actionRow(t *testing.T, d *DB, id int64) (args, status string) {
	t.Helper()
	require.NoError(t, d.QueryRow(`SELECT args_json, status FROM agent_actions WHERE id = ?`, id).Scan(&args, &status))
	return args, status
}

func actionReason(t *testing.T, d *DB, id int64) string {
	t.Helper()
	var reason string
	require.NoError(t, d.QueryRow(`SELECT reason FROM agent_actions WHERE id = ?`, id).Scan(&reason))
	return reason
}

// The trigger drops the edit's text from the action row once the row is
// settled, whoever settles it.
func TestArtifactEditTrigger(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	const at = "2026-01-01T00:00:00Z"
	settle := func(tool, args, status string) (int64, string) {
		id := insertActionRow(t, d, tool, args, "executing", at, at)
		res, err := d.Exec(`UPDATE agent_actions SET status = ? WHERE id = ?`, status, id)
		require.NoError(t, err)
		n, err := res.RowsAffected()
		require.NoError(t, err)
		assert.EqualValues(t, 1, n, "the trigger's own update is not counted")
		got, gotStatus := actionRow(t, d, id)
		assert.Equal(t, status, gotStatus)
		return id, got
	}
	for _, status := range []string{"applied", "failed", "rejected"} {
		id, got := settle("artifact_edit", editArgs, status)
		assert.JSONEq(t, editArgsDone, got, status)
		assert.Empty(t, actionReason(t, d, id), "a reason may quote the artifact")
	}
	unsettled, got := settle("artifact_edit", editArgs, "approved")
	assert.Equal(t, editArgs, got, "the arguments are still needed")
	assert.Equal(t, editReason, actionReason(t, d, unsettled))
	other, got := settle("create_target", editArgs, "applied")
	assert.Equal(t, editArgs, got, "another tool's row")
	assert.Equal(t, editReason, actionReason(t, d, other))
	invalid, got := settle("artifact_edit", `{"key":`, "failed")
	assert.Equal(t, `{"key":`, got, "invalid JSON does not fail the update")
	assert.Empty(t, actionReason(t, d, invalid))
	_, got = settle("artifact_edit", `{"key":"q4","base_version":3,"title":"secret title"}`, "applied")
	assert.JSONEq(t, `{"key":"q4","base_version":3,"edit_count":1}`, got, "a title alone is one change, as in the result")

	id, _ := settle("artifact_edit", editArgs, "failed")
	_, err := d.Exec(`UPDATE agent_actions SET status = 'applied' WHERE id = ?`, id)
	require.NoError(t, err)
	got, _ = actionRow(t, d, id)
	assert.JSONEq(t, editArgsDone, got, "the second change keeps the count")
}

// TestAgent05_ScrubStrandedArtifactEditKeepsStatus: a row whose process died
// loses the edit's text after StrandedArtifactEditAge and keeps its status,
// so only `actions apply <id> --force` reclaims it.
func TestAgent05_ScrubStrandedArtifactEditKeepsStatus(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	at := func(age time.Duration) string { return now.Add(-age).Format("2006-01-02T15:04:05Z") }
	const young = 9*time.Minute + 59*time.Second
	day := at(24 * time.Hour)
	titleOnly := `{"key":"q4","base_version":3,"title":"secret title"}`

	kept := map[string]int64{
		"approved, young":                  insertActionRow(t, d, "artifact_edit", editArgs, "approved", day, at(young)),
		"executing, young":                 insertActionRow(t, d, "artifact_edit", editArgs, "executing", day, at(young)),
		"executing, created, young":        insertActionRow(t, d, "artifact_edit", editArgs, "executing", at(young), ""),
		"pending, waits for the owner":     insertActionRow(t, d, "artifact_edit", editArgs, "pending", day, ""),
		"another tool":                     insertActionRow(t, d, "create_target", editArgs, "executing", day, day),
		"no chat: a row the journal ships": insertActionRow(t, d, "artifact_edit", editArgs, "executing", day, day),
		"invalid JSON":                     insertActionRow(t, d, "artifact_edit", `{"edits":`, "executing", day, day),
	}
	_, err := d.Exec(`UPDATE agent_actions SET conversation_id = 0 WHERE id = ?`, kept["no chat: a row the journal ships"])
	require.NoError(t, err)
	before := map[string][2]string{}
	for name, id := range kept {
		args, status := actionRow(t, d, id)
		before[name] = [2]string{args, status}
	}
	type row struct {
		id           int64
		status, want string
	}
	scrubbed := []row{
		{insertActionRow(t, d, "artifact_edit", editArgs, "approved", day, at(StrandedArtifactEditAge)), "approved", editArgsDone},
		{insertActionRow(t, d, "artifact_edit", editArgs, "executing", day, at(StrandedArtifactEditAge)), "executing", editArgsDone},
		{insertActionRow(t, d, "artifact_edit", editArgs, "executing", at(StrandedArtifactEditAge), ""), "executing", editArgsDone},
		{insertActionRow(t, d, "artifact_edit", titleOnly, "executing", day, day), "executing", `{"key":"q4","base_version":3,"edit_count":1}`},
	}

	h := recordHook(t, d)
	n, err := d.ScrubStrandedArtifactEdits(now)
	require.NoError(t, err)
	assert.EqualValues(t, len(scrubbed), n)
	var refs []string
	for _, r := range scrubbed {
		refs = append(refs, ActionRef(r.id))
		args, status := actionRow(t, d, r.id)
		assert.JSONEq(t, r.want, args)
		assert.Equal(t, r.status, status)
		assert.Empty(t, actionReason(t, d, r.id))
	}
	assert.ElementsMatch(t, refs, h.take(), "each changed row reports once")
	for _, inUse := range h.inUseAtCall {
		assert.Zero(t, inUse, "the statement's connection was still in use at the call")
	}
	for name, id := range kept {
		args, status := actionRow(t, d, id)
		assert.Equal(t, before[name], [2]string{args, status}, name)
		assert.Equal(t, editReason, actionReason(t, d, id), name)
	}

	n, err = d.ScrubStrandedArtifactEdits(now)
	require.NoError(t, err)
	assert.Zero(t, n, "a second run changes nothing")
	assert.Empty(t, h.take())
}

// TestMigration00248_UpDownRoundTrip: the columns, the trigger and the trust
// row come with Up, go with Down and come back; an owner's trust stays.
func TestMigration00248_UpDownRoundTrip(t *testing.T) {
	t.Parallel()
	d, err := Open(filepath.Join(t.TempDir(), "artifact-edits.db"))
	require.NoError(t, err)
	defer d.Close()
	check := func(present bool) {
		cols := columnNames(t, d.DB, "chat_artifacts")
		assert.Equal(t, present, cols["edit_passages"])
		assert.Equal(t, present, cols["edit_request"])
		var n int
		require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'trigger' AND name = 'agent_actions_artifact_edit_settled'`).Scan(&n))
		assert.Equal(t, present, n == 1)
	}
	trust := func() string {
		var all []string
		rows, err := d.Query(`SELECT surface || '=' || trust FROM tool_trust WHERE tool = 'artifact_edit' AND updated_at != ''`)
		require.NoError(t, err)
		defer rows.Close()
		for rows.Next() {
			var s string
			require.NoError(t, rows.Scan(&s))
			all = append(all, s)
		}
		require.NoError(t, rows.Err())
		return strings.Join(all, ",")
	}
	check(true)
	assert.Equal(t, "main=execute", trust())

	require.NoError(t, gooseDownTo(d.DB, "migrations", 247))
	check(false)
	assert.Empty(t, trust())

	_, err = d.Exec(`INSERT INTO tool_trust (tool, surface, trust) VALUES ('artifact_edit', 'main', 'ask')`)
	require.NoError(t, err)
	require.NoError(t, gooseUp(d.DB, "migrations"))
	check(true)
	assert.Equal(t, "main=ask", trust(), "the owner's own row is kept on Up")
	require.NoError(t, gooseDownTo(d.DB, "migrations", 247))
	assert.Equal(t, "main=ask", trust(), "and on Down")
}
