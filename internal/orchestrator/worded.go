package orchestrator

import (
	"errors"
	"fmt"
	"log"
	"strings"

	"watchtower/internal/logredact"
	"watchtower/internal/tools"
	"watchtower/internal/watchmanact"
)

// worded is an error with the words a result line says in its place: a line
// reaches the phone and never carries an error's own text (a path, git's
// words). Error is the whole text, as before.
type worded struct {
	words string
	err   error
}

func (w *worded) Error() string { return w.err.Error() }
func (w *worded) Unwrap() error { return w.err }

// inWords is err, said as words in a line.
func inWords(words string, err error) error { return &worded{words: words, err: err} }

// wordedf is fmt.Errorf whose line has each wrapped error's words. Every other
// argument is the caller's own: an id or a fixed phrase.
func wordedf(format string, args ...any) error {
	said := make([]any, len(args))
	for i, a := range args {
		said[i] = a
		if err, ok := a.(error); ok {
			said[i] = lineWords(err)
		}
	}
	return inWords(fmt.Sprintf(strings.ReplaceAll(format, "%w", "%s"), said...), fmt.Errorf(format, args...))
}

// lineWords is what a result line says of err: its words, a refusal's own
// sentence, or that the log has it.
func lineWords(err error) string {
	var w *worded
	if errors.As(err, &w) {
		return w.words
	}
	var refused *tools.ValidationError
	if errors.As(err, &refused) {
		return refused.Msg
	}
	var held watchmanact.CheckinRefusal
	if errors.As(err, &held) {
		return held.Error()
	}
	return "it failed; the log has the error"
}

// appliedLine is the line of tool's write on session id that made an effect and
// went no further because of err, which only the log has, redacted (FILES-01).
func appliedLine(tool string, id int64, err error) string {
	log.Printf("orchestrator: %s: #%d: %v", tool, id, logredact.Errorf("%s", logredact.Text(err.Error())))
	return lineWords(err)
}
