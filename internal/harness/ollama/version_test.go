package ollama

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/localserver"
)

func TestVersion(t *testing.T) {
	for body, want := range map[string]string{
		`{"version":"0.40.25"}`: "0.40.25", `{"version":""}`: "", `{}`: "", `<html>`: "",
	} {
		var asked atomic.Value
		url := handlerServer(func(w http.ResponseWriter, r *http.Request) {
			asked.Store(r.Method + " " + r.URL.Path)
			_, _ = w.Write([]byte(body))
		})(t)
		got, err := Version(context.Background(), url)
		require.Equal(t, want, got, body)
		require.Equal(t, want == "", err != nil, "%s: %v", body, err)
		require.Equal(t, "GET /api/version", asked.Load())
	}
}

func TestOtherProgram(t *testing.T) {
	reply := func(status int, body string) func(*testing.T) string {
		return handlerServer(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		})
	}
	for name, tc := range map[string]struct {
		server func(*testing.T) string
		want   bool
	}{
		"404":                    {reply(404, "404 page not found"), true},
		"HTML":                   {reply(200, "<html>"), true},
		"JSON without a version": {reply(200, `{"status":"ok"}`), true},
		"Ollama, broken list": {handlerServer(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/version" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{"version":"0.40.25"}`))
		}), false},
		"connection cut": {cutServer, false},
		"cut inside the answer": {handlerServer(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte(`{"vers`))
		}), false},
		"refused":           {stoppedServer, false},
		"no answer in time": {silentServer, false},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()
			require.Equal(t, tc.want, OtherProgram(ctx, tc.server(t)))
		})
	}
}

// The question keeps to this Mac as every other one does.
func TestOtherProgram_AsksOnlyThisMac(t *testing.T) {
	var elsewhere atomic.Int64
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		elsewhere.Add(1)
		_, _ = w.Write([]byte(`{"version":"0.40.25"}`))
	}))
	t.Cleanup(other.Close)
	redirect := handlerServer(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, http.StatusFound) })(t)
	require.True(t, OtherProgram(context.Background(), redirect), "Ollama does not send its callers on")
	require.False(t, OtherProgram(context.Background(), strings.Replace(other.URL, "127.0.0.1", "0.0.0.0", 1)))
	require.Zero(t, elsewhere.Load())

	seen := useProxy(t)
	require.False(t, OtherProgram(context.Background(), other.URL))
	require.Zero(t, seen.Load())

	old := dialContext
	t.Cleanup(func() { dialContext = old })
	var writes atomic.Int32
	dialContext = func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		t.Cleanup(func() { _ = server.Close() })
		return remotePeer{Conn: client, writes: &writes}, nil
	}
	require.False(t, OtherProgram(context.Background(), "http://localhost:11434"))
	require.Zero(t, writes.Load())
}

// 0.0.0.0 reaches this Mac but is no loopback address, so the server would see
// a request that is sent.
func TestVersion_AnAddressElsewhereGetsNoRequest(t *testing.T) {
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	t.Cleanup(srv.Close)
	_, err := Version(context.Background(), strings.Replace(srv.URL, "127.0.0.1", "0.0.0.0", 1))
	require.Equal(t, localserver.AnswerElsewhere, localserver.AnswerOf(err))
	require.Zero(t, requests.Load())
}
