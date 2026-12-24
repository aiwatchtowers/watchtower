package hub

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	aohlink "watchtower/internal/aoh/link"
	"watchtower/internal/aoh/oauth"
	"watchtower/internal/db"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/hub/adopt"
	"watchtower/internal/hub/link"
	"watchtower/internal/hub/slices"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/wire"
	"watchtower/internal/platform"
	"watchtower/internal/policy"
)

// The local control socket (spec §4): <dir>/hub.sock, 0600 in the 0700 hub
// dir, served while Run holds the hub lock. A client of another user is
// closed before anything is read. One JSON ControlRequest per line in, one
// JSON ControlAnswer per line out; a pair request streams the pairing
// events on its connection, and a confirm on that connection decides with
// the code the stream showed. Nothing here logs a name, a code or a URL.

// SocketName is the control socket's file name in the hub dir.
const SocketName = "hub.sock"

// maxRequestBytes caps one request line: a desktop_view of MaxViewIDs ids
// and MaxViewIDs shown-over counts fits.
const maxRequestBytes = 2 << 20

// The control ops.
const (
	OpUnlink  = "unlink"
	OpAllow   = "allow"
	OpName    = "name"
	OpEnable  = "enable"
	OpDisable = "disable"
	OpPair    = "pair"
	OpConfirm = "confirm"
	// Desktop's own writes (spec §8 p. 4a): the hub writes them, so the
	// sidecar keeps one writer while a hub runs. The CLI refuses them under
	// an agent marker; the socket is the owner's alone (0600, peer uid).
	OpDesktopHeartbeat = "desktop_heartbeat"
	OpRecordingClaim   = "recording_claim"
	OpRecordingFinish  = "recording_finish"
	// OpRecordings sets the owner's recording switch (On; protocol §9).
	OpRecordings = "recordings"
	// Desktop's inputs (plan 3 Task 5): its view of the sessions (Hidden,
	// DisplayOver), a claimed recording's phase and percent, and a stream of
	// the hub's events for Desktop (the connection stays open and gets one
	// line per event: EventStatus, EventRecordingQueued, EventPair,
	// EventSwitched, EventTypingRequest, EventBringForward,
	// EventSessionClosed, EventDevicesChanged).
	OpDesktopView, OpRecordingProgress, OpDesktopWatch = "desktop_view", "recording_progress", "desktop_watch"
	// OpConfirmDeleted records that Desktop deleted its own Keychain items
	// after the key hand-over (plan 3 Task 16): identity adopted ->
	// confirmed, written by the running hub, the sidecar's one writer.
	OpConfirmDeleted = "confirm_deleted"
	// OpSessionClosed is a session another process closed (the Watchman goal
	// chat's close_session, spec 2026-12-13-watchman-chat-session-control
	// §3.6): WorkbenchID and SessionID only; the hub writes nothing and
	// relays it to Desktop as EventSessionClosed (its drop is idempotent).
	OpSessionClosed = "session_closed"
)

// The desktop_watch events.
const (
	// EventStatus is a new hub status: State and Reason.
	EventStatus = "status"
	// EventRecordingQueued is a phone recording queued for the transcriber:
	// UploadID only.
	EventRecordingQueued = "recording_queued"
	// EventPair is a pairing step: Pair is its kind (qr, waiting, sas,
	// linked, refused) and DeviceID the phone; never a URL or a code.
	EventPair = "pair"
	// EventSwitched is an accepted transport switch (the switcher, Task 18).
	EventSwitched = "switched"
	// EventTypingRequest is a linked phone newly asking to type into
	// sessions (PROJ-16, OD-2): DeviceID and its display Name; Desktop asks
	// the owner with a macOS notice while the app is in the background.
	EventTypingRequest = "typing_request"
	// EventBringForward is a phone start with "Bring the window forward"
	// (mobile POC spec §6.5): WorkbenchID and SessionID are what Desktop
	// brings forward.
	EventBringForward = "bring_forward"
	// EventSessionClosed is a session the phone closed (session_close, phone
	// session close spec §4.3) or another process did (OpSessionClosed):
	// WorkbenchID and SessionID name the deleted row, so Desktop drops it
	// from its list without a re-read.
	EventSessionClosed = "session_closed"
	// EventDevicesChanged is a change of the linked phones or their grants
	// (a link, an unlink from either side): no fields; Desktop reads the
	// status again.
	EventDevicesChanged = "devices_changed"
)

// The error classes a ControlAnswer carries.
const (
	ErrClassBadRequest    = "bad_request"
	ErrClassHubOff        = "hub_off"
	ErrClassPolicyOff     = "policy_off"
	ErrClassNoDevice      = "no_device"
	ErrClassUnknownGrant  = "unknown_grant"
	ErrClassNoCode        = "no_code"
	ErrClassNoRequest     = "no_request"
	ErrClassCodeChanged   = "code_changed"
	ErrClassNoIdentity    = "no_identity"
	ErrClassNoJob         = "no_job"
	ErrClassJobState      = "job_state"
	ErrClassNoTranscriber = "no_transcriber"
	ErrClassFailed        = "failed"
	ErrClassTooManyIDs    = "too_many_ids"
	ErrClassNotAdopted    = adopt.ClassNotAdopted
	// ErrClassNoICloud: a CloudKit code was refused, the Mac has no usable
	// iCloud account (none, restricted, or the build lacks the entitlement).
	ErrClassNoICloud = "no_icloud"
	// ErrClassICloudUnreachable: a CloudKit code was refused, the Mac's
	// iCloud account or user could not be read just now (the bridge failed
	// or timed out, iCloud is temporarily unavailable); a retry may work.
	ErrClassICloudUnreachable = "icloud_unreachable"
	// ErrClassICloudChanged: the Mac's iCloud account changed while a
	// CloudKit code was being made; none was issued.
	ErrClassICloudChanged = "icloud_changed"
)

// ControlRequest is one request on the control socket. Device names a phone
// (unlink, allow, confirm), Grant a link.Grant (allow) with On, Name the
// hub's display name (name), Confirm the owner's answer (confirm); Upload a
// recording job (recording_claim, recording_finish) with TranscriptID or
// ErrorClass (a class, never text) for its finish, or Phase and Percent for
// its progress (recording_progress); Hidden (session ids) and DisplayOver
// (shown-over counts) a desktop_view, each at most MaxViewIDs.
type ControlRequest struct {
	Op      string `json:"op"`
	Device  string `json:"device,omitempty"`
	Grant   string `json:"grant,omitempty"`
	Name    string `json:"name,omitempty"`
	On      bool   `json:"on,omitempty"`
	Confirm bool   `json:"confirm,omitempty"`
	// Code (confirm, optional) is the code the owner was shown: a yes is
	// refused code_changed when the phone's request now has another one.
	// Without it the stream's latest code stands in (#2191).
	Code string `json:"code,omitempty"`
	// MovesToRelay (confirm, optional) is the moves_to_relay the owner was
	// shown: a yes is refused code_changed when the stream's latest sas for
	// the phone says otherwise (a replacement that kept its code).
	MovesToRelay *bool `json:"moves_to_relay,omitempty"`
	// Request (confirm, optional) is the request id of the sas line the
	// owner answered. Code, MovesToRelay and Request, when given, must be
	// this stream's last sas for the phone, else the answer (a yes or a
	// no) is refused code_changed; the hub binds every answer to that sas's
	// request id in the link's own transaction (hubRuntime.confirm). A yes
	// with Grants must have it, else bad_request.
	Request string `json:"request,omitempty"`
	// Grants (confirm, optional) is what the owner lets the phone do, saved
	// with the link (link.Center.ConfirmRequest). A yes needs all four keys;
	// without the object the hub keeps a stored phone's grants. A no's
	// grants are ignored, whatever they are (UnmarshalJSON).
	Grants       *link.PhoneGrants `json:"grants,omitempty"`
	Upload       string            `json:"upload,omitempty"`
	TranscriptID *int64            `json:"transcript_id,omitempty"`
	ErrorClass   string            `json:"error_class,omitempty"`
	Hidden       []int64           `json:"hidden,omitempty"`
	DisplayOver  []ShownOverWire   `json:"display_over,omitempty"`
	Phase        string            `json:"phase,omitempty"`
	Percent      *int              `json:"percent,omitempty"`
	// ChatLease is a desktop_heartbeat's old chat_lease flag: accepted and
	// ignored for one release (unified chat §6.4: no desktop_too_old any
	// more), then gone with the app's field.
	ChatLease int `json:"chat_lease,omitempty"`
	// WorkbenchID and SessionID name a session_closed's row.
	WorkbenchID int64 `json:"workbench_id,omitempty"`
	SessionID   int64 `json:"session_id,omitempty"`
	// OAuthStart (aoh_signin) is the flow's client record, OAuthCode
	// (aoh_signin_code) the browser's callback (aoh_signin.go).
	OAuthStart *oauth.ClientRecord `json:"oauth_start,omitempty"`
	OAuthCode  *oauth.CodeRecord   `json:"oauth_code,omitempty"`
}

// UnmarshalJSON reads the grants of a yes alone, and strictly: one that
// lacks a key is a line the hub cannot read. A no is a no with any grants.
func (r *ControlRequest) UnmarshalJSON(b []byte) error {
	type plain ControlRequest
	in := struct {
		plain
		Grants json.RawMessage `json:"grants"`
	}{plain: plain(*r)}
	if err := json.Unmarshal(b, &in); err != nil {
		return err
	}
	in.plain.Grants = nil
	if in.Op == OpConfirm && in.Confirm && len(in.Grants) > 0 {
		if err := json.Unmarshal(in.Grants, &in.plain.Grants); err != nil {
			return fmt.Errorf("hub: a confirm's grants: %w", err)
		}
	}
	*r = ControlRequest(in.plain)
	return nil
}

// ControlAnswer is one line from the hub: the answer to a request (Op set,
// OK or an Error class) or a pairing event (Event set: qr, waiting, sas,
// linked, refused).
type ControlAnswer struct {
	Op        string     `json:"op,omitempty"`
	Event     string     `json:"event,omitempty"`
	OK        bool       `json:"ok"`
	Error     string     `json:"error,omitempty"`
	DeviceID  string     `json:"device_id,omitempty"`
	Name      string     `json:"name,omitempty"`
	Grant     string     `json:"grant,omitempty"`
	Allowed   *bool      `json:"allowed,omitempty"`
	Enabled   *bool      `json:"enabled,omitempty"`
	URL       string     `json:"url,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Code      string     `json:"code,omitempty"`
	Reason    string     `json:"reason,omitempty"`
	// NoKey (aoh_done) names the linked phones that got no workspace key,
	// with the reason (aohlink.PhoneSkip).
	NoKey []aohlink.PhoneSkip `json:"no_key,omitempty"`
	// MovesToRelay (a sas event): confirming the phone moves the hub from
	// iCloud to Relay and cuts off iCloud phones (hubRuntime.movesToRelay).
	MovesToRelay bool `json:"moves_to_relay,omitempty"`
	// Request (a sas event) names the waiting request (link.RequestID).
	Request string `json:"request,omitempty"`
	// TypingRequested (a sas event): the phone's hello asks to type into
	// sessions.
	TypingRequested bool `json:"typing_requested,omitempty"`
	// Grants and LinkedBefore (every sas event, no other line) are what the
	// phone may do unless the owner changes it before Link, and whether the
	// hub has a row for the phone. Grants the reader cannot use are nil, as
	// from an older hub (UnmarshalJSON).
	Grants       *link.PhoneGrants `json:"grants,omitempty"`
	LinkedBefore *bool             `json:"linked_before,omitempty"`
	// At is when a desktop heartbeat was written; UploadID, Status and
	// TranscriptID a recording job after a claim or finish; AudioPath the
	// claimed job's audio file (claim only: Desktop never derives it).
	At           *time.Time `json:"at,omitempty"`
	UploadID     string     `json:"upload_id,omitempty"`
	Status       string     `json:"status,omitempty"`
	TranscriptID *int64     `json:"transcript_id,omitempty"`
	AudioPath    string     `json:"audio_path,omitempty"`
	// OAuthRequest (an aoh_signin step "authorize") is the AOH's request;
	// AOHAccounts (aoh_accounts) the AOH's own sign-ins (aoh_signin.go).
	OAuthRequest *oauth.RequestRecord `json:"oauth_request,omitempty"`
	AOHAccounts  *oauth.HostList      `json:"aoh_accounts,omitempty"`
	// EventID and StartedAt are the claimed job's origin (claim only): the
	// calendar event it was recorded for and its start (Unix seconds).
	EventID   string     `json:"event_id,omitempty"`
	StartedAt *wire.Time `json:"started_at,omitempty"`
	// Recordings is the switch after a recordings request: "on" | "off".
	Recordings string `json:"recordings,omitempty"`
	// Phase and Percent are a job's progress after a recording_progress;
	// State a status event's state (Reason its reason); Pair a pair event's
	// kind.
	Phase   string `json:"phase,omitempty"`
	Percent *int   `json:"percent,omitempty"`
	State   string `json:"state,omitempty"`
	// ViewNeeded on a desktop heartbeat's answer: the hub holds no current
	// desktop_view (never sent, or dropped while the heartbeat was stale).
	ViewNeeded bool `json:"view_needed,omitempty"`
	// PhoneContactAt (desktop_heartbeat, a running hub only): when a phone
	// was last in touch — the Desktop's keep-awake input (Task 23).
	PhoneContactAt *time.Time `json:"phone_contact_at,omitempty"`
	Pair           string     `json:"pair,omitempty"`
	// WorkbenchID and SessionID: a bring_forward event's workbench and the
	// session the phone started there.
	WorkbenchID int64 `json:"workbench_id,omitempty"`
	SessionID   int64 `json:"session_id,omitempty"`
}

// UnmarshalJSON reads grants that lack a key, or are no grants at all, as
// absent, and the rest of the line as it is: a pairing stream must get the
// line to say that the hub is too old, and no value is guessed.
func (a *ControlAnswer) UnmarshalJSON(b []byte) error {
	type plain ControlAnswer
	in := struct {
		plain
		Grants json.RawMessage `json:"grants"`
	}{plain: plain(*a)}
	if err := json.Unmarshal(b, &in); err != nil {
		return err
	}
	in.plain.Grants = nil
	if len(in.Grants) > 0 {
		var g *link.PhoneGrants
		if err := json.Unmarshal(in.Grants, &g); err == nil {
			in.plain.Grants = g
		} else {
			log.Printf("hub: a pairing line's grants cannot be used (%v): read as absent", err)
		}
	}
	*a = ControlAnswer(in.plain)
	return nil
}

// serveControl listens on <dir>/hub.sock until the returned stop is called
// (or ctx ends). A socket that cannot be served is logged and the hub runs
// without it: CLI writes then fail.
func (s *supervisor) serveControl(ctx context.Context) (stop func()) {
	path := filepath.Join(s.o.Dir, SocketName)
	l, err := s.o.listen(path)
	if err != nil {
		log.Printf("hub: control socket not served (%s)", errClass(err))
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	conns := map[net.Conn]bool{}
	var connsMu sync.Mutex
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			uid, err := s.o.peerUID(c)
			if err != nil || uid != os.Getuid() {
				log.Printf("hub: control socket: a client refused (another user, or its credentials unreadable)")
				_ = c.Close()
				continue
			}
			connsMu.Lock()
			conns[c] = true
			connsMu.Unlock()
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.serveConn(ctx, c)
				connsMu.Lock()
				delete(conns, c)
				connsMu.Unlock()
			}()
		}
	}()
	return func() {
		cancel()
		_ = l.Close()
		connsMu.Lock()
		for c := range conns {
			_ = c.Close()
		}
		connsMu.Unlock()
		wg.Wait()
		_ = os.Remove(path)
	}
}

// unixPeerUID is the peer's uid on a unix connection; any other
// connection is refused.
func unixPeerUID(c net.Conn) (int, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return 0, errors.New("hub: control socket: not a unix connection")
	}
	return platform.PeerUID(uc)
}

// listenControl binds path 0600, replacing a stale socket (Run holds the
// hub lock, so no other hub serves it); a non-socket file there is refused.
func listenControl(path string) (net.Listener, error) {
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode().Type() != fs.ModeSocket {
			return nil, errors.New("hub: the control socket path is not a socket")
		}
		if err := os.Remove(path); err != nil {
			return nil, fmt.Errorf("hub: removing a stale control socket: %w", err)
		}
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("hub: listening on the control socket: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = l.Close()
		return nil, fmt.Errorf("hub: tightening the control socket: %w", err)
	}
	return l, nil
}

// pairListener is one connection's pairing stream: its writer, its queue
// of events (written by its own goroutine, so a stalled client never holds
// up the other streams) and the code each phone was shown on it.
type pairListener struct {
	// ckNonce is the CloudKit code this stream issued last ("" none): its
	// link closes when the stream ends (hubRuntime.abandonCode). Written
	// and read on the connection's goroutine only.
	ckNonce string
	w       *answerWriter
	queue   chan ControlAnswer // guarded by supervisor.pairMu for sends and close
	// token names the stream to the link center (IssueFor): its own codes'
	// qr and waiting events carry it. Set at creation, never changed.
	token string
	mu    sync.Mutex
	codes map[string]pairShown
	// nonces are the codes this stream was given (their qr carried its
	// token), oldest first, at most link.KeptCodes (the center keeps no
	// more): it is shown only those codes' events (broadcast).
	nonces []string
}

// addNonce records a code this stream was given, dropping the oldest past
// link.KeptCodes. p.mu held.
func (p *pairListener) addNonce(nonce string) {
	p.nonces = append(p.nonces, nonce)
	if n := len(p.nonces); n > link.KeptCodes {
		p.nonces = p.nonces[n-link.KeptCodes:]
	}
}

// streamToken is p's token, "" for no stream (an issue no stream asked for).
func (p *pairListener) streamToken() string {
	if p == nil {
		return ""
	}
	return p.token
}

// owns reports whether nonce is one of this stream's codes.
func (p *pairListener) owns(nonce string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, n := range p.nonces {
		if n == nonce {
			return true
		}
	}
	return false
}

// refusalFor reports whether a refusal of device under the code nonce is
// this stream's (#2385): it showed that phone's request under that code, or
// that code is its newest (a phone refused on the code on screen). A
// refusal under a code the stream asked for and then replaced (a relay code
// after its CloudKit code), for a phone it never showed, is not: it would
// end a stream showing a fresh code. nonce "" is no stream's, even one
// that recorded a sas without a nonce (a sas no code names reaches every
// stream).
func (p *pairListener) refusalFor(device, nonce string) bool {
	if nonce == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.codes[strings.ToUpper(device)]; ok && c.nonce == nonce {
		return true
	}
	return len(p.nonces) > 0 && p.nonces[len(p.nonces)-1] == nonce
}

// pairShown is the last sas a pairing stream got for a phone, and the code
// it came in under.
type pairShown struct {
	code         string
	movesToRelay bool
	request      string
	nonce        string
}

func (p *pairListener) code(device string) (pairShown, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.codes[strings.ToUpper(device)]
	return c, ok
}

// pairQueue is how many events one pairing stream may have waiting; a
// stream that falls further behind is dropped (its connection closed).
const pairQueue = 64

// broadcast hands a pairing event to the pairing streams it is about,
// without waiting on any of them (a stream whose queue is full is dropped):
// a code's qr and waiting go to the stream that asked for it (Token), which
// records the code's nonce; a phone's sas and linked go to the streams that
// hold its code's nonce, which record a SAS's code (and that nonce) for the
// confirm. A refusal goes only to the streams that showed that phone's
// request under its code or whose newest code it is
// (pairListener.refusalFor); one no stream matches is sent to none, never to
// every stream (logged while any pairing stream is open). Any other event
// naming no stream or no code (an issue no stream asked for) goes to every
// stream, as does its code. The link center emits a code's qr before any
// event of a phone under it, on one channel, so a stream always holds its
// nonce first. Against a replacement: a hello under a replaced code is
// decided after the new code's qr (decideHello waits on the lock the issue
// holds while it emits), so its refusal finds the asking stream's newest
// code moved on: it reaches the streams that showed the phone, and any
// other stream that still shows the replaced code as its newest. The issue
// itself refuses the requests waiting under the CloudKit code a relay code
// replaces before it emits the new qr (link.Center.issue); those phones had
// a sas, so a stream that showed it hears the refusal — the asking stream
// too, when it asked for both codes.
func (s *supervisor) broadcast(ev link.PairEvent) {
	a := ControlAnswer{Event: ev.Kind, OK: true, URL: ev.URL, DeviceID: ev.DeviceID, Name: ev.Name, Code: ev.Code, Reason: ev.Reason,
		MovesToRelay: ev.MovesToRelay, Request: ev.Request, TypingRequested: ev.TypingRequested}
	if ev.Kind == link.EventSAS {
		a.Grants, a.LinkedBefore = &ev.Grants, &ev.LinkedBefore
	}
	if !ev.ExpiresAt.IsZero() {
		at := ev.ExpiresAt
		a.ExpiresAt = &at
	}
	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	to := func(*pairListener) bool { return true }
	switch {
	case ev.Token != "":
		to = func(p *pairListener) bool { return p.token == ev.Token }
	case ev.Kind == link.EventRefused:
		to = func(p *pairListener) bool { return p.refusalFor(ev.DeviceID, ev.Nonce) }
	case ev.Nonce != "" && ev.Kind != link.EventQR && ev.Kind != link.EventWaiting:
		to = func(p *pairListener) bool { return p.owns(ev.Nonce) }
	}
	var shown map[*pairListener]bool
	for p := range s.pairs {
		if !to(p) {
			continue
		}
		p.mu.Lock()
		switch {
		case ev.Kind == link.EventQR && ev.Nonce != "":
			p.addNonce(ev.Nonce)
		case ev.Kind == link.EventSAS:
			if p.codes == nil {
				p.codes = map[string]pairShown{}
			}
			p.codes[strings.ToUpper(ev.DeviceID)] = pairShown{code: ev.Code, movesToRelay: ev.MovesToRelay, request: ev.Request,
				nonce: ev.Nonce}
		}
		p.mu.Unlock()
		if shown == nil {
			shown = map[*pairListener]bool{}
		}
		shown[p] = true
	}
	if ev.Kind == link.EventRefused && len(shown) == 0 && len(s.pairs) > 0 {
		log.Printf("hub: a pairing refusal (%s) matched no pairing stream: sent to none", ev.Reason)
	}
	sendIf(s.pairs, a, "pairing", func(p *pairListener) bool { return shown[p] })
	// Desktop's watch hears of the step, never its URL or code.
	sendAll(s.watches, ControlAnswer{Event: EventPair, OK: true, Pair: ev.Kind, DeviceID: ev.DeviceID}, "desktop watch")
}

// notifyDesktop hands an event to every desktop_watch stream without
// waiting on any of them.
func (s *supervisor) notifyDesktop(a ControlAnswer) {
	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	sendAll(s.watches, a, "desktop watch")
}

// sendAll queues a on every stream of set (pairMu held); a stream whose
// queue is full is dropped, the others get every event.
func sendAll(set map[*pairListener]bool, a ControlAnswer, what string) { sendIf(set, a, what, nil) }

// sendIf is sendAll limited to the streams for which to returns true (every
// stream when to is nil).
func sendIf(set map[*pairListener]bool, a ControlAnswer, what string, to func(*pairListener) bool) {
	for p := range set {
		if to != nil && !to(p) {
			continue
		}
		select {
		case p.queue <- a:
		default:
			// serveConn closes the queue once its reader ends.
			log.Printf("hub: control socket: a %s stream fell behind and was dropped", what)
			delete(set, p)
			p.w.drop()
		}
	}
}

// answerWriter serialises a connection's lines (answers and events). Each
// line has a write deadline; a write that fails or times out closes the
// connection, and every later write is skipped.
type answerWriter struct {
	mu      sync.Mutex // serialises lines
	c       net.Conn
	enc     *json.Encoder
	timeout time.Duration
	dropped atomic.Bool
	once    sync.Once
}

func (w *answerWriter) write(a ControlAnswer) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.dropped.Load() {
		return false
	}
	if err := w.c.SetWriteDeadline(time.Now().Add(w.timeout)); err == nil {
		if err = w.enc.Encode(a); err == nil {
			return true
		}
	}
	if !w.dropped.Load() {
		log.Printf("hub: control socket: a client stopped reading and was dropped")
	}
	w.drop()
	return false
}

// drop closes the connection (its reader then ends serveConn). It never
// waits for a write in progress: closing the conn ends that write.
func (w *answerWriter) drop() {
	w.dropped.Store(true)
	w.once.Do(func() { _ = w.c.Close() })
}

// serveConn answers one client's requests in order.
func (s *supervisor) serveConn(ctx context.Context, c net.Conn) {
	defer func() { _ = c.Close() }()
	w := &answerWriter{c: c, enc: json.NewEncoder(c), timeout: s.o.writeTimeout}
	var (
		pl, wl  *pairListener // this connection's pairing and desktop_watch streams
		pumping sync.WaitGroup
		aoh     *aohSession       // this connection's workspace link (aoh_link.go)
		signin  *aohSigninSession // this connection's always-on sign-in (aoh_signin.go)
	)
	// stream is a new stream of this connection (the caller registers it);
	// its own goroutine writes its queue.
	stream := func() *pairListener {
		p := &pairListener{w: w, queue: make(chan ControlAnswer, s.o.pairQueue), codes: map[string]pairShown{},
			token: "stream-" + strconv.FormatUint(s.pairSeq.Add(1), 10)}
		pumping.Add(1)
		go func() {
			defer pumping.Done()
			for a := range p.queue {
				p.w.write(a)
			}
		}()
		return p
	}
	defer func() {
		aoh.stop()
		signin.stop()
		if pl != nil && pl.ckNonce != "" {
			nonce := pl.ckNonce
			s.withHubDo(func(h *hubRuntime) { h.abandonCode(nonce) })
		}
		s.pairMu.Lock()
		if pl != nil {
			delete(s.pairs, pl)
			close(pl.queue)
		}
		if wl != nil {
			delete(s.watches, wl)
			close(wl.queue)
		}
		s.pairMu.Unlock()
		pumping.Wait()
	}()
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 0, 4096), maxRequestBytes)
	for sc.Scan() {
		if ctx.Err() != nil {
			return
		}
		var r ControlRequest
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			w.write(ControlAnswer{Error: ErrClassBadRequest})
			continue
		}
		switch {
		case r.Op == OpPair && pl == nil:
			pl = stream()
			s.pairMu.Lock()
			s.pairs[pl] = true
			s.pairMu.Unlock()
		case r.Op == OpDesktopWatch && wl == nil:
			// The answer, with the status at this moment, is the stream's
			// first line: queued and registered under statusMu and pairMu,
			// so no event precedes it and no status change is missed.
			wl = stream()
			s.statusMu.Lock()
			s.pairMu.Lock()
			wl.queue <- s.watchAnswerLocked()
			s.watches[wl] = true
			s.pairMu.Unlock()
			s.statusMu.Unlock()
			continue
		}
		a, run, ok := s.aohControl(ctx, r, w, &aoh)
		if !ok {
			a, run, ok = s.aohSigninControl(ctx, r, w, &signin)
		}
		if !ok {
			a = s.handle(r, pl)
		}
		a.Op = r.Op
		if a.Error != "" {
			log.Printf("hub: control %s refused (%s)", opClass(r.Op), a.Error)
		}
		wrote := w.write(a)
		if run != nil {
			// A workspace link's events follow its answer; on a gone
			// connection it starts too, and the deferred stop ends it.
			run()
		}
		if !wrote {
			return
		}
	}
}

// opClass is a request's op for a log line (an unknown op is not echoed).
func opClass(op string) string {
	for _, known := range []string{OpUnlink, OpAllow, OpName, OpEnable, OpDisable, OpPair, OpConfirm,
		OpDesktopHeartbeat, OpRecordingClaim, OpRecordingFinish, OpRecordings,
		OpDesktopView, OpRecordingProgress, OpDesktopWatch, OpConfirmDeleted, OpRecordingDiscard, OpSessionClosed,
		OpAOHLink, OpAOHAccept, OpAOHConfirm, OpAOHSignin, OpAOHSigninCode, OpAOHAccounts} {
		if op == known {
			return known
		}
	}
	return "unknown"
}

// handle runs one request.
func (s *supervisor) handle(r ControlRequest, pl *pairListener) ControlAnswer {
	switch r.Op {
	case OpEnable:
		return s.setEnabled(true)
	case OpDisable:
		return s.setEnabled(false)
	case OpName:
		name := strings.TrimSpace(r.Name)
		if name == "" || wire.ClipMacName(name) != name {
			return ControlAnswer{Error: ErrClassBadRequest}
		}
		if err := s.st.SetMeta(state.MetaDisplayName, name); err != nil {
			return ControlAnswer{Error: ErrClassFailed}
		}
		s.poke()
		return ControlAnswer{OK: true, Name: name}
	case OpUnlink, OpAllow:
		return s.withHubOr(func(h *hubRuntime) ControlAnswer { return h.handle(r, pl) }, func() ControlAnswer { return s.offlineLink(r) })
	case OpPair:
		return s.pair(r, pl)
	case OpConfirm:
		return s.withHub(func(h *hubRuntime) ControlAnswer { return h.handle(r, pl) })
	case OpDesktopHeartbeat:
		now := s.o.Clock()
		wasFresh, _, err := s.st.DesktopHost(now)
		wasFresh = err == nil && wasFresh
		if err := s.st.Heartbeat(now); err != nil {
			return ControlAnswer{Error: ErrClassFailed}
		}
		s.recordingsChanged() // the first beat turns the default switch on
		s.poke()
		return ControlAnswer{OK: true, At: &now, ViewNeeded: s.desktopBeat(now, wasFresh), PhoneContactAt: s.phoneContactAt()}
	case OpRecordingClaim, OpRecordingFinish:
		return s.recordingJob(r)
	case OpRecordings:
		return s.setRecordings(r.On)
	case OpRecordingProgress:
		return s.recordingProgress(r)
	case OpRecordingDiscard:
		return s.recordingDiscard(r)
	case OpDesktopView:
		if len(r.Hidden) > MaxViewIDs || len(r.DisplayOver) > MaxViewIDs {
			return ControlAnswer{Error: ErrClassTooManyIDs}
		}
		v := desktopViewOf(r, s.o.Clock())
		ok := ControlAnswer{OK: true}
		return s.withHubOr(func(h *hubRuntime) ControlAnswer { h.SetDesktopView(v); return ok },
			func() ControlAnswer { s.storeDesktopView(v, nil); return ok })
	case OpConfirmDeleted:
		if err := adopt.ConfirmDeletedStore(s.st); errors.Is(err, adopt.ErrNotAdopted) {
			return ControlAnswer{Error: ErrClassNotAdopted}
		} else if err != nil {
			return ControlAnswer{Error: ErrClassFailed}
		}
		return ControlAnswer{OK: true}
	case OpSessionClosed:
		if r.WorkbenchID <= 0 || r.SessionID <= 0 {
			return ControlAnswer{Error: ErrClassBadRequest}
		}
		// Relay only a close that happened: the row must be gone from this
		// hub's own database. A row still there (a caller that has not
		// deleted it, or a restart that kept it) is refused, so the Desktop
		// never drops a live row from its list; with no database or a failed
		// read nothing is relayed either (the Desktop's reload drops a row
		// that is really gone).
		if s.o.DB == nil {
			return ControlAnswer{Error: ErrClassFailed}
		}
		ctx, cancel := context.WithTimeout(context.Background(), sessionClosedCheckTimeout)
		_, err := s.o.DB.TerminalDeleteRequestedAt(ctx, r.SessionID)
		cancel()
		switch {
		case err == nil:
			return ControlAnswer{Error: ErrClassBadRequest}
		case !errors.Is(err, db.ErrTerminalSessionNotFound):
			return ControlAnswer{Error: ErrClassFailed}
		}
		s.notifyDesktop(ControlAnswer{Event: EventSessionClosed, OK: true, WorkbenchID: r.WorkbenchID, SessionID: r.SessionID})
		return ControlAnswer{OK: true}
	case OpDesktopWatch:
		// A second watch on one connection: its stream is already there
		// (serveConn answers the first one itself, ahead of any event).
		return s.watchAnswer()
	}
	return ControlAnswer{Error: ErrClassBadRequest}
}

// sessionClosedCheckTimeout bounds session_closed's read of the row.
const sessionClosedCheckTimeout = 2 * time.Second

// watchAnswer answers desktop_watch with the current status (State, Reason),
// so a late subscriber starts from a snapshot.
func (s *supervisor) watchAnswer() ControlAnswer {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	return s.watchAnswerLocked()
}

// watchAnswerLocked is watchAnswer with statusMu held.
func (s *supervisor) watchAnswerLocked() ControlAnswer {
	return ControlAnswer{Op: OpDesktopWatch, OK: true, State: s.status.State, Reason: s.status.Reason}
}

// recordingProgress stores Desktop's phase of a claimed job and republishes
// the recording_job slice on the running hub.
func (s *supervisor) recordingProgress(r ControlRequest) ControlAnswer {
	if r.Upload == "" {
		return ControlAnswer{Error: ErrClassBadRequest}
	}
	a := RecordingProgressAnswer(s.st, r.Upload, r.Phase, r.Percent)
	if a.OK {
		s.hubMu.RLock()
		if s.hub != nil {
			s.hub.publishSoon(recordingJobKind)
		}
		s.hubMu.RUnlock()
	}
	return a
}

// recordingJobKind is the slice a job's progress changes.
const recordingJobKind slices.Kind = "recording_job"

// RecordingProgressAnswer stores a progress on st and answers it in the
// control socket's shape (the CLI's lock-free path answers through it too).
func RecordingProgressAnswer(st *state.Store, upload, phase string, percent *int) ControlAnswer {
	err := st.RecordingProgress(upload, phase, percent)
	var job state.RecordingJob
	if err == nil {
		job, err = st.RecordingJob(upload)
	}
	switch {
	case errors.Is(err, state.ErrBadProgress):
		return ControlAnswer{Error: ErrClassBadRequest}
	case errors.Is(err, state.ErrNoRecordingJob):
		return ControlAnswer{Error: ErrClassNoJob}
	case errors.Is(err, state.ErrJobState):
		return ControlAnswer{Error: ErrClassJobState}
	case err != nil:
		return ControlAnswer{Error: ErrClassFailed}
	}
	return ControlAnswer{OK: true, UploadID: job.UploadID, Status: job.Status, Phase: job.Phase, Percent: job.Percent}
}

// setRecordings stores the recording switch for the owner.
func (s *supervisor) setRecordings(on bool) ControlAnswer {
	err := s.st.SetRecordings(on)
	switch {
	case errors.Is(err, state.ErrNoTranscriber):
		return ControlAnswer{Error: ErrClassNoTranscriber}
	case err != nil:
		return ControlAnswer{Error: ErrClassFailed}
	}
	s.recordingsChanged()
	v := state.RecordingsOff
	if on {
		v = state.RecordingsOn
	}
	return ControlAnswer{OK: true, Recordings: v}
}

// recordingsChanged tells a running hub the switch may have changed: the
// heartbeat is republished within slices.MaxDebounceWait, and a pass fails
// the held uploads when it went off.
func (s *supervisor) recordingsChanged() {
	s.hubMu.RLock()
	defer s.hubMu.RUnlock()
	if s.hub != nil {
		s.hub.publishSoon(slices.KindHeartbeat)
		s.hub.kick(s.hub.passKick)
	}
}

// recordingJob claims or finishes a recording job for Desktop.
func (s *supervisor) recordingJob(r ControlRequest) ControlAnswer {
	if r.Upload == "" {
		return ControlAnswer{Error: ErrClassBadRequest}
	}
	var (
		job state.RecordingJob
		err error
	)
	if r.Op == OpRecordingClaim {
		job, err = s.st.ClaimRecording(r.Upload, s.o.Clock())
	} else {
		if (r.TranscriptID == nil) == (r.ErrorClass == "") {
			return ControlAnswer{Error: ErrClassBadRequest}
		}
		job, err = s.st.FinishRecording(r.Upload, r.TranscriptID, r.ErrorClass, s.o.Clock())
	}
	switch {
	case errors.Is(err, state.ErrNoRecordingJob):
		return ControlAnswer{Error: ErrClassNoJob}
	case errors.Is(err, state.ErrJobState):
		return ControlAnswer{Error: ErrClassJobState}
	case err != nil:
		return ControlAnswer{Error: ErrClassFailed}
	}
	s.poke()
	a := ControlAnswer{OK: true, UploadID: job.UploadID, Status: job.Status, TranscriptID: job.TranscriptID}
	if r.Op == OpRecordingClaim {
		if s.o.RecordingsDir != "" {
			a.AudioPath = handlers.RecordingAudioPath(s.o.RecordingsDir, job.UploadID)
		}
		a.EventID = job.EventID
		if !job.StartedAt.IsZero() {
			a.StartedAt = &wire.Time{Time: job.StartedAt}
		}
	}
	return a
}

// offlineLink is unlink or allow while the lock holder runs no hub
// (disabled, policy off, starting): the offline link decisions on the
// supervisor's own store, so the sidecar still has one writer. Called with
// hubMu held, so no hub starts meanwhile.
func (s *supervisor) offlineLink(r ControlRequest) ControlAnswer {
	if r.Device == "" {
		return ControlAnswer{Error: ErrClassBadRequest}
	}
	device := strings.ToUpper(r.Device)
	s.offlineMu.Lock()
	defer s.offlineMu.Unlock()
	if r.Op == OpUnlink {
		if err := UnlinkOffline(s.o.Dir, s.st, device, s.o.Clock); err != nil {
			return ControlAnswer{Error: LinkErrClass(err)}
		}
		return ControlAnswer{OK: true, DeviceID: device}
	}
	if err := AllowOffline(s.st, device, link.Grant(r.Grant), r.On, s.o.Clock); err != nil {
		return ControlAnswer{Error: LinkErrClass(err)}
	}
	on := r.On
	return ControlAnswer{OK: true, DeviceID: device, Grant: r.Grant, Allowed: &on}
}

// setEnabled flips hub_meta.enabled; turning it on is refused while the
// policy is off (the setting is not written). The write holds offlineMu, so
// it never lands in the middle of the off's unlinking (unlinkForOff).
func (s *supervisor) setEnabled(on bool) ControlAnswer {
	if on && s.o.mobileSync() == policy.MobileOff {
		return ControlAnswer{Error: ErrClassPolicyOff}
	}
	s.offlineMu.Lock()
	err := s.st.SetMeta(state.MetaEnabled, strconv.Itoa(boolInt(on)))
	s.offlineMu.Unlock()
	if err != nil {
		return ControlAnswer{Error: ErrClassFailed}
	}
	s.poke()
	return ControlAnswer{OK: true, Enabled: &on}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// withHubDo runs fn on the running hub, holding it so it cannot stop
// meanwhile; nothing when none runs.
func (s *supervisor) withHubDo(fn func(*hubRuntime)) {
	s.hubMu.RLock()
	defer s.hubMu.RUnlock()
	if s.hub != nil {
		fn(s.hub)
	}
}

// withHub runs fn on the running hub, holding it so it cannot stop
// meanwhile; hub_off when none runs.
func (s *supervisor) withHub(fn func(*hubRuntime) ControlAnswer) ControlAnswer {
	s.hubMu.RLock()
	defer s.hubMu.RUnlock()
	if s.hub == nil {
		return ControlAnswer{Error: ErrClassHubOff}
	}
	return fn(s.hub)
}

// withHubOr runs fn on the running hub, or off when none runs, holding
// hubMu throughout so a hub never starts in the middle of off.
func (s *supervisor) withHubOr(fn func(*hubRuntime) ControlAnswer, off func() ControlAnswer) ControlAnswer {
	s.hubMu.RLock()
	defer s.hubMu.RUnlock()
	if s.hub == nil {
		return off()
	}
	return fn(s.hub)
}

// pair issues a link code (OpPair). A hub whose active transport is
// CloudKit issues a CloudKit code (hubRuntime.pairCloudKit), so the phone
// links on the transport the hub publishes on; its share calls run outside
// hubMu, the hub held by its wait group, which stop cancels and waits for.
// Such a hub without the shares answers failed, never a relay code. When
// the CloudKit code is refused no_icloud (an account that refuses linking)
// and the hub's relay is connected, it issues a relay code instead (iCloud
// is not needed for linking, hubRuntime.relayCodeFallback); otherwise the
// refusal stands, icloud_unreachable included (try again). Any other hub
// issues a relay code under hubMu (hubRuntime.handle). Every path issues
// for the asking stream's token, so only that stream is shown the code and
// its phones' events (broadcast).
func (s *supervisor) pair(r ControlRequest, pl *pairListener) ControlAnswer {
	var (
		h      *hubRuntime
		shares transport.Shares
	)
	a := s.withHub(func(rt *hubRuntime) ControlAnswer {
		sh, cloudKit, ok := rt.cloudKitCodes()
		switch {
		case !cloudKit:
			return rt.handle(r, pl)
		case !ok:
			log.Printf("hub: no code: CloudKit is active but its shares are not available")
			return ControlAnswer{Error: ErrClassFailed}
		}
		shares = sh
		rt.wg.Add(1) // under hubMu: stop has not begun
		h = rt
		return ControlAnswer{}
	})
	if h == nil {
		return a
	}
	a, nonce, err := func() (ControlAnswer, string, error) {
		defer h.wg.Done()
		return h.pairCloudKit(shares, pl.streamToken())
	}()
	if nonce != "" && pl != nil {
		pl.ckNonce = nonce // the connection's own goroutine: no lock
	}
	if a.Error == ErrClassNoICloud && h.relayCodeFallback(err) {
		// iCloud is not needed for linking (F7): a Mac with a relay answers
		// like a relay hub, under hubMu, on the hub that refused.
		log.Printf("hub: no iCloud code (%s): a Relay code instead", a.Error)
		return s.withHub(func(rt *hubRuntime) ControlAnswer {
			if rt != h {
				return ControlAnswer{Error: ErrClassHubOff}
			}
			return rt.handle(r, pl)
		})
	}
	return a
}

// handle runs a request that needs the running hub.
func (h *hubRuntime) handle(r ControlRequest, pl *pairListener) ControlAnswer {
	switch r.Op {
	case OpUnlink:
		if r.Device == "" {
			return ControlAnswer{Error: ErrClassBadRequest}
		}
		if err := h.removePhone(r.Device); err != nil {
			return ControlAnswer{Error: LinkErrClass(err)}
		}
		return ControlAnswer{OK: true, DeviceID: strings.ToUpper(r.Device)}
	case OpAllow:
		if r.Device == "" {
			return ControlAnswer{Error: ErrClassBadRequest}
		}
		if err := h.center.Allow(r.Device, link.Grant(r.Grant), r.On); err != nil {
			return ControlAnswer{Error: LinkErrClass(err)}
		}
		if link.Grant(r.Grant) == link.GrantChat {
			// The chat slices publish only while a phone holds the grant; a
			// sidecar write changes no watchtower.db row. A revoked grant's
			// records go at once, past a kind's failure backoff.
			h.publishPastRetry(grantKinds...)
		}
		on := r.On
		return ControlAnswer{OK: true, DeviceID: strings.ToUpper(r.Device), Grant: r.Grant, Allowed: &on}
	case OpPair:
		// The qr and waiting events reach the asking stream through the center.
		if _, _, err := h.center.IssueFor(pl.streamToken()); err != nil {
			return ControlAnswer{Error: ErrClassFailed}
		}
		// The phone's hello may come at once: a pass now rather than at the
		// idle cadence's next tick (the Swift hub's wakeRelay, #66.7).
		h.kick(h.passKick)
		return ControlAnswer{OK: true}
	case OpConfirm:
		return h.confirm(r, pl)
	}
	return ControlAnswer{Error: ErrClassBadRequest}
}

// confirm is the owner's answer r on pairing stream pl, bound to the
// stream's own last sas for the phone (pl.code): a code, request or
// moves_to_relay the caller names that is not that sas's is another
// request (code_changed), a yes with grants names its request (else
// bad_request), and the link center checks the stream's request
// id, never only the caller's, in the transaction that links or refuses.
// A request that moved to another stream's code (the phone paired again
// through it) is no longer this stream's: no_request, which ends the
// stream, rather than code_changed, which asks the owner again. Neither
// refuses or links anything.
func (h *hubRuntime) confirm(r ControlRequest, pl *pairListener) ControlAnswer {
	if pl == nil || r.Device == "" {
		return ControlAnswer{Error: ErrClassNoCode}
	}
	if r.Confirm && r.Grants != nil && r.Request == "" {
		// The stream's newest request may not be the one the grants were
		// chosen for (#3547).
		return ControlAnswer{Error: ErrClassBadRequest}
	}
	shown, ok := pl.code(r.Device)
	if !ok {
		return ControlAnswer{Error: ErrClassNoCode}
	}
	if r.Code != "" && r.Code != shown.code || r.Request != "" && r.Request != shown.request ||
		r.MovesToRelay != nil && *r.MovesToRelay != shown.movesToRelay {
		return ControlAnswer{Error: ErrClassCodeChanged}
	}
	linked, err := h.center.ConfirmRequest(r.Device, shown.code, shown.request, r.Confirm, r.Grants)
	if err != nil {
		if errors.Is(err, link.ErrCodeChanged) && !h.waitsOnStream(pl, r.Device) {
			return ControlAnswer{Error: ErrClassNoRequest}
		}
		return ControlAnswer{Error: LinkErrClass(err)}
	}
	h.afterConfirm(r.Device, linked)
	if linked && r.Grants != nil {
		// The choice may have turned a re-linked phone's chat off: as after
		// Allow, a revoked grant's records go at once.
		h.publishPastRetry(grantKinds...)
	}
	if r.Confirm {
		// The code is used (afterConfirm closes it CloseUsed) or was
		// expired or used meanwhile: the stream's end closes nothing.
		pl.ckNonce = ""
	}
	return ControlAnswer{OK: true, DeviceID: strings.ToUpper(r.Device)}
}

// waitsOnStream: device's waiting request came in under one of pl's codes
// (a newer request on this stream: the answer stays code_changed, the
// owner answers again). No request waiting (the phone finished or was
// refused elsewhere) is not pl's: no_request ends the stream. Unreadable
// counts as pl's.
func (h *hubRuntime) waitsOnStream(pl *pairListener, device string) bool {
	pending, err := h.center.PendingLinks()
	if err != nil {
		return true
	}
	for _, p := range pending {
		if strings.EqualFold(p.DeviceID, device) {
			return pl.owns(p.Nonce)
		}
	}
	return false
}

// LinkErrClass maps a link error to its answer class (the CLI's offline
// path words its refusals through it too).
func LinkErrClass(err error) string {
	var accountErr *link.AccountError
	switch {
	case errors.Is(err, ErrIdentityMissing):
		return ErrClassNoIdentity
	case errors.Is(err, state.ErrNoDevice):
		return ErrClassNoDevice
	case errors.Is(err, link.ErrUnknownGrant):
		return ErrClassUnknownGrant
	case errors.Is(err, link.ErrStartNeedsTyping):
		return ErrClassBadRequest
	case errors.Is(err, link.ErrNoRequest):
		return ErrClassNoRequest
	case errors.Is(err, link.ErrCodeChanged):
		return ErrClassCodeChanged
	case errors.As(err, &accountErr):
		if a := accountErr.Account; a == transport.AccountNoAccount || a == transport.AccountRestricted ||
			a == transport.AccountNoEntitlement {
			return ErrClassNoICloud
		}
		// Temporarily unavailable, or unreadable (AccountUnreadable): retryable.
		return ErrClassICloudUnreachable
	case errors.Is(err, link.ErrOwnerUnknown):
		return ErrClassICloudUnreachable
	case errors.Is(err, link.ErrAccountChanged):
		return ErrClassICloudChanged
	}
	return ErrClassFailed
}

// ControlClient is a connection to a running hub's control socket.
type ControlClient struct {
	c   net.Conn
	enc *json.Encoder
	dec *json.Decoder
}

// Dial connects to the control socket of the hub running in dir.
func Dial(dir string) (*ControlClient, error) {
	c, err := net.DialTimeout("unix", filepath.Join(dir, SocketName), 5*time.Second)
	if err != nil {
		return nil, fmt.Errorf("hub: the hub is not running: %w", err)
	}
	return &ControlClient{c: c, enc: json.NewEncoder(c), dec: json.NewDecoder(c)}, nil
}

// DialContext is Dial bounded by ctx (its deadline and cancel) instead of
// Dial's fixed timeout.
func DialContext(ctx context.Context, dir string) (*ControlClient, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", filepath.Join(dir, SocketName))
	if err != nil {
		return nil, fmt.Errorf("hub: the hub is not running: %w", err)
	}
	return &ControlClient{c: c, enc: json.NewEncoder(c), dec: json.NewDecoder(c)}, nil
}

// Send writes one request.
func (c *ControlClient) Send(r ControlRequest) error { return c.enc.Encode(r) }

// Next reads the next line: an answer or a pairing event.
func (c *ControlClient) Next() (ControlAnswer, error) {
	var a ControlAnswer
	err := c.dec.Decode(&a)
	return a, err
}

// Do sends r and returns its answer, skipping pairing events.
func (c *ControlClient) Do(r ControlRequest) (ControlAnswer, error) {
	if err := c.Send(r); err != nil {
		return ControlAnswer{}, err
	}
	for {
		a, err := c.Next()
		if err != nil {
			return ControlAnswer{}, err
		}
		if a.Event == "" {
			return a, nil
		}
	}
}

// SetReadDeadline bounds the wait of Next and Do (zero: no bound); a read
// past it fails with a net.Error whose Timeout() is true.
func (c *ControlClient) SetReadDeadline(t time.Time) error { return c.c.SetReadDeadline(t) }

// SetDeadline bounds the connection's writes and reads.
func (c *ControlClient) SetDeadline(t time.Time) error { return c.c.SetDeadline(t) }

// Close closes the connection.
func (c *ControlClient) Close() error { return c.c.Close() }
