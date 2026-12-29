package gitpush

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"watchtower/internal/db"
)

// Banner is the card's banner. Tooltip is what git or the repository's check
// printed, "" for nothing; Text quotes it only when there is some.
type Banner struct {
	Title   string   `json:"title"`
	Text    string   `json:"text"`
	Tooltip string   `json:"tooltip"`
	Buttons []string `json:"buttons"` // edit, compare, project_setup, try_again, review, restore
}

const (
	findingLines  = 3
	findingLength = 200

	staysHere   = "The recipe stays on this Mac."
	deletedHere = "You deleted it here."
)

// words are the texts for a queue state.
type words struct {
	line, rowLine string
	banner        *Banner
}

func (v *folderView) notOnMain() string { return "In Git · not on " + v.branch }

// words are the texts for a row that still has something to send; false for a
// settled one.
func (v *folderView) words(p db.AutomationPush) (words, bool) {
	detail := strings.TrimSpace(p.Detail)
	version, stays := "Your version runs on this Mac.", staysHere
	if p.Op == db.PushOpDelete {
		version, stays = deletedHere, deletedHere
	}
	switch p.State {
	case db.PushPending:
		return words{line: "In Git · pushing to " + v.branch + "…"}, true
	case db.PushWaitingNetwork:
		return words{line: "In Git · will be pushed when the network is back"}, true
	case db.PushRefusedHook:
		findings := hookFindings(detail, filepath.Base(p.Path))
		if p.Op == db.PushOpDelete {
			return words{line: v.notOnMain(), banner: v.deletionKept(findings, detail)}, true
		}
		return words{v.notOnMain(), "Not on " + v.branch + ": the repository's check refused it",
			&Banner{"Not pushed to " + v.branch, findings, detail, []string{"edit"}}}, true
	case db.PushConflict:
		title := "Also changed on " + v.branch
		return words{"In Git · differs from " + v.branch, title, &Banner{title, version, detail, []string{"compare"}}}, true
	case db.PushRefusedRemote:
		title := v.folder.Name + " does not accept pushes to " + v.branch
		return words{v.notOnMain(), title, &Banner{title, stays, detail, []string{"project_setup"}}}, true
	case db.PushRefusedSetup:
		title := "Could not push to " + v.branch
		return words{v.notOnMain(), title, &Banner{title, setupText(detail, p.Op), detail, []string{"try_again"}}}, true
	}
	return words{}, false
}

func (v *folderView) deletionKept(text, tooltip string) *Banner {
	return &Banner{"Deletion not pushed to " + v.branch, text, tooltip, []string{"restore", "try_again"}}
}

func (v *folderView) notConfirmed() *Banner {
	return &Banner{Title: "Not on " + v.branch + " yet",
		Text: "This version is not on " + v.branch + ". Confirm it to push it.", Buttons: []string{"review"}}
}

// setupText is git's last line as a sentence and, for a recipe that is still
// there, where it stays.
func setupText(detail, op string) string {
	lines := textLines(detail)
	if len(lines) == 0 && op == db.PushOpDelete {
		return deletedHere
	}
	if len(lines) == 0 {
		return staysHere
	}
	last := lines[len(lines)-1]
	if !strings.ContainsAny(last[len(last)-1:], ".!?") {
		last += "."
	}
	if op == db.PushOpDelete {
		return last
	}
	return last + " " + staysHere
}

// hookFindings are the lines of a check's output that name the recipe's file,
// or its last ones: it may print advice after its findings.
func hookFindings(detail, file string) string {
	lines := textLines(detail)
	if len(lines) == 0 {
		return "The repository's check refused it."
	}
	names := regexp.MustCompile(`(^|[^\p{L}\p{N}_.-])` + regexp.QuoteMeta(file) + `($|[^\p{L}\p{N}_-])`)
	found := slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return !names.MatchString(line) })
	if len(found) == 0 {
		found = lines[max(0, len(lines)-findingLines):]
	}
	found = found[:min(len(found), findingLines)]
	for i, line := range found {
		text := []rune(line)
		found[i] = string(text[:min(len(text), findingLength)])
	}
	return "The repository's check said:\n" + strings.Join(found, "\n")
}

// textLines are the lines of text that say something.
func textLines(text string) []string {
	var lines []string
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}
