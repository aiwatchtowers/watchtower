// Package handlers holds the Go hub's action handlers (Go hub spec §8 p. 4):
// the Swift MobileHubCommandDispatcher table moved to Go with the same
// request and outcome payloads. Each handler owns its timeout and never sees
// a sidecar transaction; lines typed into a session go through SessionPort.
package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"sync"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/logreason"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/wire"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sqlcipher"
	"watchtower/internal/tower"
)

// Wire reasons the handlers answer with (the Kit's ActionReason).
const (
	reasonNotFound         = "not_found"
	reasonNotOnBoard       = "not_on_board"
	reasonAskNotOpen       = "ask_not_open"
	reasonInvalidAnswer    = "invalid_answer"
	reasonInvalidParams    = "invalid_params"
	reasonConflict         = "conflict"
	reasonDeviceNotAllowed = "device_not_allowed"
	reasonCannotType       = "cannot_type"
	reasonOutcomeUnknown   = "outcome_unknown"
	reasonWriteFailed      = "write_failed"
	// reasonFailed: the work ran and failed, nothing changed (a session
	// close whose cleanup could not run).
	reasonFailed = "failed"
	// reasonNotSupported: the host or the session's agent cannot do this
	// for the phone (a recording on a host without the transcriber, a
	// session kind whose capability row lacks it); the message says what
	// to do.
	reasonNotSupported = "not_supported"
	// reasonUploadPending: an image the action names has not reached the
	// tower yet (ErrUploadPending); the phone sends the action again.
	reasonUploadPending = "upload_pending"
)

// sessionCaps is the capability row of a session's agent; the handlers
// decide by it, never by the kind (tests swap it).
var sessionCaps = func(k agentkind.Kind) sessionagent.Caps { return sessionagent.CapsOf(string(k)) }

// The not_supported messages, by what the phone asked; %s is the agent's
// display name. An older phone without the reason shows the message.
const (
	notSupportedInputFormat      = "%s sessions can't take messages from the phone yet. Type it on your tower."
	notSupportedPermissionFormat = "%s sessions can't answer this permission from the phone yet. Answer it on your tower."
	notSupportedInterruptFormat  = "%s sessions can't be interrupted from the phone yet. Stop it on your tower."
)

// PhoneRefusal is the not_supported message of a phone action of
// actionKind on a board session of agent, refused by the agent's
// capability row's phone half (Caps.Phone, which the terminal_session slice
// publishes to the phone); refused is false when the row takes it. The
// transport contract suite asserts each agent's answer through it. A kind
// that is no agent kind of this version takes nothing and is refused with
// agentkind.Unsupported, never with an empty agent name.
func PhoneRefusal(actionKind string, agent agentkind.Kind) (message string, refused bool) {
	phone := sessionCaps(agent).Phone()
	var format string
	switch {
	case (actionKind == "session_input" || actionKind == "session_finish_request") && !phone.Input:
		format = notSupportedInputFormat
	case actionKind == "permission_answer" && !phone.PermissionAnswer:
		format = notSupportedPermissionFormat
	case actionKind == "session_interrupt" && !phone.Interrupt:
		format = notSupportedInterruptFormat
	default:
		return "", false
	}
	if !agentkind.IsAgent(string(agent)) {
		return agentkind.Unsupported(string(agent)).Error(), true
	}
	return fmt.Sprintf(format, agent.DisplayName()), true
}

// The device_not_allowed messages: what the phone may not do, then how the
// owner allows it on this hub's kind. A Mac hub points into the Mac app; a
// server hub names the grants to give with `watchtower hub allow` and the
// requesting phone's id, as `watchtower hub phones` lists it.
const (
	typingNotAllowedLead     = "This phone is not allowed to type into sessions"
	macTypingAllowStep       = " — Allow it in Settings → Mobile on the Mac"
	macStartAllowStep        = ". On the Mac: Watchtower → Settings → Mobile → allow typing, then starting sessions."
	serverAllowStepPrefix    = ". On your tower, run:"
	startNotAllowedLead      = "This phone is not allowed to start sessions"
	automationNotAllowedLead = "This phone is not allowed to run automations"
	stopNotAllowedLead       = "This phone is not allowed to stop sessions"
)

// grantsUnreadableMessage answers an action whose device's grants could not
// be read.
const grantsUnreadableMessage = "Your tower could not read this phone's permissions — try again"

// typingNotAllowed is the refusal of a line from device without the typing
// grant.
func (h *Handlers) typingNotAllowed(device secure.ID) string {
	if !h.d.ServerHost {
		return typingNotAllowedLead + macTypingAllowStep
	}
	return typingNotAllowedLead + serverAllowSteps(device, "typing")
}

// startNotAllowed is the refusal of a session start (lead
// startNotAllowedLead) or an automation run (automationNotAllowedLead) from
// device: both need typing and starting sessions.
func (h *Handlers) startNotAllowed(lead string, device secure.ID) string {
	if !h.d.ServerHost {
		return lead + macStartAllowStep
	}
	return lead + serverAllowSteps(device, "typing", "start_sessions")
}

// withServerAllowStep is a permission answer's or interrupt's refusal: msg
// alone on a Mac hub (the phone's card shows the Mac app's step), msg plus
// the missing grant's `watchtower hub allow` line on a server hub.
func (h *Handlers) withServerAllowStep(msg string, device secure.ID, grant string) string {
	if !h.d.ServerHost {
		return msg
	}
	return msg + serverAllowSteps(device, grant)
}

// serverAllowSteps is one `watchtower hub allow <device> <grant>` line per
// grant.
func serverAllowSteps(device secure.ID, grants ...string) string {
	s := serverAllowStepPrefix
	for _, g := range grants {
		s += "\nwatchtower hub allow " + device.String() + " " + g
	}
	return s
}

// DefaultTimeout is every handler's own deadline (Swift HandlerTimeout's 30 s):
// ample for a write waiting on the database lock or a delivery's pause.
const DefaultTimeout = 30 * time.Second

// submitSettle is the pause between a line's paste and its Return (both agent
// profiles, PROJ-12).
const submitSettle = askanswer.SubmitSettle

// CannotTypeMessage is a no_paste_mode line's echo on a host without a fresh
// Desktop heartbeat (spec §8 p. 4b).
const CannotTypeMessage = "This session can't take typed text right now"

// Deps is what the handlers run against. DesktopHost reports a fresh Desktop
// heartbeat (Task 5); Clipboard (pbcopy) is used only while it does.
// WakeAutomations, when set, wakes the automation executor after a run is
// queued or an automation's ask is answered (best effort: its next tick
// picks the work up anyway). Timeout 0 is DefaultTimeout; Clock nil is
// time.Now.
type Deps struct {
	DB            *db.DB
	Store         *state.Store
	Sessions      SessionPort
	DesktopHost   func() bool
	Clipboard     func(string) error
	RecordingsDir string
	// UploadsDir holds the phone's workbench images (IntakeWorkbenchUpload,
	// ResolveUploads); "" = workbench uploads are refused.
	UploadsDir string
	Clock      func() time.Time
	Policy     func() string
	// ServerHost is a hub with no Mac app around it (the heartbeat's
	// hub_kind server): a device_not_allowed message then names
	// `watchtower hub allow` with the phone's id instead of the Mac app's
	// Settings → Mobile (#1783, ask #1322).
	ServerHost      bool
	WakeAutomations func()
	Timeout         time.Duration
	// Windows (nil = nothing published, so chat and report requests fail
	// not_found), ChatWatches and Reports (nil = nothing to tell) are the
	// runner-fed slices' side of session_chat_request and
	// session_report_request (Task 8).
	Windows     SessionWindows
	ChatWatches ChatWatches
	Reports     ReportRequests
	// MacLoad takes mac_load_request; nil = this hub does not measure, so it
	// is refused not_supported.
	MacLoad MacLoadRequests
	// Sealer seals the sidecar copy of a held phone line's action
	// (held_session_lines.action); a line cannot be held without it.
	Sealer LocalSealer
	// LateEcho writes a later outcome of an action already echoed
	// (actions.Processor.LateEcho): a held phone line that went, failed,
	// expired or was cancelled.
	LateEcho func(ctx context.Context, r actions.Request, o actions.Outcome) error
	// RecordingQueued (nil = none) is told the upload id of each recording
	// the intake queued for the transcriber (Desktop's desktop_watch).
	RecordingQueued func(uploadID string)
	// BringForward (nil = none) is told the workbench and the new session
	// of a started session_start that asked for bring_forward (mobile POC
	// spec §6.5): Desktop shows that workbench and session in front. An early
	// start is told once its launch is confirmed, through the hub attached
	// then. A host without Desktop has no window and nobody hears it.
	BringForward func(workbenchID, sessionID int64)
	// Starting (sessionstart.Starting; nil = nothing is starting) reports
	// whether the session is a new one this process is placing or launching.
	Starting func(sessionID int64) bool
	// Chat is the AI chat from the phone (iPhone chat §4.5); nil = this hub
	// has no chat (the organization's workbench_only policy): every chat_*
	// kind is refused not_supported.
	Chat *ChatDeps
	// Answerer is the one answer path of asks and permission requests
	// (shared with Watchman by the daemon); nil = Register builds one over
	// DB, Sessions, Store (the held answers' ledger) and Clock.
	Answerer *askanswer.Answerer
	// Running is the actions running past their deadline (withLateOutcome),
	// shared by every hub of the process; nil = a set of this hub's own.
	Running *Running
	// Unfinished is the typed phone lines whose end was not stored, shared
	// by every hub of the process; nil = a set of this hub's own.
	Unfinished *Unfinished
	// Tower is the daemon's tower that inbox_act, watchman_act and
	// notifications_act call (as the Mac does over the socket); nil = this
	// hub has no Inbox, and all three are refused not_supported.
	Tower *tower.Tower
	// NameSession names a session started from the phone without a target
	// after its brief (#2720): fire and forget — the hub runs it on its
	// tracked background and the start's answer never waits for it. nil =
	// no naming here (the provisional title stays until the Mac's title
	// poll names the session).
	NameSession func(sessionID int64, brief string)
	// NudgeSlices publishes slice kinds now, as an applied action's nudge
	// does (actions.Config.Nudge): for a session that is started while its
	// action still runs. It must not block; nil = the next cycle does it.
	NudgeSlices func(kinds []string)
	// Watchman is what the hand-over to Watchman from the phone runs on; nil
	// = the watchman_* kinds are refused not_supported.
	Watchman *WatchmanDeps
	// SessionClose runs one session's cleanup for session_close (phone
	// session close spec §4.1): the Desktop's apply under the repository
	// lock. nil = session_close is not registered (the phone gets
	// unsupported and hides Close).
	SessionClose func(ctx context.Context, r CloseRequest) (CloseResult, error)
	// SessionClosed (nil = none) is told the workbench and the session a
	// session_close deleted: the Desktop drops the row from memory.
	SessionClosed func(workbenchID, sessionID int64)
	// OnSessionInputApplied (nil = none) is told the session a phone line
	// was submitted or typed into, first try or held retry: the session
	// chat reads that session's feed soon. Called on the try's goroutine;
	// it must not block.
	OnSessionInputApplied func(sessionID int64)
}

// CloseRequest is one session_close's cleanup. Live is the session host's
// live rows read just before it, LiveNow re-reads them at every re-check
// of the apply (nil with a port that cannot list them).
type CloseRequest struct {
	WorkbenchID, SessionID int64
	Live                   []int64
	LiveNow                func(context.Context) ([]int64, error)
}

// CloseResult is a close's cleanup as the handler judges it: Summary is
// the apply's (sessioncleanup Result.Summary), Kept its kept-on-purpose and
// could-not items (sessioncleanup.CloseOutcome); none kept is clean. The
// handlers cannot import sessioncleanup (it reaches them through
// sessionstart), so the caller converts.
type CloseResult struct {
	Summary string
	Kept    []CloseItem
}

// CloseItem is one item a close kept, as the phone shows it (the fields
// of sessioncleanup.KeptItem).
type CloseItem struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
	Detail string `json:"detail"`
}

// Handlers is the registered handler set: its in-memory state (asks being
// answered, the phone lines) lives as long as the hub; the answers held for
// their session live in the Answerer.
type Handlers struct {
	d Deps

	mu        sync.Mutex
	answering map[int64]bool
	lines     lineState
	// releaseHooks clears this set's hooks on the Answerer (ReleaseAnswerer).
	releaseHooks func()
	// chatWG tracks the chat work run after an answer (chatAsync).
	chatWG sync.WaitGroup
	// tuneMu guards the Tune kinds' state for the hub's life: each
	// conversation's turn lock (tune_turn runs one at a time per chat) and
	// the conversation each tune_start client key was answered with.
	tuneMu     sync.Mutex
	tuneConvs  map[int64]*sync.Mutex
	tuneStarts map[string]int64
	// taken is the drain of the messages the Mac took (taken_turns.go).
	taken takenDrain
	// lastOpenDropped is the malformed last_open classes already logged
	// (under mu).
	lastOpenDropped map[string]bool
	// closing is the sessions a session_close is running on (under mu).
	closing map[int64]bool
	// closePoll waits one poll of a close's stop wait (closeStopPoll);
	// tests advance their clock instead.
	closePoll func(context.Context) error
}

// Register adds every handler kind of this plan to d and returns the set;
// the runtime calls DeliverHeld on it after each read of the session states.
// Every kind registered here has a NudgeTable entry.
func Register(d *actions.Dispatcher, deps Deps) *Handlers {
	if deps.Clock == nil {
		deps.Clock = time.Now
	}
	if deps.Timeout <= 0 {
		deps.Timeout = DefaultTimeout
	}
	if deps.DesktopHost == nil {
		deps.DesktopHost = func() bool { return false }
		if deps.Store != nil {
			// The single desktop-host signal: a fresh Desktop heartbeat.
			deps.DesktopHost = func() bool {
				fresh, _, err := deps.Store.DesktopHost(deps.Clock())
				return err == nil && fresh
			}
		}
	}
	if deps.Running == nil {
		deps.Running = NewRunning()
	}
	if deps.Unfinished == nil {
		deps.Unfinished = NewUnfinished()
	}
	if deps.Answerer == nil {
		ad := askanswer.Deps{DB: deps.DB, Sessions: deps.Sessions, Clock: deps.Clock}
		if deps.Store != nil {
			ad.Held = deps.Store
		}
		deps.Answerer = askanswer.New(ad)
	}
	h := &Handlers{d: deps, answering: map[int64]bool{}, closing: map[int64]bool{}, closePoll: waitClosePoll}
	// Every line the Answerer submits counts for the phone lines' busy
	// window; a line the host cannot paste goes to the clipboard on a
	// desktop host.
	h.releaseHooks = deps.Answerer.SetHooks(askanswer.Hooks{Submitted: h.lines.noteSubmit, NoPasteMode: h.copyLine})
	h.startHeldLines()
	reg := func(kind string, fn actions.Handler) {
		if n, ok := NudgeTable[kind]; !ok || (len(n) == 0 && !EchoOnlyKinds[kind]) {
			panic("handlers: " + kind + " has no NudgeTable entry")
		}
		d.Register(kind, fn, actions.KindOptions{Nudges: nudgeNames(kind), Measure: measureRules[kind]})
	}
	reg("ask_answer", h.askAnswer)
	for _, k := range boardKinds {
		reg(k, h.board)
	}
	reg("automation_run", h.automationRun)
	reg("permission_answer", h.permissionAnswer)
	reg("session_interrupt", h.sessionInterrupt)
	reg("session_report_request", h.sessionReportRequest)
	reg("session_chat_request", h.sessionChatRequest)
	reg(macLoadRequestKind, h.macLoadRequest)
	for kind, fn := range h.chatKinds() {
		reg(kind, fn)
	}
	for kind, fn := range h.tuneKinds() {
		reg(kind, fn)
	}
	// chat_attachment, like recording_upload, is no action kind: the
	// processor calls the intake for the upload records.
	d.SetChatAttachments(h.IntakeChatAttachment, []string{"chat_feed"})
	d.SetWorkbenchUploads(h.IntakeWorkbenchUpload, nil)
	// recording_upload is no action kind: the processor calls the intake for
	// the upload records, and a received one refreshes the recording_job slice.
	d.SetRecordings(h.IntakeRecording, []string{"recording_job"})
	for _, k := range inputKinds {
		reg(k, h.sessionInput)
	}
	for _, k := range startStopKinds {
		reg(k, h.sessionStartStop)
	}
	if deps.SessionClose != nil {
		reg(sessionCloseKind, h.sessionClose)
	}
	for kind, fn := range h.watchmanKinds() {
		reg(kind, fn)
	}
	// The phone Inbox: idempotent or not per verb (inboxActOptions).
	d.Register(inboxActKind, h.inboxAct, inboxActOptions())
	// Watchman's commands from the phone: idempotent or not per command.
	d.Register(watchmanActKind, h.watchmanAct, watchmanActOptions())
	// The notification settings from the phone: the phone's routes and the
	// global rules (notifications_act).
	d.Register(notificationsActKind, h.notificationsAct, notificationsActOptions())
	return h
}

// ReleaseAnswerer clears this set's delivery hooks on its Answerer when the
// hub stops — only while they are still this set's (a later hub's Register
// owns them then).
func (h *Handlers) ReleaseAnswerer() { h.releaseHooks() }

func nudgeNames(kind string) []string {
	out := make([]string, 0, len(NudgeTable[kind]))
	for _, k := range NudgeTable[kind] {
		out = append(out, string(k))
	}
	return out
}

// withTimeout runs work in its own goroutine on a context the pass cannot
// cancel, and answers its outcome, or outcome_unknown with msg once the
// handler's deadline (or the pass) ends first. The work then runs to its end
// with its outcome dropped: it is never cut mid-write, so the phone is told
// to check on the Mac. name is a fixed label for the log, never
// payload-derived.
func (h *Handlers) withTimeout(ctx context.Context, name, msg string, work func(context.Context) actions.Outcome) actions.Outcome {
	o, later := h.await(ctx, name, work)
	if later != nil {
		return failed(reasonOutcomeUnknown, msg)
	}
	return o
}

// await runs work in its own goroutine on a context the pass cannot cancel
// and answers its outcome; later is nil then. When the handler's deadline
// (or the pass) ends first, later delivers the outcome once the work ends: it
// is never cut mid-write.
func (h *Handlers) await(ctx context.Context, name string, work func(context.Context) actions.Outcome) (o actions.Outcome, later <-chan actions.Outcome) {
	done := h.run(ctx, name, work)
	t := time.NewTimer(h.d.Timeout)
	defer t.Stop()
	select {
	case o := <-done:
		return o, nil
	case <-t.C:
	case <-ctx.Done():
	}
	return actions.Outcome{}, done
}

// run starts work in its own goroutine, on a context the pass cannot cancel,
// and delivers its outcome (a panic's is write_failed).
func (h *Handlers) run(ctx context.Context, name string, work func(context.Context) actions.Outcome) <-chan actions.Outcome {
	done := make(chan actions.Outcome, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				log.Printf("hub handlers: %s panicked", name)
				done <- failed(reasonWriteFailed, "Your tower hit an internal error applying this")
			}
		}()
		done <- work(context.WithoutCancel(ctx))
	}()
	return done
}

// failed is a failed outcome; an empty message becomes reason's
// actions.FallbackMessage (#2570).
func failed(reason, message string) actions.Outcome {
	if message == "" {
		message = actions.FallbackMessage(reason)
	}
	return actions.Outcome{Status: wire.StatusFailed, Reason: reason, Message: message}
}

// writeFailed is the write_failed echo of err met while step: the log line
// names err by its class only (logreason, never its text), and the phone
// gets message, or the reason's FallbackMessage when it is empty — a
// database error's text never reaches the phone (#2577).
func writeFailed(step string, err error, message string) actions.Outcome {
	log.Printf("hub handlers: %s", failureClass(step, err))
	return failed(reasonWriteFailed, message)
}

// failureClass is step followed by err's class for the log: a SQLite error's
// codes, a context's end by name, else logreason's (a Go type name) — never
// the error's text.
func failureClass(step string, err error) string {
	var se sqlcipher.Error
	switch {
	case errors.As(err, &se):
		return fmt.Sprintf("%s: sqlite code %d extended %d", step, int(se.Code), int(se.ExtendedCode))
	case errors.Is(err, context.Canceled):
		return step + ": context canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return step + ": context deadline exceeded"
	}
	return logreason.With(step, err)
}

func applied(result map[string]any) actions.Outcome {
	return actions.Outcome{Status: wire.StatusApplied, Result: result}
}

// refusal is a failed outcome raised inside a check or a transaction (rolling
// it back).
type refusal struct{ reason, message string }

func (r *refusal) Error() string { return r.reason + ": " + r.message }

func invalid(message string) *refusal { return &refusal{reasonInvalidParams, message} }

// entityID is the action's entity as an id; ok is false when it is missing or
// not a decimal integer.
func entityID(r actions.Request) (int64, bool) {
	if r.Action.EntityID == nil {
		return 0, false
	}
	id, err := strconv.ParseInt(*r.Action.EntityID, 10, 64)
	return id, err == nil
}

// intParam is params[name] when it is a JSON integer.
func intParam(r actions.Request, name string) (int64, bool) {
	raw, ok := r.Action.Params[name]
	if !ok {
		return 0, false
	}
	var v int64
	if err := json.Unmarshal(raw, &v); err != nil {
		return 0, false
	}
	return v, true
}

// stringParam is params[name] when it is a JSON string.
func stringParam(r actions.Request, name string) (string, bool) {
	raw, ok := r.Action.Params[name]
	if !ok {
		return "", false
	}
	var v string
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", false
	}
	return v, true
}

// isNull reports whether params[name] is missing or JSON null.
func isNull(r actions.Request, name string) bool {
	raw, ok := r.Action.Params[name]
	return !ok || string(raw) == "null"
}

// wake asks the automation executor to look now, when the hub can.
func (h *Handlers) wake() {
	if h.d.WakeAutomations != nil {
		h.d.WakeAutomations()
	}
}
