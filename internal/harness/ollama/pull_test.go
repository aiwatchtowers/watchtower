package ollama

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/localserver"
)

// pullServer answers /api/pull with body.
func pullServer(status int, body string) func(*testing.T) string {
	return handlerServer(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
}

func TestPull_SumsOllamasParts(t *testing.T) {
	var asked, sent atomic.Value
	url := handlerServer(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		asked.Store(r.Method + " " + r.URL.Path)
		sent.Store(string(body))
		_, _ = io.WriteString(w, `{"status":"pulling manifest"}
{"status":"pulling a","digest":"a","total":100}
{"status":"pulling a","digest":"a","total":100,"completed":40}
{"status":"pulling a","digest":"a","total":100,"completed":100}

{"status":"pulling b","digest":"b","total":7,"completed":3}
{"status":"verifying sha256 digest"}
{"status":"success"}
`)
	})(t)
	var got []localserver.PullProgress
	require.NoError(t, Pull(context.Background(), url, "acme:1b", func(p localserver.PullProgress) { got = append(got, p) }))
	assert.Equal(t, "POST /api/pull", asked.Load())
	assert.JSONEq(t, `{"model":"acme:1b","stream":true}`, sent.Load().(string))
	assert.Equal(t, []localserver.PullProgress{
		{Status: "pulling manifest"},
		{Status: "pulling a", Total: 100},
		{Status: "pulling a", Done: 40, Total: 100},
		{Status: "pulling a", Done: 100, Total: 100},
		{Status: "pulling b", Done: 103, Total: 107},
		{Status: "verifying sha256 digest", Done: 103, Total: 107},
		{Status: "success", Done: 103, Total: 107},
	}, got)
}

func TestPull_OllamasOwnWords(t *testing.T) {
	const words = "write error: no space left on device"
	for name, server := range map[string]func(*testing.T) string{
		"in the stream":  pullServer(http.StatusOK, `{"status":"pulling manifest"}`+"\n"+`{"error":"`+words+`"}`+"\n"),
		"as the answer":  pullServer(http.StatusInternalServerError, `{"error":"`+words+`"}`),
		"on two lines":   pullServer(http.StatusOK, `{"error":"write error:\nno space left  on device"}`),
		"after a cutoff": pullServer(http.StatusOK, `{"error":"`+words+`"}`+"\n"+`{"status":"success"}`),
	} {
		t.Run(name, func(t *testing.T) {
			var said *localserver.PullError
			require.ErrorAs(t, Pull(context.Background(), server(t), "acme:1b", func(localserver.PullProgress) {}), &said)
			assert.Equal(t, words, said.Message)
		})
	}
	t.Run("a long one is cut", func(t *testing.T) {
		var said *localserver.PullError
		url := pullServer(http.StatusOK, `{"error":"`+strings.Repeat("я", 5000)+`"}`)(t)
		require.ErrorAs(t, Pull(context.Background(), url, "acme:1b", func(localserver.PullProgress) {}), &said)
		assert.Equal(t, strings.Repeat("я", maxPullMessage), said.Message)
	})
}

func TestPull_NoUsableAnswer(t *testing.T) {
	for name, tc := range map[string]struct {
		server func(*testing.T) string
		want   localserver.Answer
	}{
		"nothing listens":        {stoppedServer, localserver.AnswerRefused},
		"the connection is cut":  {cutServer, localserver.AnswerInvalid},
		"ends without a success": {pullServer(http.StatusOK, `{"status":"pulling manifest"}`+"\n"), localserver.AnswerInvalid},
		"another program":        {pullServer(http.StatusOK, "<html>\n"), localserver.AnswerInvalid},
		"an error with no words": {pullServer(http.StatusNotFound, "not here"), localserver.AnswerInvalid},
		"a redirect":             {pullServer(http.StatusTemporaryRedirect, ""), localserver.AnswerInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			err := Pull(context.Background(), tc.server(t), "acme:1b", func(localserver.PullProgress) {})
			require.Error(t, err)
			var said *localserver.PullError
			assert.False(t, errors.As(err, &said), "%v", err)
			assert.Equal(t, tc.want, localserver.AnswerOf(err))
		})
	}
}

// 0.0.0.0 reaches this Mac but is no loopback address, so the server would see
// a request that is sent.
func TestPull_AnAddressElsewhereGetsNoRequest(t *testing.T) {
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	t.Cleanup(srv.Close)
	err := Pull(context.Background(), strings.Replace(srv.URL, "127.0.0.1", "0.0.0.0", 1), "acme:1b", func(localserver.PullProgress) {})
	require.Equal(t, localserver.AnswerElsewhere, localserver.AnswerOf(err))
	require.Zero(t, requests.Load())
}

func TestPull_FollowsNoRedirect(t *testing.T) {
	var elsewhere atomic.Int64
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		other := handlerServer(func(w http.ResponseWriter, _ *http.Request) {
			elsewhere.Add(1)
			_, _ = io.WriteString(w, `{"status":"success"}`)
		})(t)
		url := handlerServer(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other+"/api/pull", status)
		})(t)
		require.Error(t, Pull(context.Background(), url, "acme:1b", func(localserver.PullProgress) {}))
		require.Zero(t, elsewhere.Load())
	}
}

func TestPull_NeverUsesAProxy(t *testing.T) {
	for _, host := range []string{"LOCALHOST", "localhost", "127.0.0.1"} {
		seen := useProxy(t)
		url := strings.Replace(pullServer(http.StatusOK, `{"status":"success"}`)(t), "127.0.0.1", host, 1)
		require.NoError(t, Pull(context.Background(), url, "acme:1b", func(localserver.PullProgress) {}), host)
		require.Zero(t, seen.Load(), host)
	}
}

func TestPull_ACancelEndsASilentStream(t *testing.T) {
	reached := make(chan struct{})
	url := handlerServer(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body) // the server notices a client that leaves only after the body
		_, _ = io.WriteString(w, `{"status":"pulling manifest"}`+"\n")
		w.(http.Flusher).Flush()
		close(reached)
		<-r.Context().Done()
	})(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-reached
		cancel()
	}()
	require.ErrorIs(t, Pull(ctx, url, "acme:1b", func(localserver.PullProgress) {}), context.Canceled)
}
