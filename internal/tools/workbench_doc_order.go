package tools

import (
	"fmt"
	"slices"

	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/specreview"
)

// docOrder is the order a session files its documents in, each one only after
// the one before it is approved (spec 2026-12-10-watchman-checkpoints §4).
// Any other type holds nothing and is held by nothing.
var docOrder = []specreview.DocType{specreview.Design, specreview.Spec, specreview.Plan}

// docAfterEarlier refuses a document out of order: one whose earlier document
// is in review or was sent back, or one filed beside a later document still in
// review. superseding is the ask this filing replaces (previous_ask_id; 0 =
// none): it does not count as open. q is the db, or the insert's transaction.
func docAfterEarlier(q db.Querier, sessionID int64, docType specreview.DocType, superseding int64) error {
	place := docPlace(docType)
	if place < 0 {
		return nil
	}
	list, err := db.SessionDocAsks(q, sessionID)
	if err != nil {
		return err
	}
	for i := range list {
		list[i].DocType = string(specreview.ClassifyDoc(list[i].DocType, list[i].DocPath))
		// The insert withdraws it; a revision may only keep its place or move
		// earlier (a spec round that becomes a design), never later.
		if list[i].ID == superseding && list[i].Status == "open" && docPlace(specreview.DocType(list[i].DocType)) >= place {
			list[i].Status = "withdrawn"
		}
	}
	deciding := decidingDocAsks(list)
	for _, earlier := range docOrder[:place] {
		for _, a := range deciding {
			if a.DocType != string(earlier) {
				continue
			}
			if err := docHolds(a, docType); err != nil {
				return err
			}
		}
	}
	for _, a := range list {
		if a.Status == "open" && docPlace(specreview.DocType(a.DocType)) > place {
			return &ValidationError{Msg: fmt.Sprintf("doc_type: the %[1]s in ask #%[2]d is still in review — withdraw it, "+
				"file the %[3]s, and file the %[1]s again after the %[3]s is approved", a.DocType, a.ID, docType)}
		}
	}
	return nil
}

// docPlace is docType's place in docOrder; -1 = not in it.
func docPlace(docType specreview.DocType) int { return slices.Index(docOrder, docType) }

// docHolds refuses next while a, the deciding ask of an earlier document, is
// open or was answered with changes. An approval and a dismissal (no verdict)
// let next through; an answer that does not decode is an error, not a pass.
func docHolds(a db.SessionDocAsk, next specreview.DocType) error {
	if a.Status == "open" {
		after := "it is approved"
		if a.DocType == string(specreview.Spec) {
			after = "the owner approves the spec"
		}
		return &ValidationError{Msg: fmt.Sprintf("doc_type: the %s in ask #%d is not answered yet — file the %s for review after %s",
			a.DocType, a.ID, next, after)}
	}
	answer, err := asks.ParseAnswer([]byte(a.Answer))
	if err != nil {
		// Ids only (FILES-01): the decode error may quote the answer.
		return fmt.Errorf("the answer on ask #%d does not decode (%T)", a.ID, err)
	}
	if answer.Verdict != asks.VerdictChanges {
		return nil
	}
	return &ValidationError{Msg: fmt.Sprintf("doc_type: the %s in ask #%d was sent back — file its next round, and the %s after that is approved",
		a.DocType, a.ID, next)}
}

// decidingDocAsks groups list (oldest first) into documents — asks with the
// same folder and doc_path or linked by previous_ask_id, transitively — and
// returns each document's newest ask that is not withdrawn, oldest first.
// An ask outside docOrder (other) is never one: it neither joins a document
// by its path nor decides one, so an unrelated review of the spec's file
// cannot stand in for the spec.
func decidingDocAsks(list []db.SessionDocAsk) []db.SessionDocAsk {
	// A union-find over the asks' ids and paths: next leads to the document's root key.
	next := map[string]string{}
	root := func(key string) string {
		for next[key] != "" {
			key = next[key]
		}
		return key
	}
	join := func(a, b string) {
		if a, b = root(a), root(b); a != b {
			next[a] = b
		}
	}
	askKey := func(id int64) string { return fmt.Sprintf("ask:%d", id) }
	list = slices.DeleteFunc(slices.Clone(list), func(a db.SessionDocAsk) bool {
		return docPlace(specreview.DocType(a.DocType)) < 0
	})
	for _, a := range list {
		join(askKey(a.ID), fmt.Sprintf("path:%d:%s", a.DocFolderID, a.DocPath))
		if a.PreviousAskID != 0 {
			join(askKey(a.ID), askKey(a.PreviousAskID))
		}
	}
	newest := map[string]int64{}
	for _, a := range list {
		if a.Status != "withdrawn" {
			newest[root(askKey(a.ID))] = a.ID
		}
	}
	var out []db.SessionDocAsk
	for _, a := range list {
		if newest[root(askKey(a.ID))] == a.ID {
			out = append(out, a)
		}
	}
	return out
}
