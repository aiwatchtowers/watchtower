package agentlog

import (
	"encoding/json"
	"maps"
	"testing"

	"github.com/stretchr/testify/require"
)

// Claude transcript lines the scanner tests write to disk; the parser tests
// that share them live with the parser in internal/harness/claude.

func line(t *testing.T, m map[string]any) string {
	t.Helper()
	b, err := json.Marshal(m)
	require.NoError(t, err)
	return string(b) + "\n"
}

func assistant(sid, uuid, msgID, req string, out int64, content ...map[string]any) map[string]any {
	if content == nil {
		content = []map[string]any{{"type": "text", "text": "SENTINEL-REPLY"}}
	}
	return map[string]any{"type": "assistant", "sessionId": sid, "uuid": uuid, "parentUuid": "p-" + uuid,
		"timestamp": "2026-10-01T10:00:00.000Z", "cwd": "/w/app", "gitBranch": "main", "requestId": req,
		"message": map[string]any{"id": msgID, "model": "claude-opus-5-5", "role": "assistant", "content": content,
			"usage": map[string]any{"input_tokens": 10, "output_tokens": out, "cache_read_input_tokens": 100,
				"cache_creation_input_tokens": 50, "speed": "standard", "service_tier": "standard",
				"cache_creation": map[string]any{"ephemeral_5m_input_tokens": 20, "ephemeral_1h_input_tokens": 30}}}}
}

func toolUse(id, name string, input map[string]any) map[string]any {
	return map[string]any{"type": "tool_use", "id": id, "name": name, "input": input}
}

func toolResultLine(t *testing.T, sid, uuid, id, content string, isErr bool, extra map[string]any) string {
	m := map[string]any{"type": "user", "sessionId": sid, "uuid": uuid, "timestamp": "2026-10-01T10:00:03.000Z",
		"message": map[string]any{"role": "user", "content": []map[string]any{{"type": "tool_result", "tool_use_id": id, "content": content, "is_error": isErr}}}}
	maps.Copy(m, extra)
	return line(t, m)
}
