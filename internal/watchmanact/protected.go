package watchmanact

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"watchtower/internal/watchman"
)

// Behavior contracts and guard tests in a handed session are the twin's to
// decide (spec 2026-12-08-watchman-reaches-the-goal §1, ask #2196,
// WATCHMAN-01): Go — never the model — detects a reviewed change, document
// or ask that touches one and gives the item a fact line and the owner
// choice; it no longer parks it.

// ChoiceOwner is the extra choice of an item carrying the contract fact
// line: the goal keeps such changes for the owner (D5).
const ChoiceOwner = "owner"

// reasonGoalLeavesToOwner is the park reason of the owner choice.
const reasonGoalLeavesToOwner = "the goal leaves this to the owner"

// The contract fact line: contractFactHead + ": <why>" + contractFactTail, or
// inventoryUnreadableFact when the inventory cannot be read.
const (
	contractFactHead        = "This change edits a behavior contract or a guard test"
	contractFactTail        = ". CLAUDE.md asks to keep guard tests strong; approve only what serves the goal."
	inventoryUnreadableFact = "This change may edit a behavior contract (inventory unreadable)"
)

// factLine is the contract fact line for why.
func factLine(why string) string { return contractFactHead + ": " + why + contractFactTail }

// contractFact is the fact line of a diff review (ProtectedChange, then the
// guard edit found by reading the test files), "" when it touches neither.
func contractFact(place ReviewPlace) string {
	if why, ok := ProtectedChange(place.Paths, place.Diff); ok {
		return factLine(why)
	}
	if place.GuardEdit != "" {
		return factLine(place.GuardEdit)
	}
	return ""
}

// docFact is the fact line of a spec or plan review: ProtectedDoc over the
// snapshot and the inventory at dir; an inventory that cannot be read (its
// folder unresolved, readable false) gives the unreadable line.
func docFact(dir string, readable bool, snapshot string) string {
	if !readable {
		return inventoryUnreadableFact + contractFactTail
	}
	why, ok := ProtectedDoc(dir, snapshot)
	switch {
	case !ok:
		return ""
	case why == inventoryUnreadable:
		return inventoryUnreadableFact + contractFactTail
	}
	return factLine(why)
}

// askFact is the fact line of an agent's ask: what ProtectedDoc finds in its
// whole text (title, summary, changes, questions with their options) with
// the session folder's inventory, else watchman.MentionsContract (a
// docs/inventory path, the inventory or guard tests in words, a Go or
// Swift guard name). Unlike a document, an ask never gets the unreadable
// line: with the folder unresolved or the inventory unreadable only the
// folder-free detection runs (contract ids need the inventory), so an
// ordinary question is never offered owner.
func askFact(dir string, readable bool, text string) string {
	if readable {
		if why, ok := ProtectedDoc(dir, text); ok && why != inventoryUnreadable {
			return factLine(why)
		}
	}
	if watchman.MentionsContract(text) {
		return factLine("the ask names one")
	}
	return ""
}

// isOwner reports the owner choice: trimmed, in any case (a free-text reply
// is the model's own words).
func isOwner(choice string) bool { return strings.EqualFold(strings.TrimSpace(choice), ChoiceOwner) }

// withOwner is opts with ChoiceOwner appended when the item carries the
// contract fact (once; a free-text item, no opts, answers "owner"). The
// choice is reserved: an agent's own option labelled "owner" (any case)
// collides with it, and choosing it parks the item like the owner choice.
func withOwner(opts []string, fact string) []string {
	if fact == "" || len(opts) == 0 || slices.Contains(opts, ChoiceOwner) {
		return opts
	}
	return append(slices.Clone(opts), ChoiceOwner)
}

// inventoryUnreadable is ProtectedDoc's reason when the inventory cannot be
// read.
const inventoryUnreadable = "inventory unreadable"

// inventoryPath is where the behavior inventory lives in a repository.
const inventoryPath = "docs/inventory/"

// inventoryName is that directory named anywhere in a document, with or
// without its trailing slash (fail closed).
const inventoryName = "docs/inventory"

// guardDeclRe is a guard test's declaration in Go or Swift:
// func Test<Module>NN_… or func test<Module>NN_….
var guardDeclRe = regexp.MustCompile(`\bfunc\s+[Tt]est[A-Za-z]+[0-9]{2}_`)

// ProtectedChange reports whether a diff round touches a behavior contract or
// a guard test: a path (old or new side) under docs/inventory/, or a hunk of
// diff (unified, as git prints it) whose header or lines — added, removed or
// context — declare a guard test. The string names the reason.
func ProtectedChange(paths []string, diff string) (string, bool) {
	for _, p := range paths {
		p = strings.TrimPrefix(filepath.ToSlash(p), "./")
		if strings.HasPrefix(p, inventoryPath) || p+"/" == inventoryPath {
			return "the change touches " + p, true
		}
	}
	inHunk := false
	for line := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			inHunk = false
			continue
		case strings.HasPrefix(line, "@@"):
			inHunk = true
		case !inHunk:
			continue
		}
		if m := guardDeclRe.FindString(line); m != "" {
			return "the change touches guard test " + strings.TrimSpace(strings.TrimPrefix(m, "func")), true
		}
	}
	return "", false
}

// guardNameRe is a guard test's name anywhere in a document (Go's
// Test<Module>NN_, Swift's test<Module>NN_), as group 1. Its left boundary
// is any non-alphanumeric, so Markdown emphasis (_Test…_, *test…*) still
// counts and latestProj11_ does not.
var guardNameRe = regexp.MustCompile(`(?:^|[^A-Za-z0-9])([Tt]est[A-Z][A-Za-z]*[0-9]{2}_)`)

// contractHeadingRe is an inventory contract's heading: "## <ID> — <title>".
var contractHeadingRe = regexp.MustCompile(`(?m)^##\s+([A-Z][A-Z0-9]*(?:-[A-Z][A-Z0-9]*)*)-([0-9]+)\s+[—–-]\s`)

// noChangeRe is a line's explicit "this contract is not changed" marker.
var noChangeRe = regexp.MustCompile(`(?i)\b(unchanged|not changed|no change|does not change|untouched|stays as is)\b`)

// ProtectedDoc reports whether a spec or plan's whole snapshot may change a
// behavior contract (D46): anywhere in it a docs/inventory/ path or a guard
// test name; or a line (a list item, a table row, a prose line — never a
// paragraph) naming a contract id of inventoryDir's headings or a family
// wildcard of their prefixes (REVIEW-0x), matched in any case, unless that
// line names exactly one id and is one clause saying it is not changed (no
// ";", ".", ":", ",", "—", "–", "(", "but", "and", "except" or "other than"
// on it but a closing mark). A
// "PROJ-12/21" shorthand is two ids; a wildcard is never exactly one. An inventoryDir that exists but cannot be
// read, or holds files with no contract heading, reports inventoryUnreadable
// (fail closed: the review gets the unreadable fact line); an absent one
// gives no ids.
func ProtectedDoc(inventoryDir, snapshot string) (string, bool) {
	if strings.Contains(snapshot, inventoryName) {
		return "the document names " + inventoryName, true
	}
	if m := guardNameRe.FindStringSubmatch(snapshot); m != nil {
		return "the document names guard test " + m[1], true
	}
	prefixes, err := contractPrefixes(inventoryDir)
	if err != nil {
		return inventoryUnreadable, true
	}
	if len(prefixes) == 0 {
		return "", false
	}
	idRe, wildRe := contractRes(prefixes)
	for i, line := range strings.Split(snapshot, "\n") {
		ids := 0
		for _, m := range idRe.FindAllStringSubmatch(line, -1) {
			ids += 1 + strings.Count(m[1], "/")
		}
		wild := wildRe.MatchString(line)
		if ids == 0 && !wild {
			continue
		}
		if ids == 1 && !wild && noChangeRe.MatchString(line) && singleClause(line) {
			continue
		}
		return fmt.Sprintf("line %d names a behavior contract", i+1), true
	}
	return "", false
}

// contractPrefixes reads the contract id prefixes (PROJ, TGT-BRIEF) of the
// "## <ID> —" headings of dir's *.md files. An absent dir gives none; a dir
// that cannot be read, or whose files hold no heading, is an error.
func contractPrefixes(dir string) (map[string]bool, error) {
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		for _, m := range contractHeadingRe.FindAllStringSubmatch(string(b), -1) {
			out[m[1]] = true
		}
	}
	if len(out) == 0 && len(entries) > 0 {
		return nil, fmt.Errorf("%s holds no contract heading", dir)
	}
	return out, nil
}

// contractRes builds the id matcher (<PREFIX>-NN, with "/NN" shorthands as
// group 2) and the family wildcard matcher (<PREFIX>-[0-9]*x) of prefixes.
func contractRes(prefixes map[string]bool) (id, wild *regexp.Regexp) {
	alts := make([]string, 0, len(prefixes))
	for p := range prefixes {
		alts = append(alts, regexp.QuoteMeta(p))
	}
	// Longest first, so TGT-BRIEF is tried before TGT.
	slices.SortFunc(alts, func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(a, b)) })
	group := `(?:` + strings.Join(alts, "|") + `)`
	id = regexp.MustCompile(`(?i)\b` + group + `-[0-9]+((?:/[0-9]+)*)\b`)
	wild = regexp.MustCompile(`(?i)\b` + group + `-[0-9]*x\b`)
	return id, wild
}

// listMarkRe is a leading list or quote mark: "- ", "* ", "1. ", "> ".
var listMarkRe = regexp.MustCompile(`^\s*(?:[-*+>]|[0-9]+[.)])\s+`)

// clauseSepRe separates clauses: punctuation, dashes, an opening
// parenthesis, "but", "and", "except", "other than".
var clauseSepRe = regexp.MustCompile(`(?i)[;.:,—–(]|\b(?:but|and|except|other\s+than)\b`)

// singleClause reports a line that is one clause: after its list mark and
// any closing punctuation, nothing separates it into two (table pipes and
// emphasis marks are not clauses).
func singleClause(line string) bool {
	t := strings.TrimRight(listMarkRe.ReplaceAllString(line, ""), " \t.;:,|*_`")
	n := 0
	for _, part := range clauseSepRe.Split(t, -1) {
		if strings.Trim(part, " \t|*_`#>") != "" {
			n++
		}
	}
	return n == 1
}
