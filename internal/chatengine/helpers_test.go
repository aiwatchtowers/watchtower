package chatengine

import (
	"context"
	"os"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
)

// interruptedHelpers is what the translator makes of a recorded turn cut
// while both its helpers run, the CLI's own "stopped" notices included; the
// turn's end is the fake session's.
func interruptedHelpers(t *testing.T) []chat.Event {
	t.Helper()
	raw, err := os.ReadFile("../chat/testdata/claude_helpers.ndjson")
	require.NoError(t, err)
	tr := chat.NewClaudeTranslator(func() string { return "t" })
	var out []chat.Event
	feed := func(line string) {
		evs, err := tr.Feed([]byte(line))
		require.NoError(t, err)
		for _, e := range evs {
			if strings.HasPrefix(e.Type, "helper_") {
				out = append(out, e)
			}
		}
	}
	for line := range strings.Lines(string(raw)) {
		if strings.Contains(line, `"type":"tool_result"`) {
			break // both helpers have an open step here
		}
		feed(line)
	}
	tr.MarkInterrupted()
	for _, id := range []string{"01", "02"} {
		feed(`{"type":"system","subtype":"task_notification","task_id":"atask` + id + `","tool_use_id":"toolu_fake` + id + `","status":"stopped","summary":""}`)
	}
	feed(`{"type":"result","subtype":"error_during_execution","is_error":true,"session_id":"s"}`)
	return out
}

// TestChatengine_TranslatedHelpersOfAnInterruptedTurn: an interrupt looks the
// same to the translator whoever asked for it, so the store decides by the
// owner's recorded Stop: without one the helpers failed with the chat.
func TestChatengine_TranslatedHelpersOfAnInterruptedTurn(t *testing.T) {
	for name, tc := range map[string]struct {
		stop           bool
		status, reason string
	}{
		"engine closes": {false, "failed", "the chat stopped before it finished"},
		"owner's stop":  {true, "stopped", ""},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := newRig(t, fakeOpts{block: true, closeInterrupts: true, events: interruptedHelpers(t)})
				st := g.send(t, newConversation(t, g.d), "q", nil)
				synctest.Wait()
				if tc.stop {
					ok, err := g.r.Cancel(st.ConversationID, st.TurnID)
					require.NoError(t, err)
					require.True(t, ok)
					synctest.Wait()
				} else {
					require.NoError(t, g.r.Close(context.Background()))
				}
				rows, err := g.d.Query(`SELECT h.status, h.error, h.description,
					(SELECT COUNT(*) FROM chat_turn_helper_events e WHERE e.helper_id = h.id AND e.kind = 'tool' AND e.ended_at IS NULL)
					FROM chat_turn_helpers h WHERE h.message_id = ? ORDER BY h.id`, st.AssistantMessageID)
				require.NoError(t, err)
				defer rows.Close()
				var names []string
				for rows.Next() {
					var status, reason, description string
					var open int
					require.NoError(t, rows.Scan(&status, &reason, &description, &open))
					assert.Equal(t, tc.status, status)
					assert.Equal(t, tc.reason, reason)
					assert.Zero(t, open, "no step left running")
					names = append(names, description)
				}
				require.NoError(t, rows.Err())
				assert.Equal(t, []string{"Read shipping note", "Read lid price"}, names)
			})
		})
	}
}
