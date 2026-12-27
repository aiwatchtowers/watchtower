package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Once ServeStdio was told to stop, its calls have stopGrace to finish, and
// then, cancelled, endGrace to record that: a tool that does not heed its
// ctx must not keep a stopped server alive. The chat backend kills the
// process sooner (chat.stopProc). Vars for tests.
var (
	stopGrace = 5 * time.Second
	endGrace  = 2 * time.Second
)

// protocol20250618 is the first MCP version without JSON-RPC batches.
const protocol20250618 = "2025-06-18"

// ServeStdio runs the server over stdio until ctx ends or the client
// disconnects, and returns once the calls in flight did. The SDK detaches a
// call's ctx from the server's and waits for it, so the calls are ended
// here. One that waits for the owner (tools.Tool.WaitsForOwner) is cancelled
// at once on either: its question must not outlive the agent. So is a folder
// tool's (WithFolder), which changes nothing: a search and its git must not
// outlive their reader. Every other call runs to its end when the client
// leaves, since what a write did must be recorded though its reply can reach
// nobody; after ctx ended it has stopGrace for that. The ready file's lock
// (WithReadyLock) is free once ServeStdio returned.
func (srv *Server) ServeStdio(ctx context.Context) error {
	return srv.serve(ctx, os.Stdin, stdoutCloser{os.Stdout})
}

func (srv *Server) serve(ctx context.Context, in io.ReadCloser, out io.WriteCloser) error {
	// Deferred first, so that it runs last: a handshake still waiting for the
	// lock has ended with reading by then.
	defer srv.readyLock.release()
	// reading ends, with the reason as its cause, when stdin does.
	reading, stopReading := context.WithCancelCause(ctx)
	defer stopReading(nil)
	// work ends when the grace of the calls that wait for nobody is over.
	work, endWork := context.WithCancel(context.WithoutCancel(ctx))
	defer endWork()
	var noBatches atomic.Bool
	srv.s.AddReceivingMiddleware(func(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
		return func(call context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
			callCtx, cancel := context.WithCancel(call)
			until := reading
			if !srv.endsWithClient(req) {
				// The SDK cancels every call once one reply cannot be written
				// (go-sdk v1.6.1 internal/jsonrpc2/conn.go write), which is so
				// from the moment stdin ended or the server stops. Before that a
				// cancel is the client's own.
				cancel()
				callCtx, cancel = context.WithCancel(context.WithoutCancel(call))
				until = work
				defer context.AfterFunc(call, func() {
					if ctx.Err() == nil && reading.Err() == nil {
						cancel()
					}
				})()
			}
			defer cancel()
			defer context.AfterFunc(until, cancel)()
			res, err := next(callCtx, method, req)
			if init, ok := res.(*mcpsdk.InitializeResult); ok && init != nil && init.ProtocolVersion >= protocol20250618 {
				noBatches.Store(true)
			}
			if err == nil && method == "notifications/initialized" {
				srv.markReady(reading)
			}
			return res, err
		}
	})
	reader := NewReadEndReader(in, stopReading)
	reader.batches = func() bool { return !noBatches.Load() }
	done := make(chan error, 1)
	go func() {
		done <- srv.s.Run(ctx, &mcpsdk.IOTransport{Reader: reader, Writer: out})
	}()
	select {
	case err := <-done:
		if errors.Is(context.Cause(reading), io.EOF) {
			return nil // the client left; the SDK reports its unsent reply
		}
		return err
	case <-ctx.Done():
	}
	if err, ok := within(stopGrace, done); ok {
		return err
	}
	endWork()
	if err, ok := within(endGrace, done); ok {
		return err
	}
	return ctx.Err()
}

func within(d time.Duration, done <-chan error) (err error, ok bool) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case err := <-done:
		return err, true
	case <-t.C:
		return nil, false
	}
}

// endsWithClient reports whether req is a call that nobody needs once its
// client left: one that waits for the owner, or a folder tool's.
func (srv *Server) endsWithClient(req mcpsdk.Request) bool {
	call, ok := req.(*mcpsdk.CallToolRequest)
	if !ok || call.Params == nil {
		return false
	}
	if srv.isFolderTool(call.Params.Name) {
		return true
	}
	if srv.registry == nil { // NewFolderServer
		return false
	}
	t, ok := srv.registry.Get(call.Params.Name)
	return ok && t.WaitsForOwner
}

// stdoutCloser is stdout for the transport: closing the connection leaves
// the process's stdout open, as the SDK's StdioTransport does.
type stdoutCloser struct{ io.Writer }

func (stdoutCloser) Close() error { return nil }

// ReadEndReader frames stdin for the SDK and calls end when reading
// stops for good. The SDK's read loop (go-sdk v1.6.1
// internal/jsonrpc2/conn.go readIncoming) exits on any error from its
// connection's Read: EOF, a JSON syntax error or trailing bytes from the
// decoder (mcp/transport.go newIOConn), or a value that is no JSON-RPC
// message (readBatch). It closes the connection only once no call is in
// flight (conn.go updateInFlight), so a blocked call would keep it open
// for ever, and no hook shows that exit before then. So this reader
// decodes each value itself and hands the SDK only valid messages, one a
// line. Its own error (EOF, a read error, bad JSON, or a value
// jsonrpc.DecodeMessage refuses) calls end with that error and goes to the
// SDK, which then stops reading as well. A batch (a JSON array) is such an
// error unless batches says the client may send one now.
type ReadEndReader struct {
	in      io.ReadCloser
	dec     *json.Decoder
	end     context.CancelCauseFunc
	batches func() bool // nil: never
	pending []byte
	err     error // read and written by Read alone; others learn it from end
}

func NewReadEndReader(in io.ReadCloser, end context.CancelCauseFunc) *ReadEndReader {
	return &ReadEndReader{in: in, dec: json.NewDecoder(in), end: end}
}

func (r *ReadEndReader) Read(p []byte) (int, error) {
	if len(r.pending) == 0 {
		if r.err != nil {
			return 0, r.err
		}
		var raw json.RawMessage
		err := r.dec.Decode(&raw)
		if err == nil {
			err = r.check(raw)
		}
		if err != nil {
			r.err = err
			r.end(err)
			return 0, err
		}
		r.pending = append(raw, '\n')
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	return n, nil
}

// check is nil for what the SDK's own read accepts.
func (r *ReadEndReader) check(raw json.RawMessage) error {
	if raw[0] != '[' {
		_, err := jsonrpc.DecodeMessage(raw)
		return err
	}
	if r.batches == nil || !r.batches() {
		return errors.New("JSON-RPC batches are not accepted")
	}
	var batch []json.RawMessage
	if err := json.Unmarshal(raw, &batch); err != nil {
		return err
	}
	if len(batch) == 0 {
		return errors.New("empty JSON-RPC batch")
	}
	// The SDK tracks a batch by its ids and refuses one it saw already,
	// "none" (a notification's) included.
	seen := map[jsonrpc.ID]bool{}
	for _, m := range batch {
		msg, err := jsonrpc.DecodeMessage(m)
		if err != nil {
			return err
		}
		if req, ok := msg.(*jsonrpc.Request); ok {
			if seen[req.ID] {
				return errors.New("a JSON-RPC batch with one id twice")
			}
			seen[req.ID] = true
		}
	}
	return nil
}

func (r *ReadEndReader) Close() error { return r.in.Close() }
