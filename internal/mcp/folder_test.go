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
	"syscall"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/foldertools"
	"watchtower/internal/fsutil"
	"watchtower/internal/tools"
)

var folderToolNames = []string{foldertools.ToolList, foldertools.ToolSearch, foldertools.ToolRead}

// openTestFolder is a folder with one file, a.txt.
func openTestFolder(t *testing.T) *foldertools.Folder {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("needle\n"), 0o600))
	f, err := foldertools.Open(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// blockFolderTools puts calls that stay in flight in place of the folder
// tools: each reports to entered and ends with its ctx.
func (s *serving) blockFolderTools(srv *Server) {
	for _, name := range folderToolNames {
		srv.s.AddTool(&mcpsdk.Tool{Name: name, InputSchema: &jsonschema.Schema{Type: "object"}},
			func(ctx context.Context, _ *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
				s.entered <- name
				<-ctx.Done()
				s.ended <- fmt.Errorf("%s: %w", name, ctx.Err())
				return nil, ctx.Err()
			})
	}
}

// start runs srv behind s and takes it past the handshake.
func (s *serving) start(srv *Server) {
	s.t.Helper()
	in, stdin := io.Pipe()
	stdout, out := io.Pipe()
	ctx, stop := context.WithCancel(context.Background())
	s.stdin, s.stop, s.replies = stdin, stop, bufio.NewScanner(stdout)
	s.replies.Buffer(nil, 1<<20)
	go func() { s.served <- srv.serve(ctx, in, out); _ = out.Close() }()
	s.t.Cleanup(func() { stop(); _ = stdout.Close(); _ = stdin.Close() })
	s.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`)
	require.True(s.t, s.replies.Scan())
	s.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	s.ask("tools/list", `{}`) // answered once "initialized" was handled
}

// ask sends a request and returns its reply.
func (s *serving) ask(method, params string) string {
	s.t.Helper()
	s.calls++
	s.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":%s}`, s.calls, method, params))
	require.True(s.t, s.replies.Scan())
	return s.replies.Text()
}

func newServing(t *testing.T) *serving {
	return &serving{t: t, entered: make(chan string, 4), release: make(chan struct{}),
		ended: make(chan error, 4), cut: make(chan error, 4), served: make(chan error, 1), calls: 1}
}

// serveFolderAndWrite serves blocked folder tools beside "writes", a write
// tool whose call lands when released.
func serveFolderAndWrite(t *testing.T) *serving {
	t.Helper()
	s := newServing(t)
	s.d = seedDB(t)
	reg := tools.New(s.d)
	require.NoError(t, reg.Register(&tools.Tool{Name: "writes", Description: "d", Access: tools.AccessWrite,
		Surfaces: []string{"main"}, InputSchema: &jsonschema.Schema{Type: "object"},
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute: func(ctx context.Context, _ *db.DB, _ tools.Call) (any, error) {
			s.entered <- "writes"
			select {
			case <-ctx.Done():
				s.cut <- ctx.Err()
				return nil, ctx.Err()
			case <-s.release:
				return "landed", nil
			}
		}}))
	require.NoError(t, reg.SetTrust("writes", "main", tools.TrustExecute))
	srv := NewServer(s.d, WithRegistry(reg, tools.Binding{Surface: "main"}), WithFolder(openTestFolder(t)))
	s.blockFolderTools(srv)
	s.start(srv)
	s.discardReplies()
	return s
}

// writeLands checks that the running write was left alone, lets it land and
// returns how the server ended.
func (s *serving) writeLands() error {
	s.t.Helper()
	select {
	case err := <-s.served:
		s.t.Fatalf("the server left its write: %v", err)
	case err := <-s.cut:
		s.t.Errorf("the write was cancelled: %v", err)
	case <-time.After(300 * time.Millisecond): // the cancelled calls' replies failed meanwhile
	}
	close(s.release)
	err := recv(s.t, s.served)
	assert.Equal(s.t, "applied", s.row())
	return err
}

// A folder call changes nothing, so it ends with the client, the server's
// stop or the client's own cancel; a write beside it still lands.
func TestServe_FolderCallEndsWithClient(t *testing.T) {
	callAll := func(s *serving) {
		s.call("writes")
		for _, name := range folderToolNames {
			s.call(name)
		}
	}
	t.Run("stdin ends", func(t *testing.T) {
		s := serveFolderAndWrite(t)
		callAll(s)
		require.NoError(t, s.stdin.Close())
		for range folderToolNames {
			assert.ErrorIs(t, recv(t, s.ended), context.Canceled)
		}
		assert.NoError(t, s.writeLands())
	})
	t.Run("told to stop", func(t *testing.T) {
		s := serveFolderAndWrite(t)
		callAll(s)
		s.stop()
		for range folderToolNames {
			assert.ErrorIs(t, recv(t, s.ended), context.Canceled)
		}
		assert.ErrorIs(t, s.writeLands(), context.Canceled)
	})
	t.Run("the client cancels one", func(t *testing.T) {
		s := serveFolderAndWrite(t)
		callAll(s)
		second := s.calls - 1 // of the three folder calls
		s.send(fmt.Sprintf(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":%d}}`, second))
		err := recv(t, s.ended)
		assert.ErrorIs(t, err, context.Canceled)
		assert.ErrorContains(t, err, folderToolNames[1]+":", "the call that was cancelled")
		select {
		case err := <-s.ended:
			t.Errorf("another folder call was cancelled: %v", err)
		case err := <-s.cut:
			t.Errorf("the write was cancelled: %v", err)
		case <-time.After(100 * time.Millisecond):
		}
		require.NoError(t, s.stdin.Close())
		assert.NoError(t, s.writeLands())
	})
}

// The server of the folder tools alone has no registry to ask.
func TestFolderServer_NoRegistry(t *testing.T) {
	s := newServing(t)
	srv := NewFolderServer(openTestFolder(t))
	s.start(srv)
	assert.Contains(t, s.ask("tools/call", `{"name":"list_targets","arguments":{}}`), "unknown tool")
	assert.Contains(t, s.ask("tools/call", `{"name":"folder_read","arguments":{"path":"a.txt"}}`), "needle")
	s.blockFolderTools(srv)
	s.discardReplies()
	s.call(foldertools.ToolSearch)
	require.NoError(t, s.stdin.Close())
	assert.ErrorIs(t, recv(t, s.ended), context.Canceled)
	assert.NoError(t, recv(t, s.served))
}

// READ-01 counts reads of company data; the folder tools are not in it, in
// either direction.
func TestMCPFolder_NotInReadBudget(t *testing.T) {
	d := seedDB(t)
	require.NoError(t, d.SetReadOnly())
	srv := NewServer(d, WithFolder(openTestFolder(t)))
	limits := tools.DefaultReadLimits
	limits.Calls = 1
	srv.registry.SetReadLimits(limits)
	ls, err := srv.ConnectLocal(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = ls.Close() })
	call := func(name string, args map[string]any) (string, bool) {
		text, failed, err := ls.Call(context.Background(), name, args)
		require.NoError(t, err)
		return text, failed
	}
	readFile := func() {
		text, failed := call(foldertools.ToolRead, map[string]any{"path": "a.txt"})
		assert.False(t, failed, text)
		assert.Contains(t, text, "needle")
	}
	readFile()
	readFile()
	text, failed := call("list_digests", map[string]any{})
	require.False(t, failed, "folder calls spent the budget: %s", text)
	text, failed = call("list_digests", map[string]any{})
	require.True(t, failed, text)
	assert.Contains(t, text, "read limit is reached")
	readFile()
}

// Without a folder a tool that only has a folder tool's name is an ordinary
// registry tool: its call is not cut when the client leaves.
func TestEndsWithClient_FolderNameWithoutFolder(t *testing.T) {
	d := seedDB(t)
	server := func(opts ...ServerOption) *Server {
		reg := tools.New(d)
		for _, name := range folderToolNames {
			require.NoError(t, reg.Register(&tools.Tool{Name: name, Description: "d", Access: tools.AccessWrite,
				Surfaces: []string{"main"}, InputSchema: &jsonschema.Schema{Type: "object"},
				Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
				Execute:  func(context.Context, *db.DB, tools.Call) (any, error) { return "", nil }}))
		}
		return NewServer(d, append(opts, WithRegistry(reg, tools.Binding{Surface: "main"}))...)
	}
	without, with := server(), server(WithFolder(openTestFolder(t)))
	for _, name := range folderToolNames {
		req := &mcpsdk.CallToolRequest{Params: &mcpsdk.CallToolParamsRaw{Name: name}}
		assert.False(t, without.endsWithClient(req), name)
		assert.True(t, with.endsWithClient(req), name)
	}
}

func lockHeld(t *testing.T, path string) bool {
	t.Helper()
	held, err := fsutil.ProbeLockFile(path)
	require.NoError(t, err)
	return held
}

// The lock says that the server serves, so it is free once serve returned,
// whichever way, though this process lives on.
func TestReadyLock_FreeWhenServeReturns(t *testing.T) {
	setGrace(t, 10*time.Millisecond, 10*time.Millisecond)
	for name, end := range map[string]func(s *serving){
		"stdin ends":   func(s *serving) { require.NoError(t, s.stdin.Close()) },
		"told to stop": func(s *serving) { s.stop() },
		"bad input":    func(s *serving) { s.send("oops") },
		"a call that does not end": func(s *serving) {
			s.call("stuck")
			s.stop()
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newServing(t)
			ready := filepath.Join(t.TempDir(), "ready")
			srv := NewFolderServer(openTestFolder(t), WithReadyFile(ready), WithReadyLock())
			srv.s.AddTool(&mcpsdk.Tool{Name: "stuck", InputSchema: &jsonschema.Schema{Type: "object"}},
				func(context.Context, *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
					s.entered <- "stuck"
					<-s.release
					return &mcpsdk.CallToolResult{}, nil
				})
			t.Cleanup(func() { close(s.release) })
			s.start(srv)
			require.True(t, lockHeld(t, ready))
			s.discardReplies()
			end(s)
			_ = recv(t, s.served) // how it ended is TestServe_*'s
			assert.False(t, lockHeld(t, ready))
			srv.markReady(context.Background()) // a handshake that came in late
			assert.False(t, lockHeld(t, ready))
		})
	}
}

// A server that cannot have the lock says so in one line and works on: its
// caller finds no lock and fails its own turn. A link is not followed.
func TestReadyLock_Failure(t *testing.T) {
	prev := readyLockWait
	readyLockWait = 10 * time.Millisecond
	t.Cleanup(func() { readyLockWait = prev })
	dir := t.TempDir()
	taken, dangling := filepath.Join(dir, "taken"), filepath.Join(dir, "dangling")
	unlock, ok, err := fsutil.TryLockFile(taken)
	require.NoError(t, err)
	require.True(t, ok)
	t.Cleanup(unlock)
	require.NoError(t, os.Symlink(filepath.Join(dir, "nothing"), dangling))
	for _, ready := range []string{taken, dangling, filepath.Join(dir, "no folder", "ready")} {
		t.Run(filepath.Base(ready), func(t *testing.T) {
			var logged bytes.Buffer
			log.SetOutput(&logged)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })
			s := newServing(t)
			s.start(NewFolderServer(openTestFolder(t), WithReadyFile(ready), WithReadyLock()))
			assert.Contains(t, s.ask("tools/call", `{"name":"folder_read","arguments":{"path":"a.txt"}}`), "needle")
			require.NoError(t, s.stdin.Close())
			require.NoError(t, recv(t, s.served))
			assert.Equal(t, 1, strings.Count(logged.String(), "\n"), logged.String())
			assert.Contains(t, logged.String(), "ready file")
		})
	}
	assert.NoFileExists(t, filepath.Join(dir, "nothing"))
}

// The lock is on the ready path's own regular file: not on what a link names,
// and a FIFO does not hold the handshake.
func TestReadyLock_OnlyARegularFile(t *testing.T) {
	dir := t.TempDir()
	target, link, fifo := filepath.Join(dir, "target"), filepath.Join(dir, "link"), filepath.Join(dir, "fifo")
	require.NoError(t, os.WriteFile(target, nil, 0o600))
	require.NoError(t, os.Symlink(target, link))
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	for _, ready := range []string{link, fifo} {
		t.Run(filepath.Base(ready), func(t *testing.T) {
			var logged bytes.Buffer
			log.SetOutput(&logged)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })
			srv := NewFolderServer(openTestFolder(t), WithReadyFile(ready), WithReadyLock())
			t.Cleanup(srv.readyLock.release)
			marked := make(chan struct{})
			go func() { defer close(marked); srv.markReady(context.Background()) }()
			recv(t, marked)
			assert.False(t, lockHeld(t, target))
			assert.Equal(t, 1, strings.Count(logged.String(), "\n"), logged.String())
			assert.Contains(t, logged.String(), "locking the ready file")
		})
	}
}
