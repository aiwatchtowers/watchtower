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
	"watchtower/internal/chatstore"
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

// TestChatengine_AWaitingHelpersCall: a helper's approval shows on the
// helper's step and never in the answer, also when the wait comes before the
// call's own line and does not say whose it is. Whatever ends the turn — the
// owner's Stop, the host closing, the next engine after a lost one — clears
// every wait.
func TestChatengine_AWaitingHelpersCall(t *testing.T) {
	stop := func(t *testing.T, g *rig, st chatstore.Started) {
		ok, err := g.r.Cancel(st.ConversationID, st.TurnID)
		require.NoError(t, err)
		require.True(t, ok)
		synctest.Wait()
	}
	closeEngine := func(t *testing.T, g *rig, _ chatstore.Started) {
		require.NoError(t, g.r.Close(context.Background()))
	}
	for name, tc := range map[string]struct {
		opts   fakeOpts
		end    func(*testing.T, *rig, chatstore.Started)
		status string
	}{
		"owner's stop": {fakeOpts{}, stop, "stopped"},
		"host closes":  {fakeOpts{closeInterrupts: true}, closeEngine, "failed"},
		"engine restarts": {fakeOpts{}, func(t *testing.T, g *rig, st chatstore.Started) {
			closeEngine(t, g, st)
			require.NoError(t, g.newEngine().Start(context.Background()))
		}, "failed"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := func(h, call string) chat.Event {
					return chat.Event{Type: chat.EventHelperToolStart, HelperID: h, ID: call, Name: "Gmail:send"}
				}
				wait := func(typ, h, call string) chat.Event {
					return chat.Event{Type: typ, HelperID: h, ID: call, ActionID: 41, Message: chat.ToolWaitMessage}
				}
				tc.opts.block = true
				tc.opts.events = []chat.Event{
					{Type: chat.EventHelperStart, HelperID: "h1"}, {Type: chat.EventHelperStart, HelperID: "h2"},
					wait(chat.EventToolWait, "", "a"), start("h1", "a"), // whose it is comes after the wait
					start("h2", "b"), wait(chat.EventToolWait, "", "b"),
					wait(chat.EventHelperToolWait, "h2", "c"), start("h2", "c"),
				}
				g := newRig(t, tc.opts)
				st := g.send(t, newConversation(t, g.d), "q", nil)
				synctest.Wait()
				count := func(query string) (n int) {
					require.NoError(t, g.d.QueryRow(query, st.AssistantMessageID).Scan(&n))
					return n
				}
				const inAnswer = `SELECT COUNT(*) FROM chat_turn_steps WHERE message_id = ?`
				const waiting = `SELECT COUNT(*) FROM chat_turn_helper_events e JOIN chat_turn_helpers h ON h.id = e.helper_id
					WHERE h.message_id = ? AND e.waiting = 1`
				assert.Zero(t, count(inAnswer), "no orphan step in the answer")
				assert.Equal(t, 3, count(waiting))

				tc.end(t, g, st)
				assert.Zero(t, count(inAnswer))
				assert.Zero(t, count(waiting), "no step still waits")
				assert.Equal(t, 2, count(`SELECT COUNT(*) FROM chat_turn_helpers WHERE message_id = ? AND status = '`+tc.status+`'`))
			})
		})
	}
}
