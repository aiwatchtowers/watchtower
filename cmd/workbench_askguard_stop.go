package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"watchtower/internal/agentkind"
	"watchtower/internal/asks"
	"watchtower/internal/claude"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/digest"
	"watchtower/internal/sessionagent"
	"watchtower/internal/watchmanact"
	"watchtower/internal/workbenchmethod"
)

// The Stop ask guard (spec 2026-10-10-owner-asks-v2 Part 4, PROJ-13): a Stop
// command hook that classifies the turn's final message with the light-tier
// model and decides by a fixed table, with the owner's presence.

// askGuardSource is the classifier call's source tag: TierForSource routes
// it to the light tier on every provider.
const askGuardSource = "workbench.ask_guard"

// askGuardModelBudget bounds the model call inside the hook's 30 s timeout;
// on the budget the turn ends (pass). A var for tests.
var askGuardModelBudget = 20 * time.Second

// askGuardRecordBusyTimeout bounds the record or clear, which runs after the
// model call and its reads (askGuardBusyTimeout).
const askGuardRecordBusyTimeout = time.Second

// askGuardMessageLimit is how much of the turn's final message the
// classifier reads: its last 32 KiB, where a closing request sits.
const askGuardMessageLimit = 32 << 10

// askGuardCutMarker opens a message cut to its last askGuardMessageLimit
// bytes.
const askGuardCutMarker = "[earlier text cut]\n"

// Clip bounds of the model's question, context and option labels (Part
// 4.3; the context since classifier v5).
const (
	askGuardQuestionRunes = 300
	askGuardContextRunes  = 600
	askGuardLabelRunes    = 40
	askGuardMaxOptions    = 4
)

// The fixed reasons a blocked Stop hands the agent (Part 4.5); the model
// never writes them.
const (
	askGuardReasonFull = "You asked the owner for a review, a check or several decisions in plain text. File it with " +
		"ask_owner (kind review, check or question with up to 4 questions), name it as 'ask #<id>' in your text, then stop."
	askGuardReasonAway = "The owner is not in this session, so a question in the terminal would wait unseen. File it " +
		"with ask_owner (kind question; one decision with 2-3 short options shows as a one-tap Quick ask), name it as " +
		"'ask #<id>' in your text, then stop."
	askGuardReasonFinish = "Your work in this session looks complete. Call finish_session with a 2-3 line summary for " +
		"the owner (what was done, the PRs, what is left on them), say 'session finished', then stop."
	askGuardReasonFinishAsk = "Your work in this session looks complete, and your message still asks the owner " +
		"something. File the open question with ask_owner and name it as 'ask #<id>', then call finish_session with a " +
		"2-3 line summary for the owner (what was done, the PRs, what is left on them), say 'session finished', then stop."
)

// The classifier's request values.
const (
	askRequestNone = "none"
	askRequestChat = "chat"
	askRequestFull = "full"
)

// askGuardVerdict is the classifier's answer after normalisation (Part 4.3).
type askGuardVerdict struct {
	Request            string
	NamesAsk           bool
	RequestOutsideAsk  bool
	ClosingSummary     bool
	CompleteUnreported bool
	Question           string
	// Context is what the message gives the owner to answer a chat
	// question (why the agent asks, what each answer changes, what it
	// recommends); "" for any other request.
	Context string
	Options []db.ChatQuestionOption
	// BadContext is set when the model's context was present but no JSON
	// string (null included); it reads as none.
	BadContext bool
	// UnknownRequest is the model's request value when it was none of
	// none/chat/full and so read as none ("" otherwise, or for an empty one,
	// which also reads as none).
	UnknownRequest string
}

// covered: the request is the named ask itself.
func (v askGuardVerdict) covered() bool { return v.NamesAsk && !v.RequestOutsideAsk }

// askGuardModelOutput is the JSON object the classifier returns.
type askGuardModelOutput struct {
	Request            *string `json:"request"`
	NamesAsk           bool    `json:"names_ask"`
	RequestOutsideAsk  bool    `json:"request_outside_ask"`
	ClosingSummary     bool    `json:"closing_summary"`
	CompleteUnreported bool    `json:"complete_unreported"`
	Question           string  `json:"question"`
	// Context is kept raw: a context that is no JSON string (null, an
	// array) reads as none and never costs the verdict.
	Context json.RawMessage `json:"context"`
	Options []struct {
		Label       string `json:"label"`
		Recommended bool   `json:"recommended"`
	} `json:"options"`
}

// decodeAskGuardVerdict reads the model's reply: one JSON object (a code
// fence around it is tolerated) with a string request; anything else is a
// malformed reply, never a verdict.
func decodeAskGuardVerdict(reply string) (askGuardVerdict, error) {
	s := strings.TrimSpace(reply)
	if body, ok := strings.CutPrefix(s, "```"); ok {
		body = strings.TrimPrefix(body, "json")
		s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(body), "```"))
	}
	var out askGuardModelOutput
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return askGuardVerdict{}, fmt.Errorf("the classifier reply (%s) is not the verdict object: %w",
			claude.DescribeOutput([]byte(reply)), err)
	}
	if out.Request == nil {
		return askGuardVerdict{}, fmt.Errorf("the classifier reply (%s) has no request", claude.DescribeOutput([]byte(reply)))
	}
	v := askGuardVerdict{
		Request:            *out.Request,
		NamesAsk:           out.NamesAsk,
		RequestOutsideAsk:  out.RequestOutsideAsk,
		ClosingSummary:     out.ClosingSummary,
		CompleteUnreported: out.CompleteUnreported,
		Question:           out.Question,
	}
	if len(out.Context) > 0 {
		if err := json.Unmarshal(out.Context, &v.Context); err != nil || out.Context[0] != '"' {
			v.Context, v.BadContext = "", true
		}
	}
	for _, o := range out.Options {
		v.Options = append(v.Options, db.ChatQuestionOption{Label: o.Label, Recommended: o.Recommended})
	}
	return normaliseAskGuardVerdict(v), nil
}

// normaliseAskGuardVerdict applies Part 4.3 (F3) in order: the question on
// one line, clipped; each label trimmed, clipped, empty ones dropped;
// duplicates (case-folded, after the clip) dropped, keeping the first and
// OR-ing its recommended; the first 4 kept; a single remaining option
// becomes none. An unknown request reads as none, and a chat request whose
// question is empty as full. The options therefore number 0 or 2-4. The
// context goes on one line, clipped (a cut one ends with "…"), and is kept only on a chat request and
// only when it says more than the question (not equal to it, case-folded).
func normaliseAskGuardVerdict(v askGuardVerdict) askGuardVerdict {
	v.Question = clipRunes(oneLine(v.Question), askGuardQuestionRunes)
	v.Context = briefClip(v.Context, askGuardContextRunes) // one line; a cut ends with "…"
	if strings.EqualFold(v.Context, v.Question) {
		v.Context = ""
	}
	var opts []db.ChatQuestionOption
	seen := map[string]int{}
	for _, o := range v.Options {
		label := clipRunes(oneLine(o.Label), askGuardLabelRunes)
		if label == "" {
			continue
		}
		key := strings.ToLower(label)
		if i, dup := seen[key]; dup {
			opts[i].Recommended = opts[i].Recommended || o.Recommended
			continue
		}
		seen[key] = len(opts)
		opts = append(opts, db.ChatQuestionOption{Label: label, Recommended: o.Recommended})
	}
	if len(opts) > askGuardMaxOptions {
		opts = opts[:askGuardMaxOptions]
	}
	if len(opts) == 1 {
		opts = nil
	}
	v.Options = opts
	switch request := strings.ToLower(strings.TrimSpace(v.Request)); request {
	case askRequestChat:
		v.Request = askRequestChat
		if v.Question == "" {
			v.Request = askRequestFull
		}
	case askRequestFull, askRequestNone:
		v.Request = request
	default:
		v.UnknownRequest, v.Request = v.Request, askRequestNone
	}
	if v.Request != askRequestChat {
		v.Context = ""
	}
	return v
}

// askGuardMessageTail keeps message's last askGuardMessageLimit bytes, cut on
// a rune boundary and opened by askGuardCutMarker; a shorter message is kept
// whole.
func askGuardMessageTail(message string) string {
	if len(message) <= askGuardMessageLimit {
		return message
	}
	tail := message[len(message)-askGuardMessageLimit:]
	for tail != "" && !utf8.RuneStart(tail[0]) {
		tail = tail[1:]
	}
	return askGuardCutMarker + tail
}

// askGuardResolution is what the guard knows about the session after the
// model call (Part 4.6).
type askGuardResolution struct {
	// Matched: the hook runs in a Desktop terminal row of this workbench
	// running the payload's conversation, so its chat question can be
	// cleared.
	Matched bool
	// Recordable: Matched, and the folder has the core state hooks.
	Recordable bool
	// Present: the owner is in this session. False on any database failure.
	Present bool
}

// stopDecision is decideStop's outcome: Reason is the block reason ("" =
// pass); Record asks to record the verdict's question; Clear asks to clear
// the session's older question. Full: the recorded question is a full
// request the soft guard keeps with the message's own text, raised as a Full
// ask (spec 2026-10-15 §7.1).
type stopDecision struct {
	Reason string
	Record bool
	Clear  bool
	Full   bool
}

// decideStop is the Part 4.5 table. verdict nil is a model failure (pass,
// nothing recorded or cleared); empty is an empty message (pass, then the
// clear). Two phases, the first failure winning: the request phase (a named
// ask covers only itself; a full request is sent back; a chat request is a
// candidate only with the owner present and a recordable session, otherwise
// sent back), then the finish phase (a complete message that did not report
// finish_session is sent back, with the candidate R-finish-ask and nothing
// recorded). On stop_hook_active nothing is ever sent back, and a chat
// request is recorded whatever the presence. Every outcome that records no
// question clears the older one (4.2 step 6).
func decideStop(stopHookActive, empty bool, verdict *askGuardVerdict, r askGuardResolution) stopDecision {
	switch {
	case empty:
		return stopDecision{Clear: true}
	case verdict == nil:
		return stopDecision{}
	case stopHookActive:
		if verdict.chatAsk() && r.Recordable {
			return stopDecision{Record: true}
		}
		return stopDecision{Clear: true}
	}
	reason, candidate := stopRequestPhase(*verdict, r)
	if reason != "" {
		return stopDecision{Reason: reason, Clear: true}
	}
	return stopFinishPhase(*verdict, candidate)
}

// chatAsk: a chat request that is neither the named ask itself nor a closing
// summary's list.
func (v askGuardVerdict) chatAsk() bool {
	return v.Request == askRequestChat && !v.covered() && !v.ClosingSummary
}

// stopRequestPhase is rows 3-6: the block reason ("" = no request failure)
// and whether the message is a Chat candidate.
func stopRequestPhase(v askGuardVerdict, r askGuardResolution) (reason string, candidate bool) {
	switch {
	case v.ClosingSummary || v.covered():
		return "", false
	case v.Request == askRequestFull:
		return askGuardReasonFull, false
	case v.Request != askRequestChat:
		return "", false
	case r.Present && r.Recordable:
		return "", true
	}
	return askGuardReasonAway, false
}

// stopFinishPhase is rows 7-10.
func stopFinishPhase(v askGuardVerdict, candidate bool) stopDecision {
	switch {
	case v.CompleteUnreported && candidate:
		return stopDecision{Reason: askGuardReasonFinishAsk, Clear: true}
	case v.CompleteUnreported:
		return stopDecision{Reason: askGuardReasonFinish, Clear: true}
	case candidate:
		return stopDecision{Record: true}
	}
	return stopDecision{Clear: true}
}

// askGuardModes are the workbench's ask guard mode and finish check for
// this session (spec 2026-10-15 §7, PROJ-13).
type askGuardModes struct {
	askGuard    string
	finishCheck bool
}

// strictModes are the built-in defaults, and what any failure to read the
// modes resolves to.
var strictModes = askGuardModes{askGuard: workbenchmethod.AskGuardStrict, finishCheck: true}

// askGuardModesFor resolves target's modes from its session row's folder (a
// session worktree reads its own workflow.md) through a read-only open
// (never creating or migrating, reads under askGuardBusyTimeout). Any
// failure reads as strictModes, silently: the guard's stderr is pinned by
// the PROJ-13 diagnostics. A var for tests.
var askGuardModesFor = func(dbPath string, target askGuardTarget) askGuardModes {
	if _, ok, err := terminalSessionRowID(); ok && err != nil {
		return strictModes // a present but unreadable session variable: never a weaker mode
	}
	database, err := db.OpenExisting(dbPath, askGuardBusyTimeout)
	if err != nil {
		return strictModes
	}
	defer database.Close()
	e := workbenchmethod.ResolveSession(database, target.workbenchID, target.rowID)
	if e.Err != nil {
		return strictModes
	}
	return askGuardModes{askGuard: e.AskGuard, finishCheck: e.FinishOn()}
}

// decideStopMode is decideStop under the workbench's modes (spec 2026-10-15
// §7.1). strict with the finish check on — and any unknown mode with it — is
// decideStop unchanged. soft never sends a request back: a chat or full
// request is recorded whenever the session can record it, whatever the
// presence. off checks no request and records or clears nothing. The finish
// phase runs only with the finish check on. stop_hook_active never blocks.
func decideStopMode(m askGuardModes, stopHookActive, empty bool, verdict *askGuardVerdict, r askGuardResolution) stopDecision {
	switch {
	case m.askGuard == workbenchmethod.AskGuardOff:
		return decideStopOff(m.finishCheck, stopHookActive, verdict)
	case m.askGuard != workbenchmethod.AskGuardSoft && m.finishCheck:
		return decideStop(stopHookActive, empty, verdict, r)
	case empty:
		return stopDecision{Clear: true}
	case verdict == nil:
		return stopDecision{}
	case stopHookActive:
		return continuedStop(m.askGuard, *verdict, r)
	}
	var reason string
	var candidate, full bool
	if m.askGuard == workbenchmethod.AskGuardSoft {
		candidate, full = softRequestPhase(*verdict, r)
	} else {
		reason, candidate = stopRequestPhase(*verdict, r)
	}
	if reason != "" {
		return stopDecision{Reason: reason, Clear: true}
	}
	if !m.finishCheck {
		if candidate {
			return stopDecision{Record: true, Full: full}
		}
		return stopDecision{Clear: true}
	}
	d := stopFinishPhase(*verdict, candidate)
	d.Full = d.Record && full
	return d
}

// decideStopOff is the off mode: no request is checked and nothing is
// recorded or cleared; with the finish check on, a message that reports the
// work complete without finish_session is still sent back (never on a
// continued turn).
func decideStopOff(finishCheck, stopHookActive bool, v *askGuardVerdict) stopDecision {
	if finishCheck && !stopHookActive && v != nil && v.CompleteUnreported {
		return stopDecision{Reason: askGuardReasonFinish}
	}
	return stopDecision{}
}

// softRequestPhase is soft's request phase: nothing is sent back; a chat
// request, or a full one, is a candidate whenever the session can record it.
func softRequestPhase(v askGuardVerdict, r askGuardResolution) (candidate, full bool) {
	switch {
	case !r.Recordable:
		return false, false
	case v.chatAsk():
		return true, false
	case v.fullAsk():
		return true, true
	}
	return false, false
}

// continuedStop is a continued turn (stop_hook_active) under strict with the
// finish check off, or soft: it never blocks; a chat request is recorded on a
// recordable session as in Part 4.5, and under soft a full request too. It
// mirrors decideStop's stopHookActive branch, the source of truth: keep the
// two in step.
func continuedStop(mode string, v askGuardVerdict, r askGuardResolution) stopDecision {
	switch {
	case v.chatAsk() && r.Recordable:
		return stopDecision{Record: true}
	case mode == workbenchmethod.AskGuardSoft && v.fullAsk() && r.Recordable:
		return stopDecision{Record: true, Full: true}
	}
	return stopDecision{Clear: true}
}

// fullAsk: a full request that is neither the named ask itself nor a
// closing summary's list.
func (v askGuardVerdict) fullAsk() bool {
	return v.Request == askRequestFull && !v.covered() && !v.ClosingSummary
}

// askGuardFullQuestionRunes bounds a recorded full request. The raised ask
// carries the text only as its question (q1), which asks leave unbounded, so
// the cap only keeps a runaway message out of the database.
const askGuardFullQuestionRunes = 8000

// askGuardCutMark stands where askGuardFullText cut a long message.
const askGuardCutMark = "\n\n…\n\n"

// askGuardFullText is a full request's text as the soft guard records it,
// at most askGuardFullQuestionRunes runes: the message trimmed, or its start
// (about a third: the context the request rests on) and its end (the rest:
// a closing request sits there) around askGuardCutMark, both cut at a
// paragraph, else a line, else a word boundary.
func askGuardFullText(message string) string {
	s := strings.TrimSpace(message)
	r := []rune(s)
	if len(r) <= askGuardFullQuestionRunes {
		return s
	}
	budget := askGuardFullQuestionRunes - utf8.RuneCountInString(askGuardCutMark)
	head := strings.TrimSpace(cutBeforeLastBreak(string(r[:budget/3])))
	tailRunes := budget - utf8.RuneCountInString(head)
	tail := strings.TrimSpace(cutAfterFirstBreak(string(r[len(r)-tailRunes:])))
	return head + askGuardCutMark + tail
}

// textBreaks are the boundaries a cut prefers, best first.
var textBreaks = []string{"\n\n", "\n", " "}

// cutBeforeLastBreak is s up to its last paragraph, line or word break (the
// best one in its second half), or s itself when that half has none.
func cutBeforeLastBreak(s string) string {
	for _, b := range textBreaks {
		if i := strings.LastIndex(s, b); i > 0 && i >= len(s)/2 {
			return s[:i]
		}
	}
	return s
}

// cutAfterFirstBreak is s from just past its first paragraph, line or word
// break (the best one in its first half), or s itself when that half has
// none.
func cutAfterFirstBreak(s string) string {
	for _, b := range textBreaks {
		if i := strings.Index(s, b); i >= 0 && i <= len(s)/2 && i+len(b) < len(s) {
			return s[i+len(b):]
		}
	}
	return s
}

// recordedQuestion is what d records: the classifier's chat question, or
// for a soft full request (the classifier gives no question for one) the
// message's own text, marked Full so the escalation raises a Full ask.
func recordedQuestion(d stopDecision, v *askGuardVerdict, message string) db.ChatQuestion {
	switch {
	case !d.Record || v == nil:
		return db.ChatQuestion{}
	case d.Full:
		return db.ChatQuestion{Question: askGuardFullText(message), Level: asks.LevelFull}
	}
	return db.ChatQuestion{Question: v.Question, Context: v.Context, Options: v.Options}
}

// askGuardGeneratorFactory builds the classifier's model client; the seam
// tests replace (no test calls a real model). The child gets its own process
// group (killed whole on the budget or a signal) and never the Desktop
// terminal's session variable, and the message travels on stdin (as every
// CLI generator's does).
var askGuardGeneratorFactory = func(cfg *config.Config) digest.Generator {
	gen := legacyCLIGenerator(cfg)
	if s, ok := gen.(interface{ SetIsolatedChild(...string) }); ok {
		s.SetIsolatedChild(terminalSessionEnv)
	}
	return gen
}

// classifyAskGuard asks the light-tier model for the verdict on message,
// within askGuardModelBudget. The system prompt is the embedded v5 text, not
// a prompt-store entry: PROJ-13 pins it (a documented exception to the
// DB-backed prompts rule, docs/features/workbench.md).
func classifyAskGuard(parent context.Context, gen digest.Generator, message string) (askGuardVerdict, error) {
	ctx, cancel := context.WithTimeout(parent, askGuardModelBudget)
	defer cancel()
	reply, _, _, err := gen.Generate(digest.WithSource(ctx, askGuardSource), devpack.AskGuardClassifier, message, "")
	if err != nil && parent.Err() == nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return askGuardVerdict{}, fmt.Errorf("the classifier call ran past its %s budget: %w", askGuardModelBudget, err)
	}
	if err != nil {
		return askGuardVerdict{}, fmt.Errorf("the classifier call failed: %w", err)
	}
	return decodeAskGuardVerdict(reply)
}

// runAskGuardStop is `workbench ask-guard --workbench N --stop`. Its stdout
// is Claude Code's decision: nothing (the turn ends) or one block JSON, and
// it always exits 0. An input or model failure, a bad id, a broken config or
// a panic prints nothing on stdout (a real failure is one stderr line, which
// Claude Code keeps in its hook log); a database failure reads as the owner
// being away. SIGINT, SIGTERM (Claude Code's hook timeout) and SIGHUP (its
// terminal gone) cancel the model call, whose process group is killed and
// reaped before the hook returns; a signal at any point before the output
// writes nothing more and prints nothing on stdout.
func runAskGuardStop(parent context.Context, stdin io.Reader, stdout, stderr io.Writer, rawID string) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(stderr, "watchtower: ask guard skipped: %v\n", r)
		}
	}()
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	at := hookNow().Truncate(time.Millisecond)
	in, workbenchID, cfg, ok := askGuardStopSetup(ctx, stdin, stderr, rawID)
	if !ok {
		return
	}
	if askGuardWorkbenchGone(cfg.DBPath(), workbenchID) {
		return // a deleted workbench's leftover hook: nothing to say, no model call
	}
	rowID, inSession := askGuardSessionRow(stderr, in.SessionID)
	decideAskGuardStop(ctx, stdout, stderr, cfg, in, at,
		askGuardTarget{workbenchID: workbenchID, rowID: rowID, inSession: inSession, kind: agentkind.Claude})
}

// askGuardTarget is the session a Stop guard decides for: workbench
// workbenchID, Desktop terminal row rowID of agent kind when inSession.
type askGuardTarget struct {
	workbenchID, rowID int64
	inSession          bool
	kind               agentkind.Kind
}

// decideAskGuardStop is the Stop guard after its input: the model's verdict
// on the final message, the session's resolution, decideStop, then the
// record or clear and the block output.
func decideAskGuardStop(ctx context.Context, stdout, stderr io.Writer, cfg *config.Config, in hookEvent, at time.Time,
	target askGuardTarget) {
	writeStopBlock(stdout, askGuardStopReason(ctx, stderr, cfg, in, at, target))
}

func askGuardStopReason(ctx context.Context, stderr io.Writer, cfg *config.Config, in hookEvent, at time.Time,
	target askGuardTarget) string {
	if in.StopHookActive && !target.inSession {
		return "" // a continued turn with nothing to record or clear: no model call
	}
	modes := askGuardModesFor(cfg.DBPath(), target)
	if modes.askGuard == workbenchmethod.AskGuardOff && !modes.finishCheck {
		return "" // PROJ-13: no check is on, so no model call and nothing recorded or cleared
	}
	empty := strings.TrimSpace(in.LastAssistantMessage) == ""
	verdict, ok := askGuardVerdictFor(ctx, stderr, cfg, in, empty)
	if !ok || askGuardCancelled(ctx, stderr) {
		return ""
	}

	g := openAskGuardSession(stderr, cfg.DBPath(), target, in.SessionID)
	defer g.close()
	r, gone := g.resolution(stderr, hookNow())
	if gone {
		return "" // a deleted workbench's leftover hook: nothing to say
	}
	d := decideStopMode(modes, in.StopHookActive, empty, verdict, r)
	if askGuardCancelled(ctx, stderr) {
		return ""
	}
	// Only strict sends a failed record back; soft never sends a request back.
	sendBack := !in.StopHookActive && modes.askGuard != workbenchmethod.AskGuardSoft
	reason := g.apply(stderr, d, recordedQuestion(d, verdict, in.LastAssistantMessage), at, sendBack)
	if askGuardCancelled(ctx, stderr) || reason == "" {
		return ""
	}
	return reason
}

// askGuardVerdictFor classifies the Stop's message (nil verdict for an
// empty one, which calls no model); false after a model failure, reported in
// one stderr line.
func askGuardVerdictFor(ctx context.Context, stderr io.Writer, cfg *config.Config, in hookEvent, empty bool) (*askGuardVerdict, bool) {
	if empty {
		return nil, true
	}
	// This hook skips the root's pre-run, so it points its one model call's
	// record at the workspace spool itself.
	wireLLMUsage(cfg)
	v, err := classifyAskGuard(ctx, askGuardGeneratorFactory(cfg), askGuardMessageTail(in.LastAssistantMessage))
	if err != nil {
		fmt.Fprintf(stderr, "watchtower: ask guard skipped: %v\n", err)
		return nil, false
	}
	if v.UnknownRequest != "" {
		fmt.Fprintf(stderr, "watchtower: ask guard read the classifier's request %q as none\n", briefClip(v.UnknownRequest, 40))
	}
	if v.BadContext {
		fmt.Fprintln(stderr, "watchtower: ask guard read the classifier's context, which is no string, as none")
	}
	return &v, true
}

// askGuardCancelled reports a signal that cancelled the hook, in one stderr
// line: the turn ends, and nothing more is written or printed.
func askGuardCancelled(ctx context.Context, stderr io.Writer) bool {
	if ctx.Err() == nil {
		return false
	}
	fmt.Fprintln(stderr, "watchtower: ask guard skipped: cancelled")
	return true
}

// askGuardStopSetup reads the hook input (at most askGuardInputWait), the
// workbench id and the config; false when any of them fails, which ends the
// turn (a config failure is one stderr line; a bad input or id is silent).
func askGuardStopSetup(ctx context.Context, stdin io.Reader, stderr io.Writer, rawID string) (hookEvent, int64, *config.Config, bool) {
	inCtx, cancel := context.WithTimeout(ctx, askGuardInputWait)
	in, err := readHookEvent(inCtx, stdin, sessionStateStdinLimit, agentkind.Claude)
	cancel()
	if err != nil {
		return in, 0, nil, false
	}
	workbenchID, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64)
	if err != nil || workbenchID <= 0 {
		return in, 0, nil, false
	}
	cfg, err := loadWorkbenchCLIConfig()
	if err != nil {
		fmt.Fprintf(stderr, "watchtower: ask guard skipped: %v\n", err)
		return in, 0, nil, false
	}
	return in, workbenchID, cfg, true
}

// askGuardSession is the guard's handle on its session row: rowID, of
// workbench workbenchID, running conversation claudeID. database is nil when
// the hook runs outside a Desktop terminal, or opening the database or its
// schema check failed: nothing is read or written then. readFailed is a read
// failure after that (the owner reads as away): it blocks the record only,
// so a matched session's older question is still cleared (4.2 step 6).
type askGuardSession struct {
	database           *db.DB
	readFailed         bool
	rowID, workbenchID int64
	claudeID           string
	// kind is the agent the row must run (the hook's own).
	kind    agentkind.Kind
	matched bool
}

// askGuardWorkbenchGone reports whether workbench id certainly no longer
// exists, read without migrating and under askGuardBusyTimeout (query_only).
// A database that cannot be opened or read is not "gone": the guard goes on
// and reads the owner as away.
func askGuardWorkbenchGone(dbPath string, id int64) bool {
	database, err := db.OpenExisting(dbPath, askGuardBusyTimeout)
	if err != nil {
		return false
	}
	defer database.Close()
	_, err = database.GetWorkbench(id)
	return errors.Is(err, db.ErrWorkbenchNotFound)
}

// askGuardSessionRow is the Desktop terminal row the hook runs in; false
// outside one, without the payload's conversation id, or with an unreadable
// variable (one stderr line: the owner reads as away).
func askGuardSessionRow(stderr io.Writer, claudeID string) (int64, bool) {
	rowID, ok, err := terminalSessionRowID()
	if err != nil {
		fmt.Fprintf(stderr, "watchtower: ask guard reads the owner as away: %v\n", err)
		return 0, false
	}
	return rowID, ok && claudeID != ""
}

// openAskGuardSession opens the database (never creating or migrating it,
// reads under askGuardBusyTimeout) when the hook runs in target's Desktop
// terminal row (inSession), and checks the columns the guard needs by schema
// lookup. A failure is one stderr line and reads as absent.
func openAskGuardSession(stderr io.Writer, dbPath string, target askGuardTarget, claudeID string) *askGuardSession {
	g := &askGuardSession{workbenchID: target.workbenchID, claudeID: claudeID, rowID: target.rowID, kind: target.kind}
	if !target.inSession {
		return g
	}
	database, err := db.OpenExistingRW(dbPath, askGuardBusyTimeout)
	if err == nil {
		err = askGuardSchemaReady(database)
		if err != nil {
			database.Close()
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "watchtower: ask guard reads the owner as away: %v\n", err)
		return g
	}
	g.database = database
	return g
}

// askGuardSchemaReady checks the chat question columns and owner_presence
// exist (a crossed migration line is possible, so never by goose version).
func askGuardSchemaReady(database *db.DB) error {
	for _, need := range []struct {
		table string
		cols  []string
	}{
		{"terminal_sessions", []string{"chat_question", "chat_question_at"}},
		{"owner_presence", []string{"session_id", "seen_at"}},
	} {
		has, err := database.HasColumns(need.table, need.cols...)
		if err != nil {
			return err
		}
		if !has {
			return fmt.Errorf("the database lacks %s %v (an older schema)", need.table, need.cols)
		}
	}
	return nil
}

func (g *askGuardSession) close() {
	if g.database != nil {
		g.database.Close()
	}
}

// resolution resolves the session (a row of the hook's agent kind in the
// workbench running this conversation: the PROJ-11 nested-session rule), the core state hooks
// and the presence at now. gone: the workbench no longer exists (a leftover
// hook), so the guard has nothing to say. A read failure is one stderr line,
// and the owner reads as away.
func (g *askGuardSession) resolution(stderr io.Writer, now time.Time) (r askGuardResolution, gone bool) {
	if g.database == nil {
		return askGuardResolution{}, false
	}
	r, err := g.resolve(now)
	if errors.Is(err, db.ErrWorkbenchNotFound) {
		return askGuardResolution{}, true
	}
	if err != nil {
		fmt.Fprintf(stderr, "watchtower: ask guard reads the owner as away: %v\n", err)
		g.readFailed = true
		return askGuardResolution{Matched: g.matched}, false
	}
	return r, false
}

func (g *askGuardSession) resolve(now time.Time) (askGuardResolution, error) {
	if _, err := g.database.GetWorkbench(g.workbenchID); err != nil {
		return askGuardResolution{}, err
	}
	row, err := g.database.GetTerminalSession(g.rowID)
	if errors.Is(err, db.ErrTerminalSessionNotFound) {
		return askGuardResolution{}, nil
	}
	if err != nil {
		return askGuardResolution{}, err
	}
	if !row.WorkbenchID.Valid || row.WorkbenchID.Int64 != g.workbenchID || row.Kind != string(g.kind) ||
		row.ClaudeSessionID.String != g.claudeID {
		return askGuardResolution{}, nil
	}
	g.matched = true
	hooks, err := g.hasStateHooks()
	if err != nil {
		return askGuardResolution{Matched: true}, err
	}
	present, err := g.database.OwnerPresentIn(g.rowID, now)
	if err != nil {
		return askGuardResolution{Matched: true}, err
	}
	if present && hooks {
		// A session handed to Watchman reads the owner as away whatever the
		// presence says (PROJ-13); an unreadable arming keeps the presence.
		if armed, ok := askGuardSessionArmed(g.database, g.rowID, askGuardSidecarPath()); ok && armed {
			present = false
		}
	}
	return askGuardResolution{Matched: true, Recordable: hooks, Present: present}, nil
}

// askGuardSidecarPath is the Watchman arm sidecar's path, "" when the
// workspace cannot be resolved. A var for tests.
var askGuardSidecarPath = func() string {
	cfg, err := loadWorkbenchCLIConfig()
	if err != nil {
		return ""
	}
	return watchmanact.SidecarPath(cfg.WorkspaceDir())
}

// askGuardSessionArmed reports whether session rowID is handed to Watchman,
// directly or through a target: the database first (WatchmanItemArmed with
// no target walks the session's own ticket up; the arming row is
// authoritative, a stale sidecar line is not), and only when that read fails
// the sidecar's `session <id>` line. ok is false when neither could be read,
// and the caller keeps today's presence.
func askGuardSessionArmed(database *db.DB, rowID int64, sidecar string) (armed, ok bool) {
	if armed, err := database.WatchmanItemArmed(rowID, 0); err == nil {
		return armed, true
	}
	if sidecar == "" {
		return false, false
	}
	sc, err := watchmanact.ReadSidecar(sidecar)
	if err != nil {
		return false, false
	}
	return slices.Contains(sc.Sessions, rowID), true
}

// hasStateHooks reports whether the session's folder has the core state
// hooks: read from the folder for Claude Code; true by construction for
// Codex, whose whole hook set arrives in one launch (spec 2026-10-12 §6.3).
func (g *askGuardSession) hasStateHooks() (bool, error) {
	if sessionagent.CapsOf(string(g.kind)).LaunchHooks {
		return true, nil
	}
	return workbenchHasStateHooks(g.database, g.workbenchID)
}

// apply carries out d for the Stop of time at, recording q, and returns the
// block reason to print ("" = pass). A record that fails is a failure of row
// 9: with sendBack (strict, not a continued turn) the question is sent back
// (R-away) and the older one cleared; under soft it only clears. A failed
// clear is one stderr line.
func (g *askGuardSession) apply(stderr io.Writer, d stopDecision, q db.ChatQuestion, at time.Time, sendBack bool) string {
	if d.Record {
		if err := g.record(q, at); err != nil {
			fmt.Fprintf(stderr, "watchtower: chat question not recorded: %v\n", err)
			d = stopDecision{Clear: true}
			if sendBack {
				d.Reason = askGuardReasonAway
			}
		}
	}
	if d.Clear {
		if err := g.clear(at); err != nil {
			fmt.Fprintf(stderr, "watchtower: chat question not cleared: %v\n", err)
		}
	}
	return d.Reason
}

// record stores q, asked at the Stop's time at.
func (g *askGuardSession) record(q db.ChatQuestion, at time.Time) error {
	if g.database == nil || g.readFailed || !g.matched {
		return errors.New("no session to record on")
	}
	if err := g.database.SetBusyTimeout(askGuardRecordBusyTimeout); err != nil {
		return err
	}
	return g.database.SetChatQuestion(g.rowID, g.workbenchID, g.claudeID, q, at)
}

// clear drops the session's chat question recorded before at; outside a
// matched session, or without a database, there is nothing to clear.
func (g *askGuardSession) clear(at time.Time) error {
	if g.database == nil || !g.matched {
		return nil
	}
	if err := g.database.SetBusyTimeout(askGuardRecordBusyTimeout); err != nil {
		return err
	}
	return g.database.ClearChatQuestionBefore(g.rowID, g.workbenchID, g.claudeID, at)
}
