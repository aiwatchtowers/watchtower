package watchmangoal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"watchtower/internal/db"
)

// StartDraftRequest asks for the goal a session that does not exist yet would
// be handed over with.
type StartDraftRequest struct {
	WorkbenchID, TargetID int64
	Text                  string // only without a target
	// Redraft is the owner's tap on a reached goal: draft a new one from the
	// target's text. A goal not reached yet is answered as it is.
	Redraft bool
}

// StartDraft is what the start form is filled with. Revision is the target's
// goal's, 0 = it has none.
type StartDraft struct {
	Goal     string
	Criteria []string
	Revision int
	// Stored: the target's own goal, no model was asked. Reached: that goal
	// is reached and waits for Redraft, so Goal and Criteria are empty.
	// Clipped: the model read only the first part of the text.
	Stored, Reached, Clipped bool
}

// DraftFunc drafts a goal and criteria from src: Draft with its generator.
type DraftFunc func(ctx context.Context, src DraftSource) (goal string, criteria []string, err error)

// DraftForStart answers the target's stored goal, or drafts one from the
// target's text or from the typed Text. It writes nothing, and no transaction
// is open while draft runs. A workbench or target that is missing, or a target
// on another board, is sql.ErrNoRows (wrapped).
func DraftForStart(ctx context.Context, d *db.DB, draft DraftFunc, r StartDraftRequest) (StartDraft, error) {
	res, src, err := readStartDraft(ctx, d, r)
	if err != nil {
		return StartDraft{}, err
	}
	if res.Stored || res.Reached {
		return res, nil
	}
	res.Clipped = src.clipped()
	if res.Goal, res.Criteria, err = draft(ctx, src); err != nil {
		return StartDraft{}, err
	}
	return res, nil
}

// readStartDraft reads, in one snapshot, the answer that needs no model
// (Stored or Reached), or else the goal's revision and the source to draft
// from.
func readStartDraft(ctx context.Context, d *db.DB, r StartDraftRequest) (StartDraft, DraftSource, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return StartDraft{}, DraftSource{}, fmt.Errorf("reading what to draft from: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := onBoard(tx, r.WorkbenchID, r.TargetID); err != nil {
		return StartDraft{}, DraftSource{}, err
	}
	if r.TargetID == 0 {
		if strings.TrimSpace(r.Text) == "" {
			return StartDraft{}, DraftSource{}, errors.New("nothing to draft from: the text is empty")
		}
		return StartDraft{}, typedDraftSource(r.Text), nil
	}
	g, err := GetTx(ctx, tx, r.TargetID)
	switch {
	case errors.Is(err, sql.ErrNoRows): // no goal: g.Revision is 0
	case err != nil:
		return StartDraft{}, DraftSource{}, err
	case g.ReachedAt == nil:
		res := StartDraft{Goal: g.Goal, Revision: g.Revision, Stored: true}
		for _, c := range g.Criteria {
			res.Criteria = append(res.Criteria, c.Text)
		}
		return res, DraftSource{}, nil
	case !r.Redraft:
		return StartDraft{Revision: g.Revision, Reached: true}, DraftSource{}, nil
	}
	src, err := targetDraftSource(ctx, tx, r.TargetID)
	return StartDraft{Revision: g.Revision}, src, err
}
