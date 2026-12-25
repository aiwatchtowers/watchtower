package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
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
	r := NewReadEndReader(in, func(error) { ended++ })
	var got bytes.Buffer
	_, err := io.Copy(&got, r)
	require.Error(t, err)
	assert.Equal(t, `{"jsonrpc":"2.0","method":"ping","id":1}`+"\n"+`{"jsonrpc":"2.0","method":"ping","id":2}`+"\n", got.String())
	assert.Equal(t, 1, ended)
	_, err2 := r.Read(make([]byte, 8))
	assert.Equal(t, err, err2)
	assert.Equal(t, 1, ended)

	r = NewReadEndReader(io.NopCloser(strings.NewReader("")), func(error) { ended++ })
	_, err = r.Read(make([]byte, 8))
	assert.ErrorIs(t, err, io.EOF)
	assert.Equal(t, 2, ended)
}

// serving is a server with two tools whose calls stay in flight: "waits"
// waits for the owner, "writes" is a write the owner lets run unasked.
type serving struct {
	t       *testing.T
	d       *db.DB
	stdin   io.WriteCloser
	stop    context.CancelFunc
	entered chan string
	release chan struct{} // lets the write land
	ended   chan error    // the waiting call's ctx error
	cut     chan error    // the write's
	served  chan error
	replies *bufio.Scanner
	calls   int
}

func serveTools(t *testing.T, protocol string, writeHeedsCtx bool) *serving {
	t.Helper()
	s := &serving{t: t, d: seedDB(t), entered: make(chan string, 4), release: make(chan struct{}),
		ended: make(chan error, 4), cut: make(chan error, 4), served: make(chan error, 1), calls: 1}
	reg := tools.New(s.d)
	require.NoError(t, reg.Register(&tools.Tool{Name: "waits", Description: "d", Access: tools.AccessRead,
		Surfaces: []string{"main"}, InputSchema: &jsonschema.Schema{Type: "object"}, WaitsForOwner: true,
		Execute: func(ctx context.Context, _ *db.DB, _ tools.Call) (any, error) {
			s.entered <- "waits"
			<-ctx.Done()
			s.ended <- ctx.Err()
			return nil, ctx.Err()
		}}))
	require.NoError(t, reg.Register(&tools.Tool{Name: "writes", Description: "d", Access: tools.AccessWrite,
		Surfaces: []string{"main"}, InputSchema: &jsonschema.Schema{Type: "object"},
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute: func(ctx context.Context, _ *db.DB, _ tools.Call) (any, error) {
			s.entered <- "writes"
			ended := ctx.Done()
			if !writeHeedsCtx {
				ended = nil
			}
			select {
			case <-ended:
				s.cut <- ctx.Err()
				return nil, ctx.Err()
			case <-s.release:
				return "landed", nil
			}
		}}))
	require.NoError(t, reg.SetTrust("writes", "main", tools.TrustExecute))
	srv := NewServer(s.d, WithRegistry(reg, tools.Binding{Surface: "main"}))
	in, stdin := io.Pipe()
	stdout, out := io.Pipe()
	ctx, stop := context.WithCancel(context.Background())
	s.stdin, s.stop, s.replies = stdin, stop, bufio.NewScanner(stdout)
	go func() { s.served <- srv.serve(ctx, in, out); _ = out.Close() }()
	t.Cleanup(func() { stop(); _ = stdout.Close(); _ = stdin.Close() })
	s.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` + protocol +
		`","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`)
	require.True(t, s.replies.Scan())
	s.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	return s
}

func (s *serving) send(line string) {
	s.t.Helper()
	_, err := fmt.Fprintln(s.stdin, line)
	require.NoError(s.t, err)
}

// call starts tool and returns once it runs.
func (s *serving) call(tool string) {
	s.t.Helper()
	s.calls++
	s.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":{"reason":"r"}}}`, s.calls, tool))
	assert.Equal(s.t, tool, recv(s.t, s.entered))
}

// row is the status of the write's action.
func (s *serving) row() (status string) {
	s.t.Helper()
	require.NoError(s.t, s.d.QueryRow(`SELECT status FROM agent_actions WHERE tool = 'writes'`).Scan(&status))
	return status
}

// discardReplies keeps a reply nobody looks at from blocking the server.
func (s *serving) discardReplies() {
	go func() {
		for s.replies.Scan() {
		}
	}()
}

func recv[T any](t *testing.T, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(20 * time.Second):
		t.Fatal("nothing happened")
		panic("unreachable")
	}
}

func setGrace(t *testing.T, stop, end time.Duration) {
	prevStop, prevEnd := stopGrace, endGrace
	stopGrace, endGrace = stop, end
	t.Cleanup(func() { stopGrace, endGrace = prevStop, prevEnd })
}

// The client gone: what waits for the owner ends at once, and a write beside
// it, whose reply can reach nobody, still lands and is recorded.
func TestServe_StdinEnd(t *testing.T) {
	s := serveTools(t, "2025-06-18", true)
	s.discardReplies()
	s.call("writes")
	s.call("waits")
	require.NoError(t, s.stdin.Close())
	assert.ErrorIs(t, recv(t, s.ended), context.Canceled)
	select {
	case err := <-s.served:
		t.Fatalf("the server left its write: %v", err)
	case err := <-s.cut:
		t.Errorf("the write was cancelled: %v", err)
	case <-time.After(300 * time.Millisecond): // the waiting call's reply failed meanwhile
	}
	close(s.release)
	require.NoError(t, recv(t, s.served))
	assert.Equal(t, "applied", s.row())
}

// The process told to stop: the same, with the write inside the grace.
func TestServe_Stop(t *testing.T) {
	s := serveTools(t, "2025-06-18", true)
	s.discardReplies()
	s.call("writes")
	s.call("waits")
	s.stop()
	assert.ErrorIs(t, recv(t, s.ended), context.Canceled)
	select {
	case err := <-s.cut:
		t.Errorf("the write was cancelled: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	close(s.release)
	assert.ErrorIs(t, recv(t, s.served), context.Canceled)
	assert.Equal(t, "applied", s.row())
}

// The signal after the client left bounds a write that did not finish.
func TestServe_StopAfterStdinEnd(t *testing.T) {
	setGrace(t, 10*time.Millisecond, 20*time.Second)
	s := serveTools(t, "2025-06-18", true)
	s.discardReplies()
	s.call("writes")
	require.NoError(t, s.stdin.Close())
	select {
	case err := <-s.cut:
		t.Fatalf("the write was cancelled: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	s.stop()
	assert.ErrorIs(t, recv(t, s.cut), context.Canceled)
	_ = recv(t, s.served)
	assert.Equal(t, "failed", s.row())
}

// A write that outlives the grace is cancelled, and its failure recorded
// before the server returns.
func TestServe_StopCancelsAfterTheGrace(t *testing.T) {
	setGrace(t, 10*time.Millisecond, 20*time.Second)
	s := serveTools(t, "2025-06-18", true)
	s.discardReplies()
	s.call("writes")
	s.stop()
	assert.ErrorIs(t, recv(t, s.cut), context.Canceled)
	assert.ErrorIs(t, recv(t, s.served), context.Canceled)
	assert.Equal(t, "failed", s.row())
}

// A call that does not heed its ctx cannot keep a stopped server.
func TestServe_StopDoesNotWaitForever(t *testing.T) {
	setGrace(t, 10*time.Millisecond, 10*time.Millisecond)
	s := serveTools(t, "2025-06-18", false)
	s.call("writes")
	s.stop()
	assert.ErrorIs(t, recv(t, s.served), context.Canceled)
	close(s.release)
	assert.Eventually(t, func() bool { return s.row() != "executing" }, 20*time.Second, 5*time.Millisecond)
}

// The client's own cancel still reaches a call.
func TestServe_ClientCancelsAWrite(t *testing.T) {
	s := serveTools(t, "2025-06-18", true)
	s.discardReplies()
	s.call("writes")
	s.send(fmt.Sprintf(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":%d}}`, s.calls))
	assert.ErrorIs(t, recv(t, s.cut), context.Canceled)
	require.NoError(t, s.stdin.Close())
	require.NoError(t, recv(t, s.served))
}

// JSON-RPC batches are part of the protocols before 2025-06-18, and the main
// server takes them there.
func TestServe_Batch(t *testing.T) {
	const batch = `[{"jsonrpc":"2.0","id":7,"method":"ping"},{"jsonrpc":"2.0","id":8,"method":"ping"}]`
	t.Run("2025-03-26", func(t *testing.T) {
		s := serveTools(t, "2025-03-26", true)
		s.send(batch)
		require.True(t, s.replies.Scan(), "the server ended: %v", s.replies.Err())
		var got []struct{ ID int }
		require.NoError(t, json.Unmarshal(s.replies.Bytes(), &got), s.replies.Text())
		assert.Len(t, got, 2)
	})
	for name, tc := range map[string]struct{ protocol, line string }{
		"a later protocol": {"2025-06-18", batch},
		"empty":            {"2025-03-26", `[]`},
		"a bad message":    {"2025-03-26", `[{"jsonrpc":"2.0","id":7,"method":"ping"},{"id":8}]`},
		"one id twice":     {"2025-03-26", `[{"jsonrpc":"2.0","id":7,"method":"ping"},{"jsonrpc":"2.0","id":7,"method":"ping"}]`},
	} {
		// The SDK stops reading here, so the calls must hear it.
		t.Run(name, func(t *testing.T) {
			s := serveTools(t, tc.protocol, true)
			s.discardReplies()
			s.call("waits")
			s.send(tc.line)
			assert.ErrorIs(t, recv(t, s.ended), context.Canceled)
			require.Error(t, recv(t, s.served))
		})
	}
}

type brokenPipe struct{ after int }

func (w *brokenPipe) Write(p []byte) (int, error) {
	if w.after--; w.after < 0 {
		return 0, io.ErrClosedPipe
	}
	return len(p), nil
}
func (*brokenPipe) Close() error { return nil }

// stdout gone with stdin still open: the server returns while its reader is
// being closed (run with -race).
func TestServe_StdoutGone(t *testing.T) {
	in, stdin := io.Pipe()
	defer func() { _ = stdin.Close() }()
	served := make(chan error, 1)
	go func() { served <- NewServer(seedDB(t)).serve(context.Background(), in, &brokenPipe{}) }()
	_, err := fmt.Fprintln(stdin, `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	require.NoError(t, err)
	require.Error(t, recv(t, served))
}

// handshake starts a server with the ready file and takes it past the MCP
// handshake; before runs while the client has not confirmed it.
func handshake(t *testing.T, ready string, before func()) {
	t.Helper()
	srv := NewServer(seedDB(t), WithReadyFile(ready))
	in, stdin := io.Pipe()
	stdout, out := io.Pipe()
	ctx, stop := context.WithCancel(context.Background())
	go func() { _ = srv.serve(ctx, in, out); _ = out.Close() }()
	t.Cleanup(func() { stop(); _ = stdout.Close(); _ = stdin.Close() })
	replies := bufio.NewScanner(stdout)
	send := func(line string) {
		_, err := fmt.Fprintln(stdin, line)
		require.NoError(t, err)
	}
	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`)
	require.True(t, replies.Scan())
	before()
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	require.True(t, replies.Scan())
	require.Contains(t, replies.Text(), `"tools"`)
}

// The ready file says that a client has the server, not that it was started.
func TestServeReadyFileOnlyAfterTheHandshake(t *testing.T) {
	ready := filepath.Join(t.TempDir(), "ready")
	handshake(t, ready, func() { require.NoFileExists(t, ready) })
	info, err := os.Lstat(ready)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode())
	handshake(t, ready, func() {}) // an agent CLI can start the server twice
	require.FileExists(t, ready)
}

// What is at the path already, or behind a link there, is not the server's.
func TestServeReadyFileChangesNoOtherFile(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	dir := t.TempDir()
	theirs, link, dangling := filepath.Join(dir, "theirs"), filepath.Join(dir, "link"), filepath.Join(dir, "dangling")
	require.NoError(t, os.WriteFile(theirs, []byte("kept"), 0o600))
	require.NoError(t, os.Symlink(theirs, link))
	require.NoError(t, os.Symlink(filepath.Join(dir, "nothing"), dangling))
	for _, ready := range []string{theirs, link, dangling} {
		handshake(t, ready, func() {})
		raw, err := os.ReadFile(theirs)
		require.NoError(t, err)
		require.Equal(t, "kept", string(raw))
	}
	require.NoFileExists(t, filepath.Join(dir, "nothing"))
	require.NotContains(t, logged.String(), "ready file", "a file that is there is no failure")
}
