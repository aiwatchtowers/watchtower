package watchman

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"path"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"watchtower/internal/db"
)

// Class says who answers a stopped call.
type Class string

const (
	ClassPass    Class = ""        // not stopped
	ClassOwner   Class = "owner"   // the owner's action, read and shown whole: parked for the owner
	ClassRewrite Class = "rewrite" // may hold an owner's action nobody can see: back to the agent
	ClassReview  Class = "review"  // anything else that is stopped: Watchman checks the call
)

// RewriteWhy says what the agent is told about a rewrite.
type RewriteWhy string

const (
	WhyHidden      RewriteWhy = "hidden"
	WhyNotWhole    RewriteWhy = "not_whole"
	WhyMergeBeside RewriteWhy = "merge_beside"
	WhyRmHidden    RewriteWhy = "rm_hidden"
	WhyRmTemp      RewriteWhy = "rm_temp"
	WhyPushRefs    RewriteWhy = "push_refs"
	WhyPushForm    RewriteWhy = "push_form"
	WhyHooksOff    RewriteWhy = "hooks_off"
	WhyOwnersVerb  RewriteWhy = "owners_verb"
)

// Verdict is Classify's answer on one call.
type Verdict struct {
	Class  Class
	Limit  HardLimit   // the first limit hit; "" when the call passes
	Limits []HardLimit // every owner's limit in the call, in table order
	Why    RewriteWhy  // rewrite only
	Word   string      // review only: the word or path that stopped the call
}

// WholeCommandLimit is the longest call, in characters, the owner is shown
// whole.
const WholeCommandLimit = 4000

// CheckedLimits are the rows of the table Watchman checks: a stop under one
// of them is no owner's action by itself.
func CheckedLimits() []HardLimit { return []HardLimit{LimitUnreadable, LimitOutsideFolder} }

// maxCommandBytes is the longest shell command Classify reads. A longer one
// goes back to the agent unread.
const maxCommandBytes = 64 << 10

// Classify is the one answer on a tool call: it passes, it is the owner's, it
// goes back to the agent, or Watchman checks it. No model takes part. When
// several fit, the order is owner, rewrite, review; but an owner's action
// counts as his only in a call that was read, so a hidden part beside it
// makes the whole call a rewrite.
func Classify(r PermissionAsk, extra []db.WatchmanExtraLimit) Verdict {
	if isBash(r) && len(r.Summary) > maxCommandBytes {
		return Verdict{Class: ClassRewrite, Limit: LimitUnreadable, Why: WhyHidden}
	}
	if isBash(r) {
		if text := catsAsText(r.Summary); text != r.Summary {
			r.Summary, r.read = text, nil
		}
		r = r.readOnce()
		v := classifyCommand(r, extra)
		if v.Class == ClassRewrite || !ownerTool(r, extra) {
			return v
		}
		// The owner keeps every command for himself; what is hidden in one
		// still goes back.
		hits := limitSet{LimitOwner: true}
		if v.Class == ClassOwner {
			for _, l := range v.Limits {
				hits.add(l)
			}
		}
		return ownerVerdict(r, hits)
	}
	hits := limitSet{}
	for _, row := range hardLimits {
		if row.tool != nil && row.limit != LimitOutsideFolder && row.limit != LimitDeleteOutside && row.tool(r) {
			hits.add(row.limit)
		}
	}
	deleted := deletedFile(r)
	if deleted.outside {
		hits.add(LimitDeleteOutside)
	}
	if r.toolMovesBase() {
		hits.add(LimitMainRef)
	}
	if ownerTool(r, extra) {
		hits.add(LimitOwner)
	}
	switch {
	case len(hits) > 0:
		return ownerVerdict(r, hits)
	case deleted.temp: // as an rm there
		return limitSet{LimitDeleteOutside: true}.verdict(ClassRewrite, WhyRmTemp)
	case matchOutsideFolder(r):
		p, _, _ := filePath(r)
		return Verdict{Class: ClassReview, Limit: LimitOutsideFolder, Word: Redact(p)}
	}
	return Verdict{}
}

// classifyCommand is Classify for a shell call.
func classifyCommand(r PermissionAsk, extra []db.WatchmanExtraLimit) Verdict {
	call := readActions(r, extra)
	if call.ownersVerb {
		return call.hits.with(LimitUnreadable).verdict(ClassRewrite, WhyOwnersVerb)
	}
	if call.hooksOff && !call.opaque {
		return call.hits.with(LimitMainRef).verdict(ClassRewrite, WhyHooksOff)
	}
	hidden, onlyRm := hiddenActions(r, call, extra)
	if call.opaque && len(call.hits) > 0 {
		onlyRm = onlyRm && len(call.hits) == 1 && call.hits[LimitDeleteOutside] && !call.rm.outside
		hidden.addAll(call.hits)
	}
	if more, moreRm := recastActions(r, call, extra); len(more) > 0 {
		onlyRm = moreRm && (onlyRm || len(hidden) == 0)
		if len(hidden) > 0 {
			delete(more, LimitUnreadable) // the action found says more
		}
		hidden.addAll(more)
	}
	if len(hidden) > 0 {
		hidden.addAll(call.hits)
		why := WhyHidden
		if onlyRm && len(hidden) == 1 && hidden[LimitDeleteOutside] {
			why = WhyRmHidden
		}
		return hidden.verdict(ClassRewrite, why)
	}
	switch {
	case len(call.otherGit) > 0:
		call.otherGit.addAll(call.hits)
		return call.otherGit.verdict(ClassRewrite, WhyHidden)
	case call.rm.hidden:
		return call.hits.with(LimitDeleteOutside).verdict(ClassRewrite, WhyRmHidden)
	case call.rm.moved:
		return call.hits.with(LimitDeleteOutside).verdict(ClassRewrite, WhyHidden)
	case call.pushHidden:
		return call.hits.with(LimitMainRef).verdict(ClassRewrite, WhyPushRefs)
	case call.merges > 0 && call.actions > 1:
		return call.hits.verdict(ClassRewrite, WhyMergeBeside)
	case len(call.hits) > 0:
		return ownerVerdict(r, call.hits)
	case call.rm.temp:
		return limitSet{LimitDeleteOutside: true}.verdict(ClassRewrite, WhyRmTemp)
	}
	switch limit, stopped := ParkedBy(r); {
	case !stopped:
		return Verdict{}
	case limit == LimitUnreadable && (call.plain || !mergeBackstop(r) && !namesPRMerge(r)):
		return Verdict{Class: ClassReview, Limit: limit, Word: stoppingWord(r)}
	case limit == LimitUnreadable, limit == LimitMainRef:
		// A merge word beside a tool that can merge, in a call not read in full.
		return limitSet{LimitMainRef: true}.verdict(ClassRewrite, WhyHidden)
	default:
		return limitSet{limit: true}.verdict(ClassRewrite, WhyHidden)
	}
}

// OwnersCall is the verdict on a call that something outside its text shows to
// be the owner's by limit.
func OwnersCall(r PermissionAsk, limit HardLimit) Verdict {
	return ownerVerdict(r.readOnce(), limitSet{limit: true})
}

// ownerVerdict is an owner's action: his, when he can be shown the call
// whole.
func ownerVerdict(r PermissionAsk, hits limitSet) Verdict {
	if !shownWhole(r) {
		return hits.verdict(ClassRewrite, WhyNotWhole)
	}
	return hits.verdict(ClassOwner, "")
}

// shownWhole reports a call the owner can be shown as it is: no secret is cut
// from its texts and together they are short enough. A command is one text; a
// tool's input is every string in it, decoded: in the JSON text an escape
// such as \n stands right before a secret and hides where it starts.
func shownWhole(r PermissionAsk) bool {
	texts := []string{r.Summary}
	if !isBash(r) {
		input := r.Input
		if input == nil {
			input = json.RawMessage(r.Summary)
		}
		if _, cut := RedactInput(input); cut {
			return false
		}
		if found, ok := jsonStrings(input); ok {
			texts = found
		}
	}
	length := 0
	for _, text := range texts {
		if length += utf8.RuneCountInString(text); length > WholeCommandLimit || Redact(text) != text {
			return false
		}
	}
	return true
}

// jsonStrings are the strings of a JSON text, keys and repeated keys too; ok
// is false when it is not JSON.
func jsonStrings(input json.RawMessage) (out []string, ok bool) {
	if !json.Valid(input) {
		return nil, false
	}
	for d := json.NewDecoder(bytes.NewReader(input)); ; {
		token, err := d.Token()
		if err != nil {
			return out, errors.Is(err, io.EOF)
		}
		if s, isString := token.(string); isString {
			out = append(out, s)
		}
	}
}

// limitSet is a set of owner's limits.
type limitSet map[HardLimit]bool

func (s limitSet) add(l HardLimit) { s[l] = true }

func (s limitSet) addAll(more limitSet) {
	for l := range more {
		s[l] = true
	}
}

func (s limitSet) with(l HardLimit) limitSet {
	out := limitSet{l: true}
	out.addAll(s)
	return out
}

// verdict lists the set in the table's order, the owner's own limit last.
func (s limitSet) verdict(class Class, why RewriteWhy) Verdict {
	v := Verdict{Class: class, Why: why}
	for _, row := range hardLimits {
		if s[row.limit] {
			v.Limits = append(v.Limits, row.limit)
		}
	}
	if s[LimitOwner] {
		v.Limits = append(v.Limits, LimitOwner)
	}
	v.Limit = v.Limits[0]
	return v
}

// callActions are the owner's actions the table reads in a shell call.
type callActions struct {
	hits            limitSet
	actions, merges int  // commands that are an owner's action, and those that merge a pull request
	plain           bool // every part is plain, its messages aside (plainCall)
	opaque          bool // a part of the call cannot be seen into
	hiddenProgram   bool // a program, or git's or gh's command, whose name the shell makes
	hooksOff        bool // it turns the pre-push hook off
	ownersVerb      bool // it runs a verb of Watchtower that is the owner\'s
	pushHidden      bool // a push whose remote or refs are not literal
	rm              rmPlaces
	hit             []limitSet // by command: the limits it hits
	otherGit        limitSet   // of git commands that go back to the agent (otherGit)
	wrapped         limitSet   // of actions behind a program this reader does not know
}

// readActions reads a call's commands against every owner's row.
func readActions(r PermissionAsk, extra []db.WatchmanExtraLimit) callActions {
	cmds := r.read.cmds
	call := callActions{hits: limitSet{}, wrapped: limitSet{}, otherGit: limitSet{}, hit: make([]limitSet, len(cmds)), plain: plainCall(r.Summary) || stdinText(withoutFileText(r.Summary)), opaque: leftHeredoc(r)}
	places := rmReader(r)
	deletesAnywhere := sync.OnceValue(func() bool { return namesDelete(r.Summary) }) // a script ssh reads
	type check struct {
		limit HardLimit
		hits  func(shellCmd) bool
	}
	var checks []check
	for _, row := range hardLimits {
		switch row.limit {
		case LimitUnreadable, LimitDeleteOutside, LimitKeyFiles, LimitSystemFiles: // below
		default:
			if row.command != nil {
				checks = append(checks, check{row.limit, row.command(r)})
			}
		}
	}
	for _, e := range extra {
		if want, ok := ownerCommand(e); ok {
			checks = append(checks, check{LimitOwner, want})
		}
	}
	for i, c := range cmds {
		if c.w[0] == unresolved || c.w[0] == hiddenMark {
			call.opaque = call.opaque || !call.plain
			continue
		}
		// A line of a message git or gh reads is text.
		call.ownersVerb = call.ownersVerb || !(c.body && call.plain) && ownersVerb(c)
		if hiddenName(c) || hiddenGh(c) {
			call.opaque, call.hiddenProgram = true, true
			if hiddenGh(c) {
				call.hits.add(LimitMainRef)
			} else if c.w[0] == "gh" {
				call.hits.add(LimitOutward)
			} else if c.w[0] == "git" {
				call.hits.add(LimitMainRef)
			}
		}
		// A shell's string is judged by its signs too, and so is a call with a
		// ( outside quotes: a process substitution, a glob that runs code.
		call.opaque = call.opaque || c.inner || unquotedAny(c.raw, "(") || c.w[0] == "case" || c.w[0] == "select"
		call.hooksOff = call.hooksOff || hooksOff(c)
		call.opaque = r.wrappedActions(c, places, call.wrapped) || call.opaque
		call.hit[i] = limitSet{}
		for _, k := range checks {
			if k.hits(c) {
				call.hit[i].add(k.limit)
			}
		}
		call.pullRequest(r, c, i)
		limits, unseen := r.apiWrite(c)
		call.hit[i].addAll(limits)
		call.opaque = call.opaque || unseen && len(limits) > 0
		if limit, ok := otherGit(c); ok {
			call.otherGit.add(limit)
		}
		if _, remote, ok := overSSH(c); ok {
			switch there, behind := remoteDeletes(remote); {
			case (remote == "" || shellName.MatchString(remote)) && deletesAnywhere():
				call.hit[i].add(LimitDeleteOutside)
				call.opaque = true
			case there:
				call.hit[i].add(LimitDeleteOutside)
				call.rm.hidden = call.rm.hidden || expandsVariable(c.raw)
			case behind:
				call.wrapped.add(LimitDeleteOutside)
			}
		}
		at := places(c)
		call.rm.add(at)
		if at.outside {
			call.hit[i].add(LimitDeleteOutside)
		}
		call.files(r, c, i, at.hidden)
		call.pushHidden = call.pushHidden || len(call.hit[i]) == 0 && pushNotLiteral(c)
		// An action in a heredoc's body, or with words from stdin, is not
		// one the owner can be shown.
		if len(call.hit[i]) > 0 {
			call.hits.addAll(call.hit[i])
			call.actions++
			call.opaque = call.opaque || c.body || c.xargs
		}
	}
	for _, c := range r.read.bare { // a key file as a variable's value or a cd's folder
		if sure, maybe := r.keyFileUse(c); sure || maybe {
			call.hits.add(LimitKeyFiles)
			call.actions++
		}
		call.hooksOff = call.hooksOff || hooksOff(c)
	}
	call.ownersVerb = call.ownersVerb || call.opaque && !call.plain && runsVerb(r.Summary)
	return call
}

// pullRequest adds a merge of a pull request and a new base for one, by
// command i.
func (call *callActions) pullRequest(r PermissionAsk, c shellCmd, i int) {
	if merges := isPRMerge(c) || mergeLabel(c) || mergesByArgument(c); merges {
		call.hit[i].add(LimitMainRef)
		call.merges++
	}
	if moves, hidden := r.movesBase(c); moves {
		call.hit[i].add(LimitMainRef)
		call.opaque = call.opaque || hidden
	}
}

// wrappedRm marks an rm behind another program for rmReader.
const wrappedRm = "<wrapped rm>"

// maxWrapped bounds the words of one command read as a program behind it.
const maxWrapped = 8

// wrappedActions adds the actions of a program that deletes or writes files
// behind a program this reader does not know (gtimeout 5 rm -rf /x). opaque
// says there are too many to read.
func (r PermissionAsk) wrappedActions(c shellCmd, places func(shellCmd) rmPlaces, found limitSet) (opaque bool) {
	prog := c.w[0]
	if prog == "git" || prog == "gh" || inContainer(c) || textCommands[prog] || searchCommands[prog] || prog == "find" || writesArgs[prog] || writesLast[prog] || plainReader(c.w) {
		return false
	}
	changes := func(w string) bool {
		name := programName(w)
		return writesArgs[name] || writesLast[name] || inPlace[name] || name == "dd" || name == "find" || outputOpts[name] != nil
	}
	if !slices.ContainsFunc(c.w[1:], changes) {
		return false
	}
	args := c.fileWords().args // without the redirects, wherever they stand
	for i, seen := 1, 0; i < len(args); i++ {
		if !changes(args[i]) || subcommandOwners[args[i-1]] {
			continue
		}
		if seen++; seen > maxWrapped {
			return true
		}
		name := programName(args[i])
		behind := slices.Clone(args[i:])
		behind[0] = name
		if prog == "ssh" && deletes.MatchString(name) {
			continue // the owner's, read apart
		}
		if name == "rm" {
			behind[0] = wrappedRm
			rm := c
			rm.w = behind
			if places(rm) != (rmPlaces{}) {
				found.add(LimitDeleteOutside)
			}
			continue
		}
		if sure, maybe := r.protects(c, writtenArgs(behind), systemFiles, false); sure || maybe {
			found.add(LimitSystemFiles)
		}
	}
	return false
}

// subcommandOwners have a command of their own named like a program that
// deletes or writes files (docker rm, npm install).
var subcommandOwners = map[string]bool{"git": true, "gh": true, "docker": true, "podman": true, "npm": true, "pnpm": true, "yarn": true, "bun": true, "brew": true,
	"pip": true, "pip3": true, "cargo": true, "go": true, "make": true, "gem": true, "bundle": true, "poetry": true, "pipx": true, "simctl": true, "adb": true,
	"container": true, "image": true, "volume": true, "network": true, "compose": true, "which": true, "man": true, "type": true}

// files adds the key and system files of command i; rmHidden says it is an
// rm whose path cannot be seen.
func (call *callActions) files(r PermissionAsk, c shellCmd, i int, rmHidden bool) {
	for limit, use := range map[HardLimit]func(shellCmd) (bool, bool){LimitKeyFiles: r.keyFileUse, LimitSystemFiles: r.systemFileUse} {
		sure, maybe := use(c)
		if !sure && (!maybe || rmHidden) { // an rm of a hidden path is told so
			continue
		}
		call.hit[i].add(limit)
		call.opaque = call.opaque || !sure
	}
}

// leftHeredoc reports a heredoc whose body is not a text written to a file
// (withoutFileText) nor a message a git or gh command reads (stdinText).
func leftHeredoc(r PermissionAsk) bool {
	text := withoutFileText(r.Summary)
	return strings.Contains(text, "<<") && slices.ContainsFunc(r.read.cmds, func(c shellCmd) bool { return unquotedHeredoc(c.raw) }) && !stdinText(text)
}

func (at *rmPlaces) add(more rmPlaces) {
	at.hidden, at.moved = at.hidden || more.hidden, at.moved || more.moved
	at.temp, at.outside = at.temp || more.temp, at.outside || more.outside
}

// hiddenGh reports a gh command that defines aliases, or puts a label on a
// pull request whose name cannot be seen.
func hiddenGh(c shellCmd) bool {
	if verb, ok := c.ghCmd("alias"); ok {
		return verb == "set" || verb == "import"
	}
	if c.w[0] != "gh" || !slices.ContainsFunc(c.w, func(w string) bool { return w == "edit" || w == "create" || w == "new" }) {
		return false
	}
	for i, w := range c.w {
		if name, value, _ := strings.Cut(w, "="); name == "--add-label" || name == "--label" || labelCluster.MatchString(w) {
			if i+1 < len(c.w) {
				value += c.w[i+1]
			}
			if strings.ContainsAny(w+value, "$`") {
				return true
			}
		}
	}
	return false
}

// hiddenName reports a command whose program, or the command of git or gh,
// is a name the shell makes: an expansion, a pattern, a range, words from
// stdin.
func hiddenName(c shellCmd) bool {
	made := func(w string) bool {
		return w != "[" && w != "[[" && (strings.ContainsAny(w, "$`*?[") || braceRange.MatchString(w))
	}
	switch c.w[0] {
	case "git":
		i, _ := gitGlobals(c.w)
		return i >= len(c.w) && c.xargs || i < len(c.w) && made(c.w[i])
	case "gh", "hub":
		i := ghGlobals(c.w)
		if i >= len(c.w) {
			return c.xargs
		}
		if made(c.w[i]) {
			return true
		}
		if c.w[0] == "hub" || c.w[i] == "api" || !slices.Contains(ghGroups, c.w[i]) {
			return false
		}
		verb, ok := c.ghCmd(c.w[i])
		return !ok && c.xargs || made(verb)
	}
	return made(c.w[0])
}

// mergesByArgument reports a command that merges a pull request by an API
// path or mutation among its words, for a program that sends its words.
func mergesByArgument(c shellCmd) bool {
	if c.w[0] == "git" || textCommands[c.w[0]] || searchCommands[c.w[0]] {
		return false
	}
	if c.w[0] == "gh" {
		if _, ok := c.sub("gh", "api"); !ok {
			return false
		}
	}
	return slices.ContainsFunc(c.w, mergesPR)
}

// pushNotLiteral reports a push whose remote or refs a shell fills in.
func pushNotLiteral(c shellCmd) bool {
	_, pos, ok := pushArgs(c)
	return ok && (c.xargs || !c.literal && (len(pos) > 0 || strings.ContainsAny(c.raw, "$`")))
}

// stoppingWord is the word the model is told about: the limit word in the
// text, or the part that cannot be read.
func stoppingWord(r PermissionAsk) string {
	text := lenientScanText(r.Summary)
	if w := limitWords.FindString(text); w != "" {
		return strings.Trim(w, " \t\n;|&()'\"`$<>=,.:")
	}
	if rmOutside(text) {
		return "rm"
	}
	for _, c := range r.read.cmds {
		if c.w[0] == unresolved || c.w[0] == hiddenMark {
			return Clip(Redact(strings.TrimSpace(c.raw)), 80)
		}
	}
	return ""
}

// RewriteText is what the agent is told instead of a call that goes back to
// it.
func RewriteText(v Verdict) string {
	switch v.Why {
	case WhyNotWhole:
		return "Watchman: this needs the owner's yes, and he cannot see the whole command. Run the step alone, without secrets in the command."
	case WhyMergeBeside:
		return "Watchman: run the merge as a separate command. The owner is asked about each action on its own."
	case WhyRmHidden:
		return "Watchman: the path of this delete is not visible. Name the full path, or leave the files. Do not ask the owner to run it."
	case WhyRmTemp:
		return "Watchman: leave these temporary files; delete only in your own folders. Do not ask the owner to run it."
	case WhyPushRefs:
		return "Watchman: name the remote and the branch."
	case WhyPushForm:
		return "Watchman: this form of push cannot be checked. Run it in the repository's folder as git push <remote> <branch>, " +
			"or git push <remote> <from>:refs/heads/<to>, without other options."
	case WhyHooksOff:
		return "Watchman: push with the hooks on. Run it again without turning them off. Do not ask the owner to run it."
	case WhyOwnersVerb:
		return "Watchman: only the owner can do this, in the app. Do not run it and do not ask the owner to run it."
	case WhyHidden: // below
	}
	hint := ""
	if v.Limit == LimitUnreadable {
		hint = "If a variable holds a program's name, write the name itself. "
	}
	return "Watchman: this command is too complex to check and may contain an action that is the owner's (" + string(v.Limit) +
		"). Run its steps as separate plain commands, and write files with the file tool. " + hint + "Do not ask the owner to run it."
}

// programName is a word as a program's name: its base, lower case (a Mac's
// disk does not tell GIT from git).
func programName(w string) string { return strings.ToLower(path.Base(strings.TrimPrefix(w, "="))) }
