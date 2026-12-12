package watchmanact

import (
	"context"
	"database/sql"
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
// after the label call before the model (decide: reviewLeftToOwner), inside
// the answer's transaction (answer: reviewIsOwnersError), and by the lease
// filter while the project is still learning (RunOnce: ownersReview).
// A review already parked stays the owner's when the setting changes back.

// reviewIsOwnersError: the answer's transaction found the review of kind left
// to the owner (the setting was switched during the model call); the answer
// is rolled back and the item parked with ownersReason(kind) (answer).
type reviewIsOwnersError struct{ kind specreview.DocType }

func (e *reviewIsOwnersError) Error() string { return "the owner approves the " + string(e.kind) }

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
	learning, err := stillLearning(j.t.d.DB, j.it.WorkbenchID)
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

// stillLearning reads whether a workbench is still learning for
// reviewIsTwins (a seam: tests make only this read fail).
var stillLearning = (*db.DB).WatchmanStillLearning

// reviewLeftToOwner re-reads, between the label call and the model, whether
// a document review is now left to the owner (switched while the label call
// ran, spec C9): it parks it, or fails the attempt when the setting cannot be
// read. True when the item was handled; other kinds are never.
func (j *job) reviewLeftToOwner(ctx context.Context) bool {
	if j.it.Kind != "review_doc" {
		return false
	}
	owners, kind, err := reviewIsOwners(j.t.d.DB, j.it.WorkbenchID, j.ask.DocType, j.ask.DocPath)
	switch {
	case err != nil:
		j.fail(ctx, err)
		return true
	case owners:
		j.park(ctx, ownersReason(kind))
		return true
	}
	return false
}

// reviewStillTwinsTx re-reads, inside the answer's transaction, whether a
// document review is still the twin's: a *reviewIsOwnersError when the
// project now leaves it to the owner; a read error fails the answer. Other
// kinds pass.
func (j *job) reviewStillTwinsTx(tx *sql.Tx) error {
	if j.it.Kind != "review_doc" {
		return nil
	}
	owners, kind, err := reviewIsOwners(tx, j.it.WorkbenchID, j.ask.DocType, j.ask.DocPath)
	if err != nil {
		return err
	}
	if owners {
		return &reviewIsOwnersError{kind: kind}
	}
	return nil
}

// readLeaseAsk reads an ask-bound item's ask for the lease filter, once per
// probe and without its document snapshot (a seam: tests count it and make
// it fail).
var readLeaseAsk = (*db.DB).GetOwnerAskMetaByID

// ownersReview is the lease filter's way through for a document review of a
// project still learning: true when the project leaves it to the owner (it
// is parked with no model call). ask and err are the filter's one read of
// the ask; an ask or a setting that cannot be read is not (the item stays
// queued, no attempt spent).
func (t *Twin) ownersReview(it db.WatchmanItem, ask *db.OwnerAsk, err error) bool {
	if it.Kind != "review_doc" || err != nil {
		return false
	}
	owners, _, err := reviewIsOwners(t.d.DB, it.WorkbenchID, ask.DocType, ask.DocPath)
	if err != nil {
		log.Printf("watchman twin: item %d: %v", it.ID, err)
		return false
	}
	return owners
}
