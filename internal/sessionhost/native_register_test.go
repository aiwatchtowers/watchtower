package sessionhost

import (
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"

	"watchtower/internal/sessionagent"
)

const (
	markSecret = "marker-secret-7f3a"
	markToken  = "marker-token-91bc"
)

// tokenStub prints the run token its environment holds, then stays up.
const tokenStub = `printf 'ready<%s>' "$WATCHTOWER_RUN_TOKEN"; exec cat`

var runTokenShape = regexp.MustCompile(`ready<([0-9a-f]{64})>`)

func (st *stubSession) childToken() string {
	st.t.Helper()
	m := runTokenShape.FindSubmatch(st.waitRing(">"))
	if m == nil {
		st.t.Fatal("the child's environment holds no 64-hex run token")
	}
	return string(m[1])
}

func claudeAddress(token, suffix string) RegisterRouteMsg {
	return RegisterRouteMsg{
		RunToken: token, Kind: sessionagent.RouteClaudeSocket, Socket: "/tmp/acme/" + suffix + ".sock",
		Secret: "secret-" + suffix, Conversation: "conversation-" + suffix, Transcript: "/tmp/acme/" + suffix + ".jsonl",
	}
}

func stored(m RegisterRouteMsg) RegisterRouteMsg {
	m.RunToken = ""
	return m
}

func wantRefused(t *testing.T, err error, code string) {
	t.Helper()
	var he *HostError
	if !errors.As(err, &he) || he.Code != code {
		t.Fatalf("RegisterRoute = %v, want code %s", err, code)
	}
}

func wantAddress(t *testing.T, s *session, want RegisterRouteMsg) {
	t.Helper()
	got, ok := s.routeAddress()
	if !ok || got != stored(want) {
		t.Fatalf("address = %v (%v), want the one registered", got, ok)
	}
}

func wantNoAddress(t *testing.T, s *session) {
	t.Helper()
	if _, ok := s.routeAddress(); ok {
		t.Fatal("the session holds an address nobody registered for it")
	}
}

func TestLaunchGivesEachRunItsOwnToken(t *testing.T) {
	st := newStub(t, Options{}, "claude", tokenStub)
	first := st.childToken()
	_ = syscall.Kill(-st.info.Pid, syscall.SIGKILL)
	<-st.exited
	ctl := dial(t, st.path)
	ctl.send(Forget, AttachReq{Row: st.info.Row, Run: st.info.Run})
	ctl.expect(Forgot)

	// The app's own launch environment may carry an outer run's token (the
	// app started from a session): the child sees its own alone.
	ctl.launchAgent(1, "claude", tokenStub, RunTokenEnv+"="+first, RunTokenEnv+"="+markToken)
	next := &stubSession{t: t, srv: st.srv, path: st.path, sess: st.srv.lookup(1, "r1")}
	second := next.childToken()
	if first == second {
		t.Fatal("two runs of one row share a token")
	}
	ctl.send(List, nil)
	listed := string(ctl.expect(Listed))
	if strings.Contains(listed, second) || strings.Contains(listed, "token") {
		t.Fatal("the session list carries the run token")
	}
}

// A shell runs no agent: it gets no token, and not an outer run's either.
func TestLaunchGivesAShellNoOwnToken(t *testing.T) {
	path, _ := startHost(t, Options{})
	c := dial(t, path)
	c.launch(1, `printf 'ready<%s>' "${WATCHTOWER_RUN_TOKEN-unset}"; exec cat`, RunTokenEnv+"="+markToken)
	out := c.outputUntil(func(s string) bool { return strings.Contains(s, ">") })
	if out != "ready<unset>" {
		t.Fatal("a shell's environment holds a run token")
	}
}

func TestRegisterRouteFindsTheRunByToken(t *testing.T) {
	st := newStub(t, Options{}, "claude", tokenStub)
	other := launchStub(t, st.srv, st.path, 2, "claude", tokenStub)
	want := claudeAddress(st.childToken(), "a")
	if err := st.hub().RegisterRoute(ctxT(t), want); err != nil {
		t.Fatal(err)
	}
	wantAddress(t, st.sess, want)
	wantNoAddress(t, other.sess)
}

func TestRegisterRouteFindsACodexRun(t *testing.T) {
	st := newStub(t, Options{}, "codex", tokenStub)
	want := RegisterRouteMsg{RunToken: st.childToken(), Kind: sessionagent.RouteCodexAppServer,
		Socket: "/tmp/acme/c.sock", Conversation: "thread-a"}
	if err := st.hub().RegisterRoute(ctxT(t), want); err != nil {
		t.Fatal(err)
	}
	wantAddress(t, st.sess, want)
}

func TestRegisterRouteRefusesAnOldToken(t *testing.T) {
	st := newStub(t, Options{}, "claude", tokenStub)
	old := claudeAddress(st.childToken(), "a")
	cl := st.hub()
	if err := cl.RegisterRoute(ctxT(t), old); err != nil {
		t.Fatal(err)
	}
	_ = syscall.Kill(-st.info.Pid, syscall.SIGKILL)
	<-st.exited
	// The run is over but not forgotten: neither its address nor its token
	// outlives it.
	wantNoAddress(t, st.sess)
	wantRefused(t, cl.RegisterRoute(ctxT(t), old), ErrorUnknownRun)

	ctl := dial(t, st.path)
	ctl.send(Forget, AttachReq{Row: st.info.Row, Run: st.info.Run})
	ctl.expect(Forgot)
	next := launchStub(t, st.srv, st.path, 1, "claude", tokenStub)
	next.childToken()
	wantRefused(t, cl.RegisterRoute(ctxT(t), old), ErrorUnknownRun)
	wantNoAddress(t, next.sess)
}

// P1: after /clear the run's conversation is another one; nothing of the
// first registration stays beside the second.
func TestRegisterRouteReplacesTheAddress(t *testing.T) {
	st := newStub(t, Options{}, "claude", tokenStub)
	cl, token := st.hub(), st.childToken()
	for _, suffix := range []string{"a", "b"} {
		m := claudeAddress(token, suffix)
		m.Socket = "/tmp/acme/run.sock" // the process, and so its socket, is the same
		if err := cl.RegisterRoute(ctxT(t), m); err != nil {
			t.Fatal(err)
		}
		wantAddress(t, st.sess, m)
	}
}

// An agent the run's own agent started inherits the run token but listens on
// a socket of its own: it must not take the run's place.
func TestRegisterRouteRefusesASecondSocket(t *testing.T) {
	st := newStub(t, Options{}, "claude", tokenStub)
	cl, token := st.hub(), st.childToken()
	first := claudeAddress(token, "a")
	if err := cl.RegisterRoute(ctxT(t), first); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, cl.RegisterRoute(ctxT(t), claudeAddress(token, "b")), ErrorBadRoute)
	wantAddress(t, st.sess, first)
}

// An address the host could not send to is refused whole, and the one
// registered before it stays.
func TestRegisterRouteRefusesABadRoute(t *testing.T) {
	st := newStub(t, Options{}, "claude", tokenStub)
	cl := st.hub()
	good := claudeAddress(st.childToken(), "a")
	if err := cl.RegisterRoute(ctxT(t), good); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*RegisterRouteMsg){
		"no kind":             func(m *RegisterRouteMsg) { m.Kind = "" },
		"another agent":       func(m *RegisterRouteMsg) { m.Kind = sessionagent.RouteCodexAppServer },
		"relative socket":     func(m *RegisterRouteMsg) { m.Socket = "a.sock" },
		"no secret":           func(m *RegisterRouteMsg) { m.Secret = "" },
		"no conversation":     func(m *RegisterRouteMsg) { m.Conversation = "" },
		"no transcript":       func(m *RegisterRouteMsg) { m.Transcript = "" },
		"relative transcript": func(m *RegisterRouteMsg) { m.Transcript = "a.jsonl" },
	} {
		t.Run(name, func(t *testing.T) {
			m := good
			change(&m)
			wantRefused(t, cl.RegisterRoute(ctxT(t), m), ErrorBadRoute)
			wantAddress(t, st.sess, good)
		})
	}

	codex := launchStub(t, st.srv, st.path, 2, "codex", tokenStub)
	wantRefused(t, cl.RegisterRoute(ctxT(t), RegisterRouteMsg{RunToken: codex.childToken(),
		Kind: sessionagent.RouteCodexAppServer, Socket: "c.sock"}), ErrorBadRoute)
	wantNoAddress(t, codex.sess)
}

// P30: codex-run's relay registers an empty thread while the screen opens
// another one. The host keeps it, and no line matches it: lines paste.
func TestRegisterRouteKeepsACodexRunsEmptyThread(t *testing.T) {
	st := newStub(t, Options{}, "codex", tokenStub)
	cl, token := st.hub(), st.childToken()
	for _, thread := range []string{"thread-a", "", "thread-b"} {
		m := RegisterRouteMsg{RunToken: token, Kind: sessionagent.RouteCodexAppServer,
			Socket: "/tmp/acme/c.sock", Conversation: thread}
		if err := cl.RegisterRoute(ctxT(t), m); err != nil {
			t.Fatal(err)
		}
		wantAddress(t, st.sess, m)
		if thread == "" {
			for _, conv := range []string{"", "thread-a"} {
				if usable, _, _ := st.sess.channelFor(conv); usable {
					t.Fatalf("an empty registration takes a line of conversation %q", conv)
				}
			}
		}
	}
}

// P30: a registration that reaches the host after a newer one of the same
// writer (a retry read after the relay gave up on it) is answered as taken
// and changes nothing: the host never goes back to the thread the screen left.
func TestRegisterRouteIgnoresAnOlderRevision(t *testing.T) {
	st := newStub(t, Options{}, "codex", tokenStub)
	cl, token := st.hub(), st.childToken()
	reg := func(thread string, rev uint64) RegisterRouteMsg {
		t.Helper()
		m := RegisterRouteMsg{RunToken: token, Kind: sessionagent.RouteCodexAppServer,
			Socket: "/tmp/acme/c.sock", Conversation: thread, Revision: rev}
		if err := cl.RegisterRoute(ctxT(t), m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	reg("thread-a", 1)
	b := reg("thread-b", 3)
	reg("thread-a", 2) // late
	wantAddress(t, st.sess, b)
	reg("", 1) // late
	wantAddress(t, st.sess, b)
	again := reg("thread-b", 3) // the newest sent again: taken again
	wantAddress(t, st.sess, again)
	wantAddress(t, st.sess, reg("", 4))
	if usable, _, _ := st.sess.channelFor("thread-a"); usable {
		t.Fatal("a late registration of thread-a takes its lines")
	}
}

// P32: RouteThread answers the thread registered for the live run its token
// names, and nothing to any other token. The reply never carries the token.
func TestRouteThreadAnswersOnlyTheLiveRun(t *testing.T) {
	st := newStub(t, Options{}, "codex", tokenStub)
	other := launchStub(t, st.srv, st.path, 2, "codex", tokenStub)
	cl, token, otherToken := st.hub(), st.childToken(), other.childToken()
	if !cl.Supports(FeatureRouteThread) {
		t.Fatalf("features = %v, want %q", cl.Features(), FeatureRouteThread)
	}
	ask := func(tok string) string {
		t.Helper()
		got, err := cl.RouteThread(ctxT(t), tok)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := ask(token); got != "" {
		t.Fatalf("thread of a run with no route = %q, want \"\"", got)
	}
	register := func(tok, thread string) {
		t.Helper()
		if err := cl.RegisterRoute(ctxT(t), RegisterRouteMsg{RunToken: tok, Kind: sessionagent.RouteCodexAppServer,
			Socket: "/tmp/acme/c.sock", Conversation: thread}); err != nil {
			t.Fatal(err)
		}
	}
	register(token, "thread-a")
	register(otherToken, "thread-other")
	for name, c := range map[string]struct{ token, want string }{
		"the live run":  {token, "thread-a"},
		"another run":   {otherToken, "thread-other"},
		"unknown token": {strings.Repeat("0", 64), ""},
		"empty token":   {"", ""},
	} {
		if got := ask(c.token); got != c.want {
			t.Errorf("%s: thread = %q, want %q", name, got, c.want)
		}
	}
	register(token, "")
	if got := ask(token); got != "" {
		t.Fatalf("thread after the relay's empty registration = %q", got)
	}
	register(token, "thread-b")

	// The raw reply holds the thread alone.
	raw := dial(t, st.path)
	raw.send(RouteThread, RouteThreadMsg{RunToken: token})
	p := raw.expect(RouteThreadReply)
	if strings.Contains(string(p), token) || string(p) != `{"thread":"thread-b"}` {
		t.Fatalf("reply = %s", p)
	}
	raw.send(RouteThread, []byte(`not json`))
	if p := raw.expect(RouteThreadReply); string(p) != `{"thread":""}` {
		t.Fatalf("reply to a malformed request = %s", p)
	}

	// The run ends: its token names nothing any more, nor in the next run.
	_ = syscall.Kill(-st.info.Pid, syscall.SIGKILL)
	<-st.exited
	if got := ask(token); got != "" {
		t.Fatalf("an ended run's token got %q", got)
	}
	ctl := dial(t, st.path)
	ctl.send(Forget, AttachReq{Row: st.info.Row, Run: st.info.Run})
	ctl.expect(Forgot)
	next := launchStub(t, st.srv, st.path, 1, "codex", tokenStub)
	nextToken := next.childToken()
	if got := ask(token); got != "" {
		t.Fatalf("the old token got %q from the next run", got)
	}
	if got := ask(nextToken); got != "" {
		t.Fatalf("the next run, unregistered, got %q", got)
	}
}

// An old host (no route_thread in its HelloOK) is never asked: it would skip
// the frame and never answer.
func TestRouteThreadNeverAsksAnOldHost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clientEnd, hostEnd := net.Pipe()
		asked := make(chan FrameType, 1)
		go func() {
			defer func() { _ = hostEnd.Close() }()
			if _, _, err := ReadFrame(hostEnd); err != nil {
				return
			}
			hello := HelloMsg{Version: ProtocolVersion, Pid: 1, Features: []string{FeaturePromptState, FeatureRowGuard, FeatureNativeLine}}
			if WriteFrame(hostEnd, HelloOK, encode(hello)) != nil {
				return
			}
			ft, _, err := ReadFrame(hostEnd)
			if err == nil {
				asked <- ft
			}
		}()
		cl, err := NewClient(t.Context(), clientEnd)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cl.RouteThread(t.Context(), "token"); !errors.Is(err, ErrFeatureMissing) {
			t.Fatalf("RouteThread on an old host = %v, want ErrFeatureMissing", err)
		}
		_ = cl.Close()
		synctest.Wait()
		select {
		case ft := <-asked:
			t.Fatalf("the old host was sent frame %#x", ft)
		default:
		}
	})
}

// The host goes away between the hello and the answer: an error, never a
// thread.
func TestRouteThreadHostGone(t *testing.T) {
	st := newStub(t, Options{}, "codex", tokenStub)
	token := st.childToken()
	cl := st.hub()
	_ = cl.nc.Close()
	if got, err := cl.RouteThread(ctxT(t), token); err == nil {
		t.Fatalf("RouteThread over a closed connection = %q", got)
	}
}

// An empty token names no run, a shell's (which has none) least of all.
func TestRegisterRouteRefusesAnEmptyToken(t *testing.T) {
	st := newStub(t, Options{}, "", tokenStub)
	wantRefused(t, st.hub().RegisterRoute(ctxT(t), claudeAddress("", "a")), ErrorUnknownRun)
	wantNoAddress(t, st.sess)
}

// The host restarted (the runs and their tokens went with it), or closes in
// the middle of the exchange: the registration fails, nothing is stored.
func TestRegisterRouteHostGone(t *testing.T) {
	st := newStub(t, Options{}, "claude", tokenStub)
	m := claudeAddress(st.childToken(), "a")
	restarted, err := Dial(ctxT(t), startServer(t, Options{}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restarted.Close() })
	wantRefused(t, restarted.RegisterRoute(ctxT(t), m), ErrorUnknownRun)

	cl := st.hub()
	_ = cl.nc.Close()
	if err := cl.RegisterRoute(ctxT(t), m); err == nil {
		t.Fatal("registered over a closed connection")
	}
	wantNoAddress(t, st.sess)
}

// P2.
func TestRegisterRouteNeverLeaksSecrets(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	add := func(s string) { mu.Lock(); defer mu.Unlock(); seen = append(seen, s) }
	st := newStub(t, Options{Logf: func(f string, a ...any) { add(fmt.Sprintf(f, a...)) }}, "claude", tokenStub)
	token := st.childToken()
	cl := st.hub()

	good := claudeAddress(token, "a")
	good.Secret = markSecret
	if err := cl.RegisterRoute(ctxT(t), good); err != nil {
		t.Fatal(err)
	}
	bad := good
	bad.Transcript = ""
	unknown := good
	unknown.RunToken = markToken
	for _, m := range []RegisterRouteMsg{bad, unknown} {
		err := cl.RegisterRoute(ctxT(t), m)
		if err == nil {
			t.Fatal("registered")
		}
		add(fmt.Sprintf("%v %+v %#v", err, err, err))
	}
	// Malformed on the wire: the decoder's own error would quote the value.
	raw := dial(t, st.path)
	raw.send(RegisterRoute, []byte(`{"run_token":"`+markToken+`","secret":"`+markSecret+`","socket":"`+markSecret))
	add(string(raw.expect(Error)))
	raw.send(RegisterRoute, []byte(`{"`+markSecret+`":1,"secret":{"`+markToken+`":2}}`))
	add(string(raw.expect(Error)))
	add(fmt.Sprintf("%v %+v %#v %s", good, good, good, good))
	add(fmt.Sprintf("%v %+v %#v", &good, &good, &good))
	add(fmt.Sprintf("%+v", []RegisterRouteMsg{unknown}))
	add(fmt.Sprintf("%#v", struct{ M RegisterRouteMsg }{unknown}))

	mu.Lock()
	defer mu.Unlock()
	for i, s := range seen {
		for _, secret := range []string{markSecret, markToken, token} {
			if strings.Contains(s, secret) {
				t.Errorf("text %d carries a secret", i)
			}
		}
	}
	if s := fmt.Sprint(good); !strings.Contains(s, sessionagent.RouteClaudeSocket) {
		t.Errorf("String = %q, want the kind", s)
	}
}

// tokenHostStub prints the host socket its environment names.
const tokenHostStub = `printf 'ready<%s>' "${WATCHTOWER_RUN_HOST_SOCKET-unset}"; exec cat`

// The app itself may run inside a session of another host: a run sees the
// socket of its own host alone, a shell none.
func TestLaunchNamesTheRunsOwnHost(t *testing.T) {
	path, _ := startHost(t, Options{})
	outer := RunHostSocketEnv + "=/tmp/acme/outer.sock"
	for row, tc := range []struct{ agent, want string }{{"claude", path}, {"codex", path}, {"", "unset"}} {
		c := dial(t, path)
		c.launchAgent(int64(row+1), tc.agent, tokenHostStub, outer, outer)
		out := c.outputUntil(func(s string) bool { return strings.Contains(s, ">") })
		if out != "ready<"+tc.want+">" {
			t.Errorf("agent %q: %q, want socket %s", tc.agent, out, tc.want)
		}
	}
}

// P2: a peer at the host's path may answer with what it was sent; the error
// is one of the fixed codes whatever it says.
func TestRegisterRouteErrorHoldsNothingOfTheAnswer(t *testing.T) {
	m := claudeAddress(markToken, "a")
	m.Secret = markSecret
	for code, want := range map[string]string{
		ErrorUnknownRun: ErrorUnknownRun, ErrorBadRoute: ErrorBadRoute,
		markToken + markSecret: ErrorRouteRefused, "": ErrorRouteRefused,
	} {
		hook, host := net.Pipe()
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() { _ = host.Close() }()
			if _, _, err := ReadFrame(host); err != nil {
				return
			}
			_ = WriteFrame(host, HelloOK, encode(HelloMsg{Version: ProtocolVersion}))
			_, p, err := ReadFrame(host)
			if err != nil {
				return
			}
			_ = WriteFrame(host, Error, encode(ErrorMsg{Message: string(p), Code: code, Run: string(p)}))
		}()
		cl, err := NewClient(ctxT(t), hook)
		if err != nil {
			t.Fatal(err)
		}
		err = cl.RegisterRoute(ctxT(t), m)
		_ = cl.Close()
		<-done
		wantRefused(t, err, want)
		for e := err; e != nil; e = errors.Unwrap(e) {
			for _, s := range []string{fmt.Sprintf("%v", e), fmt.Sprintf("%+v", e), fmt.Sprintf("%#v", e)} {
				if strings.Contains(s, markToken) || strings.Contains(s, markSecret) {
					t.Fatal("the error repeats the host's answer")
				}
			}
		}
	}
}
