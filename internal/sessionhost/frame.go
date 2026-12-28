// Package sessionhost holds the building blocks of the workbench session
// host: the wire frame codec, the output ring buffer and the DEC private mode
// tracker used to replay terminal state to a re-attaching client.
package sessionhost

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"
)

// MaxPayload is the largest frame payload the codec accepts.
const MaxPayload = 1 << 20

// ErrFrameTooLarge is returned when a frame payload exceeds MaxPayload.
var ErrFrameTooLarge = errors.New("sessionhost: frame payload too large")

// FrameType is the one-byte frame discriminator. Client-to-host types have the
// high bit clear, host-to-client replies have it set.
type FrameType byte

// Frame types.
const (
	Hello    FrameType = 0x01
	HelloOK  FrameType = 0x81
	Launch   FrameType = 0x02
	Launched FrameType = 0x82
	Attach   FrameType = 0x03
	Attached FrameType = 0x83
	Input    FrameType = 0x04
	Resize   FrameType = 0x05
	Output   FrameType = 0x84
	Exit     FrameType = 0x85
	List     FrameType = 0x06
	Listed   FrameType = 0x86
	Forget   FrameType = 0x07
	Forgot   FrameType = 0x87
	Error    FrameType = 0x8F
)

// Protocol v2 frame types. InputTo, Deliver and PromptHint never bind the
// connection to a session. Deliver/Delivered, DeliverCheck/DeliverCheckReply
// and DeliveryEvent are the typed-never-submitted delivery (deliver.go).
const (
	InputTo           FrameType = 0x08
	Deliver           FrameType = 0x09
	Delivered         FrameType = 0x89
	DeliverCheck      FrameType = 0x8A
	DeliverCheckReply FrameType = 0x0A
	PromptHint        FrameType = 0x0B
	DeliveryEvent     FrameType = 0x8B
	Stop              FrameType = 0x0C
	Stopping          FrameType = 0x8C
)

// PromptStateReq / PromptStateReply read whether a session's prompt holds
// text not submitted; the host writes nothing to the PTY. Only a host whose
// HelloOK lists FeaturePromptState answers them: an older host skips an
// unknown frame and never replies, so a client never sends one there.
const (
	PromptStateReq   FrameType = 0x0D
	PromptStateReply FrameType = 0x8D
)

// RegisterRoute gives the host the address of a run's own input channel
// (native.go). It comes from inside the run, which holds a RunTokenEnv only
// from a host that knows the frame.
const (
	RegisterRoute   FrameType = 0x0E
	RouteRegistered FrameType = 0x8E
)

// RouteThread asks for the conversation registered for the live run a token
// names (native.go): a Codex hook under codex-run follows the thread the
// relay registered. Only a host whose HelloOK lists FeatureRouteThread
// answers it. Its reply is 0x90: 0x8F is Error.
const (
	RouteThread      FrameType = 0x0F
	RouteThreadReply FrameType = 0x90
)

// FeaturePromptState is the HelloOK feature of a host that answers
// PromptStateReq.
const FeaturePromptState = "prompt_state"

// PromptStateTimeout bounds one PromptState call: a host that has not
// answered by then leaves the prompt's state unknown, never empty.
const PromptStateTimeout = 2 * time.Second

// ProtocolVersion is the protocol version this host speaks. The protocol
// only grows additively: a v2 host accepts v1 and v2 hellos and answers
// with ProtocolVersion. A request added within a version is announced in
// HelloOK's Features instead of a bump: the client treats any host below its
// own version as v1 (ErrHostV1), which would restart every adopted host.
const ProtocolVersion = 2

// minProtocolVersion is the oldest client hello the host accepts.
const minProtocolVersion = 1

// HelloMsg is the payload of Hello (client: version) and HelloOK (host:
// version, pid and the optional requests it answers).
type HelloMsg struct {
	Version int `json:"version"`
	Pid     int `json:"pid,omitempty"`
	// Features names the optional requests the host answers
	// (FeaturePromptState, FeatureNativeLine, FeatureRouteThread) and the
	// guards it keeps
	// (FeatureRowGuard, FeaturePluginWatch); absent from an older host's
	// HelloOK.
	Features []string `json:"features,omitempty"`
}

// ErrorMsg is the payload of an Error frame.
type ErrorMsg struct {
	Message string `json:"message"`
	// Code names a refusal a client acts on (ErrorRowRunning); empty for
	// every other error and from an older host.
	Code string `json:"code,omitempty"`
	// Run is the live run an ErrorRowRunning refusal names, for the client
	// to attach to or answer.
	Run string `json:"run,omitempty"`
}

// ErrorRowRunning is the Code of a Launch refused because the host already
// holds a run of the same row and scope whose process has not exited: one
// live run per session row, whatever client asked (the Desktop's click or
// Restart, the daemon's wake, a new session's first launch).
const ErrorRowRunning = "row_running"

// FeatureRowGuard is the HelloOK feature of a host that refuses a second
// live run of a row (ErrorRowRunning). An older host, alive across an app
// update, launches it: the deliverer's wake does not run against one.
const FeatureRowGuard = "row_guard"

// FeaturePluginWatch is the HelloOK feature of a host that watches a session
// whose hooks a plugin of ours runs (pluginwatch.go): it types the first prompt
// the row holds and stops a covered session nothing checks. A launch that needs
// either is refused on a host without it.
const FeaturePluginWatch = "plugin_watch"

// LaunchReq starts a session for a terminal row.
type LaunchReq struct {
	Row        int64    `json:"row"`
	Run        string   `json:"run"`
	Executable string   `json:"executable"`
	Args       []string `json:"args"`
	Env        []string `json:"env"`
	Cwd        string   `json:"cwd"`
	Cols       uint16   `json:"cols"`
	Rows       uint16   `json:"rows"`
	// Scope names the app-side namespace of Row (the workspace whose
	// database the row lives in); stored and listed back unchanged.
	Scope string `json:"scope"`
	// Agent is "claude", "codex" or "" (a shell); stored and listed back.
	Agent string `json:"agent,omitempty"`
	// Detach launches without binding this connection to the session (the
	// hub never attaches; Desktop's pane does).
	Detach bool `json:"detach,omitempty"`
	// Watch asks the host to watch the agent's transcript (spec 2026-11-05
	// §3.5); nil = not watched (an older app, a shell). Kept apart from
	// Agent, which picks the typing profile.
	Watch *WatchSpec `json:"watch,omitempty"`
}

// WatchSpec names what a launch's watch reads: the agent kind (one whose
// sessionagent.Caps.RolloutWatch() is set, or whose hooks a plugin of ours
// runs: agentkind.Kind.HookPlugin) and the workspace database the row lives in
// (never logged).
type WatchSpec struct {
	Agent    string `json:"agent"`
	Database string `json:"database"`
}

// AttachReq attaches a client to a running session.
type AttachReq struct {
	Row int64  `json:"row"`
	Run string `json:"run"`
}

// SessionInfo describes one hosted session.
type SessionInfo struct {
	Row         int64  `json:"row"`
	Run         string `json:"run"`
	Pid         int    `json:"pid"`
	StartedAtMs int64  `json:"started_at_ms"`
	Exited      bool   `json:"exited"`
	Code        *int   `json:"code"`
	// Scope is the launch's LaunchReq.Scope.
	Scope string `json:"scope"`
	// Launch is the host's per-row launch counter: 1 for the row's first
	// launch in this host, one more for each later one, whatever client
	// asked. InputTo and Stop name it, so a line never reaches a newer run.
	Launch uint64 `json:"launch,omitempty"`
	// Agent is the launch's LaunchReq.Agent.
	Agent string `json:"agent,omitempty"`
	// Watched: the host watches this run's transcript (its Watch store
	// opened, spec 2026-11-05 §3.5), so the app's bridge poll leaves it
	// alone. False from an older host and for every run it does not watch.
	Watched bool `json:"watched,omitempty"`
	// Attached: a client's connection shows this run now. Always sent: the
	// app adopts runs it did not start only when none does, and reads a
	// missing field as an older host's "unknown".
	Attached bool `json:"attached"`
	// CodexPermissionPrompt is the hosted Codex TUI's last OSC 7501 report:
	// true for a permission dialog, false for working, nil for all other
	// states and for a TUI without status reports.
	CodexPermissionPrompt *bool `json:"codex_permission_prompt,omitempty"`
}

// ListResp is the payload of a Listed frame.
type ListResp struct {
	Sessions []SessionInfo `json:"sessions"`
}

// ResizeReq is the payload of a Resize frame.
type ResizeReq struct {
	Cols uint16 `json:"cols"`
	Rows uint16 `json:"rows"`
}

// ExitMsg is the payload of an Exit frame; Code is nil when the process was
// killed by a signal. Requested is set only when the exit followed a Stop
// request (the owner stopped the session); a natural exit never carries it.
type ExitMsg struct {
	Code      *int `json:"code"`
	Requested bool `json:"requested,omitempty"`
}

// InputToReq writes Data to a session's PTY without binding the connection.
// Row, Run and Launch must all match a running session.
type InputToReq struct {
	Row    int64  `json:"row"`
	Run    string `json:"run"`
	Launch uint64 `json:"launch"`
	Data   []byte `json:"data"`
}

// PromptHintMsg tells the host whether a permission dialog is up in a
// session (a client that reads hook state knows; the host cannot).
type PromptHintMsg struct {
	Row    int64  `json:"row"`
	Run    string `json:"run"`
	Dialog bool   `json:"dialog"`
}

// PromptStateMsg asks whether the prompt of a session's run holds text not
// submitted; Row, Run and Launch must all match a running session.
type PromptStateMsg struct {
	Row    int64  `json:"row"`
	Run    string `json:"run"`
	Launch uint64 `json:"launch"`
}

// PromptStateReplyMsg is the host's answer: HoldsText is the prompt state's
// holdsText (the owner's draft, a line left typed, a line in its pause).
// Known is set on every answer; a call that got none (a timeout, a dropped
// connection, a host without the feature) reports Known false, which a
// caller never reads as an empty prompt.
type PromptStateReplyMsg struct {
	HoldsText bool `json:"holds_text"`
	Known     bool `json:"known"`
}

// StoppingMsg is the payload of a Stopping frame. AlreadyExited: the run had
// already exited, nothing was signalled, and its Exit carries no Requested.
type StoppingMsg struct {
	AlreadyExited bool `json:"already_exited,omitempty"`
}

// StopReq asks the host to stop a session: SIGHUP to its process group, then
// SIGKILL after stopGrace. The run's Exit then carries Requested.
type StopReq struct {
	Row    int64  `json:"row"`
	Run    string `json:"run"`
	Launch uint64 `json:"launch"`
}

// WriteFrame writes one frame: type, big-endian uint32 length, payload.
func WriteFrame(w io.Writer, t FrameType, payload []byte) error {
	_, err := writeFrameN(w, t, payload)
	return err
}

// writeFrameN is WriteFrame that also says how many of the frame's bytes
// went out, for a caller that must know whether the peer may have read any.
func writeFrameN(w io.Writer, t FrameType, payload []byte) (int, error) {
	if len(payload) > MaxPayload {
		return 0, ErrFrameTooLarge
	}
	buf := make([]byte, 5+len(payload))
	buf[0] = byte(t)
	binary.BigEndian.PutUint32(buf[1:5], uint32(len(payload))) // bounded by MaxPayload above
	copy(buf[5:], payload)
	n, err := w.Write(buf)
	if err != nil {
		return n, fmt.Errorf("write frame: %w", err)
	}
	return n, nil
}

// ReadFrame reads one frame. It returns io.EOF only when the stream ends on a
// frame boundary.
func ReadFrame(r io.Reader) (FrameType, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		if errors.Is(err, io.EOF) {
			return 0, nil, io.EOF
		}
		return 0, nil, fmt.Errorf("read frame header: %w", err)
	}
	n := binary.BigEndian.Uint32(hdr[1:5])
	if n > MaxPayload {
		return 0, nil, ErrFrameTooLarge
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, fmt.Errorf("read frame payload: %w", err)
	}
	return FrameType(hdr[0]), payload, nil
}
