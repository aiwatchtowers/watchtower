package sessioncleanup

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// headEntry is one entry of a worktree's HEAD log: its new sha, its time,
// and the branch names it mentions — both sides of a `checkout: moving from
// <a> to <b>`, any `refs/heads/<name>` of another move's message
// (`rebase (finish): returning to refs/heads/<name>`), and for the
// log's first entry, which `git worktree add` writes with no message, the
// branch the worktree started on (the <a> of its first checkout, else its
// current branch). to is the branch the entry switched HEAD to: the <b> of
// a checkout move, or the branch the log's first entry started on; empty
// for every other entry.
type headEntry struct {
	sha   string
	at    time.Time
	names []string
	to    string
}

// headLog is a worktree's HEAD log. candidates are the §2c candidates it
// gives: the <a> and <b> of its checkout entries. bad counts the lines that
// did not parse. start is the index of the creation entry (-1 when the log
// has none). The branch read as the start (the first checkout's <a>, or
// the current branch with no checkout) may not be the one the worktree
// started on when an entry between them moved HEAD without a checkout
// entry: startUnsure after a rebase, which returns to a branch it names;
// startVoid after anything else naming a branch ref (a rename, a
// `symbolic-ref -m`), a checkout entry or a line that does not parse —
// then the start is no evidence.
type headLog struct {
	entries     []headEntry
	candidates  []string
	bad         int
	start       int
	startUnsure bool
	startVoid   bool
}

// headLogBranches is source §2c of the auto cleanup spec (2026-11-10): the
// branches created in the session's worktree wt in the same step that
// switched to it (`git worktree add -b`, `git checkout -b`, `git switch
// -c`). The candidates are the <a> and <b> of every `checkout: moving from
// <a> to <b>` entry of wt's own HEAD log (`git rev-parse --git-path
// logs/HEAD` in it) and wt's current branch. A candidate is named when its
// own ref log's first entry (`branch: Created from …`) has the same new sha
// as an entry of wt's HEAD log that switched to that very candidate (a
// `checkout: moving from <a> to <candidate>`, or the log's first entry when
// the worktree started on it) and lies within one second of it (git writes
// both in one command). A branch renamed after that switch is not followed
// to its new name: it is kept. Nor is a branch made under a name some
// branch's ref log records as renamed away since the second before its
// birth (renamedAway): the switch may have been to the renamed one.
// Another entry with the same sha and time — the worktree's own creation,
// a reset, a switch to another branch — is no evidence: the owner's branch
// born in that second stays switchedTo. switchedTo are the
// candidates that fail that: only checked out in wt — the default branch,
// the owner's branch, another session's, a branch made with `git branch`
// and switched to later — kept as not_this_session. A named branch that
// appears in another worktree's HEAD log at or after its creation — the
// main worktree's log
// included, read only for this — is moved to switchedTo as well.
//
// A prunable wt (its folder gone) has its log read from its admin dir. wt
// without a HEAD log names nothing (found false); wt's log that exists
// but cannot be read is err (the plan fails). unknown is true when the
// exclusion cannot be checked — another worktree's HEAD log missing,
// unreadable or with a line that does not parse, its admin dir unknown, or
// a candidate's ref log unreadable: the caller keeps the named candidates
// as created_unknown. The other logs are found from the repository's admin
// dirs (<common>/worktrees/<name>/logs/HEAD, the main one
// <common>/logs/HEAD) — the file `rev-parse --git-path` names, without a
// git run per worktree.
func headLogBranches(ctx context.Context, r *repoState, wt worktree) (named, switchedTo map[string]bool, found,
	unknown bool, err error) {
	named, switchedTo = map[string]bool{}, map[string]bool{}
	var path string
	if wt.Prunable {
		admin, ok := r.adminDirs[wt.Root]
		if !ok {
			return named, switchedTo, false, false, nil // no admin dir: no HEAD log
		}
		path = filepath.Join(admin, "logs", "HEAD")
	} else {
		out, err := r.git.output(ctx, wt.Root, "rev-parse", "--git-path", "logs/HEAD")
		if err != nil {
			return nil, nil, false, false, fmt.Errorf("locating the HEAD log of %s: %w", wt.Root, err)
		}
		path = absFrom(wt.Root, strings.TrimSpace(string(out)))
	}
	own, found, err := readHeadLog(path, wt.Branch)
	if err != nil || !found {
		return named, switchedTo, false, false, err
	}
	if own.startVoid || own.startUnsure && !r.onlyBornWith(own.entries[own.start]) {
		own.entries[own.start].to = "" // the start is a guess: no evidence for any branch
	}
	created := map[string]headEntry{}
	for _, c := range append(append([]string(nil), own.candidates...), wt.Branch) {
		if _, ok := r.branchTip(c); !ok || named[c] || created[c].sha != "" || switchedTo[c] {
			continue
		}
		birth, ok, err := branchCreation(r.commonDir, c)
		switch {
		case err != nil:
			unknown, named[c] = true, true // undecided: the caller keeps it as created_unknown
		case !ok || !enteredAtBirth(own.entries, c, birth) || renamedSinceBirth(r.commonDir, c):
			// A renamed branch is kept: its birth may match a later switch
			// to the new name.
			switchedTo[c] = true
		default:
			switch renamed, sure := r.renamedAway(c, birth); {
			case !sure:
				unknown, named[c] = true, true // undecided: created_unknown
			case renamed:
				switchedTo[c] = true
			default:
				created[c] = birth
			}
		}
	}
	if len(created) == 0 {
		return named, switchedTo, true, unknown, nil
	}
	used, unk := r.usedElsewhere(wt.Root, created)
	unknown = unknown || unk
	for c := range used {
		delete(created, c)
		switchedTo[c] = true
	}
	for c := range created {
		named[c] = true
	}
	return named, switchedTo, true, unknown, nil
}

// usedElsewhere is the "another worktree used it" half of §2c: the
// candidates of created that a listed worktree other than skip — the main
// one's included — names in its HEAD log at or after their creation.
// unknown is true when a log cannot be checked: its admin dir unknown, the
// log missing or unreadable, or a line of it unparsable.
func (r *repoState) usedElsewhere(skip string, created map[string]headEntry) (used map[string]bool, unknown bool) {
	used = map[string]bool{}
	for _, o := range r.worktrees {
		if o.Root == skip || o.Bare {
			continue
		}
		var path string
		if o.Main {
			path = filepath.Join(r.commonDir, "logs", "HEAD")
		} else if admin, ok := r.adminDirs[o.Root]; ok {
			path = filepath.Join(admin, "logs", "HEAD")
		} else {
			unknown = true
			continue
		}
		log, ok, err := readHeadLog(path, o.Branch)
		if err != nil || !ok || log.bad > 0 {
			unknown = true
			continue
		}
		for c, birth := range created {
			if mentionedSince(log.entries, c, birth.at) {
				used[c] = true
			}
		}
	}
	return used, unknown
}

// recheckCreated re-runs §2c for branch name after the worktree it was
// created in is gone, its HEAD log with it: the plan saw the creation
// there, which stands in for that log only. Everything else is read now:
// name's ref log must still open with its creation (unreadable → unknown,
// none → not owned) and record no rename, no ref log may record name
// renamed away since its birth (renamedAway), and no listed worktree may
// name it since.
func (r *repoState) recheckCreated(name string) (owned, unknown bool) {
	birth, ok, err := branchCreation(r.commonDir, name)
	switch {
	case err != nil:
		return false, true
	case !ok:
		return false, false
	}
	if renamedSinceBirth(r.commonDir, name) {
		return false, false // renamed since: not followed, kept as in the plan
	}
	switch renamed, sure := r.renamedAway(name, birth); {
	case !sure:
		return false, true
	case renamed:
		return false, false // the switch the plan saw may have been to the renamed branch
	}
	used, unk := r.usedElsewhere("", map[string]headEntry{name: birth})
	return !used[name] && !unk, !used[name] && unk
}

// enteredAtBirth: an entry of entries switched to branch c, has the new sha
// of c's creation and lies within one second of it.
func enteredAtBirth(entries []headEntry, c string, birth headEntry) bool {
	for _, e := range entries {
		d := e.at.Sub(birth.at)
		if e.to == c && e.sha == birth.sha && d <= time.Second && d >= -time.Second {
			return true
		}
	}
	return false
}

// onlyBornWith: e.to is the one existing branch whose creation has e's sha
// and lies within one second of it — no other branch born with the
// worktree's first entry could have been its start. A creation is what
// reflogBirth reads as one (`git update-ref` and `git fetch` create a
// branch with no "branch: Created from" message). A ref log that is no
// regular file, cannot be read or whose first line does not parse counts
// as such a branch: when unsure, the start is no evidence. The logs are
// read without blocking and bounded (reflogFirstLine): every local
// branch's is read here, not only the candidates'.
func (r *repoState) onlyBornWith(e headEntry) bool {
	if e.to == "" {
		return false
	}
	bornWith := func(name string) (born, safe bool) {
		path := filepath.Join(r.commonDir, "logs", "refs", "heads", filepath.FromSlash(name))
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			return false, true
		}
		line, ok := reflogFirstLine(path)
		if !ok {
			return false, false
		}
		sha, at, created, ok := reflogBirth(line)
		if !ok {
			return false, false
		}
		d := at.Sub(e.at)
		return created && sha == e.sha && d <= time.Second && d >= -time.Second, true
	}
	own := false
	for _, b := range r.branches {
		born, safe := bornWith(b.Name)
		if !safe {
			return false
		}
		if b.Name == e.to {
			own = born
		} else if born {
			return false
		}
	}
	return own
}

// mentionedSince: an entry of entries at or after since names c.
func mentionedSince(entries []headEntry, c string, since time.Time) bool {
	for _, e := range entries {
		if e.at.Before(since) {
			continue
		}
		for _, n := range e.names {
			if n == c {
				return true
			}
		}
	}
	return false
}

// readHeadLog reads the HEAD log at path of a worktree whose current
// branch is current; found is false when there is none.
func readHeadLog(path, current string) (log headLog, found bool, err error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return log, false, nil
	}
	if err != nil {
		return log, false, fmt.Errorf("reading the HEAD log %s: %w", path, err)
	}
	defer f.Close()
	log.start = -1
	first := -1 // index of the creation entry, while its branch is open
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for n := 0; sc.Scan(); n++ {
		old, sha, at, msg, ok := parseReflogLine(sc.Text())
		if !ok {
			log.bad++
			if first >= 0 {
				log.startVoid = true
			}
			continue
		}
		e := headEntry{sha: sha, at: at}
		isFirst := n == 0 && strings.Trim(old, "0") == ""
		if isFirst {
			first = len(log.entries)
			log.start = first
		}
		if strings.HasPrefix(msg, "checkout:") {
			rest, _ := strings.CutPrefix(msg, "checkout: moving from ")
			if from, to, ok := strings.Cut(rest, " to "); ok && from != "" && to != "" &&
				rest != msg && !strings.ContainsRune(from, ' ') && !strings.ContainsRune(to, ' ') {
				e.names, e.to = []string{from, to}, to
				log.candidates = append(log.candidates, from, to)
				if first >= 0 && !isFirst {
					log.entries[first].names, log.entries[first].to = []string{from}, from
					first = -1
				}
			} else if first >= 0 {
				log.startVoid = true
			}
		} else {
			e.names = refNames(msg)
			if first >= 0 && !isFirst {
				unsure, void := startEffect(msg)
				log.startUnsure = log.startUnsure || unsure
				log.startVoid = log.startVoid || void
			}
			if from, ok := renamedFrom(msg); ok {
				// The switches to the old name are no evidence any more: a
				// branch made later under that name was never switched to
				// here. The new name is kept (renamedSinceBirth).
				for i := range log.entries {
					if log.entries[i].to == from {
						log.entries[i].to = ""
					}
				}
			}
		}
		log.entries = append(log.entries, e)
	}
	if err := sc.Err(); err != nil {
		return headLog{}, false, fmt.Errorf("reading the HEAD log %s: %w", path, err)
	}
	if first >= 0 {
		log.entries[first].names = append(log.entries[first].names, current)
		log.entries[first].to = current
	}
	return log, true, nil
}

// startEffect: how a HEAD log entry other than a checkout, met before
// the first checkout, bears on the branch read as the worktree's start.
// unsure: a rebase (`rebase (finish): returning to refs/heads/<name>`,
// `rebase: checkout <name>`, `pull --rebase (finish): returning to …`),
// which may end on another branch. void: any other operation naming a full
// branch ref — a rename of the checked-out branch, `symbolic-ref -m`. A
// commit's subject is not read.
func startEffect(msg string) (unsure, void bool) {
	op, _, _ := strings.Cut(msg, ":")
	switch {
	case strings.HasPrefix(op, "commit"):
		return false, false
	case strings.HasPrefix(op, "rebase") || strings.HasPrefix(op, "pull ") && strings.HasSuffix(op, " (finish)"):
		return true, false
	default:
		return false, strings.Contains(msg, "refs/heads/")
	}
}

// renamedFrom is the old name in git's log of a rename of the checked-out
// branch, `Branch: renamed refs/heads/<from> to refs/heads/<to>`.
func renamedFrom(msg string) (string, bool) {
	rest, ok := strings.CutPrefix(msg, "Branch: renamed refs/heads/")
	if !ok {
		return "", false
	}
	from, _, ok := strings.Cut(rest, " to refs/heads/")
	return from, ok && from != ""
}

// renamedSinceBirth: branch name's own ref log records a rename to it
// (`Branch: renamed …`, which git writes there whether or not the branch
// was checked out). A ref log that cannot be read safely (scanRefLog)
// counts as renamed: when unsure, the branch is kept.
func renamedSinceBirth(commonDir, name string) bool {
	renamed := false
	ok := scanRefLog(filepath.Join(commonDir, "logs", "refs", "heads", filepath.FromSlash(name)), func(line string) {
		if _, msg, _ := strings.Cut(line, "\t"); strings.HasPrefix(msg, "Branch: renamed ") {
			renamed = true
		}
	})
	return renamed || !ok
}

// renamesFrom reads the ref logs of branches for git's record of a
// rename, `Branch: renamed refs/heads/<from> to refs/heads/<to>`, which git
// appends to the renamed branch's own log even when HEAD was elsewhere (the
// HEAD log has it only for the checked-out branch): from → the latest such
// rename's time. A rename line whose time does not parse counts as the
// latest possible (farFuture). ok is false when a log cannot be read
// safely (scanRefLog).
func renamesFrom(commonDir string, branches []branchRef) (map[string]time.Time, bool) {
	renames := map[string]time.Time{}
	for _, b := range branches {
		ok := scanRefLog(filepath.Join(commonDir, "logs", "refs", "heads", filepath.FromSlash(b.Name)), func(line string) {
			_, msg, _ := strings.Cut(line, "\t")
			from, isRename := renamedFrom(msg)
			if !isRename {
				return
			}
			_, _, at, _, parsed := parseReflogLine(line)
			if !parsed {
				at = farFuture
			}
			if at.After(renames[from]) {
				renames[from] = at
			}
		})
		if !ok {
			return nil, false
		}
	}
	return renames, true
}

// farFuture is later than any time a ref log records.
var farFuture = time.Unix(1<<62, 0)

// renamedAway: some branch's ref log records a branch once named c renamed
// away at or after the second before c's birth — the HEAD log's switch
// matched to that birth (enteredAtBirth, within one second of it) may have
// been to the renamed branch, and c a new one made under its old name.
// sure is false when a ref log cannot be read (renamesFrom). The logs are
// read once per repoState.
func (r *repoState) renamedAway(c string, birth headEntry) (renamed, sure bool) {
	r.mu.Lock()
	if !r.renamesRead {
		r.renames, r.renamesOK = renamesFrom(r.commonDir, r.branches)
		r.renamesRead = true
	}
	renames, ok := r.renames, r.renamesOK
	r.mu.Unlock()
	if !ok {
		return false, false
	}
	at, found := renames[c]
	return found && !at.Before(birth.at.Add(-time.Second)), true
}

// scanRefLog calls line for each line of the ref log at path, read like
// reflogFirstLine — a regular file, Lstat'ed, opened without following a
// link or blocking, still the file Lstat saw — with each line bounded by
// maxReflogLine. A missing log has no lines; ok is false when the log
// cannot be read so.
func scanRefLog(path string, line func(string)) (ok bool) {
	lfi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil || !lfi.Mode().IsRegular() {
		return false
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() || !os.SameFile(lfi, fi) {
		return false
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), maxReflogLine)
	for sc.Scan() {
		line(sc.Text())
	}
	return sc.Err() == nil
}

// refNames are the branches a reflog message names by full ref
// (`rebase (finish): returning to refs/heads/<name>`): that worktree had the
// branch checked out. A bare word is not counted: `merge feat/x` in the
// main worktree merges a session's branch, it does not use it there.
func refNames(msg string) []string {
	var out []string
	for _, w := range strings.Fields(msg) {
		if name, ok := strings.CutPrefix(strings.TrimRight(w, ":,;"), "refs/heads/"); ok && name != "" {
			out = append(out, name)
		}
	}
	return out
}

// branchCreation is the first entry of branch name's ref log when it is
// the branch's creation (`branch: Created from …`); ok false when the ref
// log is missing or its first entry is no creation. err is a ref log that
// exists but cannot be read.
func branchCreation(commonDir, name string) (headEntry, bool, error) {
	f, err := os.Open(filepath.Join(commonDir, "logs", "refs", "heads", filepath.FromSlash(name)))
	if errors.Is(err, fs.ErrNotExist) {
		return headEntry{}, false, nil
	}
	if err != nil {
		return headEntry{}, false, fmt.Errorf("reading the ref log of %s: %w", name, err)
	}
	defer f.Close()
	line, err := bufio.NewReader(f).ReadString('\n')
	if err != nil && line == "" {
		if errors.Is(err, io.EOF) {
			return headEntry{}, false, nil
		}
		return headEntry{}, false, fmt.Errorf("reading the ref log of %s: %w", name, err)
	}
	_, sha, at, msg, ok := parseReflogLine(line)
	if !ok || !strings.HasPrefix(msg, "branch: Created from ") {
		return headEntry{}, false, nil
	}
	return headEntry{sha: sha, at: at}, true, nil
}

// parseReflogLine reads "<old> <new> <name> <email> <unix> <tz>\t<msg>".
func parseReflogLine(line string) (old, sha string, at time.Time, msg string, ok bool) {
	head, msg, _ := strings.Cut(strings.TrimRight(line, "\n"), "\t")
	f := strings.Fields(head)
	if len(f) < 4 {
		return "", "", time.Time{}, "", false
	}
	sec, err := strconv.ParseInt(f[len(f)-2], 10, 64)
	if err != nil {
		return "", "", time.Time{}, "", false
	}
	return f[0], f[1], time.Unix(sec, 0), msg, true
}
