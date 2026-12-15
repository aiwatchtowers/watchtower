package orchestrator

import (
	"context"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// The console's hand-over from start_project_session's watchman argument
// (#3058). The goal chat refuses that argument at its scope (goalStart), and
// the console, the only chat it was for, was removed: a hand-over goes
// through the session strip's Watchman button. These answer a start that
// asks for one anyway with a refusal, so it starts nothing.

// RefusedHandOverMoved is the refusal code of a hand-over asked of a chat.
const RefusedHandOverMoved = "hand_over_moved"

// Refusal is a write the tool refused with a code the chat acts on: the
// failed action row carries it as its result (tools.ResultError), Line as its
// error.
type Refusal struct {
	Code string `json:"refused"`
	Open string `json:"open,omitempty"`
	Line string `json:"line"`
}

func (r *Refusal) Error() string      { return r.Line }
func (r *Refusal) FailureResult() any { return r }

// handOverMoved is the refusal of a hand-over asked of a chat.
var handOverMoved = &Refusal{Code: RefusedHandOverMoved,
	Line: "Hand a session over with the Watchman button on its strip"}

func trimCriteria(c []string) []string {
	out := make([]string, 0, len(c))
	for _, s := range c {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// handOverReady refuses a start's hand-over before anything starts.
func handOverReady(db.Querier, int64) (string, error) { return "", handOverMoved }

// handOverSession refuses the hand-over of a started session.
func handOverSession(context.Context, *db.DB, ToolDeps, tools.Call, int64, string, []string, *string) (string, error) {
	return "", handOverMoved
}
