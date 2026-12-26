package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"watchtower/internal/harness/acpkit"
)

// Approval is a tool call OpenCode wants to make, in the words of the request
// itself: OpenCode also streams a tool_call update, which can say something
// else, and that one is never shown for an answer.
type Approval struct {
	Tool  string
	Title string
	Kind  string
	Input json.RawMessage
	Paths []string
}

// ApproveFunc asks the owner. Only true with a nil error allows the call, and
// only this once.
type ApproveFunc func(ctx context.Context, a Approval) (bool, error)

// approvalWindow is how long the owner has, as long as the chat's own cards
// wait (chat.GateApprovalTimeout). The kit has no limit of its own.
const approvalWindow = 15 * time.Minute

// approvalGate puts OpenCode's permission requests to the owner.
type approvalGate struct {
	ask ApproveFunc
	// window bounds one answer; tests replace it.
	window func(context.Context) (context.Context, context.CancelFunc)
}

func newApprovalGate(ask ApproveFunc) *approvalGate {
	return &approvalGate{ask: ask, window: func(ctx context.Context) (context.Context, context.CancelFunc) {
		return context.WithTimeout(ctx, approvalWindow)
	}}
}

var errUnclearRequest = errors.New("the request does not say what the tool call does")

// Decide implements acpkit.PermissionGate. A request that does not say what it
// is about is refused unasked: nobody can judge it.
func (g *approvalGate) Decide(ctx context.Context, req acpkit.PermissionRequest) (bool, error) {
	if !describes(req) {
		return false, errUnclearRequest
	}
	a := Approval{Tool: req.Name, Title: req.Title, Kind: req.Kind, Input: slices.Clone(req.RawInput)}
	for _, l := range req.Locations {
		a.Paths = append(a.Paths, l.Path)
	}
	ctx, cancel := g.window(ctx)
	defer cancel()
	allow, err := g.ask(ctx, a)
	if err == nil {
		err = ctx.Err() // an answer that came too late is none
	}
	return allow && err == nil, err
}

// describes tells whether req names its tool and has an input. An empty one is
// enough only for a tool that may truly take none.
func describes(req acpkit.PermissionRequest) bool {
	var input map[string]json.RawMessage
	if req.Name == "" && req.Title == "" || len(bytes.TrimSpace(req.RawInput)) == 0 ||
		json.Unmarshal(req.RawInput, &input) != nil || input == nil {
		return false
	}
	return len(input) > 0 || !slices.Contains([]string{"execute", "edit", "delete", "move"}, req.Kind)
}
