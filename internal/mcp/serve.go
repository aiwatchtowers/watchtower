package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// stopGrace is how long ServeStdio waits, once its ctx ended, for the calls
// to finish: a tool that does not heed its ctx must not keep a stopped
// server alive. The chat backend kills the process sooner (chat.stopProc).
var stopGrace = 5 * time.Second

// ServeStdio runs the server over stdio until ctx ends or the client
// disconnects, and returns once the calls in flight did. The SDK detaches a
// call's ctx from the server's and waits for it, so the calls are ended
// here, on either: a reply can reach nobody once stdin ended, and what a
// call waits on (browser_request's card) must not outlive the agent.
func (srv *Server) ServeStdio(ctx context.Context) error {
	return srv.serve(ctx, os.Stdin, stdoutCloser{os.Stdout})
}

func (srv *Server) serve(ctx context.Context, in io.ReadCloser, out io.WriteCloser) error {
	calls, endCalls := context.WithCancel(ctx)
	defer endCalls()
	srv.s.AddReceivingMiddleware(func(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
		return func(call context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
			call, cancel := context.WithCancel(call)
			defer cancel()
			defer context.AfterFunc(calls, cancel)()
			return next(call, method, req)
		}
	})
	reader := NewReadEndReader(in, endCalls)
	done := make(chan error, 1)
	go func() {
		done <- srv.s.Run(ctx, &mcpsdk.IOTransport{Reader: reader, Writer: out})
	}()
	select {
	case err := <-done:
		if ctx.Err() == nil && errors.Is(reader.err, io.EOF) {
			return nil // the client left; the SDK reports its unsent reply
		}
		return err
	case <-ctx.Done():
	}
	grace := time.NewTimer(stopGrace)
	defer grace.Stop()
	select {
	case err := <-done:
		return err
	case <-grace.C:
		return ctx.Err()
	}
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
// line. Its own error (EOF, a read error, bad JSON, a value
// jsonrpc.DecodeMessage refuses, or a batch: a JSON array) calls end and
// goes to the SDK, which then stops reading as well. Batches are refused
// here for every protocol version (the SDK refuses them from 2025-06-18;
// MCP clients do not send them).
type ReadEndReader struct {
	in      io.ReadCloser
	dec     *json.Decoder
	end     context.CancelFunc
	pending []byte
	err     error
}

func NewReadEndReader(in io.ReadCloser, end context.CancelFunc) *ReadEndReader {
	return &ReadEndReader{in: in, dec: json.NewDecoder(in), end: end}
}

func (r *ReadEndReader) Read(p []byte) (int, error) {
	if len(r.pending) == 0 {
		if r.err != nil {
			return 0, r.err
		}
		var raw json.RawMessage
		err := r.dec.Decode(&raw)
		if err == nil && len(raw) > 0 && raw[0] == '[' {
			err = errors.New("JSON-RPC batches are not accepted")
		}
		if err == nil {
			_, err = jsonrpc.DecodeMessage(raw)
		}
		if err != nil {
			r.err = err
			r.end()
			return 0, err
		}
		r.pending = append(raw, '\n')
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	return n, nil
}

func (r *ReadEndReader) Close() error { return r.in.Close() }
