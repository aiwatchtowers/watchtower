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
// deletion: no file counts as a text. base is what the folder was built on
// when the owner approved the text (D17), its zero value for an unknown one:
// a colleague's change that reached the folder since then is not in it.
// pushedIsBehindBase: p.PushedCommit is in the merge base's history, so the
// folder had caught up with what this app pushed.
func decide(p db.AutomationPush, v workbenchgit.RecipeVersions, base workbenchgit.RecipeBase, approved string, pushedIsBehindBase bool) verdict {
	if approved == v.Main {
		return verdictAlreadyThere
	}
	if !p.SavedHere && approved == v.Head {
		return verdictIdle
	}
	if p.PushedCommit != "" && v.Main == p.PushedBlob {
		return verdictPush
	}
	if !p.MainExact && (p.PushedCommit == "" || pushedIsBehindBase) && (v.Main == base.Merge || v.Main == base.Own) {
		return verdictPush
	}
	return verdictConflict
}
