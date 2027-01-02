package chatstore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ownerconfirm"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// TestChatSetBrainstorm: which changes of the mark happen, which are answered
// done and write nothing, and which are refused.
func TestChatSetBrainstorm(t *testing.T) {
	const (
		target  = `INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at, brainstorm) VALUES (1, 'Brainstorm', 'target', '7', 1, 1, '%s')`
		track   = `INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at) VALUES (1, 'Track', 'track', '7', 1, 1)`
		mainOne = `INSERT INTO chat_conversations (id, title, created_at, updated_at) VALUES (1, 'Main', 1, 1)`
		message = `INSERT INTO chat_messages (conversation_id, role, text, created_at) VALUES (1, 'user', 'hi', 1)`
	)
	marked := func(mark string) string { return fmt.Sprintf(target, mark) }
	hub, unchecked := tower.Origin{Transport: "hub"}, tower.Origin{Transport: "socket"}
	cases := []struct {
		name    string
		seed    []string
		state   string
		origin  *tower.Origin // nil = the signed Desktop
		refusal api.RefusalCode
		want    string // the mark afterwards
	}{
		{name: "open a chat with no messages", seed: []string{marked("")}, state: "open", want: "open"},
		{name: "open again", seed: []string{marked("open")}, state: "open", want: "open"},
		{name: "accept", seed: []string{marked("open"), message}, state: "accepted", want: "accepted"},
		{name: "end", seed: []string{marked("open"), message}, state: "", want: ""},
		{name: "accept an ordinary chat", seed: []string{marked(""), message}, state: "accepted", want: ""},
		{name: "accept twice", seed: []string{marked("accepted"), message}, state: "accepted", want: "accepted"},
		{name: "end an accepted one", seed: []string{marked("accepted"), message}, state: "", want: "accepted"},
		{name: "end an ordinary chat", seed: []string{marked("")}, state: "", want: ""},

		{name: "open a chat with messages", seed: []string{marked(""), message}, state: "open", refusal: api.CodeChanged, want: ""},
		{name: "reopen an accepted one", seed: []string{marked("accepted"), message}, state: "open", refusal: api.CodeChanged, want: "accepted"},
		{name: "unknown state", seed: []string{marked("open")}, state: "closed", refusal: api.CodeUnsupported, want: "open"},
		{name: "a track's chat", seed: []string{track}, state: "open", refusal: api.CodeNotPermitted, want: ""},
		{name: "end on a track's chat", seed: []string{track}, state: "", refusal: api.CodeNotPermitted, want: ""},
		{name: "a main chat", seed: []string{mainOne}, state: "open", refusal: api.CodeNotPermitted, want: ""},
		{name: "a chat that is gone", state: "accepted", refusal: api.CodeNotFound},

		{name: "hub open", seed: []string{marked("")}, state: "open", origin: &hub, refusal: api.CodeNotPermitted, want: ""},
		{name: "hub accept", seed: []string{marked("open")}, state: "accepted", origin: &hub, refusal: api.CodeNotPermitted, want: "open"},
		{name: "hub end", seed: []string{marked("open")}, state: "", origin: &hub, refusal: api.CodeNotPermitted, want: "open"},

		{name: "an agent's open", seed: []string{marked("")}, state: "open", origin: &anAgent, refusal: api.CodeNotPermitted, want: ""},
		{name: "an agent's accept", seed: []string{marked("open")}, state: "accepted", origin: &anAgent, refusal: api.CodeNotPermitted, want: "open"},
		{name: "an agent's end", seed: []string{marked("open")}, state: "", origin: &anAgent, refusal: api.CodeNotPermitted, want: "open"},
		{name: "end with no signature check", seed: []string{marked("open")}, state: "", origin: &unchecked, refusal: api.CodeNotPermitted, want: "open"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tw, d, _ := chatTower(t)
			for _, s := range tc.seed {
				_, err := d.Exec(s)
				require.NoError(t, err, s)
			}
			origin := theApp
			if tc.origin != nil {
				origin = *tc.origin
			}
			params, err := json.Marshal(map[string]any{"conversation_id": 1, "state": tc.state})
			require.NoError(t, err)
			resp := callChatFrom(t, tw, "chat.set_brainstorm", "r1", params, origin)
			if tc.refusal == "" {
				require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
			} else {
				require.Equal(t, api.StatusRefused, resp.Status)
				assert.Equal(t, tc.refusal, resp.Refusal.Code)
				assert.NotEmpty(t, resp.Refusal.Sentence)
				switch {
				case tc.origin == &hub:
					assert.Equal(t, "Only the Mac can do this.", resp.Refusal.Sentence)
				case tc.origin != nil:
					assert.Equal(t, "Couldn't change the brainstorm: the owner changes it in Watchtower Desktop.", resp.Refusal.Sentence)
				}
			}
			want := [][]any{}
			if len(tc.seed) > 0 {
				// The mark never moves the chat in a list: updated_at stays.
				want = [][]any{{tc.want, 1.0}}
			}
			assert.Equal(t, want, rowsOf(t, d, `SELECT brainstorm, updated_at FROM chat_conversations`))
		})
	}

	t.Run("a check that did not finish is told in the log", func(t *testing.T) {
		tw, d, _ := chatTower(t)
		_, err := d.Exec(marked("open"))
		require.NoError(t, err)
		var logged bytes.Buffer
		prev := log.Writer()
		log.SetOutput(&logged)
		t.Cleanup(func() { log.SetOutput(prev) })
		slow := tower.Origin{Transport: "socket", Desktop: func(context.Context) error { return ownerconfirm.ErrCheckDidNotFinish }}
		resp := callChatFrom(t, tw, "chat.set_brainstorm", "r1", json.RawMessage(`{"conversation_id":1,"state":""}`), slow)
		require.Equal(t, api.StatusRefused, resp.Status)
		assert.Equal(t, sentenceNotDesktop, resp.Refusal.Sentence)
		assert.Contains(t, logged.String(), ownerconfirm.ErrCheckDidNotFinish.Error())
	})

	t.Run("the same request twice", func(t *testing.T) {
		tw, d, changed := chatTower(t)
		_, err := d.Exec(marked(""))
		require.NoError(t, err)
		open := json.RawMessage(`{"conversation_id":1,"state":"open"}`)
		require.Equal(t, api.StatusOK, callChatFrom(t, tw, "chat.set_brainstorm", "r1", open, theApp).Status)
		require.Equal(t, api.StatusOK, callChatFrom(t, tw, "chat.set_brainstorm", "r2",
			json.RawMessage(`{"conversation_id":1,"state":""}`), theApp).Status)
		again := callChatFrom(t, tw, "chat.set_brainstorm", "r1", open, theApp)
		require.Equal(t, api.StatusOK, again.Status)
		assert.Equal(t, [][]any{{""}}, rowsOf(t, d, `SELECT brainstorm FROM chat_conversations`), "a resend does not open it again")
		assert.Len(t, *changed, 2)
	})
}
