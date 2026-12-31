package inboxsetup

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
)

// Reasons the owner reads under the field, for what Reason logs.
const (
	ReasonWords = "your words could not be read"
	ReasonData  = "Watchtower's data could not be read"
)

// Reason is line, a plain sentence for the owner, in the place of err, which
// goes to the log. err stays in the chain: a database key failure has a
// sentence of its own.
func Reason(line string, err error) error {
	logBehind(line, err)
	return reason{line, err}
}

type reason struct {
	line string
	err  error
}

func (r reason) Error() string { return r.line }
func (r reason) Unwrap() error { return r.err }

// noDraft is ErrNoDraft, with why in the log.
func noDraft(err error) error {
	logBehind(ErrNoDraft.Error(), err)
	return ErrNoDraft
}

// logBehind logs err. A JSON error quotes what it could not read, which is the
// owner's words or the AI's answer, so only its place is logged.
func logBehind(line string, err error) {
	detail := err.Error()
	var syntax *json.SyntaxError
	var shape *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntax):
		detail = fmt.Sprintf("JSON syntax error at byte %d", syntax.Offset)
	case errors.As(err, &shape):
		detail = fmt.Sprintf("JSON value of the wrong type at byte %d", shape.Offset)
	}
	log.Printf("inbox setup draft: %s: %s", line, detail)
}
