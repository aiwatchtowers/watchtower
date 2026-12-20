package chatstore

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFinalize_DoesNotReplaceCommentedOrKeptVersion: the full text at the end
// of an answer makes the next version when the answer's own version is
// commented on or kept, and replaces it otherwise, whichever branch the owner
// looks at by then. Either way the row is no longer an edit's.
func TestFinalize_DoesNotReplaceCommentedOrKeptVersion(t *testing.T) {
	for name, tc := range map[string]struct {
		change  string
		sibling bool // another answer to the question is shown when this one ends
		want    []string
	}{
		"nothing on it":                         {want: []string{"v1: full text"}},
		"nothing on it, a sibling branch shown": {sibling: true, want: []string{"v1: full text"}},
		"commented on": {
			change: `INSERT INTO chat_artifact_comments (conversation_id, artifact_key, artifact_version, body, anchor_quote, created_at) VALUES (?1, 'plan', 1, 'b', 'edited', 1)`,
			want:   []string{"v1: edited", "v2: full text"},
		},
		"kept": {
			change: `INSERT INTO chat_knowledge_artifacts (conversation_id, artifact_key, version, kept_at) VALUES (?1, 'plan', 1, '2026-01-01T00:00:00Z')`,
			want:   []string{"v1: edited", "v2: full text"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			d, s, _ := newStore(t)
			conv := newConversation(t, d)
			st := send(t, s, conv, "q")
			turn := s.Turn(st)
			_, err := d.Exec(`INSERT INTO chat_artifacts (conversation_id, message_id, artifact_key, version, kind, content, created_at, edit_passages, edit_request)
				VALUES (?, ?, 'plan', 1, 'document', 'edited', 1, 2, 'abc')`, conv, st.AssistantMessageID)
			require.NoError(t, err)
			if tc.change != "" {
				_, err = d.Exec(tc.change, conv)
				require.NoError(t, err)
			}
			if tc.sibling {
				res, err := d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, status, created_at, parent_id)
					SELECT conversation_id, 'assistant', 'other', 'complete', 1, parent_id FROM chat_messages WHERE id = ?`, st.AssistantMessageID)
				require.NoError(t, err)
				sibling, err := res.LastInsertId()
				require.NoError(t, err)
				_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, sibling, conv)
				require.NoError(t, err)
			}
			require.NoError(t, turn.Apply(deltaEv(st.TurnID, ":::artifact key=\"plan\" kind=\"document\" title=\"Plan\"\nfull text\n:::")))
			require.NoError(t, turn.Finalize(StatusComplete, nil))

			rows, err := d.Query(`SELECT version, content, edit_passages IS NULL AND edit_request IS NULL FROM chat_artifacts WHERE conversation_id = ? ORDER BY version`, conv)
			require.NoError(t, err)
			defer rows.Close()
			var got []string
			for rows.Next() {
				var version int
				var content string
				var noEdit bool
				require.NoError(t, rows.Scan(&version, &content, &noEdit))
				got = append(got, fmt.Sprintf("v%d: %s", version, content))
				assert.Equal(t, content == "full text", noEdit, content)
			}
			require.NoError(t, rows.Err())
			assert.Equal(t, tc.want, got)
		})
	}
}
