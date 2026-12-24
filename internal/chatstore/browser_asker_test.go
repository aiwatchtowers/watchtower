package chatstore

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentbrowser"
	"watchtower/internal/browserwire/wiretest"
	"watchtower/internal/db"
)

// The browser's card is filed by the chat's MCP server, another process than
// the hub that stores the helpers. Whatever ends the helper's call, or the
// host under it, the card that still waits keeps the name and the helper's
// row says no more that it waits; nor does the same turn told again.
func TestTurn_HelperAskingForTheBrowser(t *testing.T) {
	const reason = "read the acme docs"
	for name, end := range map[string]func(t *testing.T, d *db.DB, s *Store, turn *Turn, st Started){
		"its call ends": func(t *testing.T, _ *db.DB, _ *Store, turn *Turn, st Started) {
			applyAll(t, turn, helperToolEnd(st.TurnID, "h2", "call-2", false, ""))
		},
		"the helper ends": func(t *testing.T, _ *db.DB, _ *Store, turn *Turn, st Started) {
			applyAll(t, turn, helperEnd(st.TurnID, "h2", "failed", "", "stopped"))
		},
		"the answer ends": func(t *testing.T, _ *db.DB, _ *Store, turn *Turn, _ Started) {
			require.NoError(t, turn.Finalize(StatusPartial, nil))
		},
		"the host restarts": func(t *testing.T, d *db.DB, s *Store, _ *Turn, st Started) {
			_, err := d.MarkChatTurnSessionLost(st.ConversationID, st.TurnID, time.Unix(9, 0))
			require.NoError(t, err)
			// The next host is told the turn from its start.
			applyAll(t, s.Turn(st), helperStart(st.TurnID, "h2"), helperTool(st.TurnID, "h2", "call-2", "browser_request"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			d, s, _ := newStore(t)
			st := send(t, s, newConversation(t, d), "q")
			turn := s.Turn(st)
			second := helperStart(st.TurnID, "h2")
			second.Description = "Compare the prices"
			applyAll(t, turn, helperStart(st.TurnID, "h1"), second,
				helperTool(st.TurnID, "h1", "call-1", "search_knowledge"), helperTool(st.TurnID, "h2", "call-2", "browser_request"))
			waiting := func(helper string) bool {
				steps := readHelperEvents(t, d, st.AssistantMessageID, helper)
				require.Len(t, steps, 1)
				return steps[0].Waiting
			}
			card := func() (status, reason string) {
				require.NoError(t, d.QueryRow(`SELECT status, reason FROM agent_actions WHERE tool = ?`, db.BrowserGrantCardTool).Scan(&status, &reason))
				return status, reason
			}

			now, looked := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC), false
			desk := wiretest.New(t, "inst-a")
			_, err := agentbrowser.Request(context.Background(), agentbrowser.RequestDeps{
				Deps:     agentbrowser.Deps{DB: d, Dial: desk.Dial, Now: func() time.Time { return now }},
				ChatWait: 3 * time.Second,
				Clock: func(ctx context.Context, by time.Duration) error {
					now = now.Add(by)
					if looked {
						return ctx.Err()
					}
					looked = true
					assert.True(t, waiting("h2"))
					assert.False(t, waiting("h1"), "the other helper")
					end(t, d, s, turn, st)
					status, shown := card()
					assert.Equal(t, "pending", status)
					assert.Equal(t, reason+"\nAsked by: Compare the prices", shown)
					assert.False(t, waiting("h2"))
					return ctx.Err()
				},
				Chat: agentbrowser.CardChat{Surface: "main", TurnID: st.TurnID, ToolUseID: "call-2",
					WithAsker: func(r, description string) string { return r + "\nAsked by: " + description }},
			}, fmt.Sprintf("chat:%d", st.ConversationID), []string{"example.com"}, reason)
			require.NoError(t, err)
			assert.True(t, looked)
			status, shown := card()
			assert.Equal(t, "failed", status, "nobody answered")
			assert.Equal(t, reason+"\nAsked by: Compare the prices", shown)
			assert.False(t, waiting("h2"))
		})
	}
}
