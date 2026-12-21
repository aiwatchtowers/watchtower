package delivery

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionmsg"
)

// TestOrchestratorMessage_QueuedWhileOwnerTypes: the chat's line waits
// while the owner has text in the session's prompt and is typed once the
// prompt is empty — never over the owner's draft.
func TestOrchestratorMessage_QueuedWhileOwnerTypes(t *testing.T) {
	w := newWorld(t)
	to := w.session(t, "Worker", "waiting", 0)
	w.port.setRun(to, runStart, true)
	live := func(_ context.Context, id int64) (bool, error) { return id == to, nil }
	id, state, err := sessionmsg.SendFromOwnerChat(t.Context(), w.d, live, w.wb, to, "run the billing tests", sessionmsg.Goal{})
	require.NoError(t, err)
	assert.Equal(t, sessionmsg.StateQueued, state)

	w.port.outcomes = []handlers.DeliverResult{{Outcome: handlers.DeliverHeld, Reason: "prompt_has_text"}}
	w.del.Tick(t.Context())
	assert.Equal(t, "queued", w.row(t, id).state, "the owner's draft holds the line")

	w.del.Tick(t.Context())
	require.Len(t, w.port.deliveries(), 2)
	assert.Equal(t, "delivered", w.row(t, id).state)
	assert.Equal(t, sessionmsg.OwnerChatHeader+"\nrun the billing tests", w.port.deliveries()[1].Text)
}

// A failed delivery of the chat's line queues no failure line: the row has
// no sender to tell.
func TestOrchestratorMessage_FailureTellsNobody(t *testing.T) {
	w := newWorld(t)
	to := w.session(t, "Worker", "waiting", 0)
	w.port.setRun(to, runStart, true)
	live := func(_ context.Context, id int64) (bool, error) { return id == to, nil }
	id, _, err := sessionmsg.SendFromOwnerChat(t.Context(), w.d, live, w.wb, to, "hi", sessionmsg.Goal{})
	require.NoError(t, err)
	w.port.outcomes = []handlers.DeliverResult{{Outcome: handlers.DeliverNoSession}}
	w.del.Tick(t.Context())
	assert.Equal(t, row{state: "failed", reason: "not_running"}, w.row(t, id))
	queued, err := w.d.QueuedSessionMessages(t.Context())
	require.NoError(t, err)
	assert.Empty(t, queued, "no failure line is queued for a chat message")
}
