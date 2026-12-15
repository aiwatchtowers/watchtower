package chatstore

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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

// TestEffectiveProvider: a Watchman chat's pick, else the configured
// provider (Auto, a dropped pick, another chat, a gone one).
func TestEffectiveProvider(t *testing.T) {
	d := openDB(t)
	_, err := d.Exec(`INSERT INTO chat_conversations (id, title, context_type, context_id, provider, model, created_at, updated_at) VALUES
		(1, 'G', 'watchman_goal', '7', 'codex', 'gpt-x', 1, 1),
		(2, 'G', 'watchman_goal', '8', NULL, '', 1, 1),
		(3, 'G', 'watchman_goal', '9', 'ollama', 'llama', 1, 1),
		(4, 'Q', 'code_question', '1:a.go:3', 'codex', NULL, 1, 1)`)
	require.NoError(t, err)
	ctx := context.Background()
	assert.Equal(t, "codex", EffectiveProvider(ctx, d, 1, "claude"))
	assert.Equal(t, "claude", EffectiveProvider(ctx, d, 2, "claude"))
	assert.Equal(t, "claude", EffectiveProvider(ctx, d, 3, "claude"), "a pick no longer offered runs Auto")
	assert.Equal(t, "claude", EffectiveProvider(ctx, d, 4, "claude"), "only a Watchman chat picks")
	assert.Equal(t, "claude", EffectiveProvider(ctx, d, 99, "claude"))

	pick, err := ReadModelPick(ctx, d, 3)
	require.NoError(t, err)
	assert.Equal(t, ModelPick{Dropped: "ollama"}, pick)
	pick, err = ReadModelPick(ctx, d, 1)
	require.NoError(t, err)
	assert.Equal(t, ModelPick{Provider: "codex", Model: "gpt-x"}, pick)
}
