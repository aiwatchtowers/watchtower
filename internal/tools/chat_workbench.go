package tools

import (
	"context"

	"watchtower/internal/db"
)

// ResolveChatWorkbench is the workbench a chat works on, from its context
// (db.ResolveChatWorkbench, where the rule lives: the agent browser's chat
// switch reads it too); 0 = none.
func ResolveChatWorkbench(_ context.Context, d *db.DB, contextType, contextID string, hint int64) (int64, error) {
	return d.ResolveChatWorkbench(contextType, contextID, hint) //nolint:wrapcheck // db's message names the row
}
