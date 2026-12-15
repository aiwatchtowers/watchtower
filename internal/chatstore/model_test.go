package chatstore

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/policy/policytest"
	"watchtower/internal/tower/api"
)

// TestChatSetModel_AutoAndToolRuntimesOnly: a Watchman goal chat takes ""
// as Auto (provider and model NULL) and refuses a provider that runs no
// child; a code-question chat still refuses "" (#3014 D-M1).
func TestChatSetModel_AutoAndToolRuntimesOnly(t *testing.T) {
	tw, d, _ := chatTower(t)
	_, err := d.Exec(`INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at)
		VALUES (1, 'G', 'watchman_goal', '7', 1, 1), (2, 'Q', 'code_question', '1:a.go:3', 1, 1)`)
	require.NoError(t, err)
	set := func(id, params string) api.Response {
		return callChat(t, tw, "chat.set_model", id, json.RawMessage(params), "socket")
	}

	resp := set("p1", `{"conversation_id":1,"provider":"codex","model":"gpt-x"}`)
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	assert.Equal(t, [][]any{{"codex", "gpt-x"}}, rowsOf(t, d, `SELECT provider, model FROM chat_conversations WHERE id = 1`))

	resp = set("p2", `{"conversation_id":1,"provider":"","model":"gpt-x"}`)
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	assert.Equal(t, [][]any{{nil, nil}}, rowsOf(t, d, `SELECT provider, model FROM chat_conversations WHERE id = 1`))

	resp = set("p3", `{"conversation_id":1,"provider":"ollama"}`)
	require.Equal(t, api.StatusRefused, resp.Status)
	assert.Equal(t, api.CodeUnsupported, resp.Refusal.Code)
	assert.Equal(t, [][]any{{nil, nil}}, rowsOf(t, d, `SELECT provider, model FROM chat_conversations WHERE id = 1`))

	resp = set("p4", `{"conversation_id":2,"provider":""}`)
	require.Equal(t, api.StatusRefused, resp.Status)
	assert.Equal(t, api.CodeUnsupported, resp.Refusal.Code)

	resp = set("p5", `{"conversation_id":2,"provider":"ollama"}`)
	require.Equal(t, api.StatusOK, resp.Status, "a code-question chat keeps any registered provider")

	resp = set("p6", `{"conversation_id":9,"provider":""}`)
	require.Equal(t, api.StatusRefused, resp.Status)
	assert.Equal(t, api.CodeNotFound, resp.Refusal.Code)
}

// TestReadModelPick: a Watchman chat's pick; a pick no longer offered is
// Dropped (its turn runs Auto); Auto, another chat and a gone one read zero.
func TestReadModelPick(t *testing.T) {
	d := openDB(t)
	_, err := d.Exec(`INSERT INTO chat_conversations (id, title, context_type, context_id, provider, model, created_at, updated_at) VALUES
		(1, 'G', 'watchman_goal', '7', 'codex', 'gpt-x', 1, 1),
		(2, 'G', 'watchman_goal', '8', NULL, '', 1, 1),
		(3, 'G', 'watchman_goal', '9', 'ollama', 'llama', 1, 1),
		(4, 'Q', 'code_question', '1:a.go:3', 'codex', NULL, 1, 1)`)
	require.NoError(t, err)
	ctx := context.Background()
	for conv, want := range map[int64]ModelPick{
		1:  {Provider: "codex", Model: "gpt-x"},
		2:  {},
		3:  {Dropped: "ollama"},
		4:  {},
		99: {},
	} {
		pick, err := ReadModelPick(ctx, d, conv)
		require.NoError(t, err)
		assert.Equal(t, want, pick, "chat %d", conv)
	}
}

// TestReadModelPick_PolicyDropsThePickButKeepsIt: a pick of a provider the
// policy forbids runs Auto (POLICY-03: tightening stops the forbidden
// provider) and the stored columns stay; lifting the policy brings the pick
// back.
func TestReadModelPick_PolicyDropsThePickButKeepsIt(t *testing.T) {
	d := openDB(t)
	_, err := d.Exec(`INSERT INTO chat_conversations (id, title, context_type, context_id, provider, model, created_at, updated_at)
		VALUES (1, 'G', 'watchman_goal', '7', 'codex', 'gpt-x', 1, 1)`)
	require.NoError(t, err)
	ctx := context.Background()

	policytest.Set(t, map[string]any{"AllowedAIProviders": []any{"claude"}})
	pick, err := ReadModelPick(ctx, d, 1)
	require.NoError(t, err)
	assert.Equal(t, ModelPick{Dropped: "codex"}, pick)
	assert.Equal(t, [][]any{{"codex", "gpt-x"}}, rowsOf(t, d, `SELECT provider, model FROM chat_conversations WHERE id = 1`),
		"tightening never rewrites the pick")

	policytest.Set(t, nil)
	pick, err = ReadModelPick(ctx, d, 1)
	require.NoError(t, err)
	assert.Equal(t, ModelPick{Provider: "codex", Model: "gpt-x"}, pick)
}

// TestChatPick_ModelIDBoundedAndChatNewChecked: every Mac writer refuses a
// model id past MaxModelIDBytes, and chat.new checks a Watchman chat's pick
// as chat.set_model does (#3014).
func TestChatPick_ModelIDBoundedAndChatNewChecked(t *testing.T) {
	tw, d, _ := chatTower(t)
	_, err := d.Exec(`INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at)
		VALUES (1, 'G', 'watchman_goal', '7', 1, 1)`)
	require.NoError(t, err)
	long := strings.Repeat("m", MaxModelIDBytes+1)

	resp := callChat(t, tw, "chat.set_model", "s1",
		json.RawMessage(`{"conversation_id":1,"provider":"codex","model":"`+long+`"}`), "socket")
	require.Equal(t, api.StatusRefused, resp.Status)
	assert.Equal(t, api.CodeUnsupported, resp.Refusal.Code)
	resp = callChat(t, tw, "chat.set_model", "s2",
		json.RawMessage(`{"conversation_id":1,"provider":"codex","model":"`+long[1:]+`"}`), "socket")
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)

	newChat := func(id, ctxID, routing string) api.Response {
		return callChat(t, tw, "chat.new", id, json.RawMessage(`{"context":{"type":"watchman_goal","id":"`+ctxID+`"},"routing":`+routing+`}`), "socket")
	}
	for i, routing := range []string{
		`{"automatic":false,"provider":"ollama"}`,
		`{"automatic":false,"provider":"codex","model":"` + long + `"}`,
	} {
		resp = newChat(fmt.Sprintf("n%d", i), "8", routing)
		require.Equal(t, api.StatusRefused, resp.Status, routing)
		assert.Equal(t, api.CodeUnsupported, resp.Refusal.Code, routing)
	}
	assert.Equal(t, [][]any{{1.0}}, rowsOf(t, d, `SELECT COUNT(*) FROM chat_conversations`), "a refused chat.new writes nothing")

	resp = newChat("n9", "9", `{"automatic":false,"provider":"codex","model":"gpt-x"}`)
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	assert.Equal(t, [][]any{{"codex", "gpt-x"}}, rowsOf(t, d, `SELECT provider, model FROM chat_conversations WHERE context_id = '9'`))

	// The bound is the Watchman pick's only: any other chat takes a long id.
	resp = callChat(t, tw, "chat.new", "t1",
		json.RawMessage(`{"context":{"type":"target","id":"5"},"routing":{"automatic":false,"provider":"codex","model":"`+long+`"}}`), "socket")
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	assert.Equal(t, [][]any{{long}}, rowsOf(t, d, `SELECT model FROM chat_conversations WHERE context_type = 'target'`))
	_, err = d.Exec(`INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at)
		VALUES (50, 'T', 'target', '6', 1, 1)`)
	require.NoError(t, err)
	resp = callChat(t, tw, "chat.set_model", "t2",
		json.RawMessage(`{"conversation_id":50,"provider":"codex","model":"`+long+`"}`), "socket")
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	assert.Equal(t, [][]any{{long}}, rowsOf(t, d, `SELECT model FROM chat_conversations WHERE id = 50`))
}
