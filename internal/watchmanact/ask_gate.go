package watchmanact

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"

	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// AskGateDeps is what AskParkedForCheckin reads with. Parked is the twin's
// light label (LabelParked); nil parks every ask.
type AskGateDeps struct {
	DB     *db.DB
	Parked func(ctx context.Context, text string) (bool, string, error)
}

// AskParkedForCheckin reports whether ask askID, or answer to it (the
// check-in's own words, "" = none), is the owner's, and why: what the twin
// would park, a check-in cannot answer either. In the twin's order: what it
// already parked, a hard limit in the ask, the light label of the ask and then
// of the ask with the answer (one that fails, times out or is not wired
// parks), a review the project leaves to the owner, the contract fact. The
// limits and the first label read every option and checklist item, chosen or
// not; the answer's own hard limits are checkAskContent's (orchestrator). It
// calls a model: never inside a transaction. An error is no verdict.
func AskParkedForCheckin(ctx context.Context, deps AskGateDeps, askID int64, answer string) (reason string, parked bool, err error) {
	ask, err := deps.DB.GetOwnerAskByID(askID)
	if err != nil {
		return "", false, fmt.Errorf("reading ask #%d: %w", askID, err)
	}
	var p asks.Payload
	if err := json.Unmarshal([]byte(ask.Payload), &p); err != nil {
		return "", false, fmt.Errorf("ask #%d: its payload cannot be read: %w", askID, err)
	}
	if reason, parked, err = twinParkedAsk(ctx, deps.DB, askID); err != nil || parked {
		return reason, parked, err
	}
	parts := askParts(p)
	for _, text := range append([]string{AskCheckText(ask.Title, ask.Summary, p)}, parts...) {
		if l, hit := watchman.AskParkedBy(text); hit {
			return askLimitReason(l), true, nil
		}
	}
	situation := watchman.AskSituation(ask.Title, ask.Summary, ask.Changes, p.Questions)
	for _, c := range p.Checklist {
		situation += "\n- " + itemText(c)
	}
	for _, f := range p.Focus {
		situation += "\n" + f.Text
	}
	situation = watchman.Redact(situation)
	if reason, parked, err = labelParksAsk(ctx, deps, situation); err != nil || parked {
		return reason, parked, err
	}
	if strings.TrimSpace(answer) != "" {
		if reason, parked, err = labelParksAsk(ctx, deps, situation+"\n"+watchman.Redact(answer)); err != nil || parked {
			return reason, parked, err
		}
	}
	if ask.Kind == asks.KindReview {
		owners, kind, err := reviewIsOwners(deps.DB, ask.WorkbenchID, ask.DocType, ask.DocPath)
		if err != nil {
			return "", false, fmt.Errorf("ask #%d: reading who reviews its document: %w", askID, err)
		}
		if owners {
			return ownersReason(kind), true, nil
		}
	}
	return askNamesContract(ctx, deps.DB, *ask, p)
}

// twinParkedAsk is the twin's own park of the ask, if its newest item on it
// is parked for the owner.
func twinParkedAsk(ctx context.Context, d *db.DB, askID int64) (string, bool, error) {
	var outcome, reason string
	err := d.QueryRowContext(ctx, `SELECT outcome, park_reason FROM watchman_items
		WHERE ref_kind = 'ask' AND ref_id = ? ORDER BY id DESC LIMIT 1`, askID).Scan(&outcome, &reason)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", false, fmt.Errorf("ask #%d: reading what the twin decided: %w", askID, err)
	}
	if outcome != OutcomeParked {
		return "", false, nil
	}
	if reason == "" {
		reason = "Watchman already left it to the owner"
	}
	return reason, true, nil
}

// labelParksAsk is job.labelParks without a job: the caller's end is an
// error, any other failure of the label parks.
func labelParksAsk(ctx context.Context, deps AskGateDeps, text string) (string, bool, error) {
	if deps.Parked == nil {
		return reasonLabelFailed, true, nil
	}
	lctx, cancel := context.WithTimeout(ctx, labelTimeout)
	defer cancel()
	parked, reason, err := deps.Parked(lctx, text)
	switch {
	case ctx.Err() != nil:
		return "", false, ctx.Err()
	case err != nil, lctx.Err() != nil:
		return reasonLabelFailed, true, nil
	}
	return reason, parked, nil
}

// askNamesContract is AskLeftToOwner's check with the checklist read too.
func askNamesContract(ctx context.Context, d *db.DB, ask db.OwnerAsk, p asks.Payload) (string, bool, error) {
	dir, err := sessionInventoryDir(ctx, d, ask.WorkbenchID, ask.SessionID.Int64)
	unresolved := errors.Is(err, errDocFolderUnresolved)
	if unresolved {
		log.Printf("watchman: ask #%d: its session's folder cannot be read", ask.ID)
	} else if err != nil {
		return "", false, fmt.Errorf("ask #%d: reading its session's folder: %w", ask.ID, err)
	}
	lines := []string{askFactText(ask, p)}
	for _, c := range p.Checklist {
		lines = append(lines, c.Text, c.Hint)
	}
	if askFact(dir, !unresolved, strings.Join(lines, "\n")) == "" {
		return "", false, nil
	}
	return "it touches a behavior contract", true, nil
}

// askParts is each option and checklist item of p as one text, its halves
// joined by a space so a limit split between them is still read.
func askParts(p asks.Payload) (parts []string) {
	for _, q := range p.Questions {
		for _, o := range q.Options {
			parts = append(parts, strings.TrimSpace(o.Label+" "+o.Description))
		}
	}
	for _, c := range p.Checklist {
		parts = append(parts, itemText(c))
	}
	return parts
}

func itemText(c asks.ChecklistItem) string { return strings.TrimSpace(c.Text + " " + c.Hint) }
