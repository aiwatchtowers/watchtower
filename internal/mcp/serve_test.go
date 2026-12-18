package mcp

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// The reader hands the SDK each valid message on its own line, so two
// messages run together still read as two; bad input ends the calls once
// and every later read repeats the error.
func TestReadEndReaderFrames(t *testing.T) {
	ended := 0
	in := io.NopCloser(strings.NewReader(
		`{"jsonrpc":"2.0","method":"ping","id":1}{"jsonrpc":"2.0","method":"ping","id":2}` + " oops"))
	r := NewReadEndReader(in, func() { ended++ })
	var got bytes.Buffer
	_, err := io.Copy(&got, r)
	require.Error(t, err)
	assert.Equal(t, `{"jsonrpc":"2.0","method":"ping","id":1}`+"\n"+`{"jsonrpc":"2.0","method":"ping","id":2}`+"\n", got.String())
	assert.Equal(t, 1, ended)
	_, err2 := r.Read(make([]byte, 8))
	assert.Equal(t, err, err2)
	assert.Equal(t, 1, ended)

	r = NewReadEndReader(io.NopCloser(strings.NewReader("")), func() { ended++ })
	_, err = r.Read(make([]byte, 8))
	assert.ErrorIs(t, err, io.EOF)
	assert.Equal(t, 2, ended)
}

// blocked is a served tool whose call is in flight.
type blocked struct {
	stdin   io.Closer
	stop    context.CancelFunc
	release chan struct{} // lets the call return
	ended   chan error    // its ctx's error, once that ended
	served  chan error
	replies *bufio.Scanner
}

func serveBlocked(t *testing.T, heedsCtx bool) *blocked {
	t.Helper()
	b := &blocked{release: make(chan struct{}), ended: make(chan error, 1), served: make(chan error, 1)}
	entered := make(chan struct{})
	database := seedDB(t)
	reg := tools.New(database)
	require.NoError(t, reg.Register(&tools.Tool{Name: "blocks", Description: "d", Access: tools.AccessRead,
		Surfaces: []string{"main"}, InputSchema: &jsonschema.Schema{Type: "object"},
		Execute: func(ctx context.Context, _ *db.DB, _ tools.Call) (any, error) {
			close(entered)
			ended := ctx.Done()
			if !heedsCtx {
				ended = nil
			}
			select {
			case <-ended:
				b.ended <- ctx.Err()
				return nil, ctx.Err()
			case <-b.release:
				return "answered", nil
			}
		}}))
	srv := NewServer(database, WithRegistry(reg, tools.Binding{Surface: "main"}))
	in, stdin := io.Pipe()
	stdout, out := io.Pipe()
	ctx, stop := context.WithCancel(context.Background())
	b.stdin, b.stop, b.replies = stdin, stop, bufio.NewScanner(stdout)
	go func() { b.served <- srv.serve(ctx, in, out); _ = out.Close() }()
	t.Cleanup(func() { stop(); _ = stdout.Close(); _ = stdin.Close() })
	send := func(line string) {
		_, err := fmt.Fprintln(stdin, line)
		require.NoError(t, err)
	}
	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`)
	require.True(t, b.replies.Scan())
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"blocks","arguments":{}}}`)
	<-entered
	return b
}

// discardReplies keeps a reply nobody looks at from blocking the server.
func (b *blocked) discardReplies() {
	go func() {
		for b.replies.Scan() {
		}
	}()
}

func recv(t *testing.T, c <-chan error) error {
	t.Helper()
	select {
	case err := <-c:
		return err
	case <-time.After(20 * time.Second):
		t.Fatal("nothing happened")
		return nil
	}
}

// The client gone: its calls end, and the server returns without an error.
func TestServe_StdinEndEndsTheCalls(t *testing.T) {
	b := serveBlocked(t, true)
	b.discardReplies()
	require.NoError(t, b.stdin.Close())
	assert.ErrorIs(t, recv(t, b.ended), context.Canceled)
	require.NoError(t, recv(t, b.served))
}

// The process told to stop: every call ends.
func TestServe_StopEndsEveryCall(t *testing.T) {
	b := serveBlocked(t, true)
	b.discardReplies()
	b.stop()
	assert.ErrorIs(t, recv(t, b.ended), context.Canceled)
	assert.ErrorIs(t, recv(t, b.served), context.Canceled)
}

// A call that does not heed its ctx cannot keep a stopped server.
func TestServe_StopDoesNotWaitForever(t *testing.T) {
	prev := stopGrace
	stopGrace = 10 * time.Millisecond
	t.Cleanup(func() { stopGrace = prev })
	b := serveBlocked(t, false)
	t.Cleanup(func() { close(b.release) })
	b.stop()
	assert.ErrorIs(t, recv(t, b.served), context.Canceled)
}
