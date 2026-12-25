package ollama

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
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

// 0.0.0.0 reaches this Mac but is no loopback address, so the server would see
// a request that is sent.
func TestVersion_AnAddressElsewhereGetsNoRequest(t *testing.T) {
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	t.Cleanup(srv.Close)
	_, err := Version(context.Background(), strings.Replace(srv.URL, "127.0.0.1", "0.0.0.0", 1))
	require.Equal(t, AnswerElsewhere, AnswerOf(err))
	require.Zero(t, requests.Load())
}
