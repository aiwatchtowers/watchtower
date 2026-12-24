package ollama

import (
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"watchtower/internal/netsec"
)

// responseHeaderTimeout bounds how long a request waits for the server's
// response headers. It is deliberately not a short total timeout: a
// non-streaming chat completion sends its headers only once the whole
// generation is done, and a local model on modest hardware can take minutes
// over a large prompt. 15 minutes sits above the daemon's own per-call bound
// (digest.DaemonAICallTimeout, 10 minutes), so that deadline still governs
// daemon calls and this one only catches a server that accepted the
// connection and then never answered. A streaming response is not cut off
// once its headers arrive. A var so tests can shorten it.
var responseHeaderTimeout = 15 * time.Minute

// dialContext opens the client's connections; a var so a test can hand it an
// in-memory connection instead of a socket.
var dialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext

// NewHTTPClient returns the client for an OpenAI-compatible server: bounded
// dial, TLS handshake and wait for response headers, and no total timeout, so
// a legitimately long generation or stream is never cut short. A server on
// this Mac cannot redirect a request to another one (keepOnLocalServer).
func NewHTTPClient() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = dialContext
	t.TLSHandshakeTimeout = 10 * time.Second
	t.ResponseHeaderTimeout = responseHeaderTimeout
	return &http.Client{Transport: t, CheckRedirect: keepOnLocalServer}
}

// keepOnLocalServer refuses a redirect from a loopback server to any other
// host or port: a 307 repeats the POST body, so following it would send the
// prompt somewhere CheckLocal never looked at. Go's default 10-hop cap is kept
// (a CheckRedirect replaces it).
func keepOnLocalServer(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return fmt.Errorf("stopped after %d redirects", len(via))
	}
	if from := via[0].URL; netsec.IsLoopbackHost(from.Hostname()) && !strings.EqualFold(req.URL.Host, from.Host) {
		return fmt.Errorf("redirect refused: the local model server at %s pointed to %s", from.Host, req.URL.Host)
	}
	return nil
}
