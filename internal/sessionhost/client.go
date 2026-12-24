package sessionhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync/atomic"
)

// ErrHostV1 is returned by Dial (and Ensure) when the socket is served by a
// protocol v1 host. The Go hub never talks to one; only Desktop's one-time
// restart step replaces it.
var ErrHostV1 = errors.New("sessionhost: a v1 host is running")

// ErrFeatureMissing is returned by a request the host did not name in its
// HelloOK's features (an adopted older host); nothing was sent.
var ErrFeatureMissing = errors.New("sessionhost: the host does not serve this request")

// ErrDeliverNotWritten is a Deliver that ended before a byte of its request
// went out (its context done first, or the write failed with nothing
// written): the host never saw the line and a retry may send it (#3436). A
// partial write is not it, nor a request too large to send (ErrDeliverTooLarge).
var ErrDeliverNotWritten = errors.New("sessionhost: the delivery was not written")

// ErrDeliverTooLarge is a Deliver refused before any I/O because its request
// does not fit one frame: nothing went out and no retry can send it. It
// wraps ErrFrameTooLarge. An oversized reply read after the request went out
// is ErrFrameTooLarge without it: the host may have taken the line (#3436).
var ErrDeliverTooLarge = fmt.Errorf("sessionhost: the delivery is too large to send: %w", ErrFrameTooLarge)

// HostError is an Error frame the host answered a request with.
type HostError struct {
	Message string
	// Code and Run are the frame's ErrorMsg.Code and ErrorMsg.Run.
	Code, Run string
}

func (e *HostError) Error() string { return "sessionhost: " + e.Message }

// Is makes errors.Is(err, ErrRowRunning) match a row_running refusal.
func (e *HostError) Is(target error) bool {
	return target == ErrRowRunning && e.Code == ErrorRowRunning
}

// ErrRowRunning matches a Launch the host refused because the row already
// has a live run (ErrorRowRunning); the *HostError's Run names it.
var ErrRowRunning = errors.New("sessionhost: the session row already has a live run")

// v1Refusal is how a v1 host refuses a v2 hello (its fixed message).
const v1Refusal = "(host speaks 1)"

// Client is a non-attaching v2 client: it lists, launches detached, types
// with InputTo, delivers lines (Deliver), reads prompt state, hints and stops, and never binds its connection to a
// session, so it never takes a pane over. Calls are serialised; a call
// waiting for another gives up when its ctx ends.
type Client struct {
	// turn is the call lock: a one-slot channel, so a waiter honours its ctx.
	turn chan struct{}
	nc   net.Conn
	pid  int
	// features is the HelloOK's Features (set once, before any call).
	features []string
	dead     atomic.Bool // the connection was closed (Close, or a failure that left the stream out of step)
}

// Dial connects to the host on socket and says a v2 Hello. A v1 host gives
// ErrHostV1; nothing listening gives the dial error.
func Dial(ctx context.Context, socket string) (*Client, error) {
	var d net.Dialer
	nc, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, fmt.Errorf("dial session host: %w", err)
	}
	return NewClient(ctx, nc)
}

// NewClient says the v2 Hello on an established connection to a host (Dial's
// last step; an in-memory connection in tests); nc is closed when it fails.
func NewClient(ctx context.Context, nc net.Conn) (*Client, error) {
	c := &Client{nc: nc, turn: make(chan struct{}, 1)}
	if err := c.hello(ctx); err != nil {
		_ = nc.Close()
		return nil, err
	}
	return c, nil
}

func (c *Client) hello(ctx context.Context) error {
	_, p, err := c.roundTrip(ctx, Hello, encode(HelloMsg{Version: ProtocolVersion}), HelloOK)
	if err != nil {
		var he *HostError
		if errors.As(err, &he) && strings.Contains(he.Message, v1Refusal) {
			return ErrHostV1
		}
		return fmt.Errorf("session host hello: %w", err)
	}
	var h HelloMsg
	if err := json.Unmarshal(p, &h); err != nil {
		return fmt.Errorf("session host hello: %w", err)
	}
	if h.Version < ProtocolVersion {
		return ErrHostV1
	}
	c.pid = h.Pid
	c.features = h.Features
	return nil
}

// Pid is the host's process id from its HelloOK.
func (c *Client) Pid() int { return c.pid }

// Features is the optional requests the host named in its HelloOK
// (FeaturePromptState); none from an older host.
func (c *Client) Features() []string { return slices.Clone(c.features) }

// Supports reports whether the host named feature in its HelloOK.
func (c *Client) Supports(feature string) bool { return slices.Contains(c.features, feature) }

// PromptState reads whether the prompt of a session's run holds text not
// submitted; the host writes nothing to the PTY. A host whose HelloOK did
// not name FeaturePromptState is never asked (it would skip the frame and
// never answer): ErrFeatureMissing, nothing written. The caller's ctx
// carries the deadline (PromptStateTimeout); any failure leaves Known false,
// which is never an empty prompt.
func (c *Client) PromptState(ctx context.Context, m PromptStateMsg) (PromptStateReplyMsg, error) {
	if !c.Supports(FeaturePromptState) {
		return PromptStateReplyMsg{}, ErrFeatureMissing
	}
	_, p, err := c.roundTrip(ctx, PromptStateReq, encode(m), PromptStateReply)
	if err != nil {
		return PromptStateReplyMsg{}, fmt.Errorf("prompt_state: %w", err)
	}
	var r PromptStateReplyMsg
	if err := json.Unmarshal(p, &r); err != nil {
		return PromptStateReplyMsg{}, fmt.Errorf("prompt_state: %w", err)
	}
	return r, nil
}

// RegisterRoute gives the host the address of the input channel of the run
// m.RunToken names. A refusal is a *HostError that holds one code alone,
// ErrorUnknownRun, ErrorBadRoute or ErrorRouteRefused: the host's own text may
// repeat a value of m.
func (c *Client) RegisterRoute(ctx context.Context, m RegisterRouteMsg) error {
	_, _, err := c.roundTrip(ctx, RegisterRoute, encode(m), RouteRegistered)
	var refused *HostError
	if errors.As(err, &refused) {
		code := ErrorRouteRefused
		if refused.Code == ErrorUnknownRun || refused.Code == ErrorBadRoute {
			code = refused.Code
		}
		err = &HostError{Message: code, Code: code}
	}
	if err != nil {
		return fmt.Errorf("register_route: %w", err)
	}
	return nil
}

// RouteThread reads the conversation registered for the live run runToken
// names: "" when it has none or the token is not a live run's. A host whose
// HelloOK did not name FeatureRouteThread is never asked: ErrFeatureMissing,
// nothing written. The caller's ctx carries the deadline.
func (c *Client) RouteThread(ctx context.Context, runToken string) (string, error) {
	if !c.Supports(FeatureRouteThread) {
		return "", ErrFeatureMissing
	}
	_, p, err := c.roundTrip(ctx, RouteThread, encode(RouteThreadMsg{RunToken: runToken}), RouteThreadReply)
	if err != nil {
		return "", fmt.Errorf("route_thread: %w", err)
	}
	var r RouteThreadReplyMsg
	if err := json.Unmarshal(p, &r); err != nil {
		return "", fmt.Errorf("route_thread: %w", err)
	}
	return r.Thread, nil
}

// Dead reports whether the connection is closed: Close was called, or a
// call failed with anything but the host's own Error answer (the stream was
// out of step, so it was closed). A dead client fails every later call.
func (c *Client) Dead() bool { return c.dead.Load() }

// Close closes the connection; hosted sessions keep running.
func (c *Client) Close() error {
	c.dead.Store(true)
	return c.nc.Close() //nolint:wrapcheck // the connection's own close error
}

// List returns every hosted session of every scope.
func (c *Client) List(ctx context.Context) ([]SessionInfo, error) {
	_, p, err := c.roundTrip(ctx, List, nil, Listed)
	if err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}
	var resp ListResp
	if err := json.Unmarshal(p, &resp); err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}
	return resp.Sessions, nil
}

// Launch starts a session. The client never binds, so Detach is always set.
func (c *Client) Launch(ctx context.Context, r LaunchReq) (SessionInfo, error) {
	r.Detach = true
	_, p, err := c.roundTrip(ctx, Launch, encode(r), Launched)
	if err != nil {
		return SessionInfo{}, fmt.Errorf("launch: %w", err)
	}
	var info SessionInfo
	if err := json.Unmarshal(p, &info); err != nil {
		return SessionInfo{}, fmt.Errorf("launch: %w", err)
	}
	return info, nil
}

// InputTo writes r.Data to the session's PTY. A wrong run or launch, or a run
// that exited, is refused.
func (c *Client) InputTo(ctx context.Context, r InputToReq) error {
	if err := c.fireAndSync(ctx, InputTo, encode(r)); err != nil {
		return fmt.Errorf("input_to: %w", err)
	}
	return nil
}

// PromptHint tells the host whether a permission dialog is up in a session.
func (c *Client) PromptHint(ctx context.Context, m PromptHintMsg) error {
	if err := c.fireAndSync(ctx, PromptHint, encode(m)); err != nil {
		return fmt.Errorf("prompt_hint: %w", err)
	}
	return nil
}

// Forget drops an exited session's record.
func (c *Client) Forget(ctx context.Context, row int64, run string) error {
	if _, _, err := c.roundTrip(ctx, Forget, encode(AttachReq{Row: row, Run: run}), Forgot); err != nil {
		return fmt.Errorf("forget: %w", err)
	}
	return nil
}

// Stop asks the host to stop a session and returns once it answered
// Stopping; the Exit (Requested) follows on the attached clients and in List.
// alreadyExited: the run had exited before the request, so the stop did
// nothing and its exit stays natural.
func (c *Client) Stop(ctx context.Context, r StopReq) (alreadyExited bool, err error) {
	_, p, err := c.roundTrip(ctx, Stop, encode(r), Stopping)
	if err != nil {
		return false, fmt.Errorf("stop: %w", err)
	}
	var m StoppingMsg
	if len(p) > 0 {
		if err := json.Unmarshal(p, &m); err != nil {
			return false, fmt.Errorf("stop: %w", err)
		}
	}
	return m.AlreadyExited, nil
}

// fireAndSync sends a frame the host answers only on failure, then a List as
// a barrier: the host handles a connection's frames in order, so an Error
// for the first frame arrives before Listed.
func (c *Client) fireAndSync(ctx context.Context, t FrameType, p []byte) error {
	_, _, err := c.do(ctx, func() (FrameType, []byte, error) {
		if err := WriteFrame(c.nc, t, p); err != nil {
			return 0, nil, err
		}
		ft, rp, err := c.exchangeLocked(List, nil, Listed)
		var he *HostError
		if errors.As(err, &he) {
			// The barrier's Listed still follows the Error; read it so
			// the next call starts in step.
			for {
				dt, _, derr := ReadFrame(c.nc)
				if derr != nil {
					return 0, nil, derr
				}
				if dt == Listed {
					break
				}
			}
		}
		return ft, rp, err
	})
	return err
}

func (c *Client) roundTrip(ctx context.Context, t FrameType, p []byte, want FrameType) (FrameType, []byte, error) {
	return c.do(ctx, func() (FrameType, []byte, error) { return c.exchangeLocked(t, p, want) })
}

// do runs one exchange under the lock with ctx's deadline and cancellation;
// waiting for the lock ends with ctx too (the call then sent nothing). Any
// failure but a host Error leaves the stream out of step, so the connection
// is closed and later calls fail.
func (c *Client) do(ctx context.Context, fn func() (FrameType, []byte, error)) (FrameType, []byte, error) {
	select {
	case c.turn <- struct{}{}:
	case <-ctx.Done():
		return 0, nil, ctx.Err() //nolint:wrapcheck // the caller wraps with the operation
	}
	defer func() { <-c.turn }()
	if err := ctx.Err(); err != nil {
		return 0, nil, err //nolint:wrapcheck // the caller wraps with the operation
	}
	dl, _ := ctx.Deadline() // zero = no deadline
	_ = c.nc.SetDeadline(dl)
	stop := context.AfterFunc(ctx, func() { c.dead.Store(true); _ = c.nc.Close() })
	defer stop()
	ft, p, err := fn()
	var he *HostError
	if err != nil && !errors.As(err, &he) {
		c.dead.Store(true)
		_ = c.nc.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return 0, nil, ctxErr //nolint:wrapcheck // the caller wraps with the operation
		}
	}
	return ft, p, err
}

// exchangeLocked writes one request and reads until want or an Error. Other
// frames are skipped (an unbound connection gets none today; a newer host
// may add some).
func (c *Client) exchangeLocked(t FrameType, p []byte, want FrameType) (FrameType, []byte, error) {
	if err := WriteFrame(c.nc, t, p); err != nil {
		return 0, nil, err
	}
	return c.readUntil(want)
}

// readUntil reads until want (returned) or an Error (a *HostError).
func (c *Client) readUntil(want FrameType) (FrameType, []byte, error) {
	return c.readUntilAny(want)
}

// readUntilAny reads until one of want (returned) or an Error (a
// *HostError).
func (c *Client) readUntilAny(want ...FrameType) (FrameType, []byte, error) {
	for {
		ft, rp, err := ReadFrame(c.nc)
		if err != nil {
			return 0, nil, err
		}
		if slices.Contains(want, ft) {
			return ft, rp, nil
		}
		if ft == Error {
			var m ErrorMsg
			_ = json.Unmarshal(rp, &m) // a malformed Error still fails the call
			return ft, nil, &HostError{Message: m.Message, Code: m.Code, Run: m.Run}
		}
	}
}
