package agentloop

import (
	"context"
	"errors"
	"fmt"

	"watchtower/internal/harness/localserver"
	"watchtower/internal/tools"
)

// errModelLeftThisMac ends a turn that has read raw text of a kept source when
// its model can no longer be shown to run on this Mac: the next request would
// carry that text elsewhere.
var errModelLeftThisMac = errors.New("the model is no longer confirmed to run on this Mac, so the turn stopped before raw text left it")

// localTurn is what one run knows about its model: binding is the client's,
// with LocalModel as the last check found it, and readRaw says that a tool was
// read as a local model, so the conversation may hold raw text from then on. It
// is set from the start when the caller marked the turn as one that must stay on
// this Mac (localserver.WithCallOptions): its user message may hold such text.
type localTurn struct {
	binding tools.Binding
	readRaw bool
}

// beforeRequest checks the model right before a model request (a cloud model
// can appear under the same name at any time) and returns the context to send
// it with. With no source kept on this Mac, and none read as a local model
// earlier in the turn, it does nothing: the request goes out as it always did.
func (c *Client) beforeRequest(ctx context.Context, turn *localTurn) (context.Context, error) {
	turn.binding.LocalModel = false
	var hidden []string
	if c.hidden != nil {
		hidden = c.hidden()
	}
	if !turn.readRaw && len(hidden) == 0 {
		return ctx, nil
	}
	st, err := localserver.Registered().CheckOnThisMac(ctx, c.baseURL, c.model)
	if err != nil || !st.OnThisMac {
		if turn.readRaw {
			if err != nil {
				return nil, fmt.Errorf("%w: %w", errModelLeftThisMac, err)
			}
			return nil, errModelLeftThisMac
		}
		if err := tools.RefuseKept(c.opts.RawInput, hidden); err != nil {
			return nil, err
		}
		return ctx, nil // a model elsewhere: the registry hides the text from it
	}
	turn.binding.LocalModel = true
	// Without options the request could go through a proxy, or to a peer that
	// is not this Mac (the module's Do).
	return localserver.WithCallOptions(ctx, localserver.CallOptions{}), nil
}
