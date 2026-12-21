package automations

import (
	"errors"
	"fmt"
)

// The JS Error.name values the SDK throws (spec §4). A script can catch every
// one of them; the run-ending interrupts (InterruptReason) are not errors the
// script ever sees.
const (
	ErrNamePermissionDenied = "PermissionDenied"
	ErrNameResultTooLarge   = "ResultTooLarge"
	ErrNameStateTooLarge    = "StateTooLarge"
	ErrNameValidation       = "ValidationError"
	ErrNameTool             = "ToolError"
	ErrNameBudget           = "BudgetExceeded"
	ErrNameNotAvailable     = "NotAvailable"
	// ErrNamePrimitiveFailed: a built-in primitive (brief.compose, …)
	// failed; uncaught, it ends the run failed/backend.
	ErrNamePrimitiveFailed = "PrimitiveFailed"
	// ErrNamePolicy: the organization's policy (#608) forbids the call.
	ErrNamePolicy = "PolicyError"
)

// SDKError is an error an SDK function returns to the script: it becomes a JS
// Error whose name is Name, with a `needed` property when Needed is set.
type SDKError struct {
	Name, Message, Needed string
	// cause is the Go error behind it (PolicyError's refusal), for
	// errors.Is; the script sees only Name and Message.
	cause error
}

// Unwrap returns the Go error the SDK error was made from, if any.
func (e *SDKError) Unwrap() error { return e.cause }

func (e *SDKError) Error() string {
	if e.Message == "" {
		return e.Name
	}
	return e.Name + ": " + e.Message
}

// PolicyError is the SDK error of a call the organization's policy forbids;
// err is the policy refusal, whose text the script sees; errors.Is reaches
// it (aiconsent.ErrPaused, policy.ErrNotAllowed).
func PolicyError(err error) *SDKError {
	return &SDKError{Name: ErrNamePolicy, Message: err.Error(), cause: err}
}

// InterruptReason is why a run was stopped from outside the script.
type InterruptReason string

// Interrupt reasons. None of them is catchable by the script.
const (
	InterruptTimeout InterruptReason = "timeout"
	InterruptBudget  InterruptReason = "budget"
	InterruptCancel  InterruptReason = "cancel"
	// InterruptExpired: a wait outlasted the recipe's pause_timeout_hours
	// (the executor's Waiter returns it; the run ends expired).
	InterruptExpired InterruptReason = "expired"
	// InterruptDraftStop: a draft's in-memory dry run reached a call it
	// never makes (mcp(), ask #326); DryRunInMemory reports DryRunStopped.
	InterruptDraftStop InterruptReason = "draft_stop"
	// InterruptModelCallStop: a StopAtModelCalls dry run reached a model
	// call (DryRunOptions); DryRunInMemory reports DryRunStopped with
	// ModelCallStop.
	InterruptModelCallStop InterruptReason = "model_call_stop"
	// InterruptMemory: the run passed RunHeapBudget (Run reports it as that
	// RangeError, or, when the script then stayed stuck in a native call,
	// as an abandoned interrupt; the run ends failed).
	InterruptMemory InterruptReason = "memory"
	// InterruptConnectionUnavailable: on the always-on host an mcp() call
	// named a Quick Connection not signed in there (AOH spec §3, Task 21).
	// The run ends failed/backend with ConnectionUnavailablePrefix; the
	// script cannot catch it, so it never goes on as if the call returned.
	InterruptConnectionUnavailable InterruptReason = "connection_unavailable"
)

// ConnectionUnavailablePrefix starts the error of a run that ended
// InterruptConnectionUnavailable: the class the Inbox and the run list read
// (error_kind stays backend, no CHECK change).
const ConnectionUnavailablePrefix = "connection_unavailable: "

// RunInterrupted is what Sandbox.Run returns when an interrupt stopped the
// script. An SDK function may also return it (the Waiter on an expired
// wait): the sandbox then interrupts the run instead of throwing.
type RunInterrupted struct {
	Reason InterruptReason
	// Abandoned: the script goroutine was still inside a native builtin
	// AbandonGrace after the interrupt and was left behind (AbandonedRuns).
	Abandoned bool
}

func (e *RunInterrupted) Error() string {
	if e.Abandoned {
		return fmt.Sprintf("the run was interrupted (%s); its script goroutine did not stop and was abandoned", e.Reason)
	}
	return fmt.Sprintf("the run was interrupted (%s)", e.Reason)
}

// ErrSDKPanic marks a Go panic inside an SDK function or the runtime: the run
// ends (it is a bug, never something the script can catch).
var ErrSDKPanic = errors.New("automation sandbox panic")

// ScriptError is an exception the script did not catch, or a syntax error.
// Line is the recipe file line (0 when unknown); Name is the JS error's name
// (an SDK name such as PermissionDenied, or TypeError, SyntaxError, …).
type ScriptError struct {
	Name, Message, Stack string
	Line                 int
}

func (e *ScriptError) Error() string {
	msg := e.Message
	if e.Name != "" {
		msg = e.Name + ": " + msg
	}
	if e.Line > 0 {
		return fmt.Sprintf("line %d: %s", e.Line, msg)
	}
	return msg
}

// PreParseError is a script PreParse refuses; Line is the script's own
// 1-based line (ParseRecipe adds the block offset). BigInt marks a BigInt
// literal (Word) rather than an async word.
type PreParseError struct {
	Word     string
	Line     int
	BigInt   bool
	Reserved bool // a name the sandbox uses (execHelper)
}

func (e *PreParseError) Error() string {
	if e.Reserved {
		return fmt.Sprintf("%q is reserved for the automation sandbox", e.Word)
	}
	if e.BigInt {
		return fmt.Sprintf("BigInt is not available in automations: %q", e.Word)
	}
	return fmt.Sprintf("the script API is synchronous: %q is not available", e.Word)
}
