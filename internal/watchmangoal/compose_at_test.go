package watchmangoal

import (
	"context"
	"time"

	"watchtower/internal/db"
)

// composeAt is Compose at a fixed time with no session host.
func composeAt(ctx context.Context, d *db.DB, conv int64, turnID, text string, from int64, retry, withTools bool, now time.Time,
	activity ActivityFunc, logf func(string, ...any)) (system, prompt string, anchor db.ChatAnchor, err error) {
	system, prompt, _, anchor, err = composeWorkbenchAt(ctx, d, conv, turnID, text, from, retry, ownerToolRules(withTools), now, activity, nil, logf)
	return system, prompt, anchor, err
}
