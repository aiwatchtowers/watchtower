package ollama

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"

	"watchtower/internal/harness/localserver"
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
// a legitimately long generation or stream is never cut short. Send its
// requests with Do.
func NewHTTPClient() *http.Client {
	t := newTransport()
	proxy := t.Proxy
	// Asked before every request, so a call that must stay on this Mac but
	// skipped Do stops here, before a proxy or an unchecked connection.
	t.Proxy = func(req *http.Request) (*url.URL, error) {
		if staysOnThisMac(req) {
			return nil, errors.New("a request that must stay on this Mac was not sent with ollama.Do")
		}
		if proxy == nil {
			return nil, nil
		}
		return proxy(req)
	}
	return &http.Client{Transport: t, CheckRedirect: checkRedirect}
}

func newTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = dialContext
	t.TLSHandshakeTimeout = 10 * time.Second
	t.ResponseHeaderTimeout = responseHeaderTimeout
	return t
}

// Do sends req with c, except for a call made with CallOptions to a loopback
// address: that one goes through newLocalTransport. It has its own
// connections, because one that c opened was never checked.
func Do(c *http.Client, req *http.Request) (*http.Response, error) {
	if staysOnThisMac(req) {
		return localClient.Do(req) //nolint:gosec // G704: the address is the owner's own ai.ollama_url
	}
	return c.Do(req) //nolint:gosec // G704: as above
}

func staysOnThisMac(req *http.Request) bool {
	return localserver.HasCallOptions(req.Context()) && netsec.IsLoopbackHost(req.URL.Hostname())
}

var localClient = &http.Client{Transport: newLocalTransport(), CheckRedirect: checkRedirect}

// newLocalTransport reaches only this Mac: no proxy (Go's own exception for
// "localhost" is case-sensitive), and only connections whose peer is loopback.
func newLocalTransport() *http.Transport {
	t := newTransport()
	t.Proxy = nil
	t.DialContext = dialLoopback
	return t
}

// dialLoopback refuses a peer elsewhere before anything is sent to it: a
// hosts file can give "localhost" any address.
func dialLoopback(ctx context.Context, network, addr string) (net.Conn, error) {
	conn, err := dialContext(ctx, network, addr)
	if errors.Is(err, syscall.ECONNREFUSED) {
		conn, err = dialEachAddress(ctx, network, addr, err)
	}
	if err != nil {
		return nil, err
	}
	if peer, ok := conn.RemoteAddr().(*net.TCPAddr); !ok || !peer.IP.IsLoopback() {
		_ = conn.Close()
		return nil, fmt.Errorf("%s is %w: it connected to %s", addr, localserver.ErrElsewhere, conn.RemoteAddr())
	}
	return conn, nil
}

// lookupIPAddr resolves a name; a var so a test can give it two addresses.
var lookupIPAddr = net.DefaultResolver.LookupIPAddr

// dialEachAddress asks the addresses of a refused name one by one. The dialer
// reports only one of their errors, and nothing listens only when all refuse:
// then the error is refused.
func dialEachAddress(ctx context.Context, network, addr string, refused error) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("reading the address %s: %w", addr, err)
	}
	if net.ParseIP(host) != nil {
		return nil, refused
	}
	ips, err := lookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("looking up %s: %w", host, err)
	}
	for _, ip := range ips {
		if !ip.IP.IsLoopback() {
			return nil, fmt.Errorf("%s is %w: it stands for %s", host, localserver.ErrElsewhere, ip.IP)
		}
		conn, err := dialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return conn, err
		}
	}
	return nil, refused
}

// checkRedirect keeps a call made with CallOptions on the server it was sent
// to: a 307 repeats the POST body, so following it would send the prompt
// somewhere CheckLocal never looked at. Other calls follow redirects as Go
// does by default, 10-hop cap included (a CheckRedirect replaces it).
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return fmt.Errorf("stopped after %d redirects", len(via))
	}
	if !localserver.HasCallOptions(req.Context()) {
		return nil
	}
	if from := via[0].URL; req.URL.Scheme != from.Scheme || !strings.EqualFold(req.URL.Host, from.Host) {
		return fmt.Errorf("redirect refused: the model server at %s pointed to %s://%s", from.Host, req.URL.Scheme, req.URL.Host)
	}
	return nil
}
