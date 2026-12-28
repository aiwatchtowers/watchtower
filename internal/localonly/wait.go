package localonly

import (
	"errors"

	"watchtower/internal/digest"
)

// Reason says why a call that must stay on this Mac cannot run now.
type Reason string

const (
	ServerDown      Reason = "server_down"
	ModelMissing    Reason = "model_missing"
	NotThisMac      Reason = "not_this_mac"
	ContextTooSmall Reason = "context_too_small"
	OnBattery       Reason = "on_battery"
	Policy          Reason = "policy"
	Busy            Reason = "busy"
	// ImageHeld: an image of a source that stays on this Mac. No local model
	// takes images, so it waits until the source is unticked.
	ImageHeld Reason = "image_held"
	// SettingsUnread: the setting cannot be read, so nothing says that the
	// call may leave this Mac.
	SettingsUnread Reason = "settings_unread"
	ServerSlow     Reason = "server_slow"
	// ServerInvalid: the connection broke, or what answers is no working Ollama.
	ServerInvalid Reason = "server_invalid"
	// ModelBack: the call was planned for the cloud, and the local model can
	// run again. The next try is planned for it.
	ModelBack Reason = "model_back"
	// ModelNotLoaded: the server has the model and cannot start it, for example
	// for lack of memory.
	ModelNotLoaded Reason = "model_not_loaded"
	// LockFileTrouble: a lock file cannot be opened, so nothing says that no
	// other call runs.
	LockFileTrouble Reason = "lock_file"
)

var reasonTexts = map[Reason]string{
	ServerDown:      "Local server isn't running",
	ModelMissing:    "Model isn't installed",
	NotThisMac:      "Server or model isn't on this Mac",
	ContextTooSmall: "Local model's context is too small",
	OnBattery:       "Waiting for power",
	Policy:          "Local AI is turned off by your organization",
	Busy:            "The local model is busy",
	ImageHeld:       "The local model takes no images",
	SettingsUnread:  "Watchtower's settings can't be read",
	ServerSlow:      "Local server is slow to answer",
	ServerInvalid:   "Local server gives no valid answer",
	ModelBack:       "The local model is back. Try again.",
	ModelNotLoaded:  "The local model couldn't be loaded",
	LockFileTrouble: "Watchtower can't open the local model's lock file",
}

// Text is the reason as the owner reads it.
func (r Reason) Text() string { return reasonTexts[r] }

// Waiting is a call that must stay on this Mac and cannot run now. The work
// waits: no attempt is spent. With Missing set, the guard may send the call to
// Claude or Codex instead of returning this (send.go); after any other reason
// it does not.
//
// Its text is the reason alone, and it unwraps to digest.ErrAICall only: Cause
// stays out of the chain, where a deadline or a transport failure would make
// the checks for those answer before digest.ProviderDeferred does.
type Waiting struct {
	Reason Reason
	Cause  error // what was found out, for the log; may be nil
	Sent   bool  // the local model was given the prompt before this came up
	// Missing: a check before any sending found that nothing listens at the
	// address or that the server does not list the model, and this call had not
	// loaded it.
	Missing bool
}

func (w *Waiting) Error() string { return w.Reason.Text() }

// Unwrap implements errors.Unwrap.
func (w *Waiting) Unwrap() error { return digest.ErrAICall }

// ProviderDeferred makes digest.ProviderDeferred true.
func (w *Waiting) ProviderDeferred() bool { return true }

// Is matches digest.ErrImageHeld for a held image.
func (w *Waiting) Is(target error) bool {
	return w.Reason == ImageHeld && target == digest.ErrImageHeld
}

// CloudOnly refuses a call that no local model can run and whose prompt carries
// raw text of Sources (digest.WithCarriedSources), ticked now. It is no wait:
// the same call is refused until the owner unticks the source or the recipe
// changes.
type CloudOnly struct{ Sources []string }

func (e *CloudOnly) Error() string {
	return "the prompt carries text kept on this Mac, and this call has no local model"
}

// ItemKind says what is wrong with one item.
type ItemKind string

const (
	TooLong  ItemKind = "too_long"  // the prompt does not fit the model
	TimedOut ItemKind = "timed_out" // no reply in time from a server that works
	BadReply ItemKind = "bad_reply" // broken, empty or cut, twice
)

var itemTexts = map[ItemKind]string{
	TooLong:  "The text is too long for the local model",
	TimedOut: "The local model took too long to answer",
	BadReply: "The local model's answer can't be used",
}

// ItemError is a failure of the local model at this one item: the server
// works, so it counts as an attempt at the item. Like Waiting, it keeps Cause
// out of the chain: a deadline there would read as an outage.
type ItemError struct {
	Kind  ItemKind
	Cause error
	Sent  bool // the local model was given the prompt
	// Limit is the tokens a prompt may have (promptTokens), set when one was
	// not sent for its length.
	Limit int64
}

func (e *ItemError) Error() string { return itemTexts[e.Kind] }

// LocalItemFailure lets package digest, which this one builds on, know the
// error: whether the prompt was too long, and whether the model was given it.
func (e *ItemError) LocalItemFailure() (tooLong, sent bool) { return e.Kind == TooLong, e.Sent }

// OverLimit reports whether a prompt is too long for the model whose limit err,
// a call's refusal of another prompt for its length, holds.
func OverLimit(err error, system, user string) bool {
	var item *ItemError
	return errors.As(err, &item) && item.Limit > 0 && promptTokens(system, user) > item.Limit
}

// NotSent reports whether err says that no model was given the prompt, so the
// call used no tokens.
func NotSent(err error) bool {
	var refused *CloudOnly
	var held heldBack
	if errors.As(err, &refused) || errors.As(err, &held) {
		return true
	}
	var wait *Waiting
	if errors.As(err, &wait) {
		return !wait.Sent
	}
	var item *ItemError
	return errors.As(err, &item) && !item.Sent
}

// markSent notes on a Waiting or an ItemError that the model had the prompt.
func markSent(err error) {
	var wait *Waiting
	var item *ItemError
	if errors.As(err, &wait) {
		wait.Sent = true
	} else if errors.As(err, &item) {
		item.Sent = true
	}
}

// IsItemError reports whether err holds a failure of the local model at one
// item. A cloud call never returns one.
func IsItemError(err error) bool {
	var item *ItemError
	return errors.As(err, &item)
}
