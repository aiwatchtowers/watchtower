// Package wiretest is a fake Watchtower Desktop for tests of the browser
// CLI: it serves the browserwire protocol on a real Unix socket and answers
// each command from a table the test fills. No product code imports it.
package wiretest

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"watchtower/internal/browserwire"
)

// Handler answers one command: a result, or an error.
type Handler func(args json.RawMessage) (any, *browserwire.Error)

// Drop is the error of a Handler that closes the connection instead of
// answering: Watchtower closed during the call.
var Drop = &browserwire.Error{Code: "wiretest_drop"}

// Call is one request the Desktop got.
type Call struct {
	Cmd  string
	Args json.RawMessage
}

// Desktop is the fake. It answers ensure with Instance and install_grant
// with {}, and status with the browser there is, {} for none; until a grant
// is installed every page command is no_grant, as the real one answers. On
// replaces a command's answer.
type Desktop struct {
	tb       testing.TB
	sock     string
	mu       sync.Mutex
	instance string
	helloErr *browserwire.Error
	handlers map[string]Handler
	calls    []Call
	hellos   []browserwire.Hello
	dials    int
	granted  bool
	stops    int
}

// New starts a fake Desktop whose browser instance is instance. The
// listener, every connection and every goroutine end in tb.Cleanup.
func New(tb testing.TB, instance string) *Desktop {
	tb.Helper()
	// Not tb.TempDir: its long name can pass macOS's 104-byte sun_path.
	dir, err := os.MkdirTemp("", "bw")
	if err != nil {
		tb.Fatal(err)
	}
	d := &Desktop{tb: tb, sock: filepath.Join(dir, "b.sock"), instance: instance, handlers: map[string]Handler{}}
	ln, err := net.Listen("unix", d.sock)
	if err != nil {
		_ = os.RemoveAll(dir)
		tb.Fatal(err)
	}
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		conns []net.Conn
		over  bool
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			if over {
				mu.Unlock()
				_ = c.Close()
				return
			}
			conns = append(conns, c)
			mu.Unlock()
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { _ = c.Close() }()
				d.serve(c)
			}()
		}
	}()
	tb.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		over = true
		for _, c := range conns {
			_ = c.Close()
		}
		mu.Unlock()
		wg.Wait()
		_ = os.RemoveAll(dir)
	})
	return d
}

// Dial is browserwire.Dial to this Desktop, whatever sock is, without the
// signature check (the test binary is not the Watchtower app).
func (d *Desktop) Dial(ctx context.Context, _ string, h browserwire.Hello) (*browserwire.Client, error) {
	d.mu.Lock()
	d.dials++
	d.mu.Unlock()
	return DialSock(ctx, d.sock, h)
}

// Sock is the socket this Desktop serves, for a test's own subprocess
// (DialSock there).
func (d *Desktop) Sock() string { return d.sock }

// DialSock is Dial from another process than the Desktop's.
func DialSock(ctx context.Context, sock string, h browserwire.Hello) (*browserwire.Client, error) {
	var nd net.Dialer
	conn, err := nd.DialContext(ctx, "unix", sock)
	if err != nil {
		return nil, err
	}
	return browserwire.Handshake(ctx, conn, h)
}

// On makes f the answer to cmd.
func (d *Desktop) On(cmd string, f Handler) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.handlers[cmd] = f
}

// Answer makes result the answer to cmd.
func (d *Desktop) Answer(cmd string, result any) {
	d.On(cmd, func(json.RawMessage) (any, *browserwire.Error) { return result, nil })
}

// RefuseHello makes every later hello fail with err.
func (d *Desktop) RefuseHello(err *browserwire.Error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.helloErr = err
}

// Restart is the Desktop started again: a new instance with no grant.
func (d *Desktop) Restart(instance string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.instance, d.granted = instance, false
}

// Stop is the owner's Stop (BrowserHost.stopBrowser): the browser is gone,
// and the next ensure opens a new one. The rows are the test's to end.
func (d *Desktop) Stop() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.instance, d.granted = "", false
}

// Calls are the requests so far, in order.
func (d *Desktop) Calls() []Call {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.calls)
}

// Cmds are the commands of Calls.
func (d *Desktop) Cmds() []string {
	out := []string{}
	for _, c := range d.Calls() {
		out = append(out, c.Cmd)
	}
	return out
}

// Args decodes the arguments of the last cmd into out; the test fails when
// there was none.
func (d *Desktop) Args(cmd string, out any) {
	d.tb.Helper()
	calls := d.Calls()
	for _, c := range slices.Backward(calls) {
		if c.Cmd == cmd {
			if err := json.Unmarshal(c.Args, out); err != nil {
				d.tb.Fatalf("the arguments of %s: %v", cmd, err)
			}
			return
		}
	}
	d.tb.Fatalf("the Desktop got no %s", cmd)
}

// Dials is how often Dial was called.
func (d *Desktop) Dials() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.dials
}

// Hellos are the hellos so far.
func (d *Desktop) Hellos() []browserwire.Hello {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.hellos)
}

func (d *Desktop) serve(c net.Conn) {
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 0, 64<<10), browserwire.MaxLine+1)
	if !sc.Scan() {
		return
	}
	var h browserwire.Hello
	if err := json.Unmarshal(sc.Bytes(), &h); err != nil {
		d.tb.Errorf("wiretest: hello %s: %v", sc.Bytes(), err)
		return
	}
	d.mu.Lock()
	d.hellos = append(d.hellos, h)
	herr := d.helloErr
	d.mu.Unlock()
	if !d.reply(c, browserwire.HelloReply{OK: herr == nil, Error: herr}) || herr != nil {
		return
	}
	for sc.Scan() {
		var r browserwire.Request
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			d.tb.Errorf("wiretest: request %s: %v", sc.Bytes(), err)
			return
		}
		result, werr := d.answer(r)
		if werr == Drop {
			return
		}
		resp := browserwire.Response{ID: r.ID, Error: werr}
		if werr == nil {
			raw, err := json.Marshal(result)
			if err != nil {
				d.tb.Errorf("wiretest: result of %s: %v", r.Cmd, err)
				return
			}
			resp.Result = raw
		}
		if !d.reply(c, resp) {
			return
		}
	}
}

func (d *Desktop) answer(r browserwire.Request) (any, *browserwire.Error) {
	d.mu.Lock()
	d.calls = append(d.calls, Call{Cmd: r.Cmd, Args: slices.Clone(r.Args)})
	h := d.handlers[r.Cmd]
	if r.Cmd == browserwire.CmdEnsure && h == nil && d.instance == "" {
		d.stops++
		d.instance = fmt.Sprintf("opened-again-%d", d.stops)
	}
	instance := d.instance
	if r.Cmd == browserwire.CmdInstallGrant && h == nil && instance != "" {
		d.granted = true
	}
	granted := d.granted
	d.mu.Unlock()
	switch {
	case r.Cmd == browserwire.CmdInstallGrant && h == nil && instance != "":
		return struct{}{}, nil
	case r.Cmd == browserwire.CmdEnsure && h == nil:
		return map[string]string{"instance_id": instance}, nil
	case r.Cmd == browserwire.CmdStatus && h == nil:
		if instance == "" {
			return struct{}{}, nil
		}
		return map[string]string{"instance_id": instance}, nil
	case instance == "" && r.Cmd != browserwire.CmdEnsure && r.Cmd != browserwire.CmdStatus:
		return nil, &browserwire.Error{Code: browserwire.CodeNoGrant, Message: "the browser is not open; call browser_request first"}
	case r.Cmd != browserwire.CmdEnsure && r.Cmd != browserwire.CmdInstallGrant && !granted:
		return nil, &browserwire.Error{Code: browserwire.CodeNoGrant, Message: "no grant is installed"}
	case h != nil:
		return h(r.Args)
	}
	return nil, &browserwire.Error{Code: browserwire.CodeFailed, Message: "wiretest: no answer for " + r.Cmd}
}

func (d *Desktop) reply(c net.Conn, v any) bool {
	raw, err := json.Marshal(v)
	if err != nil {
		d.tb.Errorf("wiretest: %v", err)
		return false
	}
	_, err = c.Write(append(raw, '\n'))
	return err == nil
}
