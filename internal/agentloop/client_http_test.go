package agentloop

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"watchtower/internal/harness/localserver"
	"watchtower/internal/tools"
)

// A call marked with localserver.CallOptions reaches a server on this Mac directly,
// whatever proxy is set; an ordinary one keeps using the proxy.
func TestChat_CallWithOptionsSkipsTheProxy(t *testing.T) {
	var direct, proxied atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		direct.Add(1)
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	t.Cleanup(server.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxied.Add(1)
		http.Error(w, "proxied", http.StatusBadGateway)
	}))
	t.Cleanup(proxy.Close)
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	def := http.DefaultTransport.(*http.Transport)
	old := def.Proxy
	def.Proxy = http.ProxyURL(proxyURL)
	t.Cleanup(func() { def.Proxy = old })

	c := NewClient("m", strings.Replace(server.URL, "127.0.0.1", "LOCALHOST", 1), nil, tools.Binding{})
	if _, err := c.chat(localserver.WithCallOptions(t.Context(), localserver.CallOptions{}), nil, nil, nil); err != nil {
		t.Fatalf("chat with options: %v", err)
	}
	if direct.Load() != 1 || proxied.Load() != 0 {
		t.Fatalf("with options: direct=%d proxied=%d, want 1 and 0", direct.Load(), proxied.Load())
	}
	if _, err := c.chat(t.Context(), nil, nil, nil); err == nil {
		t.Error("chat without options: want the proxy's error")
	}
	if direct.Load() != 1 || proxied.Load() != 1 {
		t.Errorf("without options: direct=%d proxied=%d, want 1 and 1", direct.Load(), proxied.Load())
	}
}

// The runtime-B client waits a bounded time for response headers (a server
// that never answers fails the turn) but carries no total timeout, which would
// cut a long generation short.
func TestNewClient_HTTPClientIsBounded(t *testing.T) {
	c := NewClient("m", "", nil, tools.Binding{})
	tr, ok := c.httpc.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("httpc.Transport = %T, want *http.Transport", c.httpc.Transport)
	}
	if tr.ResponseHeaderTimeout <= 0 {
		t.Error("ResponseHeaderTimeout unset: a server that never answers hangs the turn")
	}
	if c.httpc.Timeout != 0 {
		t.Errorf("Timeout = %v, want none (a total bound would cut long generations)", c.httpc.Timeout)
	}
}
