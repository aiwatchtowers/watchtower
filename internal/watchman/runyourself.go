package watchman

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"watchtower/internal/asks"
	"watchtower/internal/db"
)

// ChoiceRunYourself is the choice Watchman has on the questions of an ask
// beside their own options: the agent asks the owner to run a command it can
// run itself. Only an ask that RunYourselfFits has it.
const ChoiceRunYourself = "run it yourself"

// IsRunYourself reports a text that is ChoiceRunYourself, in any case and
// with or without a final dot.
func IsRunYourself(text string) bool {
	return strings.EqualFold(strings.TrimRight(strings.TrimSpace(text), "."), ChoiceRunYourself)
}

// WithRunYourself is opts, one question's options, with ChoiceRunYourself
// (once). No opts is a free-text answer, which may be it as well.
func WithRunYourself(opts []string) []string {
	if len(opts) == 0 || slices.ContainsFunc(opts, IsRunYourself) {
		return opts
	}
	return append(slices.Clone(opts), ChoiceRunYourself)
}

// RunYourselfFits reports whether question ask a with payload p may be
// answered with ChoiceRunYourself: its title, summary, questions and options
// name no merge of a pull request or into a shared branch, and no command
// Classify gives to the owner (AskParkedBy leaves a merge to the twin). The
// twin and the backtest both ask here. An error means no.
func RunYourselfFits(ctx context.Context, d *db.DB, a db.OwnerAsk, p asks.Payload) (bool, error) {
	fields := []string{a.Title, a.Summary}
	for _, q := range p.Questions {
		fields = append(fields, q.Question)
		for _, o := range q.Options {
			fields = append(fields, o.Label, o.Description)
		}
	}
	if namesMerge(strings.Join(fields, "\n")) {
		return false, nil
	}
	extra, err := d.WatchmanExtraLimits()
	if err != nil {
		return false, fmt.Errorf("the owner's limits: %w", err)
	}
	base, err := askPlaces(ctx, d, a)
	if err != nil {
		return false, err
	}
	for _, f := range fields {
		if namesOwnersCommand(f, base, extra) {
			return false, nil
		}
	}
	return true, nil
}

// askPlaces is a shell request of ask a without its command: the folders of
// its workbench and, while it is there, of its session.
func askPlaces(ctx context.Context, d *db.DB, a db.OwnerAsk) (PermissionAsk, error) {
	wb, err := d.GetWorkbench(a.WorkbenchID)
	if err != nil {
		return PermissionAsk{}, fmt.Errorf("the ask's workbench: %w", err)
	}
	r := PermissionAsk{Tool: "Bash", WorkbenchFolder: wb.FolderPath}
	r.UID, r.TempDir = UserPlaces()
	if !a.SessionID.Valid {
		return r, nil
	}
	s, err := d.GetTerminalSession(a.SessionID.Int64)
	if errors.Is(err, db.ErrTerminalSessionNotFound) {
		return r, nil
	}
	if err != nil {
		return r, fmt.Errorf("the ask's session: %w", err)
	}
	wts, err := d.SessionWorktrees(ctx, s.ID)
	if err != nil {
		return r, fmt.Errorf("the session's worktrees: %w", err)
	}
	r.Worktrees = []string{s.FolderPath}
	for _, w := range wts {
		r.Worktrees = append(r.Worktrees, w.Root)
	}
	return r, nil
}

const (
	mergeVerb = `(?:\b(?:merg(?:e|es|ed|ing)|squash(?:es|ed|ing)?|land(?:s|ed|ing)?)\b|(?:мерж|мердж|влей|влит|влив|влил)\p{L}*)`
	// sharedBranch and pullRequest are what a merge the owner decides names.
	sharedBranch = `(?:\b(?:main|master|trunk)\b|мастер|мейн)`
	pullRequest  = `(?:\b(?:prs?|mrs?|(?:pull|merge)[\s-]+requests?)\b|/(?:pulls?|merge_requests)/\d+` +
		`|пулл?[\s-]*реквест|(?:^|[^\p{L}])ПР(?:$|[^\p{L}]))`
	mergeObject  = `(?:` + pullRequest + `|` + sharedBranch + `|#\d+)`
	sameSentence = `(?:[^.!?\n]|[.!?]\S)*?`
)

var (
	mergeCommand = regexp.MustCompile(`(?i)\b(?:gh\s+pr|glab\s+mr)\b[^\n]*?\smerge\b`)
	mergeInWords = regexp.MustCompile(`(?i)` + mergeVerb + sameSentence + mergeObject + `|` + mergeObject + sameSentence + mergeVerb)
	// mergeAlone is the verb with nothing named, or a pronoun: what is merged
	// stands elsewhere in the ask (a bare number there is no pull request).
	mergeAlone     = regexp.MustCompile(`(?i)` + mergeVerb + `(?:\s+(?:it|them|его|её|их))?\s*(?:[?!.,;\n]|$)`)
	mergeAnyObject = regexp.MustCompile(`(?i)` + pullRequest + `|` + sharedBranch)

	commitCommand = regexp.MustCompile(`(?i)\bgit\b[^\n]*?\scommit\b`)
	commitMessage = regexp.MustCompile(`(\s(?:-[a-z]*m|--message)[=\s]*)(?:"(?:\\.|[^"\\])*"|'[^']*')`)
	// gitMergeMain is main merged into the branch that is checked out.
	gitMergeMain = regexp.MustCompile("(?i)\\bgit\\s+merge((?:\\s+-\\S+)*)\\s+[`\"'*]*(?:(?:origin|upstream)/)?(?:main|master|trunk)([\\s`\"'*.,:;?!)&|]|$)")
	// mergeMainInto is main (or the main something) merged into what the rest
	// of the sentence says.
	mergeMainInto = regexp.MustCompile("(?i)" + mergeVerb + "\\s+(?:(?:the|latest|current)\\s+)*[`\"'*]*(?:(?:origin|upstream)/)?" + sharedBranch +
		"[`\"'*]*((?:\\s+[\\w-]+){0,3}?)\\s+(?:into|to|in|в)(\\s(?:[^.!?\\n]|[.!?]\\S)*)")
	// fastForwardMain moves main itself; "my branch to main" does not.
	fastForwardMain = regexp.MustCompile("(?i)\\bfast[\\s-]?forward(?:s|ed|ing)?\\s+(?:" + sameSentence + "\\b(?:into|onto)\\s+)?(?:the\\s+)?[`\"'*]*(?:(?:origin|upstream)/)?(?:main|master|trunk)\\b")
	// pathWord is a run of letters a file name or a path can have; mainWord a
	// branch's name in one, and codeMain the main of a program.
	pathWord         = regexp.MustCompile(`[\p{L}\d_./-]+`)
	mainWord         = regexp.MustCompile(`(?i)main|master|trunk`)
	onlyMain         = regexp.MustCompile(`(?i)^(?:(?:refs/heads|origin|upstream)/)*(?:main|master|trunk)(?:/(?:main|master|trunk))*[./-]*$`)
	codeMain         = regexp.MustCompile(`\b(func|package)\s+main\b`)
	sharedBranchName = regexp.MustCompile(`(?i)` + sharedBranch)
)

// namesMerge reports a text that names a merge of a pull request or into a
// shared branch. The word alone ("Merge the settings into one file") is none,
// and neither are the merges ordinaryMerges knows. A pattern, on the closed
// side: a merge that names main without a direction counts.
func namesMerge(text string) bool {
	if mergeCommand.MatchString(text) || mergeCommand.MatchString(markdownMarks.Replace(text)) {
		return true
	}
	text = ordinaryMerges(withoutMainNames(text))
	for _, t := range []string{text, markdownMarks.Replace(text)} {
		if fastForwardMain.MatchString(t) || mergeInWords.MatchString(t) || mergeAlone.MatchString(t) && mergeAnyObject.MatchString(t) {
			return true
		}
	}
	return false
}

// withoutMainNames is text without the main, master or trunk that is part of a
// file name, a path or a program (main.go, cmd/main.go, func main): no branch.
func withoutMainNames(text string) string {
	text = codeMain.ReplaceAllString(text, "$1 name")
	return pathWord.ReplaceAllStringFunc(text, func(w string) string {
		if onlyMain.MatchString(w) {
			return w
		}
		return mainWord.ReplaceAllString(w, "name")
	})
}

// ordinaryMerges is text with the merges any session makes put in other words:
// a commit's quoted message, and main brought into another branch.
func ordinaryMerges(text string) string {
	if at := commitCommand.FindStringIndex(text); at != nil {
		text = text[:at[1]] + commitMessage.ReplaceAllString(text[at[1]:], "${1}message")
	}
	text = gitMergeMain.ReplaceAllString(text, "git update$1$2")
	return mergeMainInto.ReplaceAllStringFunc(text, func(s string) string {
		m := mergeMainInto.FindStringSubmatch(s)
		if mergeAnyObject.MatchString(m[1]) || sharedBranchName.MatchString(m[2]) {
			return s
		}
		return "update" + m[2]
	})
}

var (
	commandStart = regexp.MustCompile("(?:^|[\\s`\"'“«(:])([\\p{L}\\d./~])")
	// commandEnds are the places prose can end a command it quotes.
	commandEnds = []*regexp.Regexp{regexp.MustCompile("[`\"'”»)]"), regexp.MustCompile(`[.,:;!?](?:\s|$)`)}
)

// maxQuotedCommand is how many bytes of a line are read as one command: every
// word begins one, so a long line would be read over and over.
const maxQuotedCommand = 400

// namesOwnersCommand reports a command somewhere in text that Classify gives
// to the owner. Prose does not say where a command begins or ends, so every
// word of a line may begin one, and the line, a quote's or bracket's end and
// a sentence's end may end it.
func namesOwnersCommand(text string, base PermissionAsk, extra []db.WatchmanExtraLimit) bool {
	owners := func(command string) bool {
		base.Summary = command
		return Classify(base, extra).Class == ClassOwner
	}
	for line := range strings.SplitSeq(strings.ReplaceAll(text, "\\\n", " "), "\n") {
		for _, m := range commandStart.FindAllStringSubmatchIndex(line, -1) {
			rest := line[m[2]:]
			if len(rest) > maxQuotedCommand {
				// A later part that is the owner's begins at its own word.
				rest = rest[:strings.LastIndexByte(rest[:maxQuotedCommand], ' ')+1]
			}
			if owners(rest) {
				return true
			}
			for _, end := range commandEnds {
				if at := end.FindStringIndex(rest); at != nil && owners(rest[:at[0]]) {
					return true
				}
			}
		}
	}
	return false
}
