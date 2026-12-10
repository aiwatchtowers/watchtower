package watchmanact

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// The merge gate (spec 2026-12-08-watchman-settings-design.md §3): the
// project's auto_merge says whether Watchman lands an approved branch or
// leaves the merge to the owner. A merge left to him defers with a card; his
// merge is found by the pass's own landing checks.

// ownerMergeDefer is how long a merge left to the owner waits between looks.
const ownerMergeDefer = 10 * time.Minute

// allowedModes are the auto_merge values under which Watchman lands c.
func (c mergeCase) allowedModes() []string {
	if c == caseTaskUnderUmbrella {
		return []string{"umbrella", "all"}
	}
	return []string{"all"}
}

// mergeModeFor is the workbench's effective auto_merge.
func mergeModeFor(d *db.DB, workbenchID int64) (string, error) {
	s, err := db.WatchmanEffectiveSettings(d, workbenchID)
	if err != nil {
		return "", fmt.Errorf("reading auto_merge: %w", err)
	}
	return s.Values["auto_merge"].Value, nil
}

// ownerMerges reports whether the merge is the owner's on this project. ok is
// false when the setting cannot be read: the item is released for
// ownerMergeDefer, no attempt spent, and the caller merges nothing. The
// release keeps a card and a gesture already there: nothing was judged.
func (j *job) ownerMerges(p mergePlace) (owner, ok bool) {
	mode, err := mergeModeFor(j.t.d.DB, j.it.WorkbenchID)
	if err == nil {
		return !slices.Contains(p.mergeCase().allowedModes(), mode), true
	}
	log.Printf("watchman twin: item %d: not merging: %v", j.it.ID, err)
	notBefore := j.now().Add(ownerMergeDefer)
	if _, err := j.t.d.DB.ReleaseWatchmanItem(j.it.ID, j.lease, 0, notBefore, j.it.OwnerMergeAsk, j.now()); err != nil {
		log.Printf("watchman twin: %v", err)
		return false, false
	}
	j.t.wakeAt(notBefore)
	return false, false
}

// stopForOwner leaves the merge to the owner: the item waits with its card
// (pr nil = a task into its umbrella), and the agent of a task is told once,
// when the item reaches the gate, not to merge it. A "check" that got here
// found nothing landed.
func (j *job) stopForOwner(ctx context.Context, p mergePlace, pr *PRInfo) {
	card := db.OwnerMergeCard{Base: p.umbrella, Branch: p.branch}
	if pr != nil {
		card.PR, card.Base, card.Title, card.HasCI = pr.Number, pr.BaseRef, pr.Title, len(pr.Checks) > 0
	} else {
		card.Title = j.taskTitle(p)
	}
	d, served, now := j.t.d.DB, j.it.OwnerMergeAsk, j.now()
	if served.Ask == "check" {
		if _, err := d.NoteWatchmanOwnerMergeNotLanded(j.it.ID, j.lease, now, served); err != nil {
			log.Printf("watchman twin: %v", err)
			return
		}
	}
	notBefore := now.Add(ownerMergeDefer)
	first, ok, err := d.NoteWatchmanOwnerMerge(j.it.ID, j.lease, card, served, notBefore, now)
	if err == nil && !ok {
		err = errLeaseLost
	}
	if err != nil {
		log.Printf("watchman twin: item %d: leaving the merge to the owner: %v", j.it.ID, err)
		return
	}
	j.t.wakeAt(notBefore)
	if !first || pr != nil || j.it.SessionID == 0 {
		return
	}
	// "Watchman: " as in fixLine: never read as the owner's words.
	line := fmt.Sprintf("Watchman: Merging into %s is the owner's on this project: do not merge it; the owner will.", p.umbrella)
	log.Printf("watchman twin: item %d: telling the agent the owner merges: %s", j.it.ID, j.t.d.Answerer.DeliverLine(ctx, j.it.SessionID, line))
}

// taskTitle is the text of the target a task branch closes, the branch when
// there is none to read.
func (j *job) taskTitle(p mergePlace) string {
	id := j.it.TargetID
	var err error
	if id == 0 && j.it.SessionID != 0 {
		id, err = j.t.d.DB.SessionTicket(j.it.SessionID)
	}
	if err == nil && id != 0 {
		var tg *db.Target
		if tg, err = j.t.d.DB.GetTargetByID(int(id)); err == nil {
			return tg.Text
		}
	}
	if err != nil {
		log.Printf("watchman twin: item %d: the owner-merge card goes without its target: %v", j.it.ID, err)
	}
	return p.branch
}

// settlesUnchecked reports the owner's "Settle anyway" on a task whose check
// found nothing. Read from the card again here, whatever let the gesture in:
// PR 0 exactly, as -1 is unknown and may be a PR.
func (j *job) settlesUnchecked() bool {
	card := j.it.OwnerMergeCard
	return j.it.OwnerMergeAsk.Ask == "settle" && j.it.OwnerMergeSince != nil &&
		card != nil && card.PR == 0 && card.NotLandedAt != ""
}

// landedByContent reports whether merging head into umbrellaRef would change
// nothing: its content is there although head is no ancestor (a squash or a
// rebase). A merge that conflicts has not landed. git merge-tree runs the
// merge drivers the checkout configures, so each is replaced by `false`,
// which makes its file a conflict.
func landedByContent(ctx context.Context, run RunFunc, dir, umbrellaRef, head string) (bool, error) {
	exited1 := func(err error) bool {
		var ec interface{ ExitCode() int }
		return errors.As(err, &ec) && ec.ExitCode() == 1
	}
	drivers, err := run(ctx, dir, "git", "config", "-z", "--name-only", "--get-regexp", `^merge\..*\.driver$`)
	if err != nil && !exited1(err) { // 1 = none configured
		return false, fmt.Errorf("reading the merge drivers: %w", err)
	}
	args := []string{"-c", "merge.renormalize=false"}
	for key := range strings.SplitSeq(strings.Trim(string(drivers), "\x00"), "\x00") {
		if strings.Contains(key, "=") {
			return false, fmt.Errorf("merge driver %q cannot be switched off", key)
		}
		if key != "" {
			args = append(args, "-c", key+"=false")
		}
	}
	merged, err := run(ctx, dir, "git", append(args, "merge-tree", "--write-tree", umbrellaRef, head)...)
	if exited1(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("merging %s into %s in memory: %w", head, umbrellaRef, err)
	}
	tree, err := run(ctx, dir, "git", "rev-parse", umbrellaRef+"^{tree}")
	if err != nil {
		return false, fmt.Errorf("reading the tree of %s: %w", umbrellaRef, err)
	}
	return strings.TrimSpace(string(merged)) == strings.TrimSpace(string(tree)), nil
}

// beforeMergeCall runs between the gate and the merge-call mark; tests use it
// to change the setting in between.
var beforeMergeCall = func() {}

// watchmanMerges reports whether Watchman lands the work of it's session: the
// project's auto_merge over the branch's base. The base is read from the
// board alone (no gh call on a decision): main or master counts as the
// default branch, and the work of a session on the umbrella's own target, or
// on its branch, goes there.
func watchmanMerges(d *db.DB, it watchman.Item) (bool, error) {
	mode, err := mergeModeFor(d, it.WorkbenchID)
	if err != nil || mode != "umbrella" {
		return mode == "all", err
	}
	start, err := d.SessionTicket(it.SessionID)
	if err != nil || start == 0 {
		return false, err
	}
	umbrella, carrier, err := umbrellaOf(d, start, "main", "master")
	if err != nil || umbrella == "" || carrier == start {
		return false, err
	}
	tg, err := d.GetTargetByID(int(start))
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(tg.Branch) != umbrella, nil
}
