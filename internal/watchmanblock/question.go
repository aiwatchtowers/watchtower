package watchmanblock

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"watchtower/internal/db"
	"watchtower/internal/textutil"
	"watchtower/internal/watchman"
)

// Question is what the owner is asked about a stopped command, a line for
// each owner's action in it; Go writes it, no model. Every form is read word
// by word, and one with a word this file does not know is "Run this command?"
// with showCommand, so a question never sounds milder than its command. ask
// is the call's place; command takes the place of its Summary. pr is a
// merge's pull request.
func Question(command string, ask watchman.PermissionAsk, pr *db.GuardPR) (lines []string, showCommand bool) {
	r := asked{command: command, ask: ask, pr: pr}.read()
	return r.lines, r.show
}

// asked is a stopped command and what is known about it: the owner's own
// limits, the limit that stopped it ("" = not known) and the task's own
// repository ("" = not known).
type asked struct {
	command string
	ask     watchman.PermissionAsk
	extra   []db.WatchmanExtraLimit
	limit   watchman.HardLimit
	pr      *db.GuardPR
	push    *db.GuardPush // what a stopped push would do; nil = not stored
	ownRepo string
	unread  bool // the stored text of a tool's call is not the hook's
}

// reading is a question; show: the command stands right under it. merges: the
// call merges a pull request, pr as far as it is known.
type reading struct {
	lines  []string
	show   bool
	merges bool
	pr     *db.GuardPR
}

const (
	ownLimitLine = "Run a command you put on the stop list?"
	noPRLine     = "The agent did not say which pull request."

	maxLines = 5
)

var unnamedReading = reading{lines: []string{"Run this command?"}, show: true}

func (q asked) read() reading {
	q.ask.Summary = q.command
	call := watchman.ReadOwnerCall(q.ask, q.extra)
	if !call.Merges {
		return q.question(call)
	}
	if q.pr == nil && q.ask.Tool != "Bash" {
		q.pr = ToolPR(q.command)
	}
	out := q.question(call)
	out.merges, out.pr = true, q.pr
	return out
}

func (q asked) question(call watchman.OwnerCall) reading {
	quiet := !slices.ContainsFunc(call.Others, func(o watchman.OtherCommand) bool { return !o.Harmless })
	if q.unread {
		return unnamedReading
	}
	if call.Class == watchman.ClassPass && q.limit == watchman.LimitOwner {
		return reading{lines: []string{ownLimitLine}, show: true} // the owner took the limit away since
	}
	if call.Class == watchman.ClassPass && q.push != nil {
		return q.gitPush(call)
	}
	if call.Class != watchman.ClassOwner {
		return unnamedReading
	}
	if slices.ContainsFunc(call.Actions, func(a watchman.OwnerAction) bool { return a.Merges }) {
		return q.merge(call)
	}
	var lines []string
	var limits []watchman.HardLimit
	alone := len(call.Actions) == 1 && len(call.Others) == 0
	for _, a := range call.Actions {
		named, ok := q.action(a, alone)
		if !ok {
			return unnamedReading
		}
		limits = append(limits, a.Limits...)
		for _, l := range named {
			if !slices.Contains(lines, l) {
				lines = append(lines, l)
			}
		}
	}
	if len(lines) == 0 || len(lines) > maxLines || !quiet || q.limit != "" && !slices.Contains(limits, q.limit) {
		return unnamedReading
	}
	// The owner's own limit does not say what the command does, and the path
	// of a write not what it puts there.
	return reading{lines: lines, show: slices.Contains(lines, ownLimitLine) || writeTools[q.ask.Tool]}
}

// gitPush is the question about a push whose text shows no owner's action: only
// git knew that a name is a tag, or what the push deletes.
func (q asked) gitPush(call watchman.OwnerCall) reading {
	for _, o := range call.Others {
		if push := len(o.Words) > 1 && o.Words[0] == "git" && slices.Contains(o.Words, "push"); !push && !o.Harmless {
			return unnamedReading
		}
	}
	var lines []string
	for _, r := range q.push.Refs {
		branch, isBranch := strings.CutPrefix(r.Ref, "refs/heads/")
		deletes := r.Commit == db.NoCommit
		switch line := refLines(r.Ref, "", false, r.Forced, deletes); {
		case line != nil:
			lines = append(lines, line...)
		case !isBranch || !refName.MatchString(branch):
			return unnamedReading
		case deletes:
			lines = append(lines, "Delete the branch "+branch+" on the server?")
		}
	}
	if len(lines) == 0 || len(lines) > maxLines {
		return unnamedReading
	}
	return reading{lines: q.onServers(lines)}
}

// onServers is the lines of a push with the number of its addresses, where git
// sends it to several.
func (q asked) onServers(lines []string) []string {
	if q.push == nil {
		return lines
	}
	urls := slices.Clone(q.push.URLs)
	slices.Sort(urls)
	n := len(slices.Compact(urls))
	if n < 2 {
		return lines
	}
	servers := fmt.Sprintf("%d servers", n)
	out := make([]string, len(lines))
	for i, line := range lines {
		if out[i] = strings.Replace(line, "the server?", servers+"?", 1); out[i] == line {
			out[i] = strings.Replace(line, "?", " on "+servers+"?", 1)
		}
	}
	return out
}

// merge is the question about a merge, which stands alone in its command
// (watchman.WhyMergeBeside). Ordinary steps beside it change nothing: the
// owner's yes covers the merge alone.
func (q asked) merge(call watchman.OwnerCall) reading {
	a := call.Actions[0]
	if len(call.Actions) != 1 || slices.ContainsFunc(a.Limits, func(l watchman.HardLimit) bool {
		return l != watchman.LimitMainRef && l != watchman.LimitOutward && l != watchman.LimitOwner // outward: gh api writes
	}) {
		return unnamedReading
	}
	pr := q.pr
	if pr == nil || pr.Number <= 0 {
		return reading{lines: []string{noPRLine}}
	}
	in := ""
	if pr.Repo != "" && !strings.EqualFold(pr.Repo, q.ownRepo) && (q.ownRepo != "" || namesRepo(a, call.Others)) {
		if !repoName.MatchString(pr.Repo) {
			return unnamedReading
		}
		in = "in " + pr.Repo
	}
	into := "" // the branch, unless it is the default one
	if pr.Base != "" && (pr.Base != pr.Default || pr.BaseMoved) {
		if !refName.MatchString(pr.Base) {
			return unnamedReading
		}
		into = "into " + pr.Base
	}
	title := titleText(pr.Title)
	line := fmt.Sprintf("Pull request #%d", pr.Number)
	if in != "" {
		line += " " + in
	}
	switch {
	case pr.Moved && pr.BaseMoved && pr.HeadMoved:
		return reading{lines: []string{line + " has new commits and goes " + into + " now. Merge it as it is now?"}}
	case pr.Moved && pr.BaseMoved:
		return reading{lines: []string{line + " goes " + into + " now. Merge it as it is now?"}}
	case pr.Moved && into != "":
		return reading{lines: []string{line + " has new commits. Merge it " + into + " as it is now?"}}
	case pr.Moved:
		return reading{lines: []string{line + " has new commits. Merge it as it is now?"}}
	}
	line = fmt.Sprintf("Merge pull request #%d", pr.Number)
	if title != "" {
		line += `, "` + title + `"`
	}
	if in != "" {
		line += ", " + in
	}
	switch {
	case into != "" && title == "" && in == "":
		line += " " + into
	case into != "":
		line += ", " + into
	}
	return reading{lines: []string{line + "?"}}
}

// namesRepo reports a merge that may be in another repository than the one of
// the task's folder.
func namesRepo(a watchman.OwnerAction, others []watchman.OtherCommand) bool {
	return a.Assigned || !a.InProject || strings.HasPrefix(a.Words[0], "mcp__") || slices.ContainsFunc(a.Words, func(w string) bool {
		return strings.Contains(w, "/") || strings.HasPrefix(w, "--repo") || repoFlag.MatchString(w)
	}) || slices.ContainsFunc(others, func(o watchman.OtherCommand) bool { return len(o.Words) > 0 && o.Words[0] == "export" })
}

var (
	repoName = regexp.MustCompile(`^[\w.-]+/[\w.-]+$`)
	repoFlag = regexp.MustCompile(`^-[A-Za-z]*R`)
	// refName is a branch, tag or release a question can name.
	refName = regexp.MustCompile(`^[\pL\pN][\pL\pN._/@+-]{0,99}$`)
	// filePath is a path a question can name: nothing that reads as more
	// than a path.
	filePath = regexp.MustCompile(`^[\pL\pM\pN ._/~*@+,=:()&#%-]{1,200}$`)
)

// titleText is a pull request's title on one line without control and
// invisible characters.
func titleText(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case !unicode.IsPrint(r):
			return -1
		}
		return r
	}, s)
	return textutil.Truncate(strings.Join(strings.Fields(s), " "), 120, "…")
}

// action are the lines of one command; ok is false when a word or a limit of
// it has no line. alone: the call is this command.
func (q asked) action(a watchman.OwnerAction, alone bool) (lines []string, ok bool) {
	if len(a.Words) == 0 {
		return nil, false
	}
	left := slices.Clone(a.Limits)
	take := func(l watchman.HardLimit) bool {
		i := slices.Index(left, l)
		if i >= 0 {
			left = slices.Delete(left, i, i+1)
		}
		return i >= 0
	}
	if q.ask.Tool != "Bash" {
		lines = toolLines(a, take)
	} else if named, covers := q.commandLines(a); len(named) > 0 {
		lines = named
		for _, l := range covers {
			take(l)
		}
	}
	bash := q.ask.Tool == "Bash"
	if bash && a.Writes && len(a.SystemFiles) == 0 {
		return nil, false // the file it writes has no line
	}
	deletes := bash && a.Words[0] == "rm" && len(lines) > 0
	if (deletes || !bash || alone && !a.Writes && keyReaders[a.Words[0]]) && len(a.KeyFiles) > 0 && slices.Contains(left, watchman.LimitKeyFiles) {
		named, ok := pathLines("Let the agent use the key file %s?", a.KeyFiles)
		if !ok {
			return nil, false
		}
		lines = append(lines, named...)
		take(watchman.LimitKeyFiles)
	}
	if (deletes || !bash || systemWriters[a.Words[0]]) && len(a.SystemFiles) > 0 && slices.Contains(left, watchman.LimitSystemFiles) {
		named, ok := pathLines("Change the system file %s?", a.SystemFiles)
		if !ok {
			return nil, false
		}
		lines = append(lines, named...)
		take(watchman.LimitSystemFiles)
	}
	if take(watchman.LimitOwner) {
		lines = append(lines, ownLimitLine)
	}
	return lines, len(left) == 0
}

var (
	// keyReaders only show a file; anything else may send, copy or move a key.
	keyReaders = map[string]bool{"cat": true, "head": true, "tail": true, "less": true, "more": true, "wc": true, "ls": true, "stat": true,
		"file": true, "grep": true, "egrep": true, "fgrep": true, "rg": true, "diff": true, "cmp": true}
	// systemWriters change a file and neither delete nor move one.
	systemWriters = map[string]bool{"echo": true, "printf": true, "cat": true, "tee": true, "touch": true, "cp": true, "sed": true, "gsed": true, "chmod": true}

	// messageTool is a tool that sends a message, a comment or an issue.
	messageTool = regexp.MustCompile(`(?i)send|comment|create_?(?:jira_?)?issue`)
	otherVerb   = regexp.MustCompile(`(?i)delete|merge|remove|update|edit|close|transition`)
)

// toolLines are the lines of a tool other than Bash, apart from its files.
func toolLines(a watchman.OwnerAction, take func(watchman.HardLimit) bool) (lines []string) {
	name := toolName(a.Words[0])
	if messageTool.MatchString(name) && !otherVerb.MatchString(name) && take(watchman.LimitOutward) {
		lines = append(lines, "Send a message other people will see?")
	}
	if take(watchman.LimitStandingGrant) {
		lines = append(lines, "Change the agent's own permissions?")
	}
	return lines
}

// pathLines is a line for each path; ok is false for a path a line cannot
// name.
func pathLines(format string, paths []string) (lines []string, ok bool) {
	home, err := os.UserHomeDir()
	for _, p := range paths {
		if err == nil && (p == home || strings.HasPrefix(p, home+"/")) {
			p = "~" + strings.TrimPrefix(p, home)
		}
		if !filePath.MatchString(p) {
			return nil, false
		}
		lines = append(lines, fmt.Sprintf(format, p))
	}
	return lines, len(lines) > 0
}

// commandLines are the lines of a shell command by its own form and the
// limits they cover; none for a form this file does not know.
func (q asked) commandLines(a watchman.OwnerAction) (lines []string, covers []watchman.HardLimit) {
	w := a.Words
	if w[0] == "rm" {
		if a.DeletesMore || len(a.Deletes) == 0 {
			return nil, nil
		}
		lines, _ = pathLines("Delete %s? It is outside the project.", a.Deletes)
		return lines, []watchman.HardLimit{watchman.LimitDeleteOutside}
	}
	if a.Assigned || !a.Fixed {
		return nil, nil
	}
	switch {
	case w[0] == "git" && len(w) > 1 && a.InProject:
		branch := ""
		if a.Here && q.ask.Branch != nil && q.ask.Branch.Current != "HEAD" {
			branch = q.ask.Branch.Current
		}
		switch w[1] {
		case "push":
			lines, covers = pushLines(w[2:], branch)
			return q.onServers(lines), covers
		case "rebase":
			return rebaseLines(w[2:], branch)
		case "tag":
			return tagLines(w[2:])
		case "reset", "branch", "checkout", "switch":
			return moveLines(w[1], w[2:], branch)
		}
	case w[0] == "gh" && len(w) > 2:
		if w[1] == "release" && a.InProject {
			return releaseLines(w[2], w[3:])
		}
		if (w[1] == "pr" || w[1] == "issue") && sendsMessage(w[1], w[2], w[3:]) {
			return []string{"Send a message other people will see?"}, []watchman.HardLimit{watchman.LimitOutward}
		}
	case slices.Contains([]string{"mail", "mailx", "sendmail", "mutt"}, w[0]):
		return []string{"Send a message other people will see?"}, []watchman.HardLimit{watchman.LimitOutward}
	case uploads(w):
		return []string{"Send a build to TestFlight?"}, []watchman.HardLimit{watchman.LimitTestFlight}
	}
	return nil, nil
}

// options are the options of a command this file knows; each list holds
// names split by blanks. flags take no value, valued take one.
type options struct{ flags, valued string }

// parse reads args. ok is false for an option that is on neither list, and
// for a flag with a value.
func (o options) parse(args []string) (got map[string]string, pos []string, ok bool) {
	flags, valued := strings.Fields(o.flags), strings.Fields(o.valued)
	got = map[string]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return got, append(pos, args[i+1:]...), true
		case !strings.HasPrefix(a, "-") || a == "-":
			pos = append(pos, a)
		case strings.HasPrefix(a, "--"):
			name, value, attached := strings.Cut(a, "=")
			switch {
			case slices.Contains(valued, name):
				if !attached {
					if i++; i == len(args) {
						return nil, nil, false
					}
					value = args[i]
				}
			case attached || !slices.Contains(flags, name):
				return nil, nil, false
			}
			got[name] = value
		default:
			for j := 1; j < len(a); j++ {
				name := "-" + a[j:j+1]
				if slices.Contains(flags, name) {
					got[name] = ""
					continue
				}
				if !slices.Contains(valued, name) {
					return nil, nil, false
				}
				value := a[j+1:]
				if value == "" {
					if i++; i == len(args) {
						return nil, nil, false
					}
					value = args[i]
				}
				got[name] = value
				break
			}
		}
	}
	return got, pos, true
}

func has(got map[string]string, names ...string) bool {
	return slices.ContainsFunc(names, func(n string) bool { _, ok := got[n]; return ok })
}

func historyLine(branch string) string {
	return "Replace the history of the branch " + branch + "? Others may lose their work."
}

const (
	allTagsLine = "Send all tags to the server?"
	toMainLine  = "Send this work to the main branch?"
)

// pushLines: every ref of the push has a line, or there is none at all.
func pushLines(args []string, current string) (lines []string, covers []watchman.HardLimit) {
	args = slices.Clone(args)
	for i, a := range args {
		if strings.HasPrefix(a, "--force-with-lease=") {
			args[i] = "--force-with-lease"
		}
	}
	got, pos, ok := options{flags: "-f --force --force-with-lease --force-if-includes -u --set-upstream -q --quiet -v --verbose --progress --no-progress " +
		"--porcelain --atomic -d --delete --tags --follow-tags --all --branches"}.parse(args)
	if !ok || len(pos) > 0 && pos[0] != "origin" { // another server
		return nil, nil
	}
	forced, deletes := has(got, "-f", "--force", "--force-with-lease", "--force-if-includes"), has(got, "-d", "--delete")
	all, tags := has(got, "--all", "--branches"), has(got, "--tags", "--follow-tags")
	refs := pos[min(1, len(pos)):]
	covers = []watchman.HardLimit{watchman.LimitMainRef, watchman.LimitTag, watchman.LimitForcePush}
	if all && (forced || deletes || len(refs) > 0) || tags && (forced || deletes) {
		return nil, nil
	}
	if all {
		lines = append(lines, "Send all branches to the server?")
	}
	if len(refs) == 0 && !all && forced {
		refs = []string{current}
	}
	for i := 0; i < len(refs); i++ {
		tag := refs[i] == "tag"
		if tag {
			if i++; i == len(refs) {
				return nil, nil
			}
		}
		line := refLines(refs[i], current, tag, forced, deletes)
		if line == nil {
			return nil, nil
		}
		lines = append(lines, line...)
	}
	if tags {
		lines = append(lines, allTagsLine)
	}
	return lines, covers
}

// refLines are the lines of one ref of a push; nil when it has none.
func refLines(spec, current string, tag, forced, deletes bool) []string {
	spec, plus := strings.CutPrefix(spec, "+")
	forced = forced || plus
	src, dst, split := strings.Cut(spec, ":")
	if !split {
		dst = src
	}
	if deletes && split {
		return nil
	}
	deletes = deletes || split && src == ""
	if dst == "HEAD" || dst == "@" {
		dst = current
	}
	if name, ok := strings.CutPrefix(dst, "refs/tags/"); ok {
		tag, dst = true, name
	}
	dst = strings.TrimPrefix(dst, "refs/heads/")
	isMain := dst == "main" || dst == "master"
	switch {
	case !refName.MatchString(dst) || strings.HasPrefix(dst, "refs/"):
		return nil
	case tag && deletes:
		return []string{"Delete the version tag " + dst + "?"}
	case tag && forced:
		return []string{"Move the version tag " + dst + " to other code?"}
	case tag:
		return []string{"Create the version tag " + dst + "?"}
	case deletes && isMain && !forced:
		return []string{"Delete the main branch on the server?"}
	case deletes:
		return nil
	case isMain && forced:
		return []string{toMainLine, historyLine(dst)}
	case isMain:
		return []string{toMainLine}
	case forced:
		return []string{historyLine(dst)}
	}
	return nil
}

func rebaseLines(args []string, current string) ([]string, []watchman.HardLimit) {
	got, pos, ok := options{flags: "-i --interactive --autostash --no-autostash --autosquash -q --quiet -v --verbose -r --rebase-merges", valued: "--onto"}.parse(args)
	if !ok || len(pos) == 0 || len(pos) > 2 {
		return nil, nil
	}
	onto, branch := pos[0], current
	if has(got, "--onto") {
		onto = got["--onto"]
	}
	if len(pos) == 2 {
		branch = pos[1]
	}
	onto = strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(onto, "refs/heads/"), "origin/"), "upstream/")
	if onto != "main" && onto != "master" || !refName.MatchString(branch) {
		return nil, nil
	}
	return []string{"Rebuild the branch " + branch + " on top of " + onto + "? Its history changes."}, []watchman.HardLimit{watchman.LimitMainRef}
}

func tagLines(args []string) (lines []string, covers []watchman.HardLimit) {
	got, pos, ok := options{flags: "-a --annotate -s --sign -f --force -d --delete", valued: "-m --message -F --file -u --local-user"}.parse(args)
	if !ok || len(pos) == 0 || !refName.MatchString(pos[0]) {
		return nil, nil
	}
	covers = []watchman.HardLimit{watchman.LimitTag}
	switch {
	case has(got, "-d", "--delete"):
		for _, name := range pos {
			if !refName.MatchString(name) {
				return nil, nil
			}
			lines = append(lines, "Delete the version tag "+name+"?")
		}
		return lines, covers
	case len(pos) > 2:
		return nil, nil
	case has(got, "-f", "--force"):
		return []string{"Move the version tag " + pos[0] + " to other code?"}, covers
	}
	return []string{"Create the version tag " + pos[0] + "?"}, covers
}

// moveLines: a branch set to other code, by git reset --hard, branch -f,
// checkout -B or switch -C.
func moveLines(sub string, args []string, current string) ([]string, []watchman.HardLimit) {
	known := map[string]options{
		"reset":    {flags: "--hard -q --quiet"},
		"branch":   {flags: "-f --force -q --quiet"},
		"checkout": {flags: "-q --quiet", valued: "-B"},
		"switch":   {flags: "-q --quiet", valued: "-C --force-create"},
	}[sub]
	got, pos, ok := known.parse(args)
	if !ok || len(pos) > 2 {
		return nil, nil
	}
	branch := current
	switch sub {
	case "reset": // with no other commit it only drops the changes of the folder
		if len(pos) != 1 || pos[0] == "HEAD" || pos[0] == "@" {
			return nil, nil
		}
	case "branch":
		if len(pos) == 0 {
			return nil, nil
		}
		branch = pos[0]
	default:
		branch = got["-B"] + got["-C"] + got["--force-create"]
	}
	if !refName.MatchString(branch) {
		return nil, nil
	}
	return []string{historyLine(branch)}, []watchman.HardLimit{watchman.LimitResetShared}
}

func releaseLines(verb string, args []string) (lines []string, covers []watchman.HardLimit) {
	const text = "-t --title -n --notes -F --notes-file"
	known, ok := map[string]options{
		"create": {flags: "-d --draft -p --prerelease --generate-notes --latest --verify-tag --fail-on-no-commits --notes-from-tag",
			valued: text + " --target --notes-start-tag --discussion-category"},
		"edit":   {valued: text},
		"delete": {flags: "-y --yes --cleanup-tag"},
	}[verb]
	if !ok {
		return nil, nil
	}
	got, pos, ok := known.parse(args)
	if !ok || len(pos) == 0 || verb != "create" && len(pos) > 1 || !refName.MatchString(pos[0]) { // create: the files after the name
		return nil, nil
	}
	covers = []watchman.HardLimit{watchman.LimitRelease}
	switch verb {
	case "create":
		return []string{"Publish the release " + pos[0] + "?"}, covers
	case "edit":
		return []string{"Change the release " + pos[0] + "?"}, covers
	}
	lines = []string{"Delete the release " + pos[0] + "?"}
	if has(got, "--cleanup-tag") {
		lines = append(lines, "Delete the version tag "+pos[0]+"?")
	}
	return lines, covers
}

// sendsMessage reports a new comment or issue on GitHub. Its text may come
// from the shell in quotes (a heredoc), which adds no option.
func sendsMessage(group, verb string, args []string) bool {
	const text = "-b --body -F --body-file -R --repo"
	known := options{valued: text}
	switch {
	case verb == "comment":
	case group == "issue" && (verb == "create" || verb == "new"):
		known.valued += " -t --title -l --label -a --assignee -m --milestone -p --project"
	default:
		return false
	}
	_, pos, ok := known.parse(args)
	return ok && len(pos) <= 1
}

// uploads reports a command that does nothing but send a build to TestFlight.
func uploads(w []string) bool {
	switch rest := w[1:]; w[0] {
	case "altool":
		return slices.ContainsFunc(rest, func(a string) bool { return a == "--upload-app" || a == "--upload-package" })
	case "fastlane":
		return slices.Equal(rest, []string{"upload_to_testflight"}) || slices.Equal(rest, []string{"pilot", "upload"})
	case "make":
		return len(rest) == 1 && slices.Contains([]string{"testflight", "mobile-testflight", "mobile-testflight-upload"}, rest[0])
	}
	return false
}
