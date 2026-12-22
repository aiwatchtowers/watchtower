package agentbrowser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// answering gives a's chat a running answer.
func (a *asker) answering(t *testing.T) (message int64) {
	t.Helper()
	require.NoError(t, a.d.QueryRow(`INSERT INTO chat_messages (conversation_id, role, text, status, turn_id, created_at)
		VALUES (?, 'assistant', '', 'partial', 'turn-1', 1) RETURNING id`, a.conv).Scan(&message))
	return message
}

// helper starts a helper of message that made call.
func (a *asker) helper(t *testing.T, message int64, seq int, description, call string) {
	t.Helper()
	var id int64
	require.NoError(t, a.d.QueryRow(`INSERT INTO chat_turn_helpers (message_id, seq, tool_id, description, started_at)
		VALUES (?, ?, ?, ?, 1) RETURNING id`, message, seq, "task-"+call, description).Scan(&id))
	_, err := a.d.Exec(`INSERT INTO chat_turn_helper_events (helper_id, seq, event_key, kind, name, started_at)
		VALUES (?, 1, ?, 'tool', 'browser_request', 1)`, id, call)
	require.NoError(t, err)
}

func (a *asker) waiting(t *testing.T) string {
	t.Helper()
	var keys string
	require.NoError(t, a.d.QueryRow(`SELECT COALESCE(GROUP_CONCAT(event_key), '') FROM
		(SELECT event_key FROM chat_turn_helper_events WHERE waiting = 1 ORDER BY id)`).Scan(&keys))
	return keys
}

// filed is whether the card is there yet.
func (a *asker) filed(t *testing.T) bool { return a.count(t, "agent_actions") > 0 }

// cardReason is the reason in the card's args, the agent's own words.
func (a *asker) cardReason(t *testing.T) string {
	t.Helper()
	var args cardArgs
	require.NoError(t, json.Unmarshal([]byte(a.card(t).ArgsJSON), &args))
	return args.Reason
}

// askedBy stands for the gate's wording (cmd reasonWithAsker).
func askedBy(reason, description string) string { return reason + "\nAsked by: " + description }

// The card names the helper whose call it is, and that helper's step waits.
// Any other caller, or one that cannot be known, is named nowhere.
func TestBrowserRequest_CardNamesTheHelper(t *testing.T) {
	const reason = "read the acme docs"
	for name, tc := range map[string]struct {
		call, reason, waiting string
		// waited is the time spent on finding the caller.
		waited time.Duration
		seed   func(t *testing.T, a *asker, message int64)
	}{
		"the chat itself, a helper running": {"own", reason, "", 0, func(t *testing.T, a *asker, message int64) {
			a.helper(t, message, 1, "Read the acme notes", "other")
			_, err := a.d.Exec(`INSERT INTO chat_turn_steps (message_id, seq, tool_id, name, started_at)
				VALUES (?, 1, 'own', 'browser_request', 1)`, message)
			require.NoError(t, err)
		}},
		"one helper": {"call-1", reason + "\nAsked by: Read the acme notes", "call-1", 0, func(t *testing.T, a *asker, message int64) {
			a.helper(t, message, 1, "Read the acme notes", "call-1")
		}},
		"one of two at once": {"call-2", reason + "\nAsked by: Compare the prices", "call-2", 0, func(t *testing.T, a *asker, message int64) {
			a.helper(t, message, 1, "Read the acme notes", "call-1")
			a.helper(t, message, 2, "Compare the prices", "call-2")
		}},
		"a call the chat does not hold": {"call-9", reason, "", askerWait, func(t *testing.T, a *asker, message int64) {
			a.helper(t, message, 1, "Read the acme notes", "call-1")
		}},
		"no id of the call": {"", reason, "", 0, func(t *testing.T, a *asker, message int64) {
			a.helper(t, message, 1, "Read the acme notes", "call-1")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			a := newChatAsker(t)
			tc.seed(t, a, a.answering(t))
			a.rd.Chat.ToolUseID, a.rd.Chat.WithAsker = tc.call, askedBy
			a.tick = func(elapsed time.Duration) {
				if !a.filed(t) {
					return
				}
				assert.Equal(t, tc.waited, elapsed)
				assert.Equal(t, tc.reason, a.card(t).Reason)
				assert.Equal(t, reason, a.cardReason(t), "the agent's own words")
				assert.Equal(t, tc.waiting, a.waiting(t))
				a.approve(t, `{"answer":`+grantAnswer(optNone, "")+`}`)
			}
			text, err := a.ask(context.Background(), "example.com")
			require.NoError(t, err)
			assert.Equal(t, "allowed: example.com", text)
			assert.Equal(t, tc.reason, a.card(t).Reason, "the name stays on the answered card")
		})
	}
}

// The helper's line may reach the store after its call reached this server.
func TestBrowserRequest_HelperStoredAfterItsCall(t *testing.T) {
	a := newChatAsker(t)
	message := a.answering(t)
	a.rd.Chat.ToolUseID, a.rd.Chat.WithAsker = "call-1", askedBy
	stored := false
	a.tick = func(elapsed time.Duration) {
		if !stored && elapsed >= 300*time.Millisecond {
			stored = true
			a.helper(t, message, 1, "Read the acme notes", "call-1")
		}
		if a.filed(t) {
			assert.Equal(t, "call-1", a.waiting(t))
			_, err := a.d.RejectAgentAction(a.card(t).ID, []string{"pending"})
			require.NoError(t, err)
		}
	}
	text, err := a.ask(context.Background(), "example.com")
	require.NoError(t, err)
	assert.Equal(t, "refused", text)
	assert.Equal(t, "read the acme docs\nAsked by: Read the acme notes", a.card(t).Reason)
}

// A second helper's call waits on the first one's card: the card keeps the
// name of the one that asked, and both rows wait.
func TestBrowserRequest_SecondHelperWaitsOnTheFirstCard(t *testing.T) {
	a := newChatAsker(t)
	message := a.answering(t)
	a.helper(t, message, 1, "Read the acme notes", "call-1")
	a.helper(t, message, 2, "Compare the prices", "call-2")
	a.rd.Chat.ToolUseID, a.rd.Chat.WithAsker = "call-1", askedBy
	second := false
	a.tick = func(time.Duration) {
		if second {
			return
		}
		second = true
		rd := a.rd
		rd.Chat.ToolUseID = "call-2"
		rd.Deps = a.deps
		rd.Clock = func(ctx context.Context, _ time.Duration) error {
			assert.Equal(t, "call-1,call-2", a.waiting(t))
			a.approve(t, `{"answer":`+grantAnswer(optNone, "")+`}`)
			return ctx.Err()
		}
		text, err := Request(context.Background(), rd, a.caller(), []string{"example.com"}, "compare them")
		require.NoError(t, err)
		assert.Equal(t, "allowed: example.com", text)
	}
	_, err := a.ask(context.Background(), "example.com")
	require.NoError(t, err)
	assert.Equal(t, 1, a.count(t, "agent_actions"))
	assert.Equal(t, "read the acme docs\nAsked by: Read the acme notes", a.card(t).Reason)
}

// A grant in force answers at once: nobody is looked up and nothing waits.
func TestBrowserRequest_GrantInForceLooksNobodyUp(t *testing.T) {
	a := newChatAsker(t)
	a.helper(t, a.answering(t), 1, "Read the acme notes", "call-1")
	a.tick = func(time.Duration) { a.approve(t, `{"answer":`+grantAnswer(optNone, "")+`}`) }
	_, err := a.ask(context.Background(), "example.com")
	require.NoError(t, err)
	a.rd.Chat.ToolUseID, a.rd.Chat.WithAsker = "call-9", askedBy
	a.tick = func(time.Duration) { t.Error("waited") }
	text, err := a.ask(context.Background(), "example.com")
	require.NoError(t, err)
	assert.Equal(t, "allowed: example.com", text)
	assert.Empty(t, a.waiting(t))
}

// A store that cannot say who asked costs the name, never the card; the log
// holds none of the chat's words.
func TestBrowserRequest_UnreadableHelpersNameNobody(t *testing.T) {
	a := newChatAsker(t)
	a.helper(t, a.answering(t), 1, "Read the acme notes", "call-1")
	_, err := a.d.Exec(`ALTER TABLE chat_turn_helper_events RENAME TO gone`)
	require.NoError(t, err)
	var log strings.Builder
	a.deps.Logf = func(format string, args ...any) { fmt.Fprintf(&log, format+"\n", args...) }
	a.rd.Chat.ToolUseID, a.rd.Chat.WithAsker = "call-1", askedBy
	_, err = a.ask(context.Background(), "example.com")
	require.NoError(t, err)
	assert.Equal(t, "read the acme docs", a.card(t).Reason)
	assert.Contains(t, log.String(), "who asked")
	assert.NotContains(t, log.String(), "acme")
}

// A chat stopped while its caller is looked up files nothing.
func TestBrowserRequest_StoppedWhileLookingUpTheHelper(t *testing.T) {
	a := newChatAsker(t)
	a.answering(t)
	a.rd.Chat.ToolUseID, a.rd.Chat.WithAsker = "call-1", askedBy
	ctx, cancel := context.WithCancel(context.Background())
	a.tick = func(time.Duration) { cancel() }
	_, err := a.ask(ctx, "example.com")
	require.True(t, errors.Is(err, context.Canceled), "%v", err)
	assert.Zero(t, a.count(t, "agent_actions"))
}

// What the owner does while the caller is looked up counts: the state read
// before the lookup is not the one the card is filed on.
func TestBrowserRequest_OwnerActsDuringTheLookup(t *testing.T) {
	t.Run("Stop", func(t *testing.T) {
		a := newChatAsker(t)
		message := a.answering(t)
		a.rd.Chat.ToolUseID, a.rd.Chat.WithAsker = "call-1", askedBy
		stopped := false
		a.tick = func(time.Duration) {
			if !stopped {
				stopped = true
				a.desk.Stop()
				a.helper(t, message, 1, "Read the acme notes", "call-1")
				return
			}
			if a.filed(t) {
				assert.Equal(t, "opened-again-1", a.latest(t).InstanceID, "not the browser that was closed")
				a.approve(t, `{"answer":`+grantAnswer(optNone, "")+`}`)
			}
		}
		text, err := a.ask(context.Background(), "example.com")
		require.NoError(t, err)
		assert.Equal(t, "allowed: example.com", text)
		assert.Equal(t, 1, a.count(t, "agent_actions"))
	})
	t.Run("Allow of a request at the same time", func(t *testing.T) {
		a := newChatAsker(t)
		message := a.answering(t)
		a.rd.Chat.ToolUseID, a.rd.Chat.WithAsker = "call-1", askedBy
		other := false
		a.tick = func(time.Duration) {
			if other {
				return
			}
			other = true
			rd := a.rd
			rd.Deps, rd.Chat.ToolUseID = a.deps, ""
			rd.Clock = func(ctx context.Context, _ time.Duration) error {
				a.approve(t, `{"answer":`+grantAnswer(optNone, "")+`}`)
				return ctx.Err()
			}
			_, err := Request(context.Background(), rd, a.caller(), []string{"example.com"}, "compare them")
			require.NoError(t, err)
			a.helper(t, message, 1, "Read the acme notes", "call-1")
		}
		text, err := a.ask(context.Background(), "example.com")
		require.NoError(t, err)
		assert.True(t, other)
		assert.Equal(t, "allowed: example.com", text)
		assert.Equal(t, 1, a.count(t, "agent_actions"), "no second card")
		assert.Empty(t, a.waiting(t))
	})
}

// A mark that cannot be written costs the helper's row its wait, never the
// card; the log holds none of the chat's words.
func TestBrowserRequest_MarkFails(t *testing.T) {
	a := newChatAsker(t)
	a.helper(t, a.answering(t), 1, "Read the acme notes", "call-1")
	_, err := a.d.Exec(`CREATE TRIGGER no_mark BEFORE UPDATE OF waiting ON chat_turn_helper_events
		BEGIN SELECT RAISE(ABORT, 'Read the acme notes'); END`)
	require.NoError(t, err)
	var log strings.Builder
	a.deps.Logf = func(format string, args ...any) { fmt.Fprintf(&log, format+"\n", args...) }
	a.rd.Chat.ToolUseID, a.rd.Chat.WithAsker = "call-1", askedBy
	a.tick = func(time.Duration) { a.approve(t, `{"answer":`+grantAnswer(optNone, "")+`}`) }
	text, err := a.ask(context.Background(), "example.com")
	require.NoError(t, err)
	assert.Equal(t, "allowed: example.com", text)
	assert.Equal(t, "read the acme docs\nAsked by: Read the acme notes", a.card(t).Reason)
	assert.Empty(t, a.waiting(t))
	assert.Contains(t, log.String(), "waits failed")
	assert.NotContains(t, log.String(), "acme")
}

// A chat stopped between the card and the mark withdraws the card and marks
// nothing.
func TestBrowserRequest_StoppedBeforeTheMark(t *testing.T) {
	a := newChatAsker(t)
	a.helper(t, a.answering(t), 1, "Read the acme notes", "call-1")
	var log strings.Builder
	a.deps.Logf = func(format string, args ...any) { fmt.Fprintf(&log, format+"\n", args...) }
	ctx, cancel := context.WithCancel(context.Background())
	a.rd.Chat.ToolUseID = "call-1"
	a.rd.Chat.WithAsker = func(reason, description string) string { // the card is being filed
		cancel()
		return askedBy(reason, description)
	}
	_, err := a.ask(ctx, "example.com")
	require.ErrorIs(t, err, context.Canceled)
	card := a.card(t)
	assert.Equal(t, "failed", card.Status)
	assert.Equal(t, grantCardWithdrawn, card.Error)
	assert.Empty(t, a.waiting(t))
	assert.Empty(t, log.String(), "a stop is no failure")
}
