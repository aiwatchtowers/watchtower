package sessionstart

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionhost"
)

// fakeRouteHost is a session host on a pipe that announces features, takes
// one request after the hello and answers it with reply (none: silence).
type fakeRouteHost struct {
	features []string
	reply    func(sessionhost.FrameType, []byte) (sessionhost.FrameType, []byte)
	mute     bool // never answers the hello
	many     bool // answers every request, not only the first
	asked    chan sessionhost.FrameType
	payload  chan []byte
}

func (h *fakeRouteHost) dial(ctx context.Context, _ string) (*sessionhost.Client, error) {
	clientEnd, hostEnd := net.Pipe()
	h.asked = make(chan sessionhost.FrameType, 64)
	h.payload = make(chan []byte, 64)
	go func() {
		defer func() { _ = hostEnd.Close() }()
		if _, _, err := sessionhost.ReadFrame(hostEnd); err != nil || h.mute {
			_, _, _ = sessionhost.ReadFrame(hostEnd) // until the client goes
			return
		}
		hello, _ := json.Marshal(sessionhost.HelloMsg{Version: sessionhost.ProtocolVersion, Pid: 1, Features: h.features})
		if sessionhost.WriteFrame(hostEnd, sessionhost.HelloOK, hello) != nil {
			return
		}
		for {
			ft, p, err := sessionhost.ReadFrame(hostEnd)
			if err != nil {
				return
			}
			h.asked <- ft
			h.payload <- p
			if h.reply != nil {
				rt, rp := h.reply(ft, p)
				_ = sessionhost.WriteFrame(hostEnd, rt, rp)
			}
			if !h.many {
				_, _, _ = sessionhost.ReadFrame(hostEnd) // until the client goes
				return
			}
		}
	}()
	return sessionhost.NewClient(ctx, clientEnd) //nolint:wrapcheck // the real Dial's error
}

// nothingAsked fails when the host got a request after the hello.
func (h *fakeRouteHost) nothingAsked(t *testing.T) {
	t.Helper()
	synctest.Wait()
	select {
	case ft := <-h.asked:
		t.Fatalf("the host was sent frame %#x", ft)
	default:
	}
}

var (
	oldHost = []string{sessionhost.FeaturePromptState, sessionhost.FeatureRowGuard, sessionhost.FeatureNativeLine}
	newHost = append(append([]string(nil), oldHost...), sessionhost.FeatureRouteThread)
)

func registered(sessionhost.FrameType, []byte) (sessionhost.FrameType, []byte) {
	return sessionhost.RouteRegistered, []byte("{}")
}

func TestRegisterRouteCodexNeedsTheRouteThreadHost(t *testing.T) {
	codex := sessionhost.RegisterRouteMsg{RunToken: "tok", Kind: sessionagent.RouteCodexAppServer, Socket: "/s/cx-00000001"}
	t.Run("an old host is sent nothing", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := &fakeRouteHost{features: oldHost, reply: registered}
			if err := Dialer(h.dial).RegisterRoute(t.Context(), codex, "host.sock", time.Second); !errors.Is(err, sessionhost.ErrFeatureMissing) {
				t.Fatalf("RegisterRoute = %v, want ErrFeatureMissing", err)
			}
			h.nothingAsked(t)
		})
	})
	t.Run("a new host gets the relay's empty thread", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := &fakeRouteHost{features: newHost, reply: registered}
			if err := Dialer(h.dial).RegisterRoute(t.Context(), codex, "host.sock", time.Second); err != nil {
				t.Fatalf("RegisterRoute = %v", err)
			}
			if ft := <-h.asked; ft != sessionhost.RegisterRoute {
				t.Fatalf("frame %#x, want RegisterRoute", ft)
			}
			var got sessionhost.RegisterRouteMsg
			if err := json.Unmarshal(<-h.payload, &got); err != nil || got != codex {
				t.Fatalf("sent %+v (%v), want %+v", got, err, codex)
			}
		})
	})
	t.Run("Claude's channel needs no feature", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := &fakeRouteHost{features: oldHost, reply: registered}
			m := sessionhost.RegisterRouteMsg{RunToken: "tok", Kind: sessionagent.RouteClaudeSocket, Socket: "/s/c.sock", Secret: "x", Conversation: "conv"}
			if err := Dialer(h.dial).RegisterRoute(t.Context(), m, "host.sock", time.Second); err != nil {
				t.Fatalf("RegisterRoute = %v", err)
			}
			if ft := <-h.asked; ft != sessionhost.RegisterRoute {
				t.Fatalf("frame %#x, want RegisterRoute", ft)
			}
		})
	})
	t.Run("a host that never answers: the wait ends it", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := &fakeRouteHost{features: newHost, mute: true}
			start := time.Now()
			err := Dialer(h.dial).RegisterRoute(t.Context(), codex, "host.sock", time.Second)
			if err == nil {
				t.Fatal("RegisterRoute = nil on a silent host")
			}
			if waited := time.Since(start); waited > time.Second {
				t.Errorf("waited %v, want the 1 s bound", waited)
			}
		})
	})
	t.Run("no host", func(t *testing.T) {
		gone := errors.New("no host")
		d := Dialer(func(context.Context, string) (*sessionhost.Client, error) { return nil, gone })
		if err := d.RegisterRoute(t.Context(), codex, "host.sock", time.Second); !errors.Is(err, gone) {
			t.Fatalf("RegisterRoute = %v, want the dial's error", err)
		}
	})
}

func TestRouteThreadThroughTheDialer(t *testing.T) {
	t.Run("the host's answer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := &fakeRouteHost{features: newHost, reply: func(sessionhost.FrameType, []byte) (sessionhost.FrameType, []byte) {
				return sessionhost.RouteThreadReply, []byte(`{"thread":"thread-b"}`)
			}}
			got, err := Dialer(h.dial).RouteThread(t.Context(), "tok", "", "host.sock", time.Second)
			if err != nil || got != "thread-b" {
				t.Fatalf("RouteThread = %q, %v; want thread-b", got, err)
			}
			var m sessionhost.RouteThreadMsg
			if ft := <-h.asked; ft != sessionhost.RouteThread {
				t.Fatalf("frame %#x, want RouteThread", ft)
			}
			if err := json.Unmarshal(<-h.payload, &m); err != nil || m.RunToken != "tok" {
				t.Fatalf("asked %+v (%v)", m, err)
			}
		})
	})
	t.Run("it waits for the wanted thread and takes no other", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			answers := []string{"", "thread-old", "thread-new"}
			h := &fakeRouteHost{features: newHost, many: true, reply: func(sessionhost.FrameType, []byte) (sessionhost.FrameType, []byte) {
				thread := answers[0]
				if len(answers) > 1 {
					answers = answers[1:]
				}
				return sessionhost.RouteThreadReply, []byte(`{"thread":"` + thread + `"}`)
			}}
			got, err := Dialer(h.dial).RouteThread(t.Context(), "tok", "thread-new", "host.sock", time.Second)
			if err != nil || got != "thread-new" {
				t.Fatalf("RouteThread = %q, %v; want thread-new after two other answers", got, err)
			}
			if n := len(h.asked); n != 3 {
				t.Errorf("asked %d times, want 3", n)
			}
		})
	})
	t.Run("the wanted thread never comes: the last one read, within the wait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := &fakeRouteHost{features: newHost, many: true, reply: func(sessionhost.FrameType, []byte) (sessionhost.FrameType, []byte) {
				return sessionhost.RouteThreadReply, []byte(`{"thread":"thread-old"}`)
			}}
			start := time.Now()
			got, err := Dialer(h.dial).RouteThread(t.Context(), "tok", "thread-new", "host.sock", time.Second)
			if err != nil || got != "thread-old" {
				t.Fatalf("RouteThread = %q, %v; want the last thread read", got, err)
			}
			if waited := time.Since(start); waited > time.Second {
				t.Errorf("waited %v, want the 1 s bound", waited)
			}
		})
	})
	t.Run("an old host is never asked", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := &fakeRouteHost{features: oldHost}
			if _, err := Dialer(h.dial).RouteThread(t.Context(), "tok", "", "host.sock", time.Second); !errors.Is(err, sessionhost.ErrFeatureMissing) {
				t.Fatalf("RouteThread = %v, want ErrFeatureMissing", err)
			}
			h.nothingAsked(t)
		})
	})
	t.Run("a host that does not answer within the wait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := &fakeRouteHost{features: newHost} // takes the request, never answers
			start := time.Now()
			if got, err := Dialer(h.dial).RouteThread(t.Context(), "tok", "", "host.sock", time.Second); err == nil {
				t.Fatalf("RouteThread = %q, nil on a silent host", got)
			}
			if waited := time.Since(start); waited > time.Second {
				t.Errorf("waited %v, want the 1 s bound", waited)
			}
		})
	})
}
