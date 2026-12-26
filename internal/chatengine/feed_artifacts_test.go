package chatengine

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCurrentChatArtifact_Branches: after a regenerated answer the feed
// carries the artifacts of the answer shown, with their content.
func TestCurrentChatArtifact_Branches(t *testing.T) {
	d := openDB(t)
	conv := newConversation(t, d)
	ins := func(parent any, role string) int64 {
		res, err := d.Exec(`INSERT INTO chat_messages (conversation_id, parent_id, role, text, created_at) VALUES (?, ?, ?, 'x', 1)`, conv, parent, role)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	question := ins(nil, "user")
	first, second := ins(question, "assistant"), ins(question, "assistant")
	for _, a := range []struct {
		message int64
		key     string
		version int
	}{{first, "plan", 1}, {first, "table", 1}, {second, "plan", 2}, {second, "notes", 1}} {
		_, err := d.Exec(`INSERT INTO chat_artifacts (conversation_id, message_id, artifact_key, version, kind, title, content, created_at)
			VALUES (?, ?, ?, ?, 'document', 'T', ?, 1)`, conv, a.message, a.key, a.version, fmt.Sprintf("%s body %d", a.key, a.version))
		require.NoError(t, err)
	}
	shown := func(leaf int64) []string {
		_, err := d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, leaf, conv)
		require.NoError(t, err)
		f, err := ReadFeed(context.Background(), d, conv, 0, time.Unix(10, 0), nil)
		require.NoError(t, err)
		var out []string
		for _, a := range f.Artifacts {
			require.NotNil(t, a.Content)
			out = append(out, fmt.Sprintf("%s v%d: %s", a.Key, a.Version, *a.Content))
		}
		return out
	}
	assert.Equal(t, []string{"plan v1: plan body 1", "table v1: table body 1"}, shown(first))
	assert.Equal(t, []string{"plan v2: plan body 2", "notes v1: notes body 1"}, shown(second))
}
