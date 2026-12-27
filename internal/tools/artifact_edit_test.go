package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

const artifactEditTurn = "turn-a"

// artifactEditEnv is a main chat with artifact "q4" (v3, made by an earlier
// answer) and a running answer, turn-a, that may edit it.
type artifactEditEnv struct {
	db                    *db.DB
	reg                   *Registry
	conv, earlier, answer int64
}

func newArtifactEditEnv(t *testing.T, d *db.DB) *artifactEditEnv {
	t.Helper()
	conv, ids := seedChatConversation(t, d, "make a plan", "done", "change it", "")
	e := &artifactEditEnv{db: d, reg: New(d), conv: conv, earlier: ids[1], answer: ids[3]}
	require.NoError(t, e.reg.Register(NewArtifactEdit()))
	e.exec(t, `UPDATE chat_messages SET parent_id = id - 1 WHERE conversation_id = ? AND id > ?`, conv, ids[0])
	e.exec(t, `UPDATE chat_messages SET turn_id = 'turn-0' WHERE id IN (?, ?)`, ids[0], ids[1])
	e.exec(t, `UPDATE chat_messages SET turn_id = ?, status = 'partial' WHERE id = ?`, artifactEditTurn, e.answer)
	e.exec(t, `UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, e.answer, conv)
	e.lease(t, artifactEditTurn)
	e.version(t, e.earlier, 3, 0, "one\ntwo\nthree\n")
	return e
}

func (e *artifactEditEnv) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	_, err := e.db.Exec(query, args...)
	require.NoError(t, err)
}

// lease makes turn the conversation's running one; "" ends it.
func (e *artifactEditEnv) lease(t *testing.T, turn string) {
	t.Helper()
	e.exec(t, `DELETE FROM chat_turn_leases WHERE conversation_id = ?`, e.conv)
	if turn != "" {
		e.exec(t, `INSERT INTO chat_turn_leases (conversation_id, owner, owner_id, turn_id, started_at_ms, heartbeat_at_ms)
			VALUES (?, 'hub', 'h', ?, 1, 1)`, e.conv, turn)
	}
}

// version adds a version of q4; edited = 1 is the owner's save.
func (e *artifactEditEnv) version(t *testing.T, message int64, version, edited int, content string) {
	t.Helper()
	e.exec(t, `INSERT INTO chat_artifacts (conversation_id, message_id, artifact_key, version, kind, title, content, meta_json, edited, created_at)
		VALUES (?, ?, 'q4', ?, 'document', 'Q4 plan', ?, '{}', ?, 100)`, e.conv, message, version, content, edited)
}

func (e *artifactEditEnv) binding() Binding {
	return Binding{Surface: "main", ConversationID: e.conv, TurnID: artifactEditTurn}
}

func (e *artifactEditEnv) call(t *testing.T, args string) Receipt {
	t.Helper()
	rc, err := e.reg.Propose(context.Background(), ArtifactEditTool, json.RawMessage(args), e.binding())
	require.NoError(t, err)
	return rc
}

func (e *artifactEditEnv) applied(t *testing.T, args string) map[string]any {
	t.Helper()
	rc := e.call(t, args)
	require.Equal(t, "applied", rc.Status, rc.Error)
	row, err := e.db.GetAgentAction(rc.ActionID)
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(row.ResultJSON), &out))
	return out
}

// refused: the row is settled (failed and dismissed) with the reason.
func (e *artifactEditEnv) refused(t *testing.T, args, reason string) {
	t.Helper()
	rc := e.call(t, args)
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, reason)
	row, err := e.db.GetAgentAction(rc.ActionID)
	require.NoError(t, err)
	assert.NotEmpty(t, row.DismissedAt)
}

type artifactEditVersion struct {
	Version  int
	Message  int64
	Edited   int
	Passages int // -1 = not made by the tool
	Content  string
}

func (e *artifactEditEnv) versions(t *testing.T) []artifactEditVersion {
	t.Helper()
	rows, err := e.db.Query(`SELECT version, message_id, edited, COALESCE(edit_passages, -1), content FROM chat_artifacts
		WHERE conversation_id = ? AND artifact_key = 'q4' ORDER BY version`, e.conv)
	require.NoError(t, err)
	defer rows.Close()
	var out []artifactEditVersion
	for rows.Next() {
		var v artifactEditVersion
		require.NoError(t, rows.Scan(&v.Version, &v.Message, &v.Edited, &v.Passages, &v.Content))
		out = append(out, v)
	}
	require.NoError(t, rows.Err())
	return out
}

func passageArgs(base int, old, text string) string {
	return fmt.Sprintf(`{"key":"q4","base_version":%d,"edits":[{"old_text":%q,"new_text":%q}],"reason":"r"}`, base, old, text)
}

// The new version belongs to the answer that edits, so an edit by a cloud
// answer would pass the local model's text off as the cloud model's.
func TestArtifactEdit_LocalVersionStaysOnThisMac(t *testing.T) {
	for name, tc := range map[string]struct {
		ticked        bool
		made, editing string // providers of the two answers
		refused       bool
	}{
		"cloud edits a local version":        {true, "ollama", "claude", true},
		"unknown edits a local version":      {true, "ollama", "", true},
		"local edits its own version":        {true, "ollama", "ollama", false},
		"local edits a cloud version":        {true, "claude", "ollama", false},
		"cloud edits a cloud version":        {true, "claude", "codex", false},
		"nothing ticked, cloud edits local":  {false, "ollama", "claude", false},
		"cloud edits a version of old times": {true, "", "claude", false},
	} {
		t.Run(name, func(t *testing.T) {
			e := newArtifactEditEnv(t, openDB(t))
			e.exec(t, `UPDATE chat_messages SET provider = NULLIF(?, '') WHERE id = ?`, tc.made, e.earlier)
			e.exec(t, `UPDATE chat_messages SET provider = NULLIF(?, '') WHERE id = ?`, tc.editing, e.answer)
			db.LeaveOutLocalTurns = func() bool { return tc.ticked }
			t.Cleanup(func() { db.LeaveOutLocalTurns = nil })
			if !tc.refused {
				e.applied(t, passageArgs(3, "two", "TWO"))
				assert.Equal(t, e.answer, e.versions(t)[1].Message)
				return
			}
			// Also with a wrong base or passage: the reason names no text.
			for _, args := range []string{passageArgs(3, "two", "TWO"), passageArgs(2, "two", "TWO"), passageArgs(3, "guess", "x")} {
				e.refused(t, args, `version 3 of artifact "q4" was made by the local model and stays on this Mac`)
			}
			assert.Len(t, e.versions(t), 1)
		})
	}
}

func TestArtifactEdit_NewVersionThenInPlace(t *testing.T) {
	e := newArtifactEditEnv(t, openDB(t))
	got := e.applied(t, passageArgs(3, "two", "TWO"))
	assert.Equal(t, map[string]any{"key": "q4", "kind": "document", "title": "Q4 plan", "version": 4.0, "passages": 1.0,
		"changed_lines": []any{[]any{2.0, 2.0}}}, got)
	e.exec(t, `UPDATE chat_artifacts SET created_at = 100`)

	// The answer's own version is replaced while it runs.
	got = e.applied(t, `{"key":"q4","base_version":4,"title":"Q4","edits":[{"old_text":"one","new_text":"1"},{"old_text":"three","new_text":"3"}],"reason":"r"}`)
	assert.Equal(t, 4.0, got["version"])
	assert.Equal(t, 2.0, got["passages"], "this call's passages")
	got = e.applied(t, `{"key":"q4","base_version":4,"title":"Fourth","reason":"r"}`)
	assert.Equal(t, 1.0, got["passages"], "a title alone counts as one")
	assert.Equal(t, []any{}, got["changed_lines"])
	assert.Equal(t, []artifactEditVersion{
		{3, e.earlier, 0, -1, "one\ntwo\nthree\n"},
		{4, e.answer, 0, 4, "1\nTWO\n3\n"},
	}, e.versions(t))
	var title string
	var createdAt float64
	require.NoError(t, e.db.QueryRow(`SELECT title, created_at FROM chat_artifacts WHERE version = 4`).Scan(&title, &createdAt))
	assert.Equal(t, "Fourth", title)
	assert.Greater(t, createdAt, 1e9, "an in-place write moves created_at")
}

func TestArtifactEdit_Attributes(t *testing.T) {
	e := newArtifactEditEnv(t, openDB(t))
	e.exec(t, `UPDATE chat_artifacts SET kind = 'event', meta_json = '{"start":"2026-09-30","location":"Room 4"}'`)
	e.applied(t, `{"key":"q4","base_version":3,"attributes":{"location":"","attendees":"a&b@example.com"},"reason":"r"}`)
	var meta string
	require.NoError(t, e.db.QueryRow(`SELECT meta_json FROM chat_artifacts WHERE version = 4`).Scan(&meta))
	assert.Equal(t, `{"attendees":"a&b@example.com","start":"2026-09-30"}`, meta)
}

func TestArtifactEdit_OwnerSaveWins(t *testing.T) {
	e := newArtifactEditEnv(t, openDB(t))
	e.version(t, e.earlier, 4, 1, "the owner's\n")
	e.refused(t, passageArgs(3, "two", "TWO"), "changed since v3, read v4")
	assert.Len(t, e.versions(t), 2)
}

func TestArtifactEdit_ThenOwnerSave(t *testing.T) {
	e := newArtifactEditEnv(t, openDB(t))
	e.applied(t, passageArgs(3, "two", "TWO"))
	e.version(t, e.answer, 5, 1, "the owner's\n")
	// The owner's version is the answer's by message, and still never replaced.
	e.applied(t, passageArgs(5, "owner", "reader"))
	assert.Equal(t, []artifactEditVersion{
		{3, e.earlier, 0, -1, "one\ntwo\nthree\n"},
		{4, e.answer, 0, 1, "one\nTWO\nthree\n"},
		{5, e.answer, 1, -1, "the owner's\n"},
		{6, e.answer, 0, 1, "the reader's\n"},
	}, e.versions(t))
}

func TestArtifactEdit_ConcurrentCalls(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.db")
	open := func() *db.DB {
		d, err := db.Open(path)
		require.NoError(t, err)
		t.Cleanup(func() { _ = d.Close() })
		return d
	}
	e := newArtifactEditEnv(t, open())
	second := New(open())
	require.NoError(t, second.Register(NewArtifactEdit()))

	both := func(base int) map[string]int {
		var wg sync.WaitGroup
		rcs, errs := [2]Receipt{}, [2]error{}
		for i, reg := range []*Registry{e.reg, second} {
			args := passageArgs(base, []string{"one", "three"}[i], []string{"1", "3"}[i])
			wg.Go(func() {
				rcs[i], errs[i] = reg.Propose(context.Background(), ArtifactEditTool, json.RawMessage(args), e.binding())
			})
		}
		wg.Wait()
		n := map[string]int{}
		for i := range rcs {
			require.NoError(t, errs[i])
			n[rcs[i].Status]++
			if rcs[i].Status == "failed" {
				assert.Contains(t, rcs[i].Error, "changed since v3, read v4")
			}
		}
		return n
	}
	// On an earlier answer's version: one new version, one refusal.
	assert.Equal(t, map[string]int{"applied": 1, "failed": 1}, both(3))
	require.Len(t, e.versions(t), 2)

	// On this answer's own: both in place, both passages there.
	e.exec(t, `UPDATE chat_artifacts SET content = 'one
two
three
' WHERE version = 4`)
	assert.Equal(t, map[string]int{"applied": 2}, both(4))
	got := e.versions(t)
	require.Len(t, got, 2)
	assert.Equal(t, "1\ntwo\n3\n", got[1].Content)
	assert.Equal(t, 3, got[1].Passages)
}

func TestArtifactEdit_CommentedOrKeptIsNotReplaced(t *testing.T) {
	for name, mark := range map[string]string{
		"commented": `INSERT INTO chat_artifact_comments (conversation_id, artifact_key, artifact_version, body, anchor_quote, created_at) VALUES (?, 'q4', 4, 'why?', 'TWO', 1)`,
		"kept":      `INSERT INTO chat_knowledge_artifacts (conversation_id, artifact_key, version, kept_at) VALUES (?, 'q4', 4, '2026-01-01T00:00:00Z')`,
	} {
		t.Run(name, func(t *testing.T) {
			e := newArtifactEditEnv(t, openDB(t))
			e.applied(t, passageArgs(3, "two", "TWO"))
			e.exec(t, mark, e.conv)
			e.applied(t, passageArgs(4, "one", "1"))
			got := e.versions(t)
			require.Len(t, got, 3)
			assert.Equal(t, "one\nTWO\nthree\n", got[1].Content)
			assert.Equal(t, artifactEditVersion{5, e.answer, 0, 1, "1\nTWO\nthree\n"}, got[2])
		})
	}
}

func TestArtifactEdit_DeletedConversation(t *testing.T) {
	const noAnswer, noChat = "the chat or the answer was deleted", "the chat was deleted"
	for name, c := range map[string]struct{ del, reason string }{
		"answer": {`DELETE FROM chat_messages WHERE conversation_id = ? AND role = 'assistant' AND turn_id = 'turn-a'`, noAnswer},
		"chat":   {`DELETE FROM chat_conversations WHERE id = ?`, noChat},
	} {
		t.Run(name, func(t *testing.T) {
			e := newArtifactEditEnv(t, openDB(t))
			id := e.approved(t, passageArgs(3, "two", "TWO"))
			e.exec(t, c.del, e.conv)

			// An edit already proposed is settled when it is applied.
			row, err := e.reg.Apply(context.Background(), id)
			require.NoError(t, err)
			assert.Equal(t, "failed", row.Status)
			assert.Equal(t, c.reason, row.Error)
			assert.NotEmpty(t, row.DismissedAt)

			// A new one leaves no card that can only fail.
			_, err = e.reg.Propose(context.Background(), ArtifactEditTool, json.RawMessage(passageArgs(3, "two", "TWO")), e.binding())
			var refused *ValidationError
			if assert.ErrorAs(t, err, &refused) {
				assert.Equal(t, c.reason, refused.Msg)
			}
			var rows, edits int
			require.NoError(t, e.db.QueryRow(`SELECT (SELECT COUNT(*) FROM agent_actions),
				(SELECT COUNT(*) FROM chat_artifacts WHERE edit_request IS NOT NULL)`).Scan(&rows, &edits))
			assert.Equal(t, 1, rows)
			assert.Zero(t, edits)
		})
	}
}

// What the owner approves is what Execute decodes: a repeated key, which the
// card and Go's decoder read differently, leaves no row, and the stored
// arguments hold one value for each field.
func TestArtifactEdit_OneReadingOfTheArgs(t *testing.T) {
	for name, args := range map[string]string{
		"top level":         `{"key":"q4","base_version":3,"title":"SAFE","title":"EVIL","reason":"r"}`,
		"in edits":          `{"key":"q4","base_version":3,"edits":[{"old_text":"two","new_text":"SAFE","new_text":"EVIL"}],"reason":"r"}`,
		"in attributes":     `{"key":"q4","base_version":3,"title":"x","attributes":{"start":"SAFE","start":"EVIL"},"reason":"r"}`,
		"escaped key":       `{"key":"q4","base_version":3,"edits":[{"old_text":"two","new_text":"SAFE","new\u005ftext":"EVIL"}],"reason":"r"}`,
		"another case":      `{"key":"q4","base_version":3,"edits":[{"old_text":"two","new_text":"SAFE","NEW_TEXT":"EVIL"}],"reason":"r"}`,
		"another case, top": `{"key":"q4","base_version":3,"title":"SAFE","TITLE":"EVIL","reason":"r"}`,
	} {
		for _, trust := range []Trust{TrustAsk, TrustExecute} {
			t.Run(name+"/"+string(trust), func(t *testing.T) {
				e := newArtifactEditEnv(t, openDB(t))
				require.NoError(t, e.reg.SetTrust(ArtifactEditTool, "main", trust))
				_, err := e.reg.Propose(context.Background(), ArtifactEditTool, json.RawMessage(args), e.binding())
				var refused *ValidationError
				assert.ErrorAs(t, err, &refused)
				if err != nil {
					assert.NotContains(t, err.Error(), "EVIL")
				}
				var rows int
				require.NoError(t, e.db.QueryRow(`SELECT COUNT(*) FROM agent_actions`).Scan(&rows))
				assert.Zero(t, rows)
				assert.Len(t, e.versions(t), 1)
			})
		}
	}
	t.Run("stored canonical", func(t *testing.T) {
		e := newArtifactEditEnv(t, openDB(t))
		e.exec(t, `UPDATE tool_trust SET trust = 'ask' WHERE tool = 'artifact_edit'`)
		rc := e.call(t, `{ "reason":"r", "attributes":{}, "edits":[{"new_text":"a & <b>","old_text":"two"}], "base_version":3, "key":"q4" }`)
		row, err := e.db.GetAgentAction(rc.ActionID)
		require.NoError(t, err)
		assert.Equal(t, `{"key":"q4","base_version":3,"edits":[{"old_text":"two","new_text":"a & <b>"}],"reason":"r"}`, row.ArgsJSON)
	})
}

// The count a settled row keeps is the one its result gave.
func TestArtifactEdit_StoredCountIsTheResults(t *testing.T) {
	e := newArtifactEditEnv(t, openDB(t))
	e.exec(t, `UPDATE chat_artifacts SET kind = 'event', meta_json = '{"start":"2026-09-30"}'`)
	for i, c := range []struct {
		change string
		want   int
	}{
		{`"edits":[{"old_text":"one","new_text":"1"},{"old_text":"two","new_text":"2"}]`, 2},
		{`"title":"New"`, 1},
		{`"attributes":{"location":"Room 4"}`, 1},
	} {
		base := 3
		if i > 0 {
			base = 4
		}
		rc := e.call(t, fmt.Sprintf(`{"key":"q4","base_version":%d,%s,"reason":"r"}`, base, c.change))
		require.Equal(t, "applied", rc.Status, rc.Error)
		var stored, result int
		require.NoError(t, e.db.QueryRow(`SELECT json_extract(args_json, '$.edit_count'), json_extract(result_json, '$.passages')
			FROM agent_actions WHERE id = ?`, rc.ActionID).Scan(&stored, &result))
		assert.Equal(t, c.want, stored, c.change)
		assert.Equal(t, c.want, result, c.change)
	}
	assert.Equal(t, 4, e.versions(t)[1].Passages, "the version counts every call")
}

func TestArtifactEdit_NoSuchArtifact(t *testing.T) {
	e := newArtifactEditEnv(t, openDB(t))
	e.refused(t, `{"key":"other","base_version":1,"title":"x","reason":"r"}`,
		`no saved artifact "other" in this chat. An artifact written in this answer can be edited only in the next one.`)
}

// A process that dies before the commit: the transaction goes with it, the
// old version and the claimed row stay as they were.
func TestArtifactEdit_CrashBeforeCommit(t *testing.T) {
	ctx := context.Background()
	e := newArtifactEditEnv(t, openDB(t))
	id := e.approved(t, passageArgs(3, "two", "TWO"))
	ok, err := e.db.ClaimAgentAction(id, []string{"approved"}, "")
	require.NoError(t, err)
	require.True(t, ok)

	var a artifactEditArgs
	require.NoError(t, json.Unmarshal([]byte(passageArgs(3, "two", "TWO")), &a))
	tx, err := e.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	_, err = editChatArtifact(ctx, tx, e.conv, artifactEditTurn, a, "hash", time.Unix(200, 0))
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())

	assert.Equal(t, []artifactEditVersion{{3, e.earlier, 0, -1, "one\ntwo\nthree\n"}}, e.versions(t))
	row, err := e.db.GetAgentAction(id)
	require.NoError(t, err)
	assert.Equal(t, "executing", row.Status)
}

// approved records the call as a pending card (trust ask) the owner approved.
func (e *artifactEditEnv) approved(t *testing.T, args string) int64 {
	t.Helper()
	e.exec(t, `UPDATE tool_trust SET trust = 'ask' WHERE tool = 'artifact_edit'`)
	rc := e.call(t, args)
	require.Equal(t, "pending", rc.Status)
	ok, err := e.db.TransitionAgentAction(rc.ActionID, []string{"pending"}, "approved", "", "")
	require.NoError(t, err)
	require.True(t, ok)
	return rc.ActionID
}

// The process died after the commit and the model repeats the call: nothing
// is applied twice, an insertion (old_text still there) included.
func TestArtifactEdit_RepeatAfterCommit(t *testing.T) {
	for name, text := range map[string]string{"replacement": "TWO", "insertion": "two and a half"} {
		t.Run(name, func(t *testing.T) {
			e := newArtifactEditEnv(t, openDB(t))
			e.applied(t, passageArgs(3, "two", text))
			e.refused(t, passageArgs(3, "two", text), "already applied as v4")
			// The same call with its fields in another order and another reason.
			e.refused(t, fmt.Sprintf(`{"reason":"again","edits":[{"new_text":%q,"old_text":"two"}],"base_version":3,"key":"q4"}`, text), "already applied as v4")

			e.applied(t, passageArgs(4, "one", "one, "+text))
			e.refused(t, passageArgs(4, "one", "one, "+text), "already applied as v4")
			got := e.versions(t)
			require.Len(t, got, 2)
			assert.Equal(t, "one, "+text+"\n"+text+"\nthree\n", got[1].Content)
			assert.Equal(t, 2, got[1].Passages)
		})
	}
}

// An insertion keeps its old_text, so only the fingerprint stops the repeat:
// a field that asks for nothing does not make it another call.
func TestArtifactEdit_RepeatWithAnEmptyField(t *testing.T) {
	t.Run("attributes", func(t *testing.T) {
		e := newArtifactEditEnv(t, openDB(t))
		e.applied(t, passageArgs(3, "two", "TWO"))
		e.applied(t, passageArgs(4, "one", "one, 1"))
		e.refused(t, `{"key":"q4","base_version":4,"edits":[{"old_text":"one","new_text":"one, 1"}],"attributes":{},"reason":"r"}`, "already applied as v4")
		assert.Equal(t, "one, 1\nTWO\nthree\n", e.versions(t)[1].Content)
	})
	t.Run("edits", func(t *testing.T) {
		e := newArtifactEditEnv(t, openDB(t))
		e.applied(t, `{"key":"q4","base_version":3,"title":"New","reason":"r"}`)
		e.refused(t, `{"key":"q4","base_version":3,"title":"New","edits":[],"reason":"r"}`, "already applied as v4")
	})
}

func TestArtifactEdit_LateApproval(t *testing.T) {
	apply := func(t *testing.T, prepare func(e *artifactEditEnv)) (*artifactEditEnv, *db.AgentAction) {
		e := newArtifactEditEnv(t, openDB(t))
		id := e.approved(t, passageArgs(3, "two", "TWO"))
		e.lease(t, "")
		prepare(e)
		row, err := e.reg.Apply(context.Background(), id)
		require.NoError(t, err)
		return e, row
	}
	t.Run("new version under the original answer", func(t *testing.T) {
		e, row := apply(t, func(e *artifactEditEnv) { e.lease(t, "turn-b") })
		require.Equal(t, "applied", row.Status, row.Error)
		assert.Equal(t, artifactEditVersion{4, e.answer, 0, 1, "one\nTWO\nthree\n"}, e.versions(t)[1])
	})
	t.Run("the base moved", func(t *testing.T) {
		e, row := apply(t, func(e *artifactEditEnv) { e.version(t, e.earlier, 4, 1, "owner\n") })
		assert.Equal(t, "failed", row.Status)
		assert.Contains(t, row.Error, "changed since v3, read v4")
		assert.Len(t, e.versions(t), 2)
	})
	t.Run("the answer left the branch", func(t *testing.T) {
		e, row := apply(t, func(e *artifactEditEnv) {
			e.exec(t, `UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, e.earlier, e.conv)
		})
		assert.Equal(t, "failed", row.Status)
		assert.Contains(t, row.Error, "this answer is no longer shown in the chat; ask for the edit again")
		assert.Len(t, e.versions(t), 1)
	})
}

func TestArtifactEdit_InPlaceNeedsRunningAnswer(t *testing.T) {
	e := newArtifactEditEnv(t, openDB(t))
	e.applied(t, passageArgs(3, "two", "TWO"))
	e.lease(t, "turn-b")
	e.applied(t, passageArgs(4, "one", "1"))
	got := e.versions(t)
	require.Len(t, got, 3)
	assert.Equal(t, "one\nTWO\nthree\n", got[1].Content)
	assert.Equal(t, e.answer, got[2].Message)
}

func TestArtifactEdit_InputSchema(t *testing.T) {
	e := newArtifactEditEnv(t, openDB(t))
	for name, args := range map[string]string{
		"unknown field":      `{"key":"q4","base_version":3,"title":"x","reason":"r","content":"all of it"}`,
		"unknown edit field": `{"key":"q4","base_version":3,"edits":[{"old_text":"one","new_text":"1","all":true}],"reason":"r"}`,
		"empty old_text":     passageArgs(3, "", "x"),
		"base_version 0":     passageArgs(0, "one", "1"),
		"no key":             `{"key":"","base_version":3,"title":"x","reason":"r"}`,
		"nothing asked":      `{"key":"q4","base_version":3,"reason":"r"}`,
	} {
		_, err := e.reg.Propose(context.Background(), ArtifactEditTool, json.RawMessage(args), e.binding())
		var ve *ValidationError
		assert.ErrorAs(t, err, &ve, name)
	}
	assert.Len(t, e.versions(t), 1)
	var n int
	require.NoError(t, e.db.QueryRow(`SELECT COUNT(*) FROM agent_actions`).Scan(&n))
	assert.Zero(t, n)
}

// Every full chat lists the tool (AGENT-04), and only a main chat may use it:
// elsewhere the call is refused with no row, so no owner is asked to approve
// an edit that would fail.
func TestArtifactEdit_OtherSurfaces(t *testing.T) {
	const refusal = "artifacts can be edited only in a main chat"
	e := newArtifactEditEnv(t, openDB(t))
	noRow := func(t *testing.T, b Binding) {
		t.Helper()
		_, err := e.reg.Propose(context.Background(), ArtifactEditTool, json.RawMessage(passageArgs(3, "two", "TWO")), b)
		var refused *ValidationError
		if assert.ErrorAs(t, err, &refused) {
			assert.Equal(t, refusal, refused.Error())
		}
		var rows int
		require.NoError(t, e.db.QueryRow(`SELECT COUNT(*) FROM agent_actions`).Scan(&rows))
		assert.Zero(t, rows)
		e.exec(t, `DELETE FROM agent_actions`)
	}
	for _, surface := range []string{"target", AutomationEditorSurface, SurfaceInboxTuning} {
		t.Run(surface, func(t *testing.T) {
			assert.Len(t, e.reg.List(surface), 1)
			b := e.binding()
			b.Surface = surface
			noRow(t, b)
		})
	}
	for _, surface := range []string{SurfaceWatchman, "reaction", InboxSurface, WorkbenchSurface, AutomationSurface} {
		assert.Empty(t, e.reg.List(surface), surface)
	}

	raw, err := os.ReadFile(filepath.Join("testdata", "history_unreadable_context_types.json"))
	require.NoError(t, err)
	var fixture struct {
		ContextTypes []string `json:"context_types"`
	}
	require.NoError(t, json.Unmarshal(raw, &fixture))
	require.NotEmpty(t, fixture.ContextTypes)
	for _, trust := range []Trust{TrustExecute, TrustAsk} {
		require.NoError(t, e.reg.SetTrust(ArtifactEditTool, "main", trust))
		for _, ct := range append(fixture.ContextTypes, "idea", "target", "track", "meeting") {
			t.Run(string(trust)+"/"+ct, func(t *testing.T) {
				e.exec(t, `UPDATE chat_conversations SET context_type = ?, context_id = '1' WHERE id = ?`, ct, e.conv)
				noRow(t, e.binding())
			})
		}
	}
	assert.Len(t, e.versions(t), 1)
}

// The transaction checks the chat again: an edit proposed in a main chat and
// approved after the chat got a context is settled, not written.
func TestArtifactEdit_ContextSetBeforeApply(t *testing.T) {
	e := newArtifactEditEnv(t, openDB(t))
	id := e.approved(t, passageArgs(3, "two", "TWO"))
	e.exec(t, `UPDATE chat_conversations SET context_type = 'idea', context_id = '1' WHERE id = ?`, e.conv)
	row, err := e.reg.Apply(context.Background(), id)
	require.NoError(t, err)
	assert.Equal(t, "failed", row.Status)
	assert.NotEmpty(t, row.DismissedAt)
	assert.Equal(t, "artifacts can be edited only in a main chat", row.Error)
	assert.Len(t, e.versions(t), 1)
}

func TestArtifactEdit_ResultHasNoText(t *testing.T) {
	e := newArtifactEditEnv(t, openDB(t))
	e.exec(t, `UPDATE chat_conversations SET live_slack_since = ? WHERE id = ?`, e.earlier, e.conv)
	got := e.applied(t, passageArgs(3, "two", "SECRET"))
	assert.Equal(t, map[string]any{"key": "q4", "kind": "document", "version": 4.0, "passages": 1.0, "changed_lines": []any{[]any{2.0, 2.0}}}, got)
	var rows string
	require.NoError(t, e.db.QueryRow(`SELECT group_concat(args_json || result_json || error) FROM agent_actions`).Scan(&rows))
	assert.NotContains(t, rows, "SECRET")
	assert.NotContains(t, rows, "two")
}

// The scrub works on a row of the real tool path: it carries its
// conversation, which the scrub asks for. What is left is never applied.
func TestArtifactEdit_ApplyAfterScrub(t *testing.T) {
	for _, status := range []string{"approved", "executing"} {
		t.Run(status, func(t *testing.T) {
			ctx := context.Background()
			e := newArtifactEditEnv(t, openDB(t))
			id := e.approved(t, `{"key":"q4","base_version":3,"title":"New","edits":[{"old_text":"two","new_text":"TWO"}],"reason":"r"}`)
			if status == "executing" {
				ok, err := e.db.ClaimAgentAction(id, []string{"approved"}, "")
				require.NoError(t, err)
				require.True(t, ok)
			}
			row, err := e.db.GetAgentAction(id)
			require.NoError(t, err)
			assert.Equal(t, e.conv, row.ConversationID)
			n, err := e.db.ScrubStrandedArtifactEdits(time.Now().Add(db.StrandedArtifactEditAge + time.Minute))
			require.NoError(t, err)
			assert.EqualValues(t, 1, n)

			if status == "approved" {
				row, err = e.reg.Apply(ctx, id)
				require.NoError(t, err)
				assert.Equal(t, "the text of this edit is gone; ask the chat again", row.Error)
			} else { // actions apply --force
				ok, err := e.db.TransitionAgentAction(id, []string{"executing"}, "failed", "", "reclaimed after an interrupted apply")
				require.NoError(t, err)
				require.True(t, ok)
				_, err = e.reg.Apply(ctx, id)
				require.ErrorIs(t, err, ErrBadTransition)
			}
			row, err = e.db.GetAgentAction(id)
			require.NoError(t, err)
			assert.Equal(t, "failed", row.Status)
			assert.JSONEq(t, `{"key":"q4","base_version":3,"edit_count":1}`, row.ArgsJSON)
			assert.Len(t, e.versions(t), 1)
		})
	}
}

// A refused edit is settled at once: the model repairs it in the same
// answer, so the owner's Inbox and Waiting never count it (APPROVAL-01).
func TestApproval01_RefusedArtifactEditNeverWaits(t *testing.T) {
	e := newArtifactEditEnv(t, openDB(t))
	e.refused(t, passageArgs(3, "zzz", "x"), "edit 1: old_text matches 0 times")
	e.refused(t, passageArgs(2, "two", "x"), "changed since v2, read v3")
	e.refused(t, passageArgs(3, "two", "two"), "nothing to change")
	e.refused(t, `{"key":"q4","base_version":3,"attributes":{"start":"x"},"reason":"r"}`, "has no such attribute; allowed: ")
	e.refused(t, passageArgs(3, "one\ntwo\nthree\n", " "), "cannot be empty")
	e.exec(t, `UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, e.earlier, e.conv)
	e.refused(t, passageArgs(3, "two", "x"), "no longer shown")
	var total, waiting int
	require.NoError(t, e.db.QueryRow(`SELECT COUNT(*) FROM agent_actions`).Scan(&total))
	require.NoError(t, e.db.QueryRow(`SELECT COUNT(*) FROM agent_actions WHERE `+db.AwaitingOwnerClause()).Scan(&waiting))
	assert.Equal(t, 6, total)
	assert.Zero(t, waiting)
	assert.Len(t, e.versions(t), 1)
}

// proposeWith proposes args under b and returns the receipt and the error.
func (e *artifactEditEnv) proposeWith(t *testing.T, args string, b Binding) (Receipt, error) {
	t.Helper()
	return e.reg.Propose(context.Background(), ArtifactEditTool, json.RawMessage(args), b)
}

func (e *artifactEditEnv) turnOfLastRow(t *testing.T) string {
	t.Helper()
	var turn string
	require.NoError(t, e.db.QueryRow(`SELECT turn_id FROM agent_actions ORDER BY id DESC LIMIT 1`).Scan(&turn))
	return turn
}

// A live chat carries the running turn only through TurnIDFunc (a warm
// `ai session`, `mcp --chat --turn-file`): TurnID is empty there.
func TestArtifactEdit_TurnFromTurnIDFuncOnly(t *testing.T) {
	e := newArtifactEditEnv(t, openDB(t))
	b := Binding{Surface: "main", ConversationID: e.conv, TurnIDFunc: func() string { return artifactEditTurn }}
	rc, err := e.proposeWith(t, passageArgs(3, "two", "TWO"), b)
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	got := e.versions(t)
	require.Len(t, got, 2)
	assert.Equal(t, 4, got[1].Version)
	assert.Equal(t, e.answer, got[1].Message)
	assert.Equal(t, artifactEditTurn, e.turnOfLastRow(t))
}

// The running turn wins over a stale static TurnID, in the check and in the row.
func TestArtifactEdit_TurnIDFuncBeatsStaleTurnID(t *testing.T) {
	e := newArtifactEditEnv(t, openDB(t))
	b := Binding{Surface: "main", ConversationID: e.conv, TurnID: "turn-stale", TurnIDFunc: func() string { return artifactEditTurn }}
	rc, err := e.proposeWith(t, passageArgs(3, "two", "TWO"), b)
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, artifactEditTurn, e.turnOfLastRow(t))
	got := e.versions(t)
	require.Len(t, got, 2)
	assert.Equal(t, e.answer, got[1].Message)
}

// No turn (the turn file is gone or unreadable): refused, nothing written.
func TestArtifactEdit_EmptyTurnIDFuncRefused(t *testing.T) {
	e := newArtifactEditEnv(t, openDB(t))
	b := Binding{Surface: "main", ConversationID: e.conv, TurnID: artifactEditTurn, TurnIDFunc: func() string { return "" }}
	_, err := e.proposeWith(t, passageArgs(3, "two", "TWO"), b)
	var refused *ValidationError
	require.ErrorAs(t, err, &refused)
	var rows int
	require.NoError(t, e.db.QueryRow(`SELECT COUNT(*) FROM agent_actions`).Scan(&rows))
	assert.Zero(t, rows)
	assert.Len(t, e.versions(t), 1)
}

// One Binding over many turns: each proposal reads the turn that runs then.
func TestArtifactEdit_TurnChangesBetweenProposals(t *testing.T) {
	e := newArtifactEditEnv(t, openDB(t))
	turn := artifactEditTurn
	b := Binding{Surface: "main", ConversationID: e.conv, TurnIDFunc: func() string { return turn }}
	rc, err := e.proposeWith(t, passageArgs(3, "two", "TWO"), b)
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)

	e.exec(t, `UPDATE chat_messages SET status = 'complete' WHERE id = ?`, e.answer)
	next := e.addAnswer(t, "turn-b")
	e.lease(t, "turn-b")
	turn = "turn-b"
	rc, err = e.proposeWith(t, passageArgs(4, "one", "1"), b)
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, "turn-b", e.turnOfLastRow(t))
	got := e.versions(t)
	require.Len(t, got, 3)
	assert.Equal(t, next, got[2].Message)
}

// addAnswer adds a running assistant answer of turn after the current leaf.
func (e *artifactEditEnv) addAnswer(t *testing.T, turn string) int64 {
	t.Helper()
	var leaf int64
	require.NoError(t, e.db.QueryRow(`SELECT active_leaf_message_id FROM chat_conversations WHERE id = ?`, e.conv).Scan(&leaf))
	res, err := e.db.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, parent_id, turn_id, status)
		SELECT conversation_id, 'assistant', '', created_at, id, ?, 'partial' FROM chat_messages WHERE id = ?`, turn, leaf)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	e.exec(t, `UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, id, e.conv)
	return id
}

// One proposal reads the running turn once: the check, the row and Execute
// share that read, even if the turn file changes under it.
func TestArtifactEdit_TurnReadOncePerProposal(t *testing.T) {
	e := newArtifactEditEnv(t, openDB(t))
	next := e.addAnswer(t, "turn-b")
	e.lease(t, "turn-b")
	e.exec(t, `UPDATE chat_messages SET status = 'partial' WHERE id = ?`, next)
	// The first read names turn-a, every later one the running turn-b.
	calls := 0
	b := Binding{Surface: "main", ConversationID: e.conv, TurnIDFunc: func() string {
		calls++
		if calls == 1 {
			return artifactEditTurn
		}
		return "turn-b"
	}}
	rc, err := e.proposeWith(t, passageArgs(3, "two", "TWO"), b)
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, 1, calls, "one read of the turn per Propose")
	assert.Equal(t, artifactEditTurn, e.turnOfLastRow(t))
	got := e.versions(t)
	require.Len(t, got, 2)
	assert.Equal(t, e.answer, got[1].Message)
}
