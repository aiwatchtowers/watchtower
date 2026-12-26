package memory

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// TestIngestChatStatements_LocalTurnsStayOut: while a source is kept on this
// Mac a statement made to the local model is not staged for the belief pass, a
// cloud call.
func TestIngestChatStatements_LocalTurnsStayOut(t *testing.T) {
	v, d := newTestVault(t), newTestDB(t)
	seedWorkspaceRow(t, d)
	writeAndIndex(t, v, d, bareEntity("ent_00000000000000000000000001", "C1GEN"))
	sitID := seedSituationForChannel(t, d, "C1GEN", "U2BOB")
	conv := seedChatConversation(t, d, "situation", fmt.Sprintf("%d", sitID))
	seedChatMessage(t, d, conv, "user", "cloud statement", 1720000000.0)
	seedChatMessage(t, d, conv, "assistant", "cloud answer", 1720000001.0)
	seedChatMessage(t, d, conv, "user", "local statement", 1720000002.0)
	seedChatMessage(t, d, conv, "assistant", "local answer", 1720000003.0)
	_, err := d.Exec(`UPDATE chat_messages SET provider = CASE text WHEN 'local answer' THEN 'ollama' ELSE 'claude' END
		WHERE role = 'assistant'`)
	require.NoError(t, err)
	p := NewPipeline(d, v, &fakeGen{}, chatIngestConfig(), t.Logf)

	t.Cleanup(func() { db.LeaveOutLocalTurns = nil })
	for ticked, want := range map[bool][]string{
		true:  {"cloud statement"},
		false: {"cloud statement", "local statement"},
	} {
		db.LeaveOutLocalTurns = func() bool { return ticked }
		staged, _, err := p.ingestChatStatements(0, []string{"situation"})
		require.NoError(t, err)
		require.NotNil(t, staged)
		var got []string
		for _, s := range staged.statements {
			got = append(got, s.text)
		}
		assert.Equal(t, want, got, "ticked=%v", ticked)
	}
}
