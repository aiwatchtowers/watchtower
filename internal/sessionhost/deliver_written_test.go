package sessionhost

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
)

// shortConn is a connection whose every Write sends n bytes and fails.
type shortConn struct {
	net.Conn
	n int
}

func (c shortConn) Write([]byte) (int, error) { return c.n, errors.New("broken pipe") }

// A Deliver whose write sent none of the request's bytes is not written, so
// the caller may send the line again; once any byte went out the host may
// have read it, so it is not (#3436, never twice).
func TestDeliverNotWrittenOnlyWhenNoByteWentOut(t *testing.T) {
	for _, n := range []int{0, 1, 4} {
		client, host := net.Pipe()
		t.Cleanup(func() { _ = client.Close(); _ = host.Close() })
		c := &Client{nc: shortConn{Conn: client, n: n}, turn: make(chan struct{}, 1)}
		_, err := c.Deliver(context.Background(), DeliverReq{Row: 1, Run: "r1", Launch: 1, Text: "line"},
			func(context.Context) DeliverCheckReplyMsg { return DeliverCheckReplyMsg{} })
		if err == nil {
			t.Fatalf("n=%d: Deliver succeeded on a broken write", n)
		}
		if got := errors.Is(err, ErrDeliverNotWritten); got != (n == 0) {
			t.Errorf("n=%d: errors.Is(err, ErrDeliverNotWritten) = %v (err %v)", n, got, err)
		}
	}
}

// countConn counts the bytes written to it and fails no write.
type countConn struct {
	net.Conn
	wrote *int
}

func (c countConn) Write(p []byte) (int, error) { *c.wrote += len(p); return len(p), nil }

// A Deliver too large for one frame is refused before any I/O, and a retry
// cannot fix it: it is not "not written" (a requeue would loop forever),
// nothing reaches the host, and the connection stays usable (#3436).
func TestDeliverTooLargeIsRefusedNotRetried(t *testing.T) {
	client, host := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = host.Close() })
	wrote := 0
	c := &Client{nc: countConn{Conn: client, wrote: &wrote}, turn: make(chan struct{}, 1)}
	_, err := c.Deliver(context.Background(), DeliverReq{Row: 1, Run: "r1", Launch: 1, Text: strings.Repeat("x", MaxPayload)},
		func(context.Context) DeliverCheckReplyMsg { return DeliverCheckReplyMsg{} })
	if !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("err = %v, want ErrFrameTooLarge", err)
	}
	if errors.Is(err, ErrDeliverNotWritten) {
		t.Errorf("an oversized Deliver reads as not written, so it would be requeued: %v", err)
	}
	if wrote != 0 {
		t.Errorf("%d bytes went out", wrote)
	}
	if c.dead.Load() {
		t.Error("the refusal closed a connection nothing was written on")
	}
}
