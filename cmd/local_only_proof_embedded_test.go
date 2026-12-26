package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// embeddedServer is the model server an embedded chat's turn is sent to.
type embeddedServer struct {
	mu     sync.Mutex
	remote string // the cloud mark of its model; "" = runs on this Mac
	broken bool   // it cannot say where the model runs
	moves  bool   // the first request makes a tool call, and the model is a cloud one from then on
	leaves bool   // the model is a cloud one from the first check on
	hangs  bool   // the check gets no answer
	chats  []string
}

func (s *embeddedServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.hangs && r.URL.Path == "/api/show" {
		_, _ = io.Copy(io.Discard, r.Body) // else the server does not see the client leave
		<-r.Context().Done()
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.URL.Path {
	case "/api/tags":
		_ = json.NewEncoder(w).Encode(map[string]any{"models": []any{map[string]any{"name": "local-model:latest", "remote_host": s.remote}}})
	case "/api/show":
		if s.broken {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, `{"model_info":{"general.architecture":"acme"}}`)
		if s.leaves {
			s.remote = "https://cloud.example.com"
		}
	case "/v1/chat/completions":
		body, _ := io.ReadAll(r.Body)
		s.chats = append(s.chats, string(body))
		if s.moves && len(s.chats) == 1 {
			s.remote = "https://cloud.example.com"
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"no_such_tool","arguments":"{}"}}]}}]}`)
			return
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	default:
		http.NotFound(w, r)
	}
}

func (s *embeddedServer) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.chats...)
}

// The embedded twin of TestLocalOnlyProof_CloudModelBehindTheLocalAddress: the
// Desktop knows the provider's name only, so it hands over the turn's prompt
// and, apart from it, the one with the earlier local answers. Only a model
// confirmed to run on this Mac is sent the second.
func TestLocalOnlyProof_EmbeddedCloudModelBehindTheLocalAddress(t *testing.T) {
	const cloud = "https://cloud.example.com"
	for _, tc := range []struct {
		name          string
		remote        string
		broken        bool
		ticked, whole bool
	}{
		{name: "on this Mac", ticked: true, whole: true},
		{name: "a cloud model", remote: cloud, ticked: true},
		{name: "a check that fails", broken: true, ticked: true},
		{name: "a cloud model, unticked", remote: cloud, whole: true},
	} {
		for _, kind := range []string{"saved", "saved with tools", "in memory"} {
			t.Run(tc.name+", "+kind, func(t *testing.T) {
				got, evs := runEmbedded(t, &embeddedServer{remote: tc.remote, broken: tc.broken}, tc.ticked, kind)
				require.Len(t, got, 1, evs)
				assert.Equal(t, tc.whole, strings.Contains(got[0], "RAW-MARKER"), got[0])
				assert.Equal(t, !tc.whole, strings.Contains(got[0], "PROMPT-WITHOUT"), got[0])
				notices := 1
				if tc.whole {
					notices = 0
				}
				assert.Equal(t, notices, strings.Count(evs, localTurnsLine), evs)
				assert.Contains(t, evs, "ok")
			})
		}
	}
}

// A model that stops running here in the middle of a tool turn gets no second
// request, though no tool read anything: the prompt itself holds the earlier
// local answers.
func TestLocalOnlyProof_EmbeddedModelThatLeavesMidTurn(t *testing.T) {
	got, evs := runEmbedded(t, &embeddedServer{moves: true}, true, "saved with tools")
	require.Len(t, got, 1, evs)
	assert.Contains(t, got[0], "RAW-MARKER")
	assert.Contains(t, evs, "no longer confirmed to run on this Mac")
}

// runEmbedded sends one turn as the Desktop does and returns the requests the
// model got and the text and errors of the events.
func runEmbedded(t *testing.T, srv *embeddedServer, ticked bool, kind string) (sent []string, evs string) {
	t.Helper()
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	e := newComposeEnv(t, false)
	conv := e.newChat(t, "idea", "1")
	tickComposeEnv(t, e, ticked)
	data, err := os.ReadFile(e.cfg)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(e.cfg, fmt.Appendf(data, "  ollama_url: %q\n", ts.URL), 0o600))
	seedLocalTurn(t, e.d, conv)

	args := []string{"ai", "query", "--config", e.cfg, "--db-path", e.dbPath, "--events", "v2", "--prompt-stdin",
		"--provider", "ollama", "--model", "local-model"}
	q := map[string]any{"prompt": "PROMPT-WITHOUT next question", "local_prompt": "RAW-MARKER next question", "system_prompt": "SYSTEM"}
	if kind != "in memory" {
		q["owner_text"] = "next question"
		args = append(args, "--persist", "--conversation", fmt.Sprint(conv), "--turn", "t1")
	}
	if kind == "saved with tools" {
		args = append(args, "--tools", "chat", "--context-type", "idea", "--context-id", "1")
	}
	stdin, err := json.Marshal(q)
	require.NoError(t, err)
	var b strings.Builder
	for _, ev := range runQuery(t, stdin, args...) {
		b.WriteString(ev.Text + ev.Message + "\n")
	}
	return srv.sent(), b.String()
}
