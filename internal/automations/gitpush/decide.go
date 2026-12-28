package gitpush

import (
	"watchtower/internal/db"
	"watchtower/internal/workbenchgit"
)

// verdict is what a queued recipe needs next.
type verdict string

const (
	verdictPush         verdict = "push"
	verdictAlreadyThere verdict = "already_there" // main holds the approved text
	verdictIdle         verdict = "idle"          // the text stays on its branch
	verdictConflict     verdict = "conflict"      // main holds somebody else's change
)

// decide compares the approved text with the versions git holds (spec
// 2026-12-27 §1 rules 2 and 3, §3 step 2). approved is its blob id, "" for a
// deletion: no file counts as a text. pushedIsBehindBase: p.PushedCommit is
// in the merge base's history, so the folder has caught up with what this app
// pushed.
func decide(p db.AutomationPush, v workbenchgit.RecipeVersions, approved string, pushedIsBehindBase bool) verdict {
	if approved == v.Main {
		return verdictAlreadyThere
	}
	if !p.SavedHere && approved == v.Head {
		return verdictIdle
	}
	if p.PushedCommit != "" && v.Main == p.PushedBlob {
		return verdictPush
	}
	if !p.MainExact && (p.PushedCommit == "" || pushedIsBehindBase) && (v.Main == v.MergeBase || v.Main == v.Head) {
		return verdictPush
	}
	return verdictConflict
}
