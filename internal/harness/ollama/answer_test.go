package ollama

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/providers"

	"watchtower/internal/harness/localserver"
)

// checks are the ways to ask for the state of a model.
var checks = map[string]func(ctx context.Context, base, model string) (localserver.State, error){
	"CheckOnThisMac": CheckOnThisMac,
	"CheckLocal":     CheckLocal,
	"CheckLoaded":    CheckLoaded,
	"Look": func(ctx context.Context, base, model string) (localserver.State, error) {
		_, st, err := Look(ctx, base, model)
		return st, err
	},
}

func fakeServer(change func(*fakeOllama)) func(*testing.T) string {
	return func(t *testing.T) string {
		f := newFakeOllama()
		change(f)
		return f.start(t)
	}
}

// unlisted is a server that lists no model.
func unlisted(change func(*fakeOllama)) func(*testing.T) string {
	return fakeServer(func(f *fakeOllama) {
		f.tags = `{"models":[]}`
		change(f)
	})
}

// silentShow lists no model and never answers about one.
func silentShow(t *testing.T) string {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/tags" {
			<-release
			return
		}
		_, _ = w.Write([]byte(`{"models":[]}`))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	return srv.URL
}

func handlerServer(h http.HandlerFunc) func(*testing.T) string {
	return func(t *testing.T) string {
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		return srv.URL
	}
}

// stoppedServer is an address nothing listens at.
func stoppedServer(*testing.T) string {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	return srv.URL
}

func silentServer(t *testing.T) string {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	return srv.URL
}

var cutServer = handlerServer(func(w http.ResponseWriter, _ *http.Request) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		_ = conn.Close()
	}
})

func TestAnswer_EachResult(t *testing.T) {
	for name, tc := range map[string]struct {
		server func(*testing.T) string
		want   localserver.Answer
	}{
		"ready":                   {fakeServer(func(*fakeOllama) {}), localserver.AnswerReady},
		"refused":                 {stoppedServer, localserver.AnswerRefused},
		"list without the model":  {unlisted(func(f *fakeOllama) { f.noModel = true }), localserver.AnswerNoModel},
		"unlisted, but there":     {unlisted(func(*fakeOllama) {}), localserver.AnswerReady},
		"unlisted, in the cloud":  {unlisted(func(f *fakeOllama) { f.show = `{"model_info":{"a":1},"remote_model":"acme"}` }), localserver.AnswerElsewhere},
		"unlisted, HTTP 500":      {unlisted(func(f *fakeOllama) { f.status["/api/show"] = 500 }), localserver.AnswerInvalid},
		"unlisted, HTTP 400":      {unlisted(func(f *fakeOllama) { f.status["/api/show"] = 400 }), localserver.AnswerInvalid},
		"unlisted, no such page":  {unlisted(func(f *fakeOllama) { f.status["/api/show"] = 404 }), localserver.AnswerInvalid},
		"unlisted, not described": {unlisted(func(f *fakeOllama) { f.show = `{}` }), localserver.AnswerInvalid},
		"unlisted, unreadable":    {unlisted(func(f *fakeOllama) { f.show = `<html>` }), localserver.AnswerInvalid},
		"unlisted, no answer":     {silentShow, localserver.AnswerLate},
		"no answer in time":       {silentServer, localserver.AnswerLate},
		"connection cut":          {cutServer, localserver.AnswerInvalid},
		"another program":         {handlerServer(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) }), localserver.AnswerInvalid},
		"HTTP 500":                {fakeServer(func(f *fakeOllama) { f.status["/api/tags"] = 500 }), localserver.AnswerInvalid},
		"unreadable list":         {fakeServer(func(f *fakeOllama) { f.tags = `{"models":[` }), localserver.AnswerInvalid},
		"model not described":     {fakeServer(func(f *fakeOllama) { f.show = `{}` }), localserver.AnswerInvalid},
		"model in the cloud":      {fakeServer(func(f *fakeOllama) { f.show = `{"model_info":{"a":1},"remote_model":"acme"}` }), localserver.AnswerElsewhere},
		"address on another host": {func(*testing.T) string { return "http://192.0.2.10:11434" }, localserver.AnswerElsewhere},
	} {
		t.Run(name, func(t *testing.T) {
			for check, ask := range checks {
				limit := 10 * time.Second
				if tc.want == localserver.AnswerLate {
					limit = 100 * time.Millisecond
				}
				ctx, cancel := context.WithTimeout(context.Background(), limit)
				st, err := ask(ctx, tc.server(t), "acme")
				cancel()
				require.Equal(t, tc.want, localserver.AnswerFrom(st, err), "%s: %+v, %v", check, st, err)
			}
		})
	}
}

func TestAnswer_AnAddressOnAnotherHostGetsNoRequest(t *testing.T) {
	old := dialContext
	t.Cleanup(func() { dialContext = old })
	dialContext = func(context.Context, string, string) (net.Conn, error) {
		t.Error("a connection was opened")
		return nil, errors.New("not allowed")
	}
	for name, ask := range checks {
		st, err := ask(context.Background(), "http://192.0.2.10:11434", "acme")
		require.Equal(t, localserver.AnswerElsewhere, localserver.AnswerFrom(st, err), name)
	}
}

// A hosts file can point "localhost" at another machine.
func TestAnswer_APeerElsewhere(t *testing.T) {
	old := dialContext
	t.Cleanup(func() { dialContext = old })
	dialContext = func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		t.Cleanup(func() { _ = server.Close() })
		return remotePeer{Conn: client}, nil
	}
	require.Equal(t, localserver.AnswerElsewhere, localserver.AnswerFrom(CheckOnThisMac(context.Background(), "http://localhost:11434", "acme")))
}

func TestAnswer_ACancelledCallerIsNotLate(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	st, err := CheckOnThisMac(ctx, silentServer(t), "acme")
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, localserver.AnswerInvalid, localserver.AnswerFrom(st, err))
}

// The dialer reports one error for a name with two addresses, so each address
// is asked by itself before nothing is said to listen.
func TestAnswer_TwoAddressesBothMustRefuse(t *testing.T) {
	refuse := func(context.Context) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	}
	hang := func(ctx context.Context) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	oldDial, oldLookup := dialContext, lookupIPAddr
	t.Cleanup(func() { dialContext, lookupIPAddr = oldDial, oldLookup })
	v4, v6 := net.IPAddr{IP: net.IPv4(127, 0, 0, 1)}, net.IPAddr{IP: net.IPv6loopback}
	remote := net.IPAddr{IP: net.ParseIP("192.0.2.10")}

	for name, tc := range map[string]struct {
		addresses []net.IPAddr
		lookupErr error
		six       func(context.Context) (net.Conn, error)
		want      localserver.Answer
	}{
		"both refuse":             {[]net.IPAddr{v4, v6}, nil, refuse, localserver.AnswerRefused},
		"one refuses, one hangs":  {[]net.IPAddr{v4, v6}, nil, hang, localserver.AnswerLate},
		"one refuses, one is far": {[]net.IPAddr{v4, remote}, nil, refuse, localserver.AnswerElsewhere},
		"the lookup fails":        {nil, errors.New("no such host"), refuse, localserver.AnswerInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			lookupIPAddr = func(context.Context, string) ([]net.IPAddr, error) { return tc.addresses, tc.lookupErr }
			dialContext = func(ctx context.Context, _, addr string) (net.Conn, error) {
				switch addr {
				case "localhost:11434", "127.0.0.1:11434":
					return refuse(ctx)
				case "[::1]:11434":
					return tc.six(ctx)
				}
				t.Errorf("dialled %s", addr)
				return nil, errors.New("not allowed")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			// Not through the client, whose dial may outlive the request.
			_, err := dialLoopback(ctx, "tcp", "localhost:11434")
			require.Equal(t, tc.want, localserver.AnswerOf(err), "%v", err)
		})
	}
}

func TestAnswer_NoErrorPathLeavesItUnknown(t *testing.T) {
	servers := map[string]func(*testing.T) string{
		"stopped": stoppedServer, "silent": silentServer, "cut": cutServer,
		"address": func(*testing.T) string { return "http://localhost:port" },
		"load error": fakeServer(func(f *fakeOllama) {
			f.load = `{"error":"not enough memory"}`
		}),
		"no list":       fakeServer(func(f *fakeOllama) { f.tags = `{}` }),
		"not described": fakeServer(func(f *fakeOllama) { f.show = `{}` }),
	}
	for _, path := range []string{"/api/tags", "/api/show", "/api/generate", "/api/ps"} {
		servers["HTTP 500 at "+path] = fakeServer(func(f *fakeOllama) { f.status[path] = 500 })
		servers["redirect at "+path] = fakeServer(func(f *fakeOllama) { f.redirectTo, f.redirectPath = "http://example.com", path })
	}
	failed := map[string]bool{}
	for name, server := range servers {
		for check, ask := range checks {
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			st, err := ask(ctx, server(t), "acme")
			cancel()
			require.NotEqual(t, localserver.AnswerUnknown, localserver.AnswerFrom(st, err), "%s, %s: %v", name, check, err)
			if err != nil {
				failed[name] = true
				require.NotEqual(t, localserver.AnswerReady, localserver.AnswerFrom(st, err), "%s, %s", name, check)
				require.Equal(t, localserver.AnswerFrom(st, err), localserver.AnswerFrom(st, fmt.Errorf("wrapped: %w", err)), "%s, %s", name, check)
			}
		}
	}
	require.Len(t, failed, len(servers), "each server makes a check fail")
}

// Only a list that was read can say that the model is missing.
func TestAnswer_AStateAloneNeverSaysMissing(t *testing.T) {
	odd := errors.New("no check said this")
	require.Equal(t, localserver.AnswerUnknown, localserver.AnswerFrom(localserver.State{}, odd))
	require.Equal(t, localserver.AnswerUnknown, localserver.AnswerFrom(localserver.State{Reachable: true}, odd))
	require.Equal(t, localserver.AnswerElsewhere, localserver.AnswerFrom(localserver.State{}, nil), "an address elsewhere")
	require.Equal(t, localserver.AnswerNoModel, localserver.AnswerFrom(localserver.State{Reachable: true}, nil))

	refused := localserver.Checked(fmt.Errorf("ollama /api/show: %w", syscall.ECONNREFUSED))
	require.Equal(t, localserver.AnswerRefused, localserver.AnswerFrom(localserver.State{}, refused))
	for _, half := range []localserver.State{{Reachable: true}, {Reachable: true, Installed: true}, {Reachable: true, Installed: true, OnThisMac: true}, {Installed: true, OnThisMac: true}} {
		require.Equal(t, localserver.AnswerUnknown, localserver.AnswerFrom(half, odd), "%+v", half)
		require.Equal(t, localserver.AnswerInvalid, localserver.AnswerFrom(half, localserver.Checked(odd)), "%+v", half)
		require.Equal(t, localserver.AnswerLate, localserver.AnswerFrom(half, localserver.Checked(context.DeadlineExceeded)), "%+v", half)
		require.Equal(t, localserver.AnswerInvalid, localserver.AnswerFrom(half, refused), "%+v", half)
	}

	for _, tags := range []string{
		``, `{}`, `{"models":null}`, `{"models":[`, `<html>`,
		`{"models":[{}]}`, `{"models":[null]}`, `{"models":[{"id":"x"}]}`,
	} {
		url := fakeServer(func(f *fakeOllama) { f.tags = tags })(t)
		for check, ask := range checks {
			require.Equal(t, localserver.AnswerInvalid, localserver.AnswerFrom(ask(context.Background(), url, "acme")), "%s: %q", check, tags)
		}
	}
}

func TestAnswerOf_ACallThatFailedAfterItWasSent(t *testing.T) {
	ask := func(server string) error {
		ctx, cancel := context.WithTimeout(localserver.WithCallOptions(context.Background(), localserver.CallOptions{}), 100*time.Millisecond)
		defer cancel()
		_, _, _, err := NewGenerator("m", "m", server).Generate(ctx, "", "raw text", "")
		return err
	}
	answers := func(status int, body string) string {
		return handlerServer(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, body, status) })(t)
	}
	for name, tc := range map[string]struct {
		err  error
		want localserver.Answer
	}{
		"refused":       {ask(stoppedServer(t)), localserver.AnswerRefused},
		"no answer":     {ask(silentServer(t)), localserver.AnswerLate},
		"cut":           {ask(cutServer(t)), localserver.AnswerInvalid},
		"HTTP 503":      {ask(answers(503, "busy")), localserver.AnswerInvalid},
		"model removed": {ask(answers(404, "model not found")), localserver.AnswerNoModel},
		"any other":     {providers.WithFailure("ollama", providers.Unknown, errors.New("odd")), localserver.AnswerInvalid},
	} {
		require.Equal(t, tc.want, localserver.AnswerOf(tc.err), "%s: %v", name, tc.err)
	}
}
