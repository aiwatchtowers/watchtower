package watchmanact

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/textutil"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmanblock"
)

// A merge the owner allows (spec 2026-12-25-watchman-fewer-handoffs part 3):
// the guard hook names the pull request of the stopped command, the daemon
// reads it from GitHub, and the owner's yes gives a pass for one other command,
// the merge pinned to the head he was asked about.

// githubHost is the only host a stopped merge may name; another one comes from
// GH_HOST alone (StoppedMerge).
const githubHost = "github.com"

var (
	hostPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*(?::[0-9]+)?$`)
	repoPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_.-]+$`)
	pullAddress   = regexp.MustCompile(`^https://github\.com/([^/\s]+/[^/\s]+)/pull/([0-9]+)(?:[/?#].*)?$`)
	mergePath     = regexp.MustCompile(`^(?:https://api\.github\.com/|/)?repos/([^/\s]+/[^/\s]+)/pulls/([0-9]+)/merge$`)
	mergeMethodIn = regexp.MustCompile(`merge_method["']?\s*[=:]\s*["']?([a-z]+)`)
	sshAddress    = regexp.MustCompile(`^(?:ssh://)?(?:[\w.-]+@)?github\.com[:/](.+)$`)
	httpsAddress  = regexp.MustCompile(`^https://(?:[^@/\s]+@)?github\.com/(.+)$`)
)

// mergeMethods are gh pr merge's methods, in the order one is picked for a
// command that names none.
var mergeMethods = []string{"merge", "squash", "rebase"}

// MergeTarget is the pull request a stopped merge names, with the merge method
// if it names one. originRepo ("owner/name", "" = not known) is the repository
// of the folder it works in, for a command that names none. ok is false for a
// call that merges none, or none this can read: no number, two, another host
// than github.com, an option it does not know.
func MergeTarget(r watchman.PermissionAsk, originRepo string) (pr db.GuardPR, ok bool) {
	call := watchman.ReadOwnerCall(r, nil)
	if !call.Merges || len(call.Actions) != 1 || !call.Actions[0].Merges {
		return pr, false
	}
	a := call.Actions[0]
	if r.Tool != "Bash" {
		pr, ok = toolMerge(r)
	} else {
		var known bool
		if originRepo, known = repoByEnv(a, call.Others, originRepo); !known {
			return pr, false
		}
		switch {
		case !a.Fixed && slices.ContainsFunc(a.Words, func(w string) bool { return strings.ContainsAny(w, "$`*?[") }):
		case a.Words[0] == "gh" && slices.Contains(a.Words, "api"), a.Words[0] == "curl":
			pr, ok = apiMerge(a.Words, originRepo)
		case a.Words[0] == "gh":
			pr, ok = ghMerge(a.Words[1:], originRepo)
		}
	}
	if !ok || pr.Number <= 0 || !repoPattern.MatchString(pr.Repo) || pr.Method != "" && !slices.Contains(mergeMethods, pr.Method) {
		return db.GuardPR{}, false
	}
	return pr, true
}

// repoByEnv is the repository GH_REPO names for the merge a, in front of it or
// exported before it, else repo; ok is false when the call points gh at another
// host or names none that can be read.
func repoByEnv(a watchman.OwnerAction, others []watchman.OtherCommand, repo string) (string, bool) {
	var set []string
	for _, c := range others {
		if c.At < a.At && len(c.Words) > 0 && c.Words[0] == "export" {
			set = append(set, c.Words[1:]...)
		}
	}
	for _, s := range append(set, a.Env...) {
		switch name, value, _ := strings.Cut(s, "="); name {
		case "GH_HOST":
			if value != githubHost {
				return "", false
			}
		case "GH_REPO":
			if repo = repoArg(value); repo == "" {
				return "", false
			}
		}
	}
	return repo, true
}

// repoArg reads gh's [HOST/]OWNER/REPO, or a repository's address; "" for
// another host.
func repoArg(s string) string {
	s = strings.TrimSuffix(strings.TrimPrefix(s, "https://"), "/")
	s = strings.TrimSuffix(strings.TrimPrefix(s, githubHost+"/"), ".git")
	if !repoPattern.MatchString(s) {
		return ""
	}
	return s
}

// ghMerge reads the words of gh pr merge.
func ghMerge(words []string, repo string) (pr db.GuardPR, ok bool) {
	const valued, flags = "RbFtA", "msrd"
	long := map[string]string{"--repo": "R", "--body": "b", "--body-file": "F", "--subject": "t", "--author-email": "A", "--match-head-commit": "b",
		"--merge": "m", "--squash": "s", "--rebase": "r", "--delete-branch": "d", "--admin": "d", "--auto": "d"}
	var pos []string
	for i := 0; i < len(words); i++ {
		w := words[i]
		if w == "-" || !strings.HasPrefix(w, "-") {
			pos = append(pos, w)
			continue
		}
		name, value, attached := strings.Cut(w, "=")
		opts := long[name]
		if !strings.HasPrefix(w, "--") {
			opts, value, attached = w[1:], "", false
			if at := strings.IndexAny(opts, valued); at >= 0 && at+1 < len(opts) {
				opts, value, attached = opts[:at+1], strings.TrimPrefix(opts[at+1:], "="), true
			}
		}
		if opts == "" {
			return pr, false
		}
		for _, o := range opts {
			switch {
			case strings.ContainsRune(valued, o):
				if !attached {
					if i++; i >= len(words) {
						return pr, false
					}
					value = words[i]
				}
				if o == 'R' {
					if repo = repoArg(value); repo == "" {
						return pr, false
					}
				}
			case !strings.ContainsRune(flags, o), attached && strings.HasPrefix(w, "--"):
				return pr, false
			case o != 'd':
				method := map[rune]string{'m': "merge", 's': "squash", 'r': "rebase"}[o]
				if pr.Method != "" && pr.Method != method {
					return pr, false
				}
				pr.Method = method
			}
		}
	}
	if len(pos) != 3 || pos[0] != "pr" || pos[1] != "merge" {
		return pr, false
	}
	pr.Repo = repo
	number := strings.TrimPrefix(pos[2], "#")
	if m := pullAddress.FindStringSubmatch(pos[2]); m != nil {
		pr.Repo, number = m[1], m[2]
	}
	n, err := strconv.Atoi(number)
	pr.Number = n
	return pr, err == nil
}

// apiMerge reads a merge by the REST path, with gh api or curl.
func apiMerge(words []string, repo string) (pr db.GuardPR, ok bool) {
	for _, w := range words {
		if strings.HasPrefix(w, "--hostname") {
			return pr, false
		}
		if m := mergeMethodIn.FindStringSubmatch(w); m != nil {
			pr.Method = m[1]
		}
		m := mergePath.FindStringSubmatch(w)
		if m == nil {
			continue
		}
		if ok { // a second one
			return pr, false
		}
		if words[0] == "curl" && !strings.HasPrefix(w, "https://") {
			return pr, false
		}
		n, err := strconv.Atoi(m[2])
		pr.Repo, pr.Number, ok = m[1], n, err == nil
		if pr.Repo == "{owner}/{repo}" || pr.Repo == ":owner/:repo" {
			pr.Repo = repo
		}
	}
	return pr, ok
}

// toolMerge reads the input of a GitHub server's merge tool.
func toolMerge(r watchman.PermissionAsk) (pr db.GuardPR, ok bool) {
	input := r.Input
	if input == nil {
		input = json.RawMessage(r.Summary)
	}
	named := watchmanblock.ToolPR(string(input))
	if named == nil || !strings.Contains(strings.ToLower(r.Tool), "github") {
		return pr, false
	}
	var fields struct {
		Method      string `json:"merge_method"`
		MethodCamel string `json:"mergeMethod"`
	}
	_ = json.Unmarshal(input, &fields) // ToolPR read it; another type is no method
	pr.Repo, pr.Number, pr.Method = named.Repo, named.Number, strings.ToLower(cmp.Or(fields.Method, fields.MethodCamel))
	return pr, true
}

// StoppedMerge is the pull request of the owner's stopped call r, nil when it
// merges none MergeTarget can read. dir is the folder of a call that names
// none. It asks the local repository only; an error says that it did not
// answer. With another host in GH_HOST, which the agent's own gh reads too, the
// pull request carries the one gh takes for the call.
func StoppedMerge(ctx context.Context, run RunFunc, dir string, r watchman.PermissionAsk) (*db.GuardPR, error) {
	r.Cwd = cmp.Or(r.Cwd, dir)
	call := watchman.ReadOwnerCall(r, nil)
	if !call.Merges {
		return nil, nil
	}
	origin, remote := repoArg(os.Getenv("GH_REPO")), "" // the agent's own gh reads it too
	pr, ok := MergeTarget(r, cmp.Or(origin, anyRepo))
	if ok && pr.Repo == anyRepo { // the call names none
		if len(call.Actions) != 1 || call.Actions[0].Dir == "" {
			return nil, nil
		}
		var err error
		if remote, err = OriginRepo(ctx, run, call.Actions[0].Dir); err != nil {
			return nil, err
		}
		pr, ok = MergeTarget(r, remote)
	}
	if !ok {
		return nil, nil
	}
	if host := strings.ToLower(os.Getenv("GH_HOST")); host != "" && host != githubHost {
		pr.Host = host
		if r.Tool != "Bash" || remote != "" || strings.Contains(strings.ToLower(r.Summary+os.Getenv("GH_REPO")), githubHost) {
			pr.Host = githubHost
		}
		if !hostPattern.MatchString(pr.Host) {
			return nil, nil
		}
	}
	return &pr, nil
}

// anyRepo stands for the repository of a merge that names none.
const anyRepo = "x/-"

// OriginRepo is the GitHub repository gh works with in dir, "" when none can
// be told: the one `gh repo set-default` chose, else the first of upstream,
// github, origin and the others. An error: git did not answer.
func OriginRepo(ctx context.Context, run RunFunc, dir string) (string, error) {
	out, err := run(ctx, dir, "git", "config", "--get-regexp", `^remote\..*\.(url|gh-resolved)$`)
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() >= 0 || errors.Is(err, fs.ErrNotExist) {
			return "", nil // no remote, no repository or no folder
		}
		return "", fmt.Errorf("reading the remotes: %w", cmp.Or(ctx.Err(), err))
	}
	address, resolved := map[string]string{}, map[string]string{}
	var names []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		key, value, _ := strings.Cut(line, " ")
		key = strings.TrimPrefix(key, "remote.")
		if name, ok := strings.CutSuffix(key, ".gh-resolved"); ok {
			resolved[name] = value
		} else if name, ok := strings.CutSuffix(key, ".url"); ok && address[name] == "" {
			address[name] = value
			names = append(names, name)
		}
	}
	rank := func(name string) int {
		if i := slices.Index([]string{"upstream", "github", "origin"}, name); i >= 0 {
			return i
		}
		return 3
	}
	slices.SortStableFunc(names, func(a, b string) int { return cmp.Compare(rank(a), rank(b)) })
	for _, name := range names {
		switch chosen := resolved[name]; chosen {
		case "":
		case "base":
			return repoOfAddress(address[name]), nil
		default:
			return repoArg(chosen), nil
		}
	}
	for _, name := range names {
		if repo := repoOfAddress(address[name]); repo != "" {
			return repo, nil
		}
	}
	return "", nil
}

// repoOfAddress is the owner/name of a remote's address on GitHub, "" for any
// other.
func repoOfAddress(address string) string {
	for _, form := range []*regexp.Regexp{sshAddress, httpsAddress} {
		if m := form.FindStringSubmatch(address); m != nil {
			return repoArg(m[1])
		}
	}
	return ""
}

// PinnedMerge is the one command the owner's yes to a merge lets through.
func PinnedMerge(pr db.GuardPR) string {
	return fmt.Sprintf("gh pr merge %d -R %s --%s --match-head-commit %s", pr.Number, repoAt(pr), pr.Method, pr.Head)
}

// repoAt is pr's repository as gh takes it.
func repoAt(pr db.GuardPR) string {
	if pr.Host == "" {
		return pr.Repo
	}
	return pr.Host + "/" + pr.Repo
}

// MergePassKey names the one merge command the owner allowed. The command
// names its repository itself, so the key holds no folder.
func MergePassKey(command string) string {
	sum := sha256.Sum256([]byte("merge\x00" + command))
	return hex.EncodeToString(sum[:])
}

// couldNotRead is what the owner reads when a pull request cannot be read.
func couldNotRead(pr db.GuardPR, err error) error {
	return fmt.Errorf("Could not read pull request #%d: %w", pr.Number, err) //nolint:staticcheck // the panel shows it as it is
}

var errNoPR = errors.New("The agent did not say which pull request.") //nolint:staticcheck // the panel shows it as it is

// readMergeStop reports whether the stop is of a merge, and whether its
// command has other steps beside it that change something.
func readMergeStop(it db.WatchmanItem) (merge, beside bool) {
	r := watchman.PermissionAsk{Tool: "Bash", Summary: it.GuardText, Lenient: true}
	if c, err := ReadGuardCheckedCall(it.GuardText); err == nil && c.Tool != "" {
		r.Tool, r.Summary, r.Input = c.Tool, c.Call, json.RawMessage(c.Call)
	}
	call := watchman.ReadOwnerCall(r, nil)
	return it.MergePR != nil || call.Merges, slices.ContainsFunc(call.Others, func(o watchman.OtherCommand) bool { return !o.Harmless })
}

// AllowResult is what the owner's yes did. Settled: somebody answered the stop
// before. Moved: the pull request got new commits, nothing is allowed and the
// stop now asks about them. Command is the pinned merge the agent has to run in
// place of what it tried; "" when its own command may run. Unseen: the question
// changed since he saw it, and nothing was written.
type AllowResult struct {
	Settled, Moved bool
	Command        string
	Unseen         bool
}

// questionMoved reports that the stop id asks something else than the owner
// saw: seen is the key of that (watchmanblock.Block.Key), "" = not known.
func questionMoved(ctx context.Context, d *db.DB, id int64, seen string, now time.Time) (bool, error) {
	if seen == "" {
		return false, nil
	}
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, fmt.Errorf("reading the stop %d: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	stop, err := watchmanblock.ReadStop(ctx, tx, id, now)
	return stop != nil && stop.Key != seen, err
}

// errSessionEnded: a pass belongs to one session, so the question stays.
var errSessionEnded = errors.New("The agent's session has ended. Start the agent again.") //nolint:staticcheck // the panel shows it as it is

// openGuardStop reads the owner's stop id and whether he has still to answer it.
func openGuardStop(ctx context.Context, d *db.DB, id int64, now time.Time) (it db.WatchmanItem, open bool, err error) {
	if it, err = d.WatchmanItemByID(ctx, id); err != nil {
		return it, false, err
	}
	if it.Kind != "guard" || it.Outcome != "parked" || it.GuardKey == "" {
		return it, false, fmt.Errorf("item %d is no stopped command the owner can answer", id)
	}
	open, err = d.GuardStopOpen(ctx, id, now)
	return it, open, err
}

// OwnerConfirms asks the owner whether he answers this way; detail is what he
// is shown. An error is a no.
type OwnerConfirms func(detail string) error

// DenyResult is what the owner's no did; Settled as in AllowResult. Moved: the
// question changed since he saw it, and nothing was written.
type DenyResult struct {
	Settled, Moved bool
	Recipient
}

// DenyGuardStop settles the owner's stop id with no pass, once he confirms,
// ends the block that asked about it and tells the agent, with his note. seen as
// in AllowGuardStop.
func DenyGuardStop(ctx context.Context, d *db.DB, confirm OwnerConfirms, id int64, note, seen string, clock func() time.Time) (res DenyResult, err error) {
	if note, err = ownerNote(note); err != nil {
		return res, err
	}
	it, open, err := openGuardStop(ctx, d, id, clock())
	if err != nil || !open {
		return DenyResult{Settled: err == nil}, err
	}
	if moved, err := questionMoved(ctx, d, id, seen, clock()); err != nil || moved {
		return DenyResult{Moved: moved && err == nil}, err
	}
	if err := confirm(withNote("The stopped command:\n"+it.GuardText, note)); err != nil {
		return res, err
	}
	err = d.WithTx(func(tx *sql.Tx) error {
		now := clock()
		stop, err := watchmanblock.ReadStop(ctx, tx, id, now)
		if err != nil {
			return err
		}
		if stop != nil && seen != "" && stop.Key != seen {
			res.Moved = true
			return nil
		}
		if res.Settled, err = d.DenyGuardStopTx(tx, id, now); err != nil || res.Settled || stop == nil {
			return err
		}
		_, res.Recipient, err = answerStopTx(ctx, tx, d, id, stop, typed("The owner did not allow it: "+stop.Question, note, "Find another way."), now)
		return err
	})
	if err != nil {
		return DenyResult{}, err
	}
	return res, nil
}

// withNote is what the owner confirms, with the note the agent will read.
func withNote(detail, note string) string {
	if note == "" {
		return detail
	}
	return detail + "\nYour note to the agent: " + note
}

// AllowGuardStop gives the owner's pass for his stop id, once confirm says the
// owner himself asks for it; nothing is written before. A merge is read again
// first, outside the transaction: without a stored head, or with another head
// or base than the owner was asked about, there is no pass. The pass, the end
// of the block that asked about the stop and the agent's line are one write; to
// is who reads the line. A stop whose task went on without it is settled with
// no pass. seen is the key of the question he answers (watchmanblock.Block.Key),
// "" = not known: with another question there now the press is Unseen.
func AllowGuardStop(ctx context.Context, d *db.DB, run RunFunc, confirm OwnerConfirms, id int64, note, seen string, clock func() time.Time) (res AllowResult, to Recipient, err error) {
	if note, err = ownerNote(note); err != nil {
		return res, to, err
	}
	it, open, err := openGuardStop(ctx, d, id, clock())
	if err != nil || !open {
		return AllowResult{Settled: err == nil}, to, err
	}
	if moved, err := questionMoved(ctx, d, id, seen, clock()); err != nil || moved {
		return AllowResult{Moved: moved && err == nil, Unseen: moved && err == nil}, to, err
	}
	key, detail := it.GuardKey, "The agent may run this once:\n"+it.GuardText
	var fresh db.GuardPR
	merge, beside := readMergeStop(it)
	if merge {
		if it.MergePR == nil || it.MergePR.Number <= 0 {
			return res, to, errNoPR
		}
		if it.MergePR.Head == "" {
			return res, to, couldNotRead(*it.MergePR, errors.New(cmp.Or(it.MergePR.Error, "it was not read yet")))
		}
		readCtx, cancel := context.WithTimeout(ctx, guardPRWait)
		fresh, err = ReadGuardPR(readCtx, run, *it.MergePR)
		cancel()
		if err != nil {
			return res, to, couldNotRead(*it.MergePR, err)
		}
		at := clock().UTC().Truncate(time.Second)
		fresh.ReadAt = &at
		if fresh.Head != it.MergePR.Head || fresh.Base != it.MergePR.Base {
			// What changed before stays named: he has not answered that yet.
			fresh.Moved = true
			fresh.BaseMoved = it.MergePR.BaseMoved || fresh.Base != it.MergePR.Base
			fresh.HeadMoved = it.MergePR.HeadMoved || fresh.Head != it.MergePR.Head
			res, err = askAgain(ctx, d, confirm, it, fresh, clock)
			return res, to, err
		}
		res.Command = PinnedMerge(fresh)
		key = MergePassKey(res.Command)
		detail = fmt.Sprintf("The agent may run this once, into the branch %q:\n%s", fresh.Base, res.Command)
	}
	if err := confirm(withNote(detail, note)); err != nil {
		return AllowResult{}, Recipient{}, err
	}
	err = d.WithTx(func(tx *sql.Tx) error {
		now := clock()
		stop, err := watchmanblock.ReadStop(ctx, tx, id, now)
		if err != nil {
			return err
		}
		if stop == nil {
			res.Settled = true
			return nil
		}
		if seen != "" && stop.Key != seen {
			res = AllowResult{Moved: true, Unseen: true}
			return nil
		}
		if stop.Task == 0 {
			if res.Settled, err = d.GuardStopOvertakenTx(tx, id); err != nil {
				return err
			}
			if res.Settled {
				_, err = d.SettleGuardStopTx(tx, id, now)
				return err
			}
		}
		if !stop.Live {
			return errSessionEnded
		}
		if res.Settled, err = d.AllowGuardStopTx(tx, id, key, now); err != nil || res.Settled {
			return err
		}
		if res.Command != "" {
			stored, err := d.StoreGuardPRTx(tx, id, *it.MergePR, fresh)
			if err != nil {
				return err
			}
			if !stored {
				return errChangedMeanwhile
			}
		}
		freed, reader, err := answerStopTx(ctx, tx, d, id, stop, allowedLine(stop.Question, note, res.Command, beside), now)
		if err != nil {
			return err
		}
		to = reader
		// While another stop holds the task the yes sets nothing free yet, but
		// unused it has to hold the task again all the same.
		return d.SetGuardTaskTx(tx, id, cmp.Or(freed, stop.Task))
	})
	if err != nil {
		return AllowResult{}, Recipient{}, err
	}
	if res.Settled {
		res.Command = ""
	}
	return res, to, nil
}

// askAgain stores what the pull request of the stop it is now, for the owner's
// next answer.
func askAgain(ctx context.Context, d *db.DB, confirm OwnerConfirms, it db.WatchmanItem, fresh db.GuardPR, clock func() time.Time) (AllowResult, error) {
	if err := confirm(fmt.Sprintf("Pull request #%d changed since you were asked. Nothing is allowed yet: you will be asked about this merge into the branch %q:\n%s",
		fresh.Number, fresh.Base, PinnedMerge(fresh))); err != nil {
		return AllowResult{}, err
	}
	stored, err := d.StoreGuardPR(it.ID, *it.MergePR, fresh)
	if err != nil || stored {
		return AllowResult{Moved: err == nil}, err
	}
	if open, err := d.GuardStopOpen(ctx, it.ID, clock()); err != nil || !open {
		return AllowResult{Settled: err == nil}, err
	}
	return AllowResult{}, errChangedMeanwhile
}

var errChangedMeanwhile = errors.New("the stop changed meanwhile, try again")

// guardPRAgain is how long after each failed read the daemon reads a pull
// request again; after the last one only the owner's Try again does.
var guardPRAgain = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}

// guardPRWait bounds one read.
const guardPRWait = 30 * time.Second

func guardPRDue(pr db.GuardPR, now time.Time) bool {
	switch {
	case pr.Head != "" || pr.Number <= 0:
		return false
	case pr.Tries == 0 || pr.ReadAt == nil:
		return true
	}
	return pr.Tries <= len(guardPRAgain) && !now.Before(pr.ReadAt.Add(guardPRAgain[pr.Tries-1]))
}

// ReadGuardPRs reads from GitHub the pull requests of the owner's stopped
// merges that are due, and those of the open merge passes (checkMergePass), in
// the background (Wait waits for it), one pass at a
// time. It types nothing and decides nothing, so it does not ask whether the
// session is still handed over (WATCHMAN-04).
func (t *Twin) ReadGuardPRs(ctx context.Context) {
	if !t.readingPRs.TryLock() {
		return
	}
	items, err := t.d.DB.GuardPRsToRead()
	if err != nil {
		log.Printf("watchman twin: %v", err)
	}
	items = slices.DeleteFunc(items, func(it db.WatchmanItem) bool { return it.MergePR == nil || !guardPRDue(*it.MergePR, t.d.Clock()) })
	passes := t.mergePassesDue(ctx)
	if len(items)+len(passes) == 0 {
		t.readingPRs.Unlock()
		return
	}
	t.wg.Add(1)
	go func() {
		defer t.wg.Done()
		defer t.readingPRs.Unlock()
		withdrawn := false
		for _, it := range passes { // first: a read of the others may take long
			if ctx.Err() != nil {
				return
			}
			ok, err := t.checkMergePass(ctx, it)
			if withdrawn = withdrawn || ok; err != nil && ctx.Err() == nil {
				log.Printf("watchman twin: the merge pass of stop %d: %v", it.ID, err)
			}
		}
		if withdrawn {
			t.DeliverLines(ctx)
		}
		for _, it := range items {
			if ctx.Err() != nil {
				return
			}
			if err := storeReadPR(ctx, t.d.DB, t.d.Run, it.ID, *it.MergePR, it.MergePR.Tries+1, t.d.Clock()); err != nil && ctx.Err() == nil {
				log.Printf("watchman twin: the pull request of stop %d: %v", it.ID, err)
			}
		}
	}()
}

// mergePassAgain is how long after one read of an open merge pass's pull
// request the next is due: under the worker's tick of a minute, so that every
// tick reads it.
const mergePassAgain = 45 * time.Second

// mergePassesDue are the open merge passes to check now; t.readingPRs is held.
func (t *Twin) mergePassesDue(ctx context.Context) []db.WatchmanItem {
	now := t.d.Clock()
	open, err := t.d.DB.OpenMergePasses(ctx, now)
	if err != nil {
		log.Printf("watchman twin: %v", err)
		return nil
	}
	read := map[int64]time.Time{}
	due := slices.DeleteFunc(open, func(it db.WatchmanItem) bool {
		at, ok := t.basesRead[it.ID]
		if ok && now.Sub(at) < mergePassAgain {
			read[it.ID] = at
			return true
		}
		read[it.ID] = now
		return false
	})
	t.basesRead = read
	return due
}

// checkMergePass takes the owner's pass of the merge it back when the pull
// request goes into another branch now: gh pins the head of a merge, not its
// base. A move in the minute between two reads is not seen. A pull request
// that cannot be read keeps its pass.
func (t *Twin) checkMergePass(ctx context.Context, it db.WatchmanItem) (withdrawn bool, err error) {
	if it.MergePR == nil {
		return false, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, guardPRWait)
	defer cancel()
	fresh, err := ReadGuardPR(readCtx, t.d.Run, *it.MergePR)
	if err != nil || fresh.Base == it.MergePR.Base {
		return false, err
	}
	now := t.d.Clock()
	at := now.UTC().Truncate(time.Second)
	fresh.ReadAt, fresh.Moved, fresh.BaseMoved, fresh.HeadMoved = &at, true, true, fresh.Head != it.MergePR.Head
	told := fmt.Sprintf("Watchman: the owner's yes to merge pull request #%d does not count any more: it goes into %s now. Do not merge it; the owner is asked again.",
		fresh.Number, onOneLine(fresh.Base))
	err = t.d.DB.WithTx(func(tx *sql.Tx) error {
		withdrawn, err = t.d.DB.WithdrawMergePassTx(tx, it, fresh, func() (string, error) { return stopStepTx(ctx, tx, it.ID, now) }, told, now)
		return err
	})
	return withdrawn && err == nil, err
}

// RetryGuardPR is the owner's Try again: it reads the pull request of his stop
// id now, and after a failure the daemon's own tries start over.
func RetryGuardPR(ctx context.Context, d *db.DB, run RunFunc, id int64, now time.Time) error {
	it, err := d.WatchmanItemByID(ctx, id)
	if err != nil {
		return err
	}
	if it.Kind != "guard" || it.Outcome != "parked" || it.MergePR == nil || it.MergePR.Number <= 0 {
		return errNoPR
	}
	if open, err := d.GuardStopOpen(ctx, id, now); err != nil || !open || it.MergePR.Head != "" { // answered or read meanwhile
		return err
	}
	if err := storeReadPR(ctx, d, run, id, *it.MergePR, 1, now); err != nil {
		return couldNotRead(*it.MergePR, err)
	}
	return nil
}

// storeReadPR reads pr and stores it on its stop, or why it could not be read
// as failure number tries. A read cut short by ctx is no failure.
func storeReadPR(ctx context.Context, d *db.DB, run RunFunc, id int64, pr db.GuardPR, tries int, now time.Time) error {
	readCtx, cancel := context.WithTimeout(ctx, guardPRWait)
	defer cancel()
	fresh, readErr := ReadGuardPR(readCtx, run, pr)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	at := now.UTC().Truncate(time.Second)
	if readErr != nil {
		fresh = pr
		fresh.Tries, fresh.Error = tries, logredact.Full(readErr)
	}
	fresh.ReadAt = &at
	if _, err := d.StoreGuardPR(id, pr, fresh); err != nil { // not stored: somebody read it meanwhile
		return err
	}
	return readErr
}

// ReadGuardPR reads pr's title, head and base from GitHub and its repository's
// default branch, and for a merge with no method named the one the repository
// allows: a merge commit, else squash, else rebase. A pull request that is not
// open is an error. The error is one short
// line without secrets.
func ReadGuardPR(ctx context.Context, run RunFunc, pr db.GuardPR) (db.GuardPR, error) {
	if !repoPattern.MatchString(pr.Repo) || pr.Host != "" && !hostPattern.MatchString(pr.Host) || pr.Number <= 0 {
		return pr, errNoPR
	}
	read := func(into any, args ...string) error {
		out, err := run(ctx, "", "gh", args...)
		if err != nil {
			return logredact.Errorf("%s", logredact.Text(textutil.Truncate(watchman.Redact(strings.Join(strings.Fields(commandOutput(err)), " ")), 200, "…")))
		}
		if json.Unmarshal(out, into) != nil {
			return errors.New("gh gave an answer that cannot be read")
		}
		return nil
	}
	var got struct {
		Number  int    `json:"number"`
		State   string `json:"state"`
		Title   string `json:"title"`
		HeadOID string `json:"headRefOid"`
		Base    string `json:"baseRefName"`
	}
	if err := read(&got, "pr", "view", strconv.Itoa(pr.Number), "-R", repoAt(pr), "--json", "number,state,title,headRefOid,baseRefName"); err != nil {
		return pr, err
	}
	switch {
	case got.Number != pr.Number:
		return pr, fmt.Errorf("gh answered pull request #%d", got.Number)
	case got.State != "OPEN":
		return pr, fmt.Errorf("it is %s", strings.ToLower(cmp.Or(watchman.Clip(got.State, 20), "not open")))
	case !objectID.MatchString(got.HeadOID):
		return pr, errors.New("gh gave no commit")
	case got.Base == "":
		return pr, errors.New("gh gave no branch it merges into")
	}
	var allowed struct {
		Merge   bool `json:"mergeCommitAllowed"`
		Squash  bool `json:"squashMergeAllowed"`
		Rebase  bool `json:"rebaseMergeAllowed"`
		Default struct {
			Name string `json:"name"`
		} `json:"defaultBranchRef"`
	}
	if err := read(&allowed, "repo", "view", repoAt(pr), "--json", "defaultBranchRef,mergeCommitAllowed,squashMergeAllowed,rebaseMergeAllowed"); err != nil {
		return pr, err
	}
	if pr.Method == "" {
		for i, ok := range []bool{allowed.Merge, allowed.Squash, allowed.Rebase} {
			if ok {
				pr.Method = mergeMethods[i]
				break
			}
		}
		if pr.Method == "" {
			return pr, errors.New("the repository allows no merge method")
		}
	}
	pr.Title, pr.Head, pr.Base, pr.Default, pr.Error, pr.Tries = got.Title, got.HeadOID, got.Base, allowed.Default.Name, "", 0
	return pr, nil
}
