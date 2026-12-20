package chatengine

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/chatstore"
)

const browserStepFixture = "testdata/browser_step_feed.json"

// typedSecret stands for what a command may hold: none of it is on the feed.
const typedSecret = "hunter2-typed-secret"

// bashArgs is a Bash call's arguments as a step keeps them.
func bashArgs(command string) string { return mustJSON(map[string]string{"command": command}) }

// browserVerbs are the steps' `browser` as the encoded message has it; nil
// for an absent key. No word of a command but that verb is on the wire.
func browserVerbs(t *testing.T, m FeedMessage) []any {
	t.Helper()
	b, err := json.Marshal(m)
	require.NoError(t, err)
	for _, s := range []string{typedSecret, "command", "args", "watchtower", "example.com", "--mode", "o3", "title"} {
		assert.NotContains(t, string(b), s, "a step's command stays off the wire")
	}
	var msg struct {
		Steps []map[string]any `json:"steps"`
	}
	require.NoError(t, json.Unmarshal(b, &msg))
	out := make([]any, len(msg.Steps))
	for i, s := range msg.Steps {
		out[i] = s["browser"]
	}
	return out
}

var browserStepCases = []struct {
	name, args string
	want       any
}{
	{"Bash", bashArgs("watchtower browser open 'https://example.com/?token=" + typedSecret + "'"), "open"},
	{"Bash", bashArgs("watchtower browser read --mode " + typedSecret), "read"},
	{"Bash", bashArgs("watchtower browser act o3 type '" + typedSecret + "'"), "act"},
	{"Bash", bashArgs("watchtower browser eval 'document.title=\"" + typedSecret + "\"'"), "eval"},
	{"Bash", bashArgs("watchtower browser screenshot"), "screenshot"},
	{"Bash", bashArgs("watchtower browser login example.com"), "login"},
	{"Bash", bashArgs("watchtower browser " + typedSecret), nil},
	{"Bash", bashArgs("watchtower browser open https://example.com/?token=" + typedSecret), nil}, // an unquoted "?" globs
	{"Bash", bashArgs("watchtower browser read; echo " + typedSecret), nil},
	{"Bash", bashArgs("ls -la"), nil},
	{"Bash", "{}", nil},
	{"Read", bashArgs("watchtower browser read"), nil},
}

// TestFeed_BrowserStep: a step that is one plain browser call says its verb,
// and nothing else of the call, both in the engine's live steps and in the stored
// ones a full read uses without them; the phone gets no verb.
func TestFeed_BrowserStep(t *testing.T) {
	d := openDB(t)
	conv, msg := editAnswer(t, d, "partial")
	runHelperTurn(t, d, conv, "t1", editNow)
	var live []chatstore.Step
	var want []any
	for i, c := range browserStepCases {
		id := string(rune('a' + i))
		mustExec(t, d, `INSERT INTO chat_turn_steps (message_id, seq, tool_id, name, args_json, started_at) VALUES (?, ?, ?, ?, ?, 1)`,
			msg, i, id, c.name, c.args)
		live = append(live, chatstore.Step{ToolID: id, Name: c.name, ArgsJSON: c.args, State: chatstore.StepRunning})
		want = append(want, c.want)
	}
	stored := editFeed(t, d, conv, editNow)
	assert.Equal(t, want, browserVerbs(t, stored.Messages[0]), "stored")

	f, err := ReadFeed(context.Background(), d, conv, 0, editNow, stepOverlay{steps: live})
	require.NoError(t, err)
	assert.Equal(t, want, browserVerbs(t, f.Messages[0]), "live")

	phone := FilterFeed(f, Client{Kind: clientPhone})
	assert.Equal(t, make([]any, len(want)), browserVerbs(t, phone.Messages[0]), "phone")
	assert.Equal(t, want, browserVerbs(t, f.Messages[0]), "the filter changes a copy")

	// A call the gate put to the owner does not run: no browser works yet.
	live[0].State = chatstore.StepWaiting
	f, err = ReadFeed(context.Background(), d, conv, 0, editNow, stepOverlay{steps: live[:1]})
	require.NoError(t, err)
	assert.Equal(t, []any{nil}, browserVerbs(t, f.Messages[0]), "waiting")
}

// TestChatengine_BrowserStepDelta: the verb comes with the message_upsert of
// the step's start, the step still without a result or a summary.
func TestChatengine_BrowserStepDelta(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newRig(t, fakeOpts{block: true, text: "a"})
		c := newConversation(t, g.d)
		st, err := g.r.Turn(context.Background(), turnReq(c, "go", ""))
		require.NoError(t, err)
		synctest.Wait()
		sub := g.r.Subscribe(Target{Conversation: c}, Client{Kind: "mac"})
		defer sub.Close()
		rec := record(sub)
		synctest.Wait()
		g.f.all()[0].emit(chat.Event{Type: chat.EventToolStart, TurnID: st.TurnID, ID: "tool-1", Name: "Bash",
			Args: json.RawMessage(browserStepCases[2].args)})
		time.Sleep(time.Second)
		synctest.Wait()
		upserts := rec.of(EventMessageUpsert)
		require.NotEmpty(t, upserts)
		m := upserts[len(upserts)-1].ev.Message
		assert.Equal(t, []any{"act"}, browserVerbs(t, *m))
		assert.Nil(t, m.Steps[0].OK)
		assert.Empty(t, m.Steps[0].Summary)
	})
}

// TestFeed_BrowserStepFixture: by verb, the feed the Mac gets while that
// browser call runs, byte for byte what the engine encodes. ChatLiveLineTests
// (Swift) decodes the same file; -update rewrites it.
func TestFeed_BrowserStepFixture(t *testing.T) {
	d := openDB(t)
	conv, _ := editAnswer(t, d, "partial")
	runHelperTurn(t, d, conv, "t1", editNow)
	feeds := map[string]Feed{}
	for _, c := range browserStepCases {
		verb, ok := c.want.(string)
		if !ok {
			continue
		}
		f, err := ReadFeed(context.Background(), d, conv, 0, editNow, stepOverlay{steps: []chatstore.Step{
			{ToolID: "a", Name: c.name, ArgsJSON: c.args, State: chatstore.StepRunning},
		}})
		require.NoError(t, err)
		f = FilterFeed(f, Client{Kind: "mac"})
		require.Equal(t, []any{verb}, browserVerbs(t, f.Messages[0]))
		feeds[verb] = f
	}
	require.Len(t, feeds, 6)
	got, err := json.MarshalIndent(feeds, "", "  ")
	require.NoError(t, err)
	got = append(got, '\n')
	if *updateParts {
		require.NoError(t, os.WriteFile(browserStepFixture, got, 0o644))
	}
	want, err := os.ReadFile(browserStepFixture)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(got))
}
