package sessionhost

import (
	"context"
	"errors"
	"net"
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
