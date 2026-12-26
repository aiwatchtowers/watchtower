package ollama

import (
	"errors"
	"net"
	"syscall"

	"watchtower/internal/providers"
)

// Answer is what a question about a model on this Mac came to. Only
// AnswerRefused and AnswerNoModel say that the server or the model is missing.
type Answer string

const (
	AnswerUnknown   Answer = ""          // no check said anything
	AnswerReady     Answer = "ready"     // the model runs on this Mac
	AnswerRefused   Answer = "refused"   // nothing listens at the address
	AnswerNoModel   Answer = "no_model"  // the server says that it has no such model
	AnswerLate      Answer = "late"      // no answer in time
	AnswerInvalid   Answer = "invalid"   // an answer that cannot be used, or a broken connection
	AnswerElsewhere Answer = "elsewhere" // the server or the model is not on this Mac
)

// errElsewhere is a loopback name that leads to another machine.
var errElsewhere = errors.New("not on this Mac")

// checkError is the error of a check in this package. AnswerFrom reads an
// answer only from it: any other error was not found out by asking a server.
type checkError struct{ error }

func (e checkError) Unwrap() error { return e.error }

func checked(err error) error {
	if err == nil {
		return nil
	}
	return checkError{err}
}

// AnswerFrom is the answer in the result of CheckOnThisMac, CheckLocal,
// CheckLoaded or Look for a named model. Do not pass it the result of a Look
// without a model: that would read as AnswerNoModel. AnswerNoModel needs a model
// list that was read (Reachable) and the server's word that it has no such model. A zero State without an error is an address
// elsewhere, which gets no request.
func AnswerFrom(st State, err error) Answer {
	var failed checkError
	switch {
	case errors.As(err, &failed):
		answer := AnswerOf(failed)
		if answer == AnswerRefused && (st.Reachable || st.OnThisMac) {
			return AnswerInvalid // it answered a moment ago (CheckLocal then drops Reachable): a break, not yet a stopped server
		}
		return answer
	case err != nil:
		return AnswerUnknown
	case st.OnThisMac:
		return AnswerReady
	case st.Reachable && !st.Installed:
		return AnswerNoModel
	}
	return AnswerElsewhere
}

// AnswerOf is the answer in the error of a call that failed after it was sent.
func AnswerOf(err error) Answer {
	var netErr net.Error
	var failure *providers.Failure
	switch {
	case errors.Is(err, errElsewhere):
		return AnswerElsewhere
	case errors.Is(err, syscall.ECONNREFUSED):
		return AnswerRefused
	case errors.As(err, &netErr) && netErr.Timeout(): // context.DeadlineExceeded is one too
		return AnswerLate
	case errors.As(err, &failure) && failure.Category == providers.Model:
		return AnswerNoModel
	}
	return AnswerInvalid
}
