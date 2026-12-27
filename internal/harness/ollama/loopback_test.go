package ollama

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/localserver"
)

// useProxy sends every request of a transport that honours the proxy
// environment through a counting proxy. Go reads that environment once per
// process and exempts a lower-case "localhost", so the test replaces the
// proxy function instead, with one that exempts nothing.
func useProxy(t *testing.T) *atomic.Int32 {
	t.Helper()
	var seen atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		seen.Add(1)
		http.Error(w, "proxied", http.StatusBadGateway)
	}))
	t.Cleanup(srv.Close)
	proxy, err := url.Parse(srv.URL)
	require.NoError(t, err)

	def := http.DefaultTransport.(*http.Transport)
	old := def.Proxy
	def.Proxy = http.ProxyURL(proxy)
	t.Cleanup(func() { def.Proxy = old })
	return &seen
}

func TestLocalRequests_NeverUseAProxy(t *testing.T) {
	for _, host := range []string{"LOCALHOST", "localhost", "127.0.0.1"} {
		t.Run(host, func(t *testing.T) {
			seen := useProxy(t)
			withHost := func(rawURL string) string { return strings.Replace(rawURL, "127.0.0.1", host, 1) }

			f := newFakeOllama()
			st, err := CheckLocal(context.Background(), withHost(f.start(t)), "acme")
			require.NoError(t, err)
			require.True(t, st.OnThisMac)
			st, err = CheckOnThisMac(context.Background(), withHost(f.start(t)), "acme")
			require.NoError(t, err)
			require.True(t, st.OnThisMac)

			for name, call := range chatCalls {
				answer := okReply
				if name == "Query" {
					answer = "data: [DONE]\n"
				}
				server, got := bodyServer(t, answer)
				require.NoError(t, call(localserver.WithCallOptions(context.Background(), localserver.CallOptions{}), withHost(server)), name)
				require.Contains(t, *got, "raw text", name)
				require.Zero(t, seen.Load(), name)

				require.ErrorContains(t, call(context.Background(), withHost(server)), "HTTP 502", name)
				require.Equal(t, int32(1), seen.Swap(0), "%s without options uses the proxy as before", name)
			}
		})
	}
}

// remotePeer is a connection to a machine elsewhere that counts the writes.
type remotePeer struct {
	net.Conn
	writes *atomic.Int32
}

func (remotePeer) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.ParseIP("192.0.2.10"), Port: 11434}
}

func (p remotePeer) Write([]byte) (int, error) {
	p.writes.Add(1)
	return 0, errors.New("the peer got data")
}

// A hosts file can point "localhost" at another machine.
func TestLocalRequests_SendNothingToAPeerElsewhere(t *testing.T) {
	var dials, writes atomic.Int32
	old := dialContext
	t.Cleanup(func() { dialContext = old })
	dialContext = func(context.Context, string, string) (net.Conn, error) {
		dials.Add(1)
		client, server := net.Pipe()
		t.Cleanup(func() { _ = server.Close() })
		return remotePeer{Conn: client, writes: &writes}, nil
	}
	const base = "http://localhost:11434"

	st, err := CheckLocal(context.Background(), base, "acme")
	require.ErrorContains(t, err, "not on this Mac")
	require.Equal(t, localserver.State{}, st)
	st, err = CheckOnThisMac(context.Background(), base, "acme")
	require.ErrorContains(t, err, "not on this Mac")
	require.Equal(t, localserver.State{}, st)
	for name, call := range chatCalls {
		require.ErrorContains(t, call(localserver.WithCallOptions(context.Background(), localserver.CallOptions{}), base), "not on this Mac", name)
	}
	require.Equal(t, int32(2+len(chatCalls)), dials.Load(), "each request reached the dialer")
	require.Zero(t, writes.Load())

	require.Error(t, chatCalls["Generate"](context.Background(), base))
	require.NotZero(t, writes.Load(), "a call without options connects as before")
}

// A caller that skips Do must not reach the shared client's proxy or its
// unchecked connections.
func TestNewHTTPClient_RefusesALocalRequestThatSkipsDo(t *testing.T) {
	server, got := bodyServer(t, okReply)
	req, err := http.NewRequestWithContext(localserver.WithCallOptions(context.Background(), localserver.CallOptions{}),
		http.MethodPost, server, strings.NewReader("raw text"))
	require.NoError(t, err)
	resp, err := NewHTTPClient().Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	require.ErrorContains(t, err, "ollama.Do")
	require.Empty(t, *got)
}
