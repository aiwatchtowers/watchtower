package sessionstart

import (
	"context"
	"strconv"

	"watchtower/internal/harness"
)

// PrepareSession writes the files agent's session needs before its process
// starts (harness.SessionPreparer) and returns the environment entries that
// go with them; nothing for an agent that needs none, and for a shell. Both
// launch paths go through it, so a row's files are the same whoever starts
// it. in's MCPArgs are filled here: the workbench's server.
func PrepareSession(ctx context.Context, agent string, in harness.PrepareInput, workbenchID int64) ([]string, error) {
	h, err := harness.Lookup(harness.ID(agent))
	if err != nil {
		return nil, nil //nolint:nilerr // a shell; Launch has refused an unknown agent
	}
	p, ok := harness.As[harness.SessionPreparer](h)
	if !ok {
		return nil, nil
	}
	in.MCPArgs = []string{"mcp", "--workbench", strconv.FormatInt(workbenchID, 10), "--agent", agent}
	return p.PrepareSession(ctx, in) //nolint:wrapcheck // the module's own sentence
}
