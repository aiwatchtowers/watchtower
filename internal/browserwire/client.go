package browserwire

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"watchtower/internal/ownerconfirm"
)

// Test seams: the dial, and the peer check the CLI runs before it writes
// anything (the other side's audit token must be the signed Watchtower
// app, as for the owner-confirm and chat sockets).
var (
	dialSocket = func(ctx context.Context, sock string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", sock)
	}
	readPeerToken = ownerconfirm.ReadPeerToken
	verifyPeer    = ownerconfirm.VerifyDesktopPeer
)

// Client is one CLI run's connection to the Desktop's browser socket. Dial
// sends the hello; calls may overlap (each waits for the response with its
// own id), and the Desktop runs one instance's calls in order.
type Client struct {
	key  string // the hello's: it decides the wheel wait
	conn net.Conn
	// writeTurn holds one token while a line is written (a lock a
	// cancelled call can stop waiting for).
	writeTurn chan struct{}
	nextID    atomic.Int64
	readDone  chan struct{}

	mu      sync.Mutex
	pending map[int64]chan Response
	// ended is the error every call gets once the connection is gone;
	// nil while it is open.
	ended *Error
}

// idleConnWindow is how long a connection may stay silent while its peer is
// checked before Dial asks on a new one: the Desktop closes a connection
// with no hello after HelloTimeout.
const idleConnWindow = 4 * time.Second

// Dial connects to the browser socket at sock, checks that the program
// serving it is the Watchtower app, and sends the hello. A check slower
// than idleConnWindow is followed by a second connection, which must be
// served by the same process, by its audit token (as ownerconfirm.Ask
// does). Every failure is an *Error: no_desktop when the dial or the peer
// check fails (nothing is written to a peer that is not the Watchtower
// app), the reply's own error when the Desktop refuses the hello, timeout
// or closed otherwise. A cancelled ctx returns its error.
func Dial(ctx context.Context, sock string, h Hello) (*Client, error) {
	dialed := time.Now() // the Desktop's hello clock starts at the connect
	conn, tok, err := dialPeer(ctx, sock)
	if err != nil {
		return nil, err
	}
	if err := checkPeer(ctx, tok); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if time.Since(dialed) > idleConnWindow {
		_ = conn.Close()
		var again ownerconfirm.PeerToken
		conn, again, err = dialPeer(ctx, sock)
		if err != nil {
			return nil, err
		}
		if again != tok {
			_ = conn.Close()
			return nil, &Error{Code: CodeNoDesktop, Message: "the program serving the browser socket changed while it was checked, so nothing was sent; try again"}
		}
	}
	return Handshake(ctx, conn, h)
}

// dialPeer connects to sock and reads the audit token of the process
// serving it.
func dialPeer(ctx context.Context, sock string) (net.Conn, ownerconfirm.PeerToken, error) {
	var none ownerconfirm.PeerToken
	conn, err := dialSocket(ctx, sock)
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return nil, none, ctx.Err()
	case errors.Is(err, syscall.EPERM):
		return nil, none, &Error{Code: CodeNoDesktop, Message: MsgSandboxBlocked}
	default:
		return nil, none, &Error{Code: CodeNoDesktop, Message: MsgNoDesktop}
	}
	tok, err := readPeerToken(conn)
	if err != nil {
		_ = conn.Close()
		return nil, none, &Error{Code: CodeNoDesktop, Message: fmt.Sprintf(
			"could not tell which program serves the browser socket, so nothing was sent: %v", err)}
	}
	return conn, tok, nil
}

// checkPeer refuses a process that is not the signed Watchtower app.
func checkPeer(ctx context.Context, tok ownerconfirm.PeerToken) error {
	err := verifyPeer(ctx, tok)
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, ownerconfirm.ErrDevBuild), errors.Is(err, ownerconfirm.ErrCheckDidNotFinish):
		// Nothing is known about the peer; the reason is the message.
		return &Error{Code: CodeNoDesktop, Message: err.Error(), Cause: err}
	}
	return &Error{Code: CodeNoDesktop, Message: fmt.Sprintf(
		"the program serving the browser socket is not the Watchtower app, so nothing was sent (%v)", err)}
}

// scanLine is bufio.ScanLines without the last, unterminated line: a tail
// the end of the connection cut is dropped, even when its JSON is complete,
// so the scan ends as at a clean EOF.
func scanLine(data []byte, _ bool) (advance int, token []byte, err error) {
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		return i + 1, data[:i], nil
	}
	return 0, nil, nil
}

// Handshake sends the hello on conn and reads its reply within
// HelloTimeout, then starts the response reader. It does not check who serves
// conn: callers use Dial; only a test's fake Desktop (wiretest) comes here
// directly.
func Handshake(ctx context.Context, conn net.Conn, h Hello) (*Client, error) {
	deadline := time.Now().Add(HelloTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	// A cancelled ctx ends a hello still waiting.
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	fail := func(e *Error) (*Client, error) {
		stop()
		_ = conn.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, e
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return fail(&Error{Code: CodeClosed, Message: "the connection to Watchtower broke before the hello"})
	}
	line, err := json.Marshal(h)
	if err != nil {
		return fail(&Error{Code: CodeBadArgs, Message: "the hello could not be encoded"})
	}
	sc := bufio.NewScanner(conn)
	sc.Split(scanLine)
	// The newline is not counted: a line of MaxLine bytes still fits.
	sc.Buffer(make([]byte, 0, 64<<10), MaxLine+1)
	if _, err := conn.Write(append(line, '\n')); err == nil && sc.Scan() {
		var reply HelloReply
		switch {
		case json.Unmarshal(sc.Bytes(), &reply) != nil:
			return fail(&Error{Code: CodeFailed, Message: "Watchtower answered the hello with a line that is not a hello reply"})
		case !reply.OK && reply.Error != nil:
			return fail(reply.Error)
		case !reply.OK:
			return fail(&Error{Code: CodeFailed, Message: "Watchtower refused the hello without a reason"})
		}
	} else {
		if err == nil {
			err = sc.Err()
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return fail(&Error{Code: CodeTimeout, Message: fmt.Sprintf("Watchtower did not answer the hello within %s", HelloTimeout)})
		}
		if errors.Is(err, bufio.ErrTooLong) {
			return fail(&Error{Code: CodeFailed, Message: "Watchtower answered the hello with a line over 1 MiB"})
		}
		return fail(&Error{Code: CodeClosed, Message: MsgClosed})
	}
	if !stop() || conn.SetDeadline(time.Time{}) != nil {
		return fail(&Error{Code: CodeClosed, Message: "the connection to Watchtower broke after the hello"})
	}
	c := &Client{
		key:       h.Key,
		conn:      conn,
		writeTurn: make(chan struct{}, 1),
		readDone:  make(chan struct{}),
		pending:   map[int64]chan Response{},
	}
	go c.read(sc)
	return c, nil
}

// read hands each response to the call waiting for its id; a response no
// call waits for (its call timed out) is dropped. When the socket ends
// (closed, F2), a line is over MaxLine or is not a response (failed), the
// connection is closed and every waiting and later call gets that error.
func (c *Client) read(sc *bufio.Scanner) {
	defer close(c.readDone)
	ended := &Error{Code: CodeClosed, Message: MsgClosed}
	for sc.Scan() {
		var r Response
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			ended = &Error{Code: CodeFailed, Message: "Watchtower sent a line that is not a response; the connection is closed"}
			break
		}
		c.mu.Lock()
		ch := c.pending[r.ID]
		delete(c.pending, r.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- r
		}
	}
	if errors.Is(sc.Err(), bufio.ErrTooLong) {
		ended = &Error{Code: CodeFailed, Message: "Watchtower answered with a line over 1 MiB; the connection is closed"}
	}
	_ = c.conn.Close()
	c.mu.Lock()
	c.ended = ended
	for id, ch := range c.pending {
		close(ch)
		delete(c.pending, id)
	}
	c.mu.Unlock()
}

// Call sends cmd with args (nil sends {}) and waits for its response
// up to Budget(cmd) + 5 s (plus the key's wheel wait for open, act and
// login_open, and EvalWait for eval), decoding the result into out when out
// is not nil. A refused or failed call comes back as *Error; a cancelled ctx
// returns its error.
func (c *Client) Call(ctx context.Context, cmd string, args, out any) error {
	raw := json.RawMessage(`{}`)
	if args != nil {
		b, err := json.Marshal(args)
		if err != nil {
			return &Error{Code: CodeBadArgs, Message: fmt.Sprintf("the arguments of %s could not be encoded: %v", cmd, err)}
		}
		raw = b
	}
	id := c.nextID.Add(1)
	line, err := json.Marshal(Request{ID: id, Cmd: cmd, Args: raw})
	if err != nil {
		return &Error{Code: CodeBadArgs, Message: fmt.Sprintf("the arguments of %s are not valid JSON", cmd)}
	}
	if len(line) > MaxLine {
		return &Error{Code: CodeBadArgs, Message: fmt.Sprintf("the arguments of %s are over 1 MiB", cmd)}
	}

	ch := make(chan Response, 1)
	c.mu.Lock()
	if c.ended != nil {
		ended := c.ended
		c.mu.Unlock()
		return ended
	}
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	limit := callTimeout(c.key, cmd)
	callCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	if started, err := c.write(callCtx, line); err != nil {
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case started && errors.Is(err, os.ErrDeadlineExceeded):
			return timedOut(cmd, limit)
		case started:
			// The connection broke under the write.
			return &Error{Code: CodeClosed, Message: MsgClosed}
		}
		// Nothing was sent; the connection and the other calls are fine.
		return &Error{Code: CodeTimeout, NotRun: true, Message: fmt.Sprintf(
			"%s was not sent: the connection stayed busy for %s; nothing changed, call it again", cmd, limit)}
	}
	select {
	case r, ok := <-ch:
		if !ok {
			c.mu.Lock()
			ended := c.ended
			c.mu.Unlock()
			return ended
		}
		return decodeResult(cmd, r, out)
	case <-callCtx.Done():
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return timedOut(cmd, limit)
	}
}

// decodeResult turns a response into Call's answer.
func decodeResult(cmd string, r Response, out any) error {
	switch {
	case r.Error != nil:
		return r.Error
	case len(r.Result) == 0:
		return &Error{Code: CodeFailed, Message: fmt.Sprintf("Watchtower answered %s without a result", cmd)}
	case out == nil:
		return nil
	}
	if err := json.Unmarshal(r.Result, out); err != nil {
		return &Error{Code: CodeFailed, Message: fmt.Sprintf("Watchtower's answer to %s could not be read: %v", cmd, err)}
	}
	return nil
}

// timedOut is a call's error past its deadline: the Desktop may still be
// running it, so its outcome is unknown.
func timedOut(cmd string, limit time.Duration) *Error {
	return &Error{Code: CodeTimeout, Message: fmt.Sprintf(
		"Watchtower did not answer %s within %s; its outcome is unknown", cmd, limit)}
}

// write sends one line under the call's budget: a call cancelled or out of
// budget while it waits for the write turn sends nothing (started false),
// and the write deadline keeps a Desktop that stopped reading from hanging
// the call. A started write that fails closes the connection while it
// still holds the turn, so no queued line is glued to a cut one.
func (c *Client) write(ctx context.Context, line []byte) (started bool, err error) {
	select {
	case c.writeTurn <- struct{}{}:
	case <-ctx.Done():
		return false, ctx.Err()
	}
	defer func() { <-c.writeTurn }()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	deadline, _ := ctx.Deadline()
	err = c.conn.SetWriteDeadline(deadline)
	if err == nil {
		// A cancelled call does not wait out the deadline. The callback is
		// waited for, so it never cuts the deadline of the next line.
		fired := make(chan struct{})
		stop := context.AfterFunc(ctx, func() {
			defer close(fired)
			_ = c.conn.SetWriteDeadline(time.Unix(1, 0))
		})
		_, err = c.conn.Write(append(line, '\n'))
		if !stop() {
			<-fired
		}
	}
	if err != nil {
		_ = c.conn.Close()
	}
	return true, err
}

// Close drops the connection and waits for its reader; waiting calls get
// closed.
func (c *Client) Close() error {
	err := c.conn.Close()
	<-c.readDone
	return err //nolint:wrapcheck // the caller only drops the connection
}
