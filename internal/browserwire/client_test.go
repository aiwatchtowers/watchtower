package browserwire

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ownerconfirm"
)

var testHello = Hello{V: Version, Key: "session:42", Cwd: "/w/app", PID: 4242}

// shortSocketPath is a socket path inside a fresh folder under the system
// temp folder: t.TempDir's long name can pass macOS's 104-byte sun_path.
func shortSocketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "bw")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "b.sock")
}

// stubPeer replaces the peer check with one that returns verr (nil: any
// peer is the Watchtower app) and counts its calls.
func stubPeer(t *testing.T, verr error) *int {
	t.Helper()
	oldRead, oldVerify := readPeerToken, verifyPeer
	calls := new(int)
	readPeerToken = func(net.Conn) (ownerconfirm.PeerToken, error) { return ownerconfirm.PeerToken{}, nil }
	verifyPeer = func(context.Context, ownerconfirm.PeerToken) error { *calls++; return verr }
	t.Cleanup(func() { readPeerToken, verifyPeer = oldRead, oldVerify })
	return calls
}

// fakeDesktop serves sock with handle, one goroutine per connection; the
// listener, every connection and every goroutine end in t.Cleanup.
func fakeDesktop(t *testing.T, sock string, handle func(c net.Conn)) {
	t.Helper()
	ln, err := net.Listen("unix", sock)
	require.NoError(t, err)
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		conns []net.Conn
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
			conns = append(conns, c)
			mu.Unlock()
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { _ = c.Close() }()
				handle(c)
			}()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		for _, c := range conns {
			_ = c.Close()
		}
		mu.Unlock()
		wg.Wait()
	})
}

// acceptHello reads the hello and answers ok; it returns the reader for
// the lines that follow.
func acceptHello(t *testing.T, c net.Conn) *bufio.Reader {
	r := bufio.NewReader(c)
	line, err := r.ReadBytes('\n')
	if err != nil {
		return r
	}
	var h Hello
	if json.Unmarshal(line, &h) != nil || h != testHello {
		t.Errorf("hello = %s", line)
	}
	_, _ = c.Write([]byte(`{"ok":true}` + "\n"))
	return r
}

// requireCode checks that err is an *Error with code; it returns the
// message.
func requireCode(t *testing.T, err error, code string) string {
	t.Helper()
	var we *Error
	require.ErrorAs(t, err, &we)
	assert.Equal(t, code, we.Code, "%v", err)
	return we.Message
}

func TestBrowserWire_DialNoSocketIsNoDesktop(t *testing.T) {
	stubPeer(t, nil)
	_, err := Dial(context.Background(), shortSocketPath(t), testHello)
	msg := requireCode(t, err, CodeNoDesktop)
	assert.Equal(t, MsgNoDesktop, msg)
}

func TestBrowserWire_DialEPERMNamesCodexSandbox(t *testing.T) {
	stubPeer(t, nil)
	old := dialSocket
	dialSocket = func(context.Context, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.EPERM)}
	}
	t.Cleanup(func() { dialSocket = old })

	_, err := Dial(context.Background(), "/w/browser.sock", testHello)
	msg := requireCode(t, err, CodeNoDesktop)
	assert.Contains(t, msg, MsgSandboxBlocked)
}

func TestBrowserWire_PeerNotWatchtowerRefused(t *testing.T) {
	calls := stubPeer(t, ownerconfirm.ErrNotDesktop)
	sock := shortSocketPath(t)
	got := make(chan []byte, 1)
	fakeDesktop(t, sock, func(c net.Conn) {
		b, _ := io.ReadAll(c) // until the client closes
		got <- b
	})

	_, err := Dial(context.Background(), sock, testHello)
	msg := requireCode(t, err, CodeNoDesktop)
	assert.Contains(t, msg, "not the Watchtower app")
	assert.Equal(t, 1, *calls)
	assert.Empty(t, <-got, "nothing is written to a peer that is not the Watchtower app")
}

func TestBrowserWire_HelloRefusalIsTheError(t *testing.T) {
	stubPeer(t, nil)
	sock := shortSocketPath(t)
	fakeDesktop(t, sock, func(c net.Conn) {
		r := bufio.NewReader(c)
		if _, err := r.ReadBytes('\n'); err == nil {
			_, _ = c.Write([]byte(`{"error":{"code":"off","message":"the agent browser is off"},"ok":false}` + "\n"))
		}
	})
	_, err := Dial(context.Background(), sock, testHello)
	msg := requireCode(t, err, CodeOff)
	assert.Equal(t, "the agent browser is off", msg)
}

func TestBrowserWire_CallRoundTrip(t *testing.T) {
	stubPeer(t, nil)
	sock := shortSocketPath(t)
	fakeDesktop(t, sock, func(c net.Conn) {
		r := acceptHello(t, c)
		for {
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var req Request
			if json.Unmarshal(line, &req) != nil {
				return
			}
			var resp Response
			if req.Cmd == CmdAct {
				resp = Response{ID: req.ID, Error: &Error{Code: CodeOwnerWheel, Message: "the owner is using the browser, try again later"}}
			} else {
				resp = Response{ID: req.ID, Result: json.RawMessage(fmt.Sprintf(`{"cmd":%q,"args":%s}`, req.Cmd, req.Args))}
			}
			b, _ := json.Marshal(resp)
			_, _ = c.Write(append(b, '\n'))
		}
	})
	c, err := Dial(context.Background(), sock, testHello)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	var out struct {
		Cmd  string            `json:"cmd"`
		Args map[string]string `json:"args"`
	}
	require.NoError(t, c.Call(context.Background(), CmdOpen, map[string]string{"url": "https://example.com/"}, &out))
	assert.Equal(t, CmdOpen, out.Cmd)
	assert.Equal(t, "https://example.com/", out.Args["url"])

	out.Args = nil
	require.NoError(t, c.Call(context.Background(), CmdStatus, nil, &out))
	assert.Equal(t, CmdStatus, out.Cmd)
	assert.Empty(t, out.Args, "nil args go as {}")

	requireCode(t, c.Call(context.Background(), CmdAct, map[string]string{"click": "#go"}, nil), CodeOwnerWheel)
}

func TestBrowserWire_EOFMidCall(t *testing.T) {
	stubPeer(t, nil)
	sock := shortSocketPath(t)
	fakeDesktop(t, sock, func(c net.Conn) {
		r := acceptHello(t, c)
		_, _ = r.ReadBytes('\n') // the request, then Watchtower quits
	})
	c, err := Dial(context.Background(), sock, testHello)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	msg := requireCode(t, c.Call(context.Background(), CmdRead, nil, nil), CodeClosed)
	assert.Equal(t, MsgClosed, msg)

	requireCode(t, c.Call(context.Background(), CmdRead, nil, nil), CodeClosed)
}

func TestBrowserWire_LineOverLimitRefused(t *testing.T) {
	stubPeer(t, nil)
	sock := shortSocketPath(t)
	serverSawClose := make(chan error, 1)
	fakeDesktop(t, sock, func(c net.Conn) {
		r := acceptHello(t, c)
		if _, err := r.ReadBytes('\n'); err != nil {
			return
		}
		big := `{"id":1,"result":"` + strings.Repeat("a", MaxLine+1-len(`{"id":1,"result":""}`)) + `"}`
		if len(big) != MaxLine+1 {
			t.Errorf("line is %d bytes", len(big))
		}
		_, _ = c.Write([]byte(big + "\n"))
		_, err := r.ReadBytes('\n') // the client closes the connection
		serverSawClose <- err
	})
	c, err := Dial(context.Background(), sock, testHello)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	requireCode(t, c.Call(context.Background(), CmdRead, nil, nil), CodeFailed)
	// The client leaves the rest of the line unread: closing then is a reset on
	// Linux and an end of file on macOS.
	saw := <-serverSawClose
	assert.True(t, errors.Is(saw, io.EOF) || errors.Is(saw, syscall.ECONNRESET), "the client closed the connection, got %v", saw)
	requireCode(t, c.Call(context.Background(), CmdRead, nil, nil), CodeFailed)
}

// A line of exactly MaxLine bytes is still taken.
func TestBrowserWire_LineAtLimitAccepted(t *testing.T) {
	stubPeer(t, nil)
	sock := shortSocketPath(t)
	fakeDesktop(t, sock, func(c net.Conn) {
		r := acceptHello(t, c)
		if _, err := r.ReadBytes('\n'); err != nil {
			return
		}
		big := `{"id":1,"result":"` + strings.Repeat("a", MaxLine-len(`{"id":1,"result":""}`)) + `"}`
		_, _ = c.Write([]byte(big + "\n"))
		_, _ = r.ReadBytes('\n')
	})
	c, err := Dial(context.Background(), sock, testHello)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	var s string
	require.NoError(t, c.Call(context.Background(), CmdRead, nil, &s))
	assert.Len(t, s, MaxLine-len(`{"id":1,"result":""}`))
}

func TestBrowserWire_RequestOverLimitNotSent(t *testing.T) {
	stubPeer(t, nil)
	sock := shortSocketPath(t)
	fakeDesktop(t, sock, func(c net.Conn) {
		r := acceptHello(t, c)
		_, _ = r.ReadBytes('\n')
	})
	c, err := Dial(context.Background(), sock, testHello)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	requireCode(t, c.Call(context.Background(), CmdEval, map[string]string{"js": strings.Repeat("x", MaxLine)}, nil), CodeBadArgs)
}

// pipeDesktop dials a net.Pipe whose far end serve drives (inside a
// synctest bubble the fake clock then runs the deadlines).
func pipeDesktop(t *testing.T, serve func(c net.Conn)) {
	t.Helper()
	old := dialSocket
	dialSocket = func(context.Context, string) (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			defer func() { _ = server.Close() }()
			serve(server)
		}()
		return client, nil
	}
	t.Cleanup(func() { dialSocket = old })
}

// The call's deadline is its budget plus 5 s, and the wheel wait for the
// commands that take the wheel: a Desktop that never answers `read` gets the
// client's timeout after 20 s, `open` after 95 s, `act` after 80 s.
func TestBrowserWire_CallTimesOutAtBudgetPlus5s(t *testing.T) {
	for cmd, want := range map[string]time.Duration{
		CmdRead: 20 * time.Second, CmdOpen: 95 * time.Second, CmdAct: 80 * time.Second,
	} {
		t.Run(cmd, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				stubPeer(t, nil)
				pipeDesktop(t, func(c net.Conn) {
					r := acceptHello(t, c)
					_, _ = r.ReadBytes('\n') // the request; no answer, then the client closes
					_, _ = r.ReadBytes('\n')
				})
				c, err := Dial(context.Background(), "/w/browser.sock", testHello)
				require.NoError(t, err)
				defer func() { _ = c.Close() }()

				start := time.Now()
				msg := requireCode(t, c.Call(context.Background(), cmd, nil, nil), CodeTimeout)
				assert.Equal(t, want, time.Since(start))
				assert.Contains(t, msg, cmd)
			})
		})
	}
}

// The hello's key decides how long its connection waits for the wheel.
func TestBrowserWire_ConnectCallTimesOutAfterTheShortWheelWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stubPeer(t, nil)
		pipeDesktop(t, func(c net.Conn) {
			r := bufio.NewReader(c)
			_, _ = r.ReadBytes('\n')
			_, _ = c.Write([]byte("{\"ok\":true}\n"))
			_, _ = r.ReadBytes('\n') // the request; no answer, then the client closes
			_, _ = r.ReadBytes('\n')
		})
		hello := testHello
		hello.Key = "connect:7"
		c, err := Dial(context.Background(), "/w/browser.sock", hello)
		require.NoError(t, err)
		defer func() { _ = c.Close() }()

		start := time.Now()
		msg := requireCode(t, c.Call(context.Background(), CmdOpen, nil, nil), CodeTimeout)
		assert.Equal(t, 45*time.Second, time.Since(start))
		assert.Contains(t, msg, "within 45s")
	})
}

func TestBrowserWire_HelloTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stubPeer(t, nil)
		pipeDesktop(t, func(c net.Conn) {
			r := bufio.NewReader(c)
			_, _ = r.ReadBytes('\n') // the hello; never answered
			_, _ = r.ReadBytes('\n')
		})
		start := time.Now()
		_, err := Dial(context.Background(), "/w/browser.sock", testHello)
		requireCode(t, err, CodeTimeout)
		assert.Equal(t, HelloTimeout, time.Since(start))
	})
}

func TestBrowserWire_CancelledCallIsContextError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stubPeer(t, nil)
		pipeDesktop(t, func(c net.Conn) {
			r := acceptHello(t, c)
			_, _ = r.ReadBytes('\n')
			_, _ = r.ReadBytes('\n')
		})
		c, err := Dial(context.Background(), "/w/browser.sock", testHello)
		require.NoError(t, err)
		defer func() { _ = c.Close() }()

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		err = c.Call(ctx, CmdRead, nil, nil)
		assert.True(t, errors.Is(err, context.DeadlineExceeded), "%v", err)
	})
}

// A Desktop that stopped reading: the write itself is bounded by the call's
// deadline (timeout, not closed) and by a cancelled ctx.
func TestBrowserWire_StalledWrite(t *testing.T) {
	stalled := func(t *testing.T) *Client {
		stubPeer(t, nil)
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		pipeDesktop(t, func(c net.Conn) {
			acceptHello(t, c)
			<-release
		})
		c, err := Dial(context.Background(), "/w/browser.sock", testHello)
		require.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	t.Run("deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := stalled(t)
			start := time.Now()
			var e *Error
			require.ErrorAs(t, c.Call(context.Background(), CmdRead, nil, nil), &e)
			assert.Equal(t, CodeTimeout, e.Code)
			assert.False(t, e.NotRun, "a part of it may have been read")
			assert.Equal(t, 20*time.Second, time.Since(start))
		})
	})
	t.Run("cancel", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := stalled(t)
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(time.Second, cancel)
			start := time.Now()
			require.ErrorIs(t, c.Call(ctx, CmdRead, nil, nil), context.Canceled)
			assert.Equal(t, time.Second, time.Since(start))
		})
	})
	t.Run("a call behind it was never sent", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := stalled(t)
			ctx, cancel := context.WithCancel(context.Background())
			first := make(chan error, 1)
			go func() { first <- c.Call(ctx, CmdOpen, nil, nil) }()
			synctest.Wait() // it holds the write
			var late *Error
			require.ErrorAs(t, c.Call(context.Background(), CmdRead, nil, nil), &late)
			assert.Equal(t, CodeTimeout, late.Code)
			assert.True(t, late.NotRun, "the Desktop never saw it")
			cancel()
			require.ErrorIs(t, <-first, context.Canceled)
		})
	})
}

// The Desktop waits 60 s for the wheel before it answers owner_wheel; the
// client is still there to take that answer.
func TestBrowserWire_OwnerWheelAnswerAfterWheelWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stubPeer(t, nil)
		pipeDesktop(t, func(c net.Conn) {
			r := acceptHello(t, c)
			_, _ = r.ReadBytes('\n')
			time.Sleep(60 * time.Second) // fake clock
			_, _ = c.Write([]byte(`{"error":{"code":"owner_wheel","message":"the owner is using the browser, try again later"},"id":1}` + "\n"))
		})
		c, err := Dial(context.Background(), "/w/browser.sock", testHello)
		require.NoError(t, err)
		defer func() { _ = c.Close() }()
		requireCode(t, c.Call(context.Background(), CmdAct, nil, nil), CodeOwnerWheel)
	})
}

// A line without its newline was cut by Watchtower quitting: it is never
// taken, even when the JSON happens to be complete.
func TestBrowserWire_CutResponseIsClosed(t *testing.T) {
	for name, tail := range map[string]string{
		"partial":                  `{"id":1,"result":{"text":"abc`,
		"complete without newline": `{"id":1,"result":{"text":"abc"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			stubPeer(t, nil)
			sock := shortSocketPath(t)
			fakeDesktop(t, sock, func(c net.Conn) {
				r := acceptHello(t, c)
				_, _ = r.ReadBytes('\n')
				_, _ = c.Write([]byte(tail))
			})
			c, err := Dial(context.Background(), sock, testHello)
			require.NoError(t, err)
			t.Cleanup(func() { _ = c.Close() })
			assert.Equal(t, MsgClosed, requireCode(t, c.Call(context.Background(), CmdRead, nil, nil), CodeClosed))
		})
	}
}

func TestBrowserWire_CutHelloReplyIsClosed(t *testing.T) {
	for name, tail := range map[string]string{
		"partial":                  `{"ok":tr`,
		"complete without newline": `{"ok":true}`,
	} {
		t.Run(name, func(t *testing.T) {
			stubPeer(t, nil)
			sock := shortSocketPath(t)
			fakeDesktop(t, sock, func(c net.Conn) {
				_, _ = bufio.NewReader(c).ReadBytes('\n')
				_, _ = c.Write([]byte(tail))
			})
			c, err := Dial(context.Background(), sock, testHello)
			if c != nil {
				_ = c.Close()
			}
			assert.Equal(t, MsgClosed, requireCode(t, err, CodeClosed))
		})
	}
}

// An unfinished signature check reads as no Desktop to a verb, and a caller
// that asks again can tell it from a Desktop that is not there.
func TestBrowserWire_UnfinishedPeerCheckIsTold(t *testing.T) {
	for verr, unfinished := range map[error]bool{
		fmt.Errorf("%w: busy", ownerconfirm.ErrCheckDidNotFinish): true, ownerconfirm.ErrDevBuild: false,
	} {
		stubPeer(t, verr)
		sock := shortSocketPath(t)
		fakeDesktop(t, sock, func(net.Conn) {})
		_, err := Dial(context.Background(), sock, testHello)
		var we *Error
		require.ErrorAs(t, err, &we)
		assert.Equal(t, CodeNoDesktop, we.Code)
		assert.Equal(t, verr.Error(), we.Message)
		assert.Equal(t, unfinished, errors.Is(err, ownerconfirm.ErrCheckDidNotFinish))
	}
}

// slowPeerCheck stubs the peer check with one that takes d; the i-th dial
// is served by tokens[i]. It returns the number of dials.
func slowPeerCheck(t *testing.T, d time.Duration, tokens ...ownerconfirm.PeerToken) *int {
	t.Helper()
	stubPeer(t, nil)
	dials := new(int)
	readPeerToken = func(net.Conn) (ownerconfirm.PeerToken, error) {
		*dials++
		return tokens[*dials-1], nil
	}
	verifyPeer = func(context.Context, ownerconfirm.PeerToken) error {
		time.Sleep(d) // fake clock
		return nil
	}
	return dials
}

// The Desktop drops a connection with no hello for 5 s; a signature check
// slower than that is followed by a second connection to the same process.
func TestBrowserWire_SlowPeerCheckRedials(t *testing.T) {
	for _, tc := range []struct {
		check time.Duration
		dials int
	}{{time.Second, 1}, {4500 * time.Millisecond, 2}, {20 * time.Second, 2}} {
		t.Run(tc.check.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				same := ownerconfirm.PeerToken{1}
				dials := slowPeerCheck(t, tc.check, same, same)
				pipeDesktop(t, func(c net.Conn) {
					_ = c.SetReadDeadline(time.Now().Add(HelloTimeout))
					r := acceptHello(t, c)
					_, _ = r.ReadBytes('\n') // until the client closes
				})
				c, err := Dial(context.Background(), "/w/browser.sock", testHello)
				require.NoError(t, err)
				_ = c.Close()
				assert.Equal(t, tc.dials, *dials)
			})
		})
	}
}

func TestBrowserWire_PeerChangedOnRedialRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dials := slowPeerCheck(t, 6*time.Second, ownerconfirm.PeerToken{1}, ownerconfirm.PeerToken{2})
		got := make(chan []byte, 2)
		pipeDesktop(t, func(c net.Conn) {
			b, _ := io.ReadAll(c) // until the client closes
			got <- b
		})
		c, err := Dial(context.Background(), "/w/browser.sock", testHello)
		if c != nil {
			_ = c.Close()
		}
		assert.Contains(t, requireCode(t, err, CodeNoDesktop), "changed")
		assert.Equal(t, 2, *dials)
		assert.Empty(t, <-got)
		assert.Empty(t, <-got, "nothing is written to a process that was not checked")
	})
}

// The Desktop asks the owner before it runs a script and waits up to
// EvalWait for the answer: the client is still there when the script's
// result comes back 100 s later, and gives up only past 15 + 5 + 90 s.
func TestEvalClientWaitsForTheOwner(t *testing.T) {
	t.Run("the answer after the owner's Run once is taken", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			stubPeer(t, nil)
			pipeDesktop(t, func(c net.Conn) {
				r := acceptHello(t, c)
				_, _ = r.ReadBytes('\n')
				time.Sleep(EvalWait + 10*time.Second) // fake clock: the owner, then the script
				_, _ = c.Write([]byte(`{"id":1,"result":{"text":"42"}}` + "\n"))
			})
			c, err := Dial(context.Background(), "/w/browser.sock", testHello)
			require.NoError(t, err)
			defer func() { _ = c.Close() }()
			var out struct{ Text string }
			require.NoError(t, c.Call(context.Background(), CmdEval, map[string]string{"js": "6*7"}, &out))
			assert.Equal(t, "42", out.Text)
		})
	})
	t.Run("no answer at all times out at 110 s", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			stubPeer(t, nil)
			pipeDesktop(t, func(c net.Conn) {
				r := acceptHello(t, c)
				_, _ = r.ReadBytes('\n')
				_, _ = r.ReadBytes('\n')
			})
			c, err := Dial(context.Background(), "/w/browser.sock", testHello)
			require.NoError(t, err)
			defer func() { _ = c.Close() }()
			start := time.Now()
			requireCode(t, c.Call(context.Background(), CmdEval, nil, nil), CodeTimeout)
			assert.Equal(t, 110*time.Second, time.Since(start))
		})
	})
}
