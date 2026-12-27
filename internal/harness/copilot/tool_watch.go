package copilot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"sync"

	"watchtower/internal/ai"
	"watchtower/internal/digest"
	"watchtower/internal/harness/acpkit"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// ErrToolRefused is in the error of a call that ended because Copilot was
// not let do something.
var ErrToolRefused = errors.New("tool_refused")

// Copilot's own notices, which it sends as a part of the answer (captures
// permission/reject.jsonl and unknown-tool.jsonl).
const (
	cancelledNotice   = "Info: Operation cancelled by user"
	unknownToolNotice = `Info: Unknown tool name in the tool allowlist: "%s"`
)

// toolWatch refuses every permission request of a turn and passes its answer
// on. Copilot ends the turn at a refusal as if it were done, so the call
// fails then: what it said until there is no answer.
//
// A request names no server, and its title is the server's own choice, so
// there is nothing a gate could trust.
//
// v1 limit: the kit passes no tool step on before its first status update, so
// a call without tools is ended there or at the turn's end, not when Copilot
// announces the step. One that stays pending ends with the call's deadline.
type toolWatch struct {
	tools   string // the name in --available-tools
	mounted bool   // our server has it

	shown, cut bool // for pass alone

	mu      sync.Mutex
	failed  error
	noTools bool // failed is acpkit.ErrToolsNotStarted
}

var _ acpkit.PermissionGate = (*toolWatch)(nil)

// Decide implements acpkit.PermissionGate.
func (w *toolWatch) Decide(context.Context, acpkit.PermissionRequest) (bool, error) {
	w.refuse("it asked for a permission that Watchtower does not give")
	return false, nil
}

func (w *toolWatch) refuse(why string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.failed == nil {
		err := fmt.Errorf("Copilot stopped before the end of its answer (%w): %s. Try again", ErrToolRefused, why) //nolint:staticcheck // ST1005: starts with the product name
		w.failed = failure(providers.InvalidOutput, err)
	}
}

// missingTools handles Copilot's notice that it does not know the name in
// --available-tools. Without our server nothing has the name and the notice is
// expected. With it, the answer would come without our tools. Copilot waits for
// a slow server without the notice (seen with 5 s); one that exits at once gives
// no notice either, which is why turn looks for the ready file too.
func (w *toolWatch) missingTools() {
	if w.mounted {
		w.toolsNotStarted()
	}
}

// toolsNotStarted fails the call: its tools were never there.
func (w *toolWatch) toolsNotStarted() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.failed == nil {
		w.noTools = true
		w.failed = toolsFailure(acpkit.ErrToolsNotStarted)
	}
}

// toolsFailure is why an answer does not count: Watchtower's tools were not
// there for it, so it may rest on a part of what it was to read. err is
// ToolServerAlive's; one that is neither of the two is a check that could not
// be made, and then nobody knows. It is an outage, so the item the call was
// made for is not charged.
func toolsFailure(err error) error {
	var cause error
	switch {
	case err == nil:
		return nil
	case errors.Is(err, acpkit.ErrToolsNotStarted):
		cause = logredact.Errorf("Watchtower's tools did not start in Copilot (%w). Try again", acpkit.ErrToolsNotStarted)
	case errors.Is(err, acpkit.ErrToolsStopped):
		cause = logredact.Errorf("Watchtower's tools stopped during the answer (%w). Try again", acpkit.ErrToolsStopped)
	default:
		var at *fs.PathError
		if errors.As(err, &at) {
			err = at.Err // without the path
		}
		cause = logredact.Errorf("Watchtower could not check that its tools were there to the end of the answer. Try again. The check said: %s", logredact.Text(err.Error()))
	}
	return failure(providers.Transport, digest.WithCause(cause, digest.ErrAICall))
}

// stop tells whether the turn must end now. Not at a refusal with our server
// mounted: Copilot ends that turn itself, after our answer went out.
func (w *toolWatch) stop() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.failed != nil && (w.noTools || !w.mounted)
}

// err is why the call fails whatever its answer; nil while all is well.
func (w *toolWatch) err() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.failed
}

// pass is c as the caller sees it: without Copilot's notices, and with our
// tools named as the other providers name them.
func (w *toolWatch) pass(c ai.StreamChunk) (_ ai.StreamChunk, show bool) {
	switch strings.TrimSpace(c.Text) {
	case cancelledNotice: // also after a request that never reached the gate
		w.refuse("it asked for a permission that Watchtower does not give")
		return c, false
	case fmt.Sprintf(unknownToolNotice, w.tools):
		w.missingTools()
		w.cut = true
		return c, false
	}
	if (c.Tool != nil || c.ToolBoundary) && !w.mounted {
		w.refuse("it used a tool in a call that has none")
	}
	if c.Tool != nil {
		if tool, ours := strings.CutPrefix(c.Tool.Name, w.tools+"-"); ours {
			named := *c.Tool
			named.Name = "mcp__watchtower__" + tool
			c.Tool = &named
		}
	}
	if c.Text != "" && !w.shown {
		if w.cut { // the kit parts it from the notice
			c.Text = strings.TrimPrefix(c.Text, "\n\n")
		}
		w.shown = true
	}
	return c, true
}
