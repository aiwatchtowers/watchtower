package watchmanact

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"watchtower/internal/db"
)

// MergedHeads are the heads approved and merged for the target sessionID was
// started for, or an error saying why the session's work does not stand
// merged: no target, a target not done, or no merge item whose last one
// landed (spec 2026-12-29-watchman-manager D17, §4.6). A session whose work
// never went through a merge item is the owner's to close.
func MergedHeads(ctx context.Context, d *db.DB, sessionID int64) ([]string, error) {
	targetID, err := d.SessionTicket(sessionID)
	if err != nil {
		return nil, err //nolint:wrapcheck // names the session
	}
	if targetID == 0 {
		return nil, errors.New("it has no target whose merge could be checked")
	}
	target, err := d.GetTargetByID(int(targetID))
	if err != nil {
		return nil, err //nolint:wrapcheck // names the target
	}
	if target.Status != "done" {
		return nil, fmt.Errorf("its target #%d is %s, not done", targetID, target.Status)
	}
	merges, err := d.WatchmanTargetMerges(ctx, targetID)
	if err != nil {
		return nil, err //nolint:wrapcheck // names the target
	}
	if len(merges) == 0 || merges[len(merges)-1].Outcome != OutcomeMerged {
		return nil, fmt.Errorf("the work of its target #%d is not merged", targetID)
	}
	var heads []string
	for _, m := range merges {
		if h := strings.TrimSpace(m.ApprovedHead); m.Outcome == OutcomeMerged && h != "" {
			heads = append(heads, h)
		}
	}
	return heads, nil
}
