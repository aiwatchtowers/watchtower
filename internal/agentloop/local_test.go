package agentloop

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/tools"
)

// localOllama is an Ollama server with model "m": on this Mac while remote is
// "", else proxied to that host. onChat runs after each chat request.
type localOllama struct {
	remote string
	checks int
	chats  []string
	broken bool // the check endpoints fail
	onChat func()
}

func (s *localOllama) start(t *testing.T, replies ...oaResponse) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.broken && r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		switch r.URL.Path {
		case "/api/tags":
			s.checks++
			_ = json.NewEncoder(w).Encode(map[string]any{"models": []any{map[string]any{"name": "m:latest", "remote_host": s.remote}}})
		case "/api/show":
			_ = json.NewEncoder(w).Encode(map[string]any{"model_info": map[string]any{"general.architecture": "acme"}})
		default:
			body, _ := io.ReadAll(r.Body)
			s.chats = append(s.chats, string(body))
			_ = json.NewEncoder(w).Encode(replies[min(len(s.chats), len(replies))-1])
			if s.onChat != nil {
				s.onChat()
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func localLoop(url string, hidden ...string) (*Client, *fakeReg) {
	reg := &fakeReg{tools: map[string]*tools.Tool{"get_transcript": tools.NewGetTranscript()}, readData: "raw words"}
	c := clientWith(reg, url)
	c.SetHiddenSources(func() []string { return hidden })
	return c, reg
}

func TestLocalModel_SetOnlyWhenTheCheckPasses(t *testing.T) {
	for _, tc := range []struct {
		name, remote string
		hidden       []string
		local        bool
		checked      bool
	}{
		{name: "on this Mac", hidden: []string{"meetings"}, local: true, checked: true},
		{name: "a cloud model behind the local address", remote: "https://cloud.example.com", hidden: []string{"meetings"}, checked: true},
		{name: "nothing kept: no check, no change"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := &localOllama{remote: tc.remote}
			c, reg := localLoop(srv.start(t, toolCallResp("get_transcript", `{"id":1}`), finalResp("done")), tc.hidden...)
			text, _, err := c.QuerySync(context.Background(), "", "hi", "")
			require.NoError(t, err)
			assert.Equal(t, "done", text)
			require.Len(t, reg.readBindings, 1)
			assert.Equal(t, tc.local, reg.readBindings[0].LocalModel)
			assert.Equal(t, tc.checked, srv.checks > 0)
			assert.False(t, c.binding.LocalModel, "one turn's answer is not kept for the next")
		})
	}
}

// A model that cannot be checked counts as a cloud one.
func TestLocalModel_UncheckableIsCloud(t *testing.T) {
	srv := &localOllama{broken: true}
	c, reg := localLoop(srv.start(t, toolCallResp("get_transcript", `{"id":1}`), finalResp("done")), "meetings")
	_, _, err := c.QuerySync(context.Background(), "", "hi", "")
	require.NoError(t, err)
	require.Len(t, reg.readBindings, 1)
	assert.False(t, reg.readBindings[0].LocalModel)
}

// The model became a cloud one after it had read raw text: the next request
// would carry the text away, so it is never sent.
func TestLocalModel_StopsWhenTheModelLeavesThisMac(t *testing.T) {
	srv := &localOllama{}
	srv.onChat = func() { srv.remote = "https://cloud.example.com" }
	c, reg := localLoop(srv.start(t, toolCallResp("get_transcript", `{"id":1}`), finalResp("done")), "meetings")
	_, _, err := c.QuerySync(context.Background(), "", "hi", "")
	require.ErrorIs(t, err, errModelLeftThisMac)
	assert.Len(t, reg.reads, 1)
	require.Len(t, srv.chats, 1)
	assert.NotContains(t, srv.chats[0], "raw words")
}

// An untick in the middle of a turn does not open the text already read.
func TestLocalModel_KeepsCheckingAfterAnUntick(t *testing.T) {
	srv := &localOllama{}
	hidden := []string{"meetings"}
	srv.onChat = func() { hidden, srv.remote = nil, "https://cloud.example.com" }
	c, _ := localLoop(srv.start(t, toolCallResp("get_transcript", `{"id":1}`), finalResp("done")))
	c.SetHiddenSources(func() []string { return hidden })
	_, _, err := c.QuerySync(context.Background(), "", "hi", "")
	require.ErrorIs(t, err, errModelLeftThisMac)
	assert.Len(t, srv.chats, 1)
}

// A user message that may carry a kept source's raw text goes only to a model
// confirmed to run on this Mac, on every request of the turn.
func TestRawInput_GoesOnlyToAModelOnThisMac(t *testing.T) {
	const cloud = "https://cloud.example.com"
	for _, tc := range []struct {
		name          string
		srv           *localOllama
		raw, hidden   []string
		leavesThisMac bool // after the first request
		chats         int
		refused       string
	}{
		{name: "on this Mac", srv: &localOllama{}, raw: []string{"slack", "email"}, hidden: []string{"slack"}, chats: 2},
		{name: "a cloud model", srv: &localOllama{remote: cloud}, raw: []string{"slack", "email"}, hidden: []string{"email", "meetings"}, refused: "Email is kept on this Mac"},
		{name: "a model that cannot be checked", srv: &localOllama{broken: true}, raw: []string{"slack"}, hidden: []string{"slack"}, refused: "Slack is kept on this Mac"},
		{name: "a cloud model, another source kept", srv: &localOllama{remote: cloud}, raw: []string{"slack"}, hidden: []string{"meetings"}, chats: 2},
		{name: "a cloud model, nothing kept", srv: &localOllama{remote: cloud}, raw: []string{"slack"}, chats: 2},
		{name: "a cloud model, no raw input", srv: &localOllama{remote: cloud}, hidden: []string{"slack"}, chats: 2},
		{name: "left this Mac mid-turn", srv: &localOllama{}, raw: []string{"slack"}, hidden: []string{"slack"}, leavesThisMac: true, chats: 1, refused: "this Mac"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.leavesThisMac {
				tc.srv.onChat = func() { tc.srv.remote = cloud }
			}
			c, _ := localLoop(tc.srv.start(t, toolCallResp("get_transcript", `{"id":1}`), finalResp("done")), tc.hidden...)
			c.opts.RawInput = tc.raw
			_, _, err := c.QuerySync(context.Background(), "", "raw words", "")
			assert.Len(t, tc.srv.chats, tc.chats)
			if tc.refused == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.refused)
		})
	}
}

// While the text of a kept source may be in the conversation, the request
// bypasses HTTP_PROXY (localserver.WithCallOptions).
func TestLocalModel_RequestCarriesCallOptions(t *testing.T) {
	srv := &localOllama{}
	c, _ := localLoop(srv.start(t, finalResp("done")), "slack")
	c.httpc = &http.Client{Transport: refuseTransport{t}}
	_, _, err := c.QuerySync(context.Background(), "", "hi", "")
	require.NoError(t, err)
	assert.Len(t, srv.chats, 1)
}

// refuseTransport stands for the client's usual connections, which may go
// through a proxy.
type refuseTransport struct{ t *testing.T }

func (r refuseTransport) RoundTrip(*http.Request) (*http.Response, error) {
	r.t.Error("the request went out without the local transport")
	return nil, http.ErrUseLastResponse
}
