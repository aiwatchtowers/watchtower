package sessioncleanup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"watchtower/internal/sessionhost"
)

// SessionReads are the two sources that say whose a process is.
type SessionReads struct {
	Scope string // this workspace, as the session hosts name it
	// Runs is every live run of every workspace (sessionhost.LiveRuns).
	Runs func(ctx context.Context) ([]sessionhost.HostRun, error)
	// Env is what a process's environment names (ProcessEnvSession).
	Env func(pid int) (EnvSession, error)
}

// Why a holder may not be stopped (Holder.Refusal).
const (
	RefusalSessionUnfinished = "session_unfinished"
	RefusalUnknownOwner      = "unknown_owner"
	RefusalOtherWorkspace    = "other_workspace"
	RefusalOtherUser         = "other_user"
	RefusalUnknownFolder     = "unknown_folder"
	RefusalWatchtower        = "watchtower"
	RefusalWorktreeKept      = "worktree_kept"
)

// HolderProgram is a program a listed process started. One that holds the
// worktree too has a key and is stopped with its row; one that works outside
// has none and gets no signal.
type HolderProgram struct {
	Key  string `json:"key"`
	PID  int    `json:"pid"`
	Name string `json:"name"`
}

// Holder is one row of the listing: a process that keeps a worktree of the
// session, and what it started.
type Holder struct {
	Key           string          `json:"key"`
	PID           int             `json:"pid"`
	Name          string          `json:"name"`
	Worktree      string          `json:"worktree"`
	Folder        string          `json:"folder"`         // its cwd, "" = unknown
	WorktreeStays string          `json:"worktree_stays"` // the reason code that keeps the worktree even without it
	SessionID     int64           `json:"session_id"`     // 0 = no session of this workspace
	SessionTitle  string          `json:"session_title"`  // "" with an id: the session was deleted
	FinishedAt    string          `json:"finished_at"`    // RFC 3339 UTC, "" = none
	Stoppable     bool            `json:"stoppable"`
	Leftover      bool            `json:"leftover"` // nothing can tell whose it was
	Refusal       string          `json:"refusal"`
	KeptBy        string          `json:"kept_by,omitempty"` // worktree_kept: by what
	Programs      []HolderProgram `json:"programs"`          // never null
}

// HolderList is what the listing prints.
type HolderList struct {
	Processes []Holder `json:"processes"` // never null
}

// Holders lists the processes that keep the session's worktrees, whose they
// are and which of them may be stopped. It signals nothing. A read that
// failed (the scan, the database, git, a session host) is an error, never a
// shorter list.
func Holders(ctx context.Context, d Deps, r Request) (HolderList, error) {
	if r.Sweep {
		return HolderList{}, errors.New("session cleanup: processes are listed for one session, not for a sweep")
	}
	r.Observer, r.NoSize = nil, true
	parts, err := evaluationBuilders(ctx, d, r)
	if err != nil {
		return HolderList{}, err
	}
	for _, b := range parts {
		b.evaluate(ctx)
	}
	set, err := holdersOf(ctx, d, parts)
	if err != nil {
		return HolderList{}, err
	}
	return set.list, nil
}

// holderSet is what one evaluation says about the processes in the
// session's worktrees.
type holderSet struct {
	list HolderList
	// holders are the keys of every holder, a refused one too.
	holders map[string]bool
	// stoppable are the rows and keyed programs a stop may signal, by key.
	stoppable map[string]Proc
	// owner is the session of this workspace of every scanned process that
	// has one, by key.
	owner map[string]int64
}

// procOwner is whose a process is: refusal is what the owner alone says
// against a stop, id 0 no session of this workspace.
type procOwner struct {
	id                int64
	title, finishedAt string
	refusal           string
	leftover          bool
	// unread: a read failed or an ancestor is missing, so nothing is known.
	unread bool
}

// heldTree is a worktree kept by a process.
type heldTree struct {
	b *builder
	w worktree
	// inside are the pids of its blockers and of the orphans in it.
	inside map[int]bool
}

// holderProc is one process that keeps a worktree.
type holderProc struct {
	Proc
	owner   procOwner
	trees   []int // indexes in holderScan.trees
	refusal string
	keptBy  string
}

// holderScan resolves holders over one scan of the processes.
type holderScan struct {
	reads     *SessionReads
	procs     []Proc // in pid order
	byPID     map[int]Proc
	runs      map[int]sessionhost.HostRun
	activity  map[int64]SessionActivity
	workbench int64
	envs      map[int]envRead
	trees     []heldTree
	listed    []worktree        // every worktree of the parts, kept or not
	guards    map[string]string // root -> the unfinished session whose agent works in it
	holders   []*holderProc     // in pid order
	holderOf  map[int]*holderProc
	owners    map[int]procOwner
}

type envRead struct {
	EnvSession
	err error
}

// holdersOf reads the holders of the worktrees that evaluate kept for a
// process in them (W5). The parts are evaluated session builders, all of one
// session. An error when a read behind the evaluation failed.
func holdersOf(ctx context.Context, d Deps, parts []*builder) (*holderSet, error) {
	if d.SessionOf == nil || d.SessionOf.Runs == nil || d.SessionOf.Env == nil {
		return nil, errors.New("session cleanup: the sessions of the processes cannot be read")
	}
	if len(parts) == 0 {
		return nil, errors.New("session cleanup: nothing was evaluated")
	}
	for _, b := range parts {
		if b.evaluated == nil {
			return nil, errors.New("session cleanup: the worktrees were not evaluated")
		}
		if b.gitErr != nil {
			return nil, b.gitErr
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err // a catch cut short is no answer
	}
	runs, err := d.SessionOf.Runs(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the running sessions: %w", err)
	}
	s := newHolderScan(d.SessionOf, parts[0], runs)
	for _, b := range parts {
		s.listed = append(s.listed, b.repo.worktrees...)
		s.collect(b)
	}
	s.guardWorktrees()
	s.placeHolders()
	s.refuseByOwner(parts[0].self)
	s.spread()
	return s.set(ctx)
}

func newHolderScan(reads *SessionReads, b *builder, runs []sessionhost.HostRun) *holderScan {
	s := &holderScan{reads: reads, activity: b.activity, workbench: b.session.WorkbenchID,
		procs: slices.SortedFunc(slices.Values(b.procs), func(a, b Proc) int { return cmp.Compare(a.PID, b.PID) }),
		byPID: map[int]Proc{}, runs: map[int]sessionhost.HostRun{}, envs: map[int]envRead{},
		holderOf: map[int]*holderProc{}, owners: map[int]procOwner{}}
	for _, p := range s.procs {
		s.byPID[p.PID] = p
	}
	for _, r := range runs {
		s.runs[r.Pid] = r
	}
	for _, p := range s.procs {
		s.owners[p.PID] = s.ownerOf(p)
	}
	return s
}

// collect adds b's worktrees kept by a process, and their holders.
func (s *holderScan) collect(b *builder) {
	kept := map[string]bool{}
	for _, it := range b.evaluated {
		if it.Kind == KindWorktree && (it.Reason == ReasonProcessRunning || it.Reason == ReasonProcessUnknown) {
			kept[it.Key] = true
		}
	}
	for _, w := range b.repo.worktrees {
		if !kept["worktree:"+w.Root] {
			continue
		}
		orphans, blockers := OrphansIn(s.procs, []string{w.Root}, b.self)
		tree := heldTree{b: b, w: w, inside: map[int]bool{}}
		for _, p := range slices.Concat(orphans, blockers) {
			tree.inside[p.PID] = true
		}
		s.trees = append(s.trees, tree)
		for _, p := range blockers {
			if s.holderOf[p.PID] == nil {
				h := &holderProc{Proc: p, owner: s.owners[p.PID]}
				s.holderOf[p.PID] = h
				s.holders = append(s.holders, h)
			}
		}
	}
	slices.SortFunc(s.holders, func(a, b *holderProc) int { return cmp.Compare(a.PID, b.PID) })
}

// placeHolders finds every worktree each holder is in. A program built in
// one worktree and working in another is an orphan of the first and a holder
// of the second: a signal ends its work in both.
func (s *holderScan) placeHolders() {
	for _, h := range s.holders {
		for i, t := range s.trees {
			if t.inside[h.PID] {
				h.trees = append(h.trees, i)
			}
		}
	}
}

// sessionOver: nothing of the session is kept any more.
func sessionOver(a SessionActivity) bool { return a.Finished || a.DeleteRequested }

// guardWorktrees names, per worktree, the unfinished session whose agent
// works in it. Unlike W6 it does not ask how long ago the session reported:
// it guards what a signal would end, not what a cleanup would remove.
func (s *holderScan) guardWorktrees() {
	s.guards = map[string]string{}
	for _, id := range slices.Sorted(maps.Keys(s.activity)) {
		a := s.activity[id]
		root := s.innermost(a.AgentCwd).Root
		if root == "" || sessionOver(a) || s.guards[root] != "" {
			continue
		}
		s.guards[root] = "session “" + a.Title + "”"
		if blank(a.Title) {
			s.guards[root] = fallbackTitle(id)
		}
	}
}

func blank(title string) bool { return strings.TrimSpace(title) == "" }

// fallbackTitle names a session that has a row but no title.
func fallbackTitle(id int64) string { return fmt.Sprintf("session %d", id) }

// innermost is the deepest listed worktree path is in, zero = none. Linked
// worktrees often lie inside the main checkout, so a path is in several.
func (s *holderScan) innermost(path string) worktree {
	var best worktree
	for _, w := range s.listed {
		if path != "" && pathWithin(path, w.Root) && len(w.Root) > len(best.Root) {
			best = w
		}
	}
	return best
}

// line is p and its ancestors, without pid 1. whole is false when it does
// not reach pid 1: a parent is not in the scan, or the pids form a circle.
func (s *holderScan) line(p Proc) (line []Proc, whole bool) {
	seen := map[int]bool{}
	for p.PID != 1 {
		if seen[p.PID] {
			return line, false
		}
		seen[p.PID] = true
		line = append(line, p)
		if p.PPID == 1 {
			break
		}
		parent, ok := s.byPID[p.PPID]
		if !ok {
			return line, false
		}
		p = parent
	}
	return line, true
}

// ownerOf is whose p is: the nearest live run at or above it, by the word of
// the session hosts; else the first environment that can be read, from p up.
func (s *holderScan) ownerOf(p Proc) procOwner {
	line, whole := s.line(p)
	for _, a := range line {
		if run, ok := s.runs[a.PID]; ok {
			if run.Scope != s.reads.Scope {
				return procOwner{refusal: RefusalOtherWorkspace}
			}
			return s.sessionOwner(run.Row)
		}
	}
	if !whole {
		return procOwner{refusal: RefusalUnknownOwner, unread: true}
	}
	for _, a := range line {
		if a.UID != os.Getuid() {
			return procOwner{} // login of a plain terminal: no session starts one
		}
		switch env := s.env(a.PID); {
		case env.err != nil:
			return procOwner{refusal: RefusalUnknownOwner, unread: true}
		case env.Hidden:
			continue
		case env.Value == "":
			return procOwner{}
		default:
			return s.claimedOwner(env.Value)
		}
	}
	return procOwner{leftover: true}
}

func (s *holderScan) env(pid int) envRead {
	e, ok := s.envs[pid]
	if !ok {
		e.EnvSession, e.err = s.reads.Env(pid)
		s.envs[pid] = e
	}
	return e
}

// claimedOwner believes a number from an environment only when it is a
// session of this session's workbench: another workspace numbers its own.
func (s *holderScan) claimedOwner(value string) procOwner {
	id, err := strconv.ParseInt(value, 10, 64)
	a, known := s.activity[id]
	if err != nil || id <= 0 || !known || a.WorkbenchID != s.workbench {
		return procOwner{refusal: RefusalUnknownOwner}
	}
	return s.sessionOwner(id)
}

// sessionOwner is session id of this workspace; one without a row was
// deleted, and nothing of it is kept. Only that one has an empty title: the
// app reads it as deleted.
func (s *holderScan) sessionOwner(id int64) procOwner {
	a, known := s.activity[id]
	if known && blank(a.Title) {
		a.Title = fallbackTitle(id)
	}
	switch {
	case !known:
		return procOwner{id: id}
	case !sessionOver(a):
		return procOwner{id: id, title: a.Title, refusal: RefusalSessionUnfinished}
	}
	return procOwner{id: id, title: a.Title, finishedAt: a.FinishedAt}
}

// refuseByOwner sets each holder's own refusal: what it is first, then whose
// it is, then whose what it started is.
func (s *holderScan) refuseByOwner(self int) {
	cleanup := map[int]bool{self: true}
	if p, ok := s.byPID[self]; ok {
		line, _ := s.line(p)
		for _, a := range line {
			cleanup[a.PID] = true
		}
	}
	for _, h := range s.holders {
		switch {
		case h.UID != os.Getuid():
			h.refusal = RefusalOtherUser
		case h.Cwd == "":
			h.refusal = RefusalUnknownFolder
		case partOfApp(h.Proc) || cleanup[h.PID]:
			h.refusal = RefusalWatchtower
		default:
			h.refusal = h.owner.refusal
		}
	}
	// An unfinished session goes first: its row can name it.
	s.refuseAbove(RefusalSessionUnfinished, func(h *holderProc, owner procOwner) { h.owner = owner })
	s.refuseAbove(RefusalOtherWorkspace, func(*holderProc, procOwner) {})
}

// refuseAbove refuses every holder that started, at any depth, a process
// whose owner is refused by code: a signal to the holder (a session host, or
// the agent that started one) would end that process too.
func (s *holderScan) refuseAbove(code string, mark func(h *holderProc, owner procOwner)) {
	for _, p := range s.procs {
		owner := s.owners[p.PID]
		if owner.refusal != code {
			continue
		}
		line, _ := s.line(p)
		for _, a := range line {
			if h := s.holderOf[a.PID]; h != nil && h.refusal == "" {
				h.refusal = code
				mark(h, owner)
			}
		}
	}
}

// spread refuses, until nothing changes, what a refusal takes with it: every
// holder of a worktree that stays anyway, and a watchtower command whose
// starter is not stopped with it. Each round reads the refusals of the one
// before, so a holder names the nearest cause.
func (s *holderScan) spread() {
	for {
		var next []func()
		for _, h := range s.holders {
			if h.refusal != "" {
				continue
			}
			if starter := s.startedBy(h.Proc); procLabel(h.Proc) == "watchtower" && (starter == nil || starter.refusal != "") {
				next = append(next, func() { h.refusal = RefusalWatchtower })
			} else if by := s.keptBy(h); by != "" {
				next = append(next, func() { h.refusal, h.keptBy = RefusalWorktreeKept, by })
			}
		}
		if len(next) == 0 {
			return
		}
		for _, apply := range next {
			apply()
		}
	}
}

// keptBy is what keeps one of h's worktrees whatever happens to h.
func (s *holderScan) keptBy(h *holderProc) string {
	for _, o := range s.holders {
		if o.refusal != "" && slices.ContainsFunc(o.trees, func(t int) bool { return slices.Contains(h.trees, t) }) {
			return fmt.Sprintf("%s (pid %d)", holderName(o.Proc), o.PID)
		}
	}
	if by := s.guards[s.innermost(h.Cwd).Root]; by != "" {
		return by
	}
	// A program built in the main checkout is not of a session there.
	if built := s.innermost(h.Exe); !built.Main {
		return s.guards[built.Root]
	}
	return ""
}

// partOfApp: p runs from a Watchtower*.app bundle; by its name when its
// executable is not known.
func partOfApp(p Proc) bool {
	if p.Exe != "" {
		return watchtowerApp(p.Exe)
	}
	return watchtowerApp(p.Name) || strings.HasPrefix(procLabel(p), "Watchtower")
}

// versionName is a file named by a version: 2.1.296, v1.4, 2.0.0-beta.1.
var versionName = regexp.MustCompile(`^v?\d+(\.\d+)+([-+][0-9A-Za-z.+-]+)?$`)

// holderName is procLabel, but the program's folder name for an install whose
// executable is named by its version (`…/<program>/versions/<version>`). A
// file of any other name in a folder called versions keeps its own.
func holderName(p Proc) string {
	if dir := filepath.Dir(p.Exe); filepath.Base(dir) == "versions" && versionName.MatchString(filepath.Base(p.Exe)) {
		return filepath.Base(filepath.Dir(dir))
	}
	return procLabel(p)
}

// treeOf is the worktree h's row names: the deepest its cwd is in, else its
// executable, else the first.
func (s *holderScan) treeOf(h *holderProc) int {
	for _, path := range []string{h.Cwd, h.Exe} {
		best := -1
		for _, t := range h.trees {
			if path != "" && pathWithin(path, s.trees[t].w.Root) &&
				(best < 0 || len(s.trees[t].w.Root) > len(s.trees[best].w.Root)) {
				best = t
			}
		}
		if best >= 0 {
			return best
		}
	}
	return h.trees[0]
}

// stays is the reason that keeps t even when nothing holds it, "" = none.
func (t heldTree) stays(ctx context.Context) (string, error) {
	for _, c := range laterCatches() {
		reason, _, err := c(ctx, t.b, t.w)
		var failed *gitReadError
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if errors.As(err, &failed) {
			return "", err
		}
		if err != nil {
			reason = ReasonCheckFailed // as evaluateWorktree has it
		}
		if reason != "" {
			return reason, nil
		}
	}
	return "", nil
}

// set builds the rows. A holder joins the row of the nearest holder that
// started it when both may be stopped, are of one session and are in one
// worktree (the row says what else keeps that one); else it has its own.
// Anything else a holder started is named in its row, without a key.
func (s *holderScan) set(ctx context.Context) (*holderSet, error) {
	set := &holderSet{list: HolderList{Processes: []Holder{}}, holders: map[string]bool{},
		stoppable: map[string]Proc{}, owner: map[string]int64{}}
	stays := map[int]string{}
	rows := map[int]*Holder{} // by the pid that heads the row
	head := map[int]int{}     // holder pid -> the pid heading its row
	var headOf func(h *holderProc) int
	headOf = func(h *holderProc) int {
		if pid, ok := head[h.PID]; ok {
			return pid
		}
		head[h.PID] = h.PID // also ends a circle of pids
		if up := s.startedBy(h.Proc); up != nil && h.refusal == "" && up.refusal == "" &&
			h.owner.id == up.owner.id && s.treeOf(h) == s.treeOf(up) {
			head[h.PID] = headOf(up)
		}
		return head[h.PID]
	}
	for _, h := range s.holders {
		set.holders[procKey(h.Proc)] = true
		if h.refusal == "" {
			set.stoppable[procKey(h.Proc)] = h.Proc
		}
		if headOf(h) != h.PID {
			continue
		}
		tree := s.treeOf(h)
		if _, ok := stays[tree]; !ok {
			reason, err := s.trees[tree].stays(ctx)
			if err != nil {
				return nil, err
			}
			stays[tree] = reason
		}
		rows[h.PID] = &Holder{Key: procKey(h.Proc), PID: h.PID, Name: holderName(h.Proc),
			Worktree: s.trees[tree].w.Root, Folder: h.Cwd, WorktreeStays: stays[tree],
			SessionID: h.owner.id, SessionTitle: h.owner.title, FinishedAt: h.owner.finishedAt,
			Stoppable: h.refusal == "", Leftover: h.owner.leftover, Refusal: h.refusal, KeptBy: h.keptBy,
			Programs: []HolderProgram{}}
	}
	for _, p := range s.procs {
		if id := s.owners[p.PID].id; id != 0 {
			set.owner[procKey(p)] = id
		}
		program := HolderProgram{PID: p.PID, Name: holderName(p)}
		h := s.holderOf[p.PID]
		if h == nil {
			h = s.startedBy(p)
		} else if head[h.PID] == h.PID {
			continue
		} else {
			program.Key = procKey(p)
		}
		if h != nil {
			row := rows[head[h.PID]]
			row.Programs = append(row.Programs, program)
		}
	}
	for _, h := range s.holders {
		if row := rows[h.PID]; row != nil {
			set.list.Processes = append(set.list.Processes, *row)
		}
	}
	return set, nil
}

// startedBy is the nearest holder above p, nil = none.
func (s *holderScan) startedBy(p Proc) *holderProc {
	line, _ := s.line(p)
	for _, a := range line[min(1, len(line)):] {
		if h := s.holderOf[a.PID]; h != nil {
			return h
		}
	}
	return nil
}
