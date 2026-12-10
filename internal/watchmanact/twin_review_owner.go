package watchmanact

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"

	"watchtower/internal/db"
	"watchtower/internal/specreview"
)

// The owner's reviews (spec 2026-12-10-watchman-checkpoints-design §3,
// WATCHMAN-09): a project says, per document type, who approves a design, a
// spec and a plan (review_design, review_spec, review_plan). A review left to
// the owner is parked with no model call, whatever the goal, an instruction or
// a learned rule says — read before the decision (decideReviewDoc), again
// inside the answer's transaction (answer: errReviewIsOwners), and by the
// lease filter while the project is still learning (RunOnce: ownersReview).
// A review already parked stays the owner's when the setting changes back.

// errReviewIsOwners: the answer's transaction found the review left to the
// owner (the setting was switched during the model call); the answer is
// rolled back and the item parked (answer).
var errReviewIsOwners = errors.New("the review is left to the owner")

// ownerApproves is the park reason's plural of each document type.
var ownerApproves = map[specreview.DocType]string{
	specreview.Design: "designs",
	specreview.Spec:   "specs",
	specreview.Plan:   "plans",
}

// ownersReason is the park reason of a review left to the owner.
func ownersReason(kind specreview.DocType) string {
	return "the owner approves " + ownerApproves[kind] + " on this project"
}

// reviewIsOwners: does the project leave this review to the owner? docType is the
// stored doc_type, or ClassifyDoc of the path when it is empty; `other` never is.
func reviewIsOwners(q db.Querier, workbenchID int64, docType, docPath string) (owners bool, kind specreview.DocType, err error) {
	kind = specreview.ClassifyDoc(docType, docPath)
	key, ok := db.WatchmanReviewKeys[string(kind)]
	if !ok {
		return false, kind, nil
	}
	s, err := db.WatchmanEffectiveSettings(q, workbenchID)
	if err != nil {
		return false, kind, fmt.Errorf("reading who approves the %s: %w", kind, err)
	}
	// Read values are listed ones; anything but watchman is the owner's.
	return s.Values[key].Value != "watchman", kind, nil
}

// reviewIsTwins runs between the wait for the review and the model: a review
// left to the owner is parked; one that is not waits queued, its attempt
// returned, while the project is still learning (it was leased as the
// owner's and switched back meanwhile); a setting that cannot be read is a
// failed attempt (the MaxAttempts-th parks). True when the twin decides it.
func (j *job) reviewIsTwins(ctx context.Context) bool {
	owners, kind, err := reviewIsOwners(j.t.d.DB, j.it.WorkbenchID, j.ask.DocType, j.ask.DocPath)
	switch {
	case err != nil:
		j.fail(ctx, err)
		return false
	case owners:
		j.park(ctx, ownersReason(kind))
		return false
	}
	learning, err := j.t.d.DB.WatchmanStillLearning(j.it.WorkbenchID)
	if err != nil {
		// Read as learning, as RunOnce does: never decided on a guess.
		log.Printf("watchman twin: item %d: %v", j.it.ID, err)
	}
	if err != nil || learning {
		j.deferItem()
		return false
	}
	return true
}

// reviewStillTwinsTx re-reads, inside the answer's transaction, whether a
// document review is still the twin's: errReviewIsOwners when the project
// now leaves it to the owner (the kind is kept for the park's reason); a read
// error fails the answer. Other kinds pass.
func (j *job) reviewStillTwinsTx(tx *sql.Tx) error {
	if j.it.Kind != "review_doc" {
		return nil
	}
	owners, kind, err := reviewIsOwners(tx, j.it.WorkbenchID, j.ask.DocType, j.ask.DocPath)
	if err != nil {
		return err
	}
	if owners {
		j.ownersKind = kind
		return errReviewIsOwners
	}
	return nil
}

// readReviewAsk reads a review item's ask for the lease filter (a seam:
// tests make only this read fail).
var readReviewAsk = (*db.DB).GetOwnerAskByID

// ownersReview is the lease filter's way through for a document review of a
// project still learning: true when the project leaves it to the owner (it
// is parked with no model call). An ask or a setting that cannot be read is
// not (the item stays queued, no attempt spent).
func (t *Twin) ownersReview(it db.WatchmanItem) bool {
	if it.Kind != "review_doc" {
		return false
	}
	ask, err := readReviewAsk(t.d.DB, it.RefID)
	if err != nil {
		log.Printf("watchman twin: item %d: %v", it.ID, err)
		return false
	}
	owners, _, err := reviewIsOwners(t.d.DB, it.WorkbenchID, ask.DocType, ask.DocPath)
	if err != nil {
		log.Printf("watchman twin: item %d: %v", it.ID, err)
		return false
	}
	return owners
}
