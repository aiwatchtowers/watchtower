package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// The sessions whose owner's lines a review before a merge reads, and the merge
// itself (spec 2026-12-31-watchman-sub-sessions-view, Part 4 "The merge").

// MergeSetOf is a branch: of session SessionID (0 = none), of the targets that
// carry it (UmbrellaTargets, none for a task's branch), or both. RunnerID is
// another session of it, the one that runs its merge (0 = none).
type MergeSetOf struct {
	WorkbenchID, SessionID, RunnerID int64
	UmbrellaTargets                  []int64
	Branch                           string
}

// WatchmanMergeSet lists the sessions whose work lands with the branch of, by
// id, finished, closed, deleted and deleting ones too: its session and the one
// that runs the merge; every session on a target that carries it or under one,
// whatever goal it has; the sessions started to fix or merge the branch; the
// covered ones that worked on it (branchWorkers), related or not; the helpers
// whose approved work waits for one of these; and of each of them its
// sub-sessions, the whole chain of its restarts (restartChains), and the
// sessions above it that worked on the branch too, with theirs (mergeSetAbove).
// A deleted one is known by its saved row.
func WatchmanMergeSet(ctx context.Context, db *DB, of MergeSetOf) ([]int64, error) {
	ids, err := db.watchmanMergeSet(ctx, of)
	if err != nil {
		return nil, fmt.Errorf("listing the sessions of branch %s: %w", of.Branch, err)
	}
	return ids, nil
}

func (db *DB) watchmanMergeSet(ctx context.Context, of MergeSetOf) ([]int64, error) {
	places, err := db.mergeSetPlaces(ctx, of.WorkbenchID)
	if err != nil {
		return nil, err
	}
	// links are from a session to one that is in the set when it is.
	links := map[int64][]int64{}
	for id, p := range places {
		links[p.parent] = append(links[p.parent], id)
	}
	chains, err := db.restartChains(ctx)
	if err != nil {
		return nil, err
	}
	for id, chain := range chains {
		links[id] = append(links[id], chain...)
	}
	workers, err := db.branchWorkers(ctx, of)
	if err != nil {
		return nil, err
	}
	if workers != nil { // else the branch tells nothing
		for id := range places {
			links[id] = append(links[id], mergeSetAbove(id, places, chains, workers)...)
		}
	}
	waiting, err := db.WaitingHelperMerges(ctx)
	if err != nil {
		return nil, err
	}
	for _, it := range waiting {
		if mark, ok := ReadHelperMergeWaits(it.Error); ok && it.WorkbenchID == of.WorkbenchID {
			links[mark.Parent] = append(links[mark.Parent], it.SessionID)
		}
	}

	todo := []int64{of.SessionID, of.RunnerID}
	if len(workers) > 0 {
		covered, err := ownerPairs(ctx, db, ownerSinceCTE("")+` SELECT DISTINCT id, 0 FROM covered`)
		if err != nil {
			return nil, err
		}
		for _, c := range covered {
			if workers[c[0]] {
				todo = append(todo, c[0])
			}
		}
	}
	if of.Branch != "" {
		fixes, err := ownerPairs(ctx, db, `SELECT s.session_id, 0 FROM watchman_starts s JOIN watchman_items i ON i.id = s.item_id
			WHERE s.cause = '`+WatchmanStartFix+`' AND s.session_id <> 0 AND i.kind = 'merge' AND i.workbench_id = ? AND TRIM(i.question) = ?`,
			of.WorkbenchID, of.Branch)
		if err != nil {
			return nil, err
		}
		for _, f := range fixes {
			todo = append(todo, f[0])
		}
	}
	if len(of.UmbrellaTargets) > 0 {
		parents, err := ownerLinks(ctx, db, `SELECT id, COALESCE(parent_id, 0) FROM targets`)
		if err != nil {
			return nil, err
		}
		for id, p := range places {
			if slices.ContainsFunc(of.UmbrellaTargets, func(u int64) bool { return p.onUmbrella(u, parents) }) {
				todo = append(todo, id)
			}
		}
	}
	// A session of which nothing is left still leads to the others.
	in := map[int64]bool{0: true}
	for len(todo) > 0 {
		id := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if !in[id] {
			in[id] = true
			todo = append(todo, links[id]...)
		}
	}
	maps.DeleteFunc(in, func(id int64, _ bool) bool {
		_, known := places[id]
		return !known
	})
	return slices.Sorted(maps.Keys(in)), nil
}

// restartChains is, for each session that was restarted or is a restart, all the
// sessions of its chain, itself too. What is known of one of them holds for all: a
// restart takes the rows of the worktree along (handOverWorktreeTx), while the
// sub-sessions keep the stopped session as their parent. Every restart is linked
// by restarted_from (linkRestartTx), a deleted session's by its saved row; the
// other two links tell Watchman's restarts from before that column.
func (db *DB) restartChains(ctx context.Context) (map[int64][]int64, error) {
	replaced, err := ownerPairs(ctx, db, `SELECT id, restarted_from FROM terminal_sessions WHERE restarted_from <> 0
		UNION SELECT session_id, restarted_from FROM watchman_owner_sessions WHERE restarted_from <> 0
		UNION SELECT session_id, replaces_session_id FROM watchman_starts WHERE session_id <> 0 AND replaces_session_id <> 0
		UNION SELECT replaced_by_session_id, ref_id FROM watchman_arming WHERE scope = 'session' AND replaced_by_session_id <> 0`)
	if err != nil {
		return nil, err
	}
	chains := map[int64][]int64{}
	for _, p := range replaced {
		a, b := chainOf(chains, p[0]), chainOf(chains, p[1])
		if slices.Contains(a, p[1]) {
			continue
		}
		whole := slices.Concat(a, b)
		for _, id := range whole {
			chains[id] = whole
		}
	}
	return chains, nil
}

// chainOf is the chain of restarts of session id: itself alone when it has none.
func chainOf(chains map[int64][]int64, id int64) []int64 {
	if chain := chains[id]; chain != nil {
		return chain
	}
	return []int64{id}
}

// mergeSetAbove lists the sessions above id, at any height, whose work on the
// branch of workers id's lands with. A chain of restarts is one session. It
// counts when any of it worked on the branch, or when the row of any of it is
// gone, and the row's branches with it.
func mergeSetAbove(id int64, places map[int64]mergeSetPlace, chains map[int64][]int64, workers map[int64]bool) (out []int64) {
	above := func(of int64) (parents []int64) {
		for _, one := range chainOf(chains, of) {
			if p := places[one].parent; p != 0 {
				parents = append(parents, p)
			}
		}
		return parents
	}
	counts := func(one int64) bool { return workers[one] || !places[one].live }
	seen := map[int64]bool{}
	for _, one := range chainOf(chains, id) {
		seen[one] = true
	}
	for todo := above(id); len(todo) > 0; {
		next := todo[0]
		todo = todo[1:]
		if seen[next] {
			continue
		}
		chain := chainOf(chains, next)
		for _, one := range chain {
			seen[one] = true
		}
		if slices.ContainsFunc(chain, counts) {
			out = append(out, chain...)
		}
		todo = append(todo, above(next)...)
	}
	return out
}

// branchWorkers are the sessions known to have worked on the branch: seen on it,
// or read by an approval of it. By the name alone, as TargetsCarrying. nil for no
// branch, and for main and master: all work lands there (BranchTargets).
func (db *DB) branchWorkers(ctx context.Context, of MergeSetOf) (map[int64]bool, error) {
	branch := strings.TrimSpace(of.Branch)
	if branch == "" || branch == "main" || branch == "master" {
		return nil, nil
	}
	seen, err := ownerPairs(ctx, db, `SELECT session_id, 0 FROM terminal_session_worktrees WHERE branch = ?1
		UNION SELECT session_id, 0 FROM watchman_owner_reads WHERE workbench_id = ?2 AND branch = ?1`, branch, of.WorkbenchID)
	if err != nil {
		return nil, err
	}
	workers := map[int64]bool{}
	for _, s := range seen {
		workers[s[0]] = true
	}
	return workers, nil
}

// mergeSetPlace is where a session stands. live: it has its row. unreadable: the
// goals saved with it do not parse.
type mergeSetPlace struct {
	ownerPlace
	live, unreadable bool
}

// onUmbrella reports whether the session is on target umbrella or under it, by
// the board as it is now (parents). With its own target deleted the goals saved
// with it tell: one at or under the umbrella; or the nearest one above it, as
// nobody knows then on which side of the umbrella the target was.
func (p mergeSetPlace) onUmbrella(umbrella int64, parents map[int64]int64) bool {
	under := func(target, top int64) bool {
		for seen := map[int64]bool{0: true}; !seen[target]; target = parents[target] {
			if target == top {
				return true
			}
			seen[target] = true
		}
		return false
	}
	if p.target == 0 {
		return false
	}
	if _, there := parents[p.target]; there {
		return under(p.target, umbrella)
	}
	return p.unreadable || slices.ContainsFunc(p.goals, func(goal int64) bool { return under(goal, umbrella) }) ||
		(len(p.goals) > 0 && under(umbrella, p.goals[0]))
}

// mergeSetPlaces reads the agent sessions of a workbench by id, deleting and
// deleted ones too. What a live row lost with its target or its parent comes
// from its saved one.
func (db *DB) mergeSetPlaces(ctx context.Context, workbenchID int64) (map[int64]mergeSetPlace, error) {
	saved := map[int64]mergeSetPlace{}
	rows, err := db.QueryContext(ctx, `SELECT session_id, target_id, parent_session_id, goal_targets FROM watchman_owner_sessions WHERE workbench_id = ?`, workbenchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var p mergeSetPlace
		var goals string
		if err := rows.Scan(&id, &p.target, &p.parent, &goals); err != nil {
			return nil, err
		}
		p.unreadable = json.Unmarshal([]byte(goals), &p.goals) != nil
		saved[id] = p
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	ids, err := db.WorkbenchSessionIDs(ctx, workbenchID)
	if err != nil {
		return nil, err
	}
	live, err := ownerPlaces(ctx, db, `SELECT id, COALESCE(target_id, 0), COALESCE(parent_session_id, 0), '[]' FROM terminal_sessions
		WHERE project_id = ? AND `+NotDeletingSQL+` AND kind <> 'shell'`, map[int64]error{}, workbenchID)
	if err != nil {
		return nil, err
	}
	shells, err := ownerLinks(ctx, db, `SELECT id, 0 FROM terminal_sessions WHERE project_id = ? AND `+NotDeletingSQL+` AND kind = 'shell'`, workbenchID)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		_, known := live[id]
		if _, shell := shells[id]; known || shell {
			continue
		}
		s, err := db.GetTerminalSession(id) // being deleted
		if errors.Is(err, ErrTerminalSessionNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if s.Kind != "shell" {
			live[id] = ownerPlace{target: s.TargetID, parent: s.ParentSessionID.Int64}
		}
	}
	out := saved
	for id, now := range live {
		p := saved[id]
		p.live = true
		if now.target != 0 {
			p.target = now.target
		}
		if now.parent != 0 {
			p.parent = now.parent
		}
		out[id] = p
	}
	return out, nil
}

// ownerPairs reads a query's rows of two ids.
func ownerPairs(ctx context.Context, q Querier, query string, args ...any) ([][2]int64, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][2]int64
	for rows.Next() {
		var p [2]int64
		if err := rows.Scan(&p[0], &p[1]); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// TargetsCarrying lists the targets whose branch is branch, by id, whatever
// their status and wherever they stand: a leaf may carry the branch of its
// umbrella, and a session may work on an umbrella's branch with no target, or
// from one outside it. By the name alone: one in another repository counts too.
func (db *DB) TargetsCarrying(ctx context.Context, branch string) ([]int64, error) {
	if branch = strings.TrimSpace(branch); branch == "" {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT id FROM targets WHERE TRIM(branch) = ? ORDER BY id`, branch)
	if err != nil {
		return nil, fmt.Errorf("reading the targets that carry branch %s: %w", branch, err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("reading the targets that carry branch %s: %w", branch, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the targets that carry branch %s: %w", branch, err)
	}
	return ids, nil
}

// OwnerApprovals is up to when the approvals of a branch have read each
// session, and up to when the owner's own approvals of it cover every one; zero
// = none does. A folder root is one checkout: an approval made in another one
// does not count.
func (db *DB) OwnerApprovals(ctx context.Context, workbenchID int64, folderRoot, branch string) (read map[int64]time.Time, owner time.Time, err error) {
	read = map[int64]time.Time{}
	if branch == "" { // a detached HEAD: nothing tells which work it was
		return read, owner, nil
	}
	rows, err := db.QueryContext(ctx, `WITH mine AS MATERIALIZED (
			SELECT round_id, session_id, read_to FROM watchman_owner_reads WHERE workbench_id = ? AND folder_root = ? AND branch = ?
		), twins AS MATERIALIZED (
			SELECT round_id FROM watchman_items WHERE kind = 'review_code' AND outcome <> 'owner_first' AND round_id IN (SELECT round_id FROM mine)
		) SELECT session_id, read_to, round_id IN (SELECT round_id FROM twins) FROM mine`, workbenchID, folderRoot, branch)
	if err != nil {
		return nil, owner, fmt.Errorf("reading the approvals of branch %s: %w", branch, err)
	}
	defer rows.Close()
	for rows.Next() {
		var session int64
		var raw string
		var twins bool
		if err := rows.Scan(&session, &raw, &twins); err != nil {
			return nil, owner, fmt.Errorf("reading the approvals of branch %s: %w", branch, err)
		}
		to, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return nil, owner, fmt.Errorf("reading the approvals of branch %s: %w", branch, err)
		}
		switch {
		case !twins && to.After(owner):
			owner = to
		case twins && to.After(read[session]):
			read[session] = to
		}
	}
	if err := rows.Err(); err != nil {
		return nil, owner, fmt.Errorf("reading the approvals of branch %s: %w", branch, err)
	}
	return read, owner, nil
}

// twinsApprovalSQL is true when Watchman approved the round with this id.
func twinsApprovalSQL(round string) string {
	return `EXISTS (SELECT 1 FROM watchman_items review WHERE review.kind = 'review_code' AND review.outcome <> 'owner_first' AND review.round_id = ` + round + `)`
}

// OwnersApproval reports whether the approval of round is the owner's own, by
// OwnerApprovals' rule.
func (db *DB) OwnersApproval(ctx context.Context, round int64) (bool, error) {
	var twins bool
	if err := db.QueryRowContext(ctx, `SELECT `+twinsApprovalSQL("?"), round).Scan(&twins); err != nil {
		return false, fmt.Errorf("reading who approved review round %d: %w", round, err)
	}
	return !twins, nil
}

// BranchApproval is what ApproveReviewRoundOn is told of the approved work.
type BranchApproval struct {
	// Branch is the work's branch; "" = not known: the approval notes nothing and
	// queues nothing.
	Branch string
	// Settles says for which park reasons the owner's approval is what the merge
	// waited for; nil = none, also for a round whose tree is not its head's: a
	// merge lands the head.
	Settles func(parkReason string) bool
	// ParentTakes: a working parent of the round's session is on the branch, so the
	// work lands with the parent's merge, and none is queued but for the session's
	// own parked one.
	ParentTakes bool
}

// ApproveReviewRoundOn is ApproveReviewRound by the owner, who read every
// session of branch up to now: the approval says so in its own transaction
// (OwnerApprovals), and queues the merge that waited for it
// (queueWaitingMergeTx).
func (db *DB) ApproveReviewRoundOn(projectID, id int64, resolveOpen bool, on BranchApproval) (ok bool, err error) {
	branch := on.Branch
	err = db.WithTx(func(tx *sql.Tx) error {
		if ok, err = db.ApproveReviewRoundTx(tx, projectID, id, resolveOpen); err != nil {
			return err
		}
		if !ok {
			return errNothingWritten
		}
		if branch == "" {
			return nil
		}
		r, err := db.ReviewRoundTx(tx, id)
		if err != nil {
			return err
		}
		at, err := time.Parse(time.RFC3339, r.SentAt.String)
		if err != nil {
			return fmt.Errorf("approving review round %d: %w", id, err)
		}
		if err := SaveOwnerReadsTx(tx, id, projectID, r.FolderRoot, branch, map[int64]time.Time{r.SessionID.Int64: at}); err != nil {
			return err
		}
		if on.Settles == nil || r.HeadSHA == "" {
			return nil
		}
		return queueWaitingMergeTx(tx, r, on)
	})
	if errors.Is(err, errNothingWritten) {
		return false, nil
	}
	return ok && err == nil, err
}

// queueWaitingMergeTx queues the merge of r, which the owner has just approved,
// as Watchman's Approve does, when the newest merge of the branch in r's
// repository, or a review of it left to him since (leftReviewTx), is parked for a
// reason that on.Settles names. Any other approval of the owner's queues none. A
// merge this queued for an approval of his before r, not called yet, is passed
// over: r supersedes that one (a newer round of its session), and the one parked
// before it still tells what was waiting. Nothing is queued for work that is no
// longer handed over (WATCHMAN-04), over a merge that was called (WATCHMAN-03),
// while a parent works on the branch (BranchApproval.ParentTakes), nor once the
// owner closed the card himself (closedByOwnerTx).
func queueWaitingMergeTx(tx *sql.Tx, r *ReviewRound, on BranchApproval) error {
	branch := strings.TrimSpace(on.Branch)
	merge := WatchmanItem{WorkbenchID: r.ProjectID, SessionID: r.SessionID.Int64, RefKind: "round", RefID: r.ID,
		ApprovedHead: r.HeadSHA, Question: branch, CreatedAt: time.Now()}
	folder, err := watchmanMergeFolderTx(tx, merge)
	if err != nil {
		return err
	}
	home, err := HomeFolderIDOn(context.Background(), tx, r.ProjectID)
	if err != nil {
		return err
	}
	if !folder.Valid {
		folder.Int64 = home
	}
	parked, err := parkedMergeTx(tx, r.ProjectID, home, folder.Int64, branch)
	if err != nil {
		return fmt.Errorf("reading the newest merge of branch %s: %w", branch, err)
	}
	review, err := leftReviewTx(tx, r.ProjectID, home, folder.Int64, branch)
	if err != nil {
		return fmt.Errorf("reading the newest review of branch %s: %w", branch, err)
	}
	if review != nil && (parked == nil || (parked.State == "done" && parked.DecidedAt != nil && review.DecidedAt.After(*parked.DecidedAt))) {
		if on.ParentTakes {
			return nil
		}
		if via, _, err := WatchmanHeldThrough(context.Background(), tx, merge.SessionID); err != nil || via != 0 {
			return err // its parent's to merge, as at Watchman's Approve
		}
		parked = review
	}
	if parked == nil || parked.State != "done" || parked.Outcome != "parked" || !on.Settles(parked.ParkReason) ||
		strings.HasPrefix(parked.Error, WatchmanMergeCallPrefix) {
		return nil
	}
	if on.ParentTakes && parked.SessionID != merge.SessionID {
		return nil
	}
	if his, err := closedByOwnerTx(tx, parked); err != nil || his {
		return err
	}
	was := parked.TargetID
	if parked.SessionID != merge.SessionID { // an umbrella's, approved in another session
		if err := tx.QueryRow(`SELECT COALESCE(target_id, 0) FROM terminal_sessions WHERE id = ?`, merge.SessionID).Scan(&was); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("reading the target of session %d: %w", merge.SessionID, err)
		}
	}
	if merge.TargetID, err = HelperTarget(context.Background(), tx, merge.SessionID, was); err != nil {
		return err
	}
	armed, err := WatchmanItemArmedTx(tx, merge.SessionID, merge.TargetID)
	if err != nil || !armed {
		return err
	}
	if _, _, err := QueueWatchmanMergeTx(tx, merge); err != nil {
		return err
	}
	if parked.Kind != "merge" {
		return nil // his round closes the review's card (watchmanOwnerActedSQL)
	}
	// The card asked for this approval.
	if _, err := tx.Exec(`UPDATE watchman_items SET owner_done_at = ? WHERE id = ? AND owner_done_at IS NULL`, wmTime(merge.CreatedAt), parked.ID); err != nil {
		return fmt.Errorf("closing the card of parked merge %d: %w", parked.ID, err)
	}
	return nil
}

// closedByOwnerTx reports whether the owner marked the card of it done: he took the
// work himself. queueWaitingMergeTx closes a card too, at the time of the merge it
// queues.
func closedByOwnerTx(tx *sql.Tx, it *WatchmanItem) (his bool, err error) {
	err = tx.QueryRow(`SELECT owner_done_at IS NOT NULL AND NOT EXISTS (SELECT 1 FROM watchman_items queued
			WHERE queued.kind = 'merge' AND queued.ref_kind = 'round' AND queued.workbench_id = it.workbench_id AND queued.id > it.id
			  AND queued.created_at = it.owner_done_at)
		FROM watchman_items it WHERE it.id = ?`, it.ID).Scan(&his)
	if err != nil {
		return false, fmt.Errorf("reading who closed the card of watchman item %d: %w", it.ID, err)
	}
	return his, nil
}

// parkedMergeTx is the newest merge item of branch in the workbench folder (an
// item with none is the home folder's), nil = none. One that rests on a round the
// owner approved himself is left out while it is open and uncalled, and once it
// is superseded.
func parkedMergeTx(tx *sql.Tx, workbenchID, home, folder int64, branch string) (*WatchmanItem, error) {
	it, err := scanWatchmanItem(tx.QueryRow(`SELECT `+watchmanItemCols+` FROM watchman_items
		WHERE kind = 'merge' AND workbench_id = ? AND COALESCE(workbench_folder_id, ?) = ? AND TRIM(question) = ?
		  AND NOT (ref_kind = 'round' AND (outcome = 'superseded' OR `+watchmanItemOpenSQL+`) AND substr(error, 1, length(?)) <> ?
			AND NOT EXISTS (SELECT 1 FROM watchman_items review WHERE review.kind = 'review_code' AND review.outcome <> 'owner_first'
				AND review.round_id = watchman_items.ref_id))
		ORDER BY id DESC LIMIT 1`, workbenchID, home, folder, strings.TrimSpace(branch), WatchmanMergeCallPrefix, WatchmanMergeCallPrefix))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return it, err
}

// reviewLeftOn opens WatchmanItem.Error of a code review left to the owner; the
// branch it reviewed follows, which nothing else of the item tells.
const reviewLeftOn = "the review was left to the owner on branch "

// ReviewLeftOn is the error of a code review left to the owner on branch; "" for
// no branch.
func ReviewLeftOn(branch string) string {
	if branch = strings.TrimSpace(branch); branch == "" {
		return ""
	}
	return reviewLeftOn + branch
}

// leftReviewTx is the newest code review of branch in the workbench folder that
// was left to the owner (ReviewLeftOn), nil = none. One whose session had a later
// review is not the last word on its work.
func leftReviewTx(tx *sql.Tx, workbenchID, home, folder int64, branch string) (*WatchmanItem, error) {
	it, err := scanWatchmanItem(tx.QueryRow(`SELECT `+watchmanItemCols+` FROM watchman_items
		WHERE kind = 'review_code' AND workbench_id = ? AND state = 'done' AND outcome = 'parked' AND error = ? AND decided_at IS NOT NULL
		  AND COALESCE((SELECT ts.workbench_folder_id FROM terminal_sessions ts WHERE ts.id = watchman_items.session_id), ?) = ?
		  AND NOT EXISTS (SELECT 1 FROM watchman_items later WHERE later.kind = 'review_code' AND later.session_id = watchman_items.session_id
			AND later.id > watchman_items.id)
		ORDER BY decided_at DESC, id DESC LIMIT 1`, workbenchID, ReviewLeftOn(branch), home, folder))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return it, err
}
