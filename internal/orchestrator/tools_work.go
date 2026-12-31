package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/db"
	"watchtower/internal/foldertools"
	"watchtower/internal/gitbin"
	"watchtower/internal/logredact"
	"watchtower/internal/textutil"
	"watchtower/internal/tools"
	"watchtower/internal/watchmanact"
)

const (
	gitReadLimit = 10 * time.Second // ToolDeps.GitLimit's default
	ghReadLimit  = 15 * time.Second

	workCommits      = 30  // the newest commit subjects session_work lists
	workSubjectRunes = 200 // where it cuts one
	workFiles        = 100 // the changed files it lists
	fileLines        = 400 // the most lines of one session_file call
	// fileBytes ends a page of long lines before fileLines; one line always
	// fits, so that paging goes on.
	fileBytes = 64 << 10
)

var (
	errFolderGone = &tools.ValidationError{Msg: "the session's folder is gone"}
	errNoRepo     = &tools.ValidationError{Msg: "the session's folder is in no git repository"}
	errNoBase     = &tools.ValidationError{Msg: "there is no base branch to compare with"}
	errNoFile     = &tools.ValidationError{Msg: "no such file in the folder, now or at the base"}
	errWasFolder  = &tools.ValidationError{Msg: "the path is not a file at the base"}

	errPageFull = errors.New("the page is full")
)

type sessionWorkArgs struct {
	SessionID int64 `json:"session_id" jsonschema:"a session of this goal"`
}

type sessionFileArgs struct {
	SessionID int64  `json:"session_id" jsonschema:"a session of this goal"`
	Path      string `json:"path" jsonschema:"the file, relative to the session's folder"`
	Mode      string `json:"mode,omitempty" jsonschema:"content (default) or diff: the file's changes since the base branch"`
	Offset    int    `json:"offset,omitempty" jsonschema:"how many lines to skip: the next_offset of the page before"`
}

type sessionWork struct {
	Folder       string `json:"folder"`
	FolderGone   bool   `json:"folder_gone,omitempty"`
	NoRepository bool   `json:"no_repository,omitempty"`
	Branch       string `json:"branch"`
	BaseBranch   string `json:"base_branch"`
	// BaseCommit is what the commits and files are counted from.
	// FromWorktreeStart: it is where the session's worktree was cut, which
	// need not be on BaseBranch, and since then nothing of BaseBranch came in
	// and nothing of the session went out to it (see base).
	BaseCommit        string `json:"base_commit,omitempty"`
	FromWorktreeStart bool   `json:"from_worktree_start,omitempty"`

	Commits     []string     `json:"commits"`
	MoreCommits bool         `json:"more_commits,omitempty"`
	Files       []workedFile `json:"files"`
	FilesTotal  int          `json:"files_total"`
	Uncommitted int          `json:"uncommitted"`
	PR          *workPR      `json:"pr"`
}

type workedFile struct {
	Path    string `json:"path"`
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
}

// workPR is the branch's pull request. Stale: GitHub gave no answer for it,
// so the number and state are the stored ones and nothing else is known;
// Error is why, when gh failed.
type workPR struct {
	Number         int64         `json:"number,omitempty"`
	State          string        `json:"state,omitempty"`
	Checks         *workChecks   `json:"checks,omitempty"`
	ReviewDecision string        `json:"review_decision,omitempty"`
	Comments       []workComment `json:"comments,omitempty"`
	CommentCount   int           `json:"comment_count,omitempty"`
	// LineCommentsError: Comments lacks those on lines of the diff, or
	// CommentCount the older ones of them.
	LineCommentsError string `json:"line_comments_error,omitempty"`

	Stale bool   `json:"stale,omitempty"`
	Error string `json:"error,omitempty"`
}

type workChecks struct {
	State  string   `json:"state"` // green, red, pending or none
	Total  int      `json:"total"`
	Failed []string `json:"failed,omitempty"`
}

type workComment struct {
	Author string `json:"author"`
	Path   string `json:"path,omitempty"`
	At     string `json:"at"`
	Body   string `json:"body"`
}

type sessionFile struct {
	Path       string   `json:"path"`
	Mode       string   `json:"mode"`
	Offset     int      `json:"offset"`
	Lines      []string `json:"lines"`
	More       bool     `json:"more"`
	NextOffset int      `json:"next_offset,omitempty"`
}

// sessionWorkTool reads what a session of the goal has done (spec
// 2026-12-29-watchman-manager §1.3). It writes and caches nothing, so a git
// killed at its limit leaves nothing behind.
func sessionWorkTool(deps ToolDeps) *tools.Tool {
	return goalReadTool("session_work",
		"What a session of this goal has done: its branch, the commits and changed files that the base branch does not hold yet "+
			"(once it holds them all, everything since the session's worktree was cut), how many files are uncommitted, "+
			"and its pull request with checks, review decision and newest comments. "+
			"from_worktree_start: they are counted from the cut, and the base branch took none of them and gave none (a squash merge does not show). "+
			"Without it, work that is merged already can be missing, or other people's counted. "+
			"Commits of another branch merged into the session's, and not in the base branch, are counted either way. "+
			"pr.stale: only the stored number and state are known. pr.line_comments_error: comments on lines of code could not be read or counted. "+
			"folder_gone: the session's folder is removed.",
		func(a *sessionWorkArgs) (int64, error) { return a.SessionID, nil },
		func(ctx context.Context, d *db.DB, s *db.TerminalSession, _ sessionWorkArgs) (any, error) {
			return readSessionWork(ctx, d, deps, s)
		})
}

// sessionFileTool reads a file of a goal session's folder, through the
// folder tools' sandbox and list of secrets.
func sessionFileTool(deps ToolDeps) *tools.Tool {
	return goalReadTool("session_file",
		"Read a file of the folder of a session of this goal, up to 400 lines a call: its content, or its diff since the base branch with uncommitted changes. "+
			"When more is true, call again with next_offset. The diff of a deleted file works too. A new file git does not track yet has an empty diff: read its content.",
		func(a *sessionFileArgs) (int64, error) {
			switch {
			case a.Path == "":
				return 0, errors.New("path is empty")
			case a.Offset < 0:
				return 0, errors.New("offset must be 0 or more")
			case a.Mode == "":
				a.Mode = "content"
			case a.Mode != "content" && a.Mode != "diff":
				return 0, errors.New("mode must be content or diff")
			}
			return a.SessionID, nil
		},
		func(ctx context.Context, _ *db.DB, s *db.TerminalSession, a sessionFileArgs) (any, error) {
			return readSessionFile(ctx, deps, s, a)
		})
}

// goalReadTool builds one read of a goal's session: the arguments are
// decoded strictly and checked, and the session must be in the goal's tree.
func goalReadTool[T any](name, description string, check func(*T) (sessionID int64, err error),
	run func(context.Context, *db.DB, *db.TerminalSession, T) (any, error)) *tools.Tool {
	schema, err := jsonschema.For[T](nil)
	if err != nil {
		panic(name + " schema: " + err.Error())
	}
	return tools.NeedsWorkbench(&tools.Tool{
		Name: name, Description: description, InputSchema: schema,
		Access: tools.AccessRead, Surfaces: []string{tools.SurfaceWatchman},
		Execute: func(ctx context.Context, d *db.DB, call tools.Call) (any, error) {
			var a T
			dec := json.NewDecoder(bytes.NewReader(call.Args))
			dec.DisallowUnknownFields()
			err := dec.Decode(&a)
			var id int64
			if err == nil {
				id, err = check(&a)
			}
			if err != nil {
				return nil, &tools.ValidationError{Msg: err.Error()}
			}
			if call.Binding.GoalTargetID == 0 {
				return nil, &tools.ValidationError{Msg: fmt.Sprintf("%s works only from a goal's Watchman chat", name)}
			}
			if call.Binding.WorkbenchID == 0 {
				return nil, &tools.ValidationError{Msg: "this goal's target is in no workbench"}
			}
			if err := speakSessionIn(ctx, d, call.Binding, id); err != nil {
				return nil, err
			}
			s, err := d.GetTerminalSession(id)
			if err != nil {
				return nil, err //nolint:wrapcheck // it names the session
			}
			return run(ctx, d, s, a)
		},
	})
}

func readSessionWork(ctx context.Context, d *db.DB, deps ToolDeps, s *db.TerminalSession) (any, error) {
	blank := sessionWork{Folder: s.FolderPath, Commits: []string{}, Files: []workedFile{}}
	there, err := folderThere(s.FolderPath)
	if err != nil {
		return nil, err
	}
	w := blank
	if there {
		if gitbin.InsideRepository(s.FolderPath) {
			var g gitIn
			if g, err = deps.gitIn(s.FolderPath); err == nil {
				err = g.readWork(ctx, s.WorktreeBase, &w)
			}
		} else {
			w.NoRepository = true
		}
		// A folder removed meanwhile reads as a failure or as no repository.
		if (err != nil || w.NoRepository) && ctx.Err() == nil && folderGone(s.FolderPath) {
			w, there, err = blank, false, nil
		}
		if err != nil {
			return nil, err
		}
	}
	w.FolderGone = !there
	if w.PR, err = readWorkPR(ctx, d, deps, s, w.Branch, there); err != nil {
		return nil, err
	}
	return w, nil
}

// folderThere reports whether path is a folder on disk.
func folderThere(path string) (bool, error) {
	if !filepath.IsAbs(path) {
		return false, nil
	}
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading the session's folder: %w", err)
	}
	return fi.IsDir(), nil
}

// folderGone is a sure no from folderThere.
func folderGone(path string) bool {
	there, err := folderThere(path)
	return err == nil && !there
}

// readWorkPR is the pull request of branch, read by gh from the session's
// folder. In a removed folder it is the branch the session's rows name, read
// from the folder it was started for. With no answer from gh what is stored
// stands in, stale. nil = no PR is known.
func readWorkPR(ctx context.Context, d *db.DB, deps ToolDeps, s *db.TerminalSession, branch string, there bool) (*workPR, error) {
	var targetPR string
	if branch == "" {
		branch = s.WorktreeBranch.String
	}
	if s.TargetID > 0 {
		t, err := d.GetTargetByID(int(s.TargetID))
		if err != nil {
			return nil, err //nolint:wrapcheck // it names the target
		}
		targetPR = t.PR
		if branch == "" && !there {
			branch = t.Branch
		}
	}
	dir := s.FolderPath
	if !there {
		var err error
		if dir, _, err = d.SessionFolderPath(ctx, s.ID); err != nil {
			return nil, err //nolint:wrapcheck // it names the session
		}
		if there, err = folderThere(dir); err != nil {
			return nil, err
		}
	}
	// In a folder that is no repository gh could only fail.
	if deps.RunGh == nil || branch == "" || !there || !gitbin.InsideRepository(dir) {
		return storedPR(ctx, d, s, targetPR, branch)
	}
	pr, err := askGh(ctx, deps, dir, branch)
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err() //nolint:wrapcheck // the call itself was cut off
	case err != nil:
		stored, serr := storedPR(ctx, d, s, targetPR, branch)
		if serr != nil {
			return nil, serr
		}
		if stored == nil {
			stored = &workPR{Stale: true}
		}
		stored.Error = logredact.Full(err) // gh's own words, for the model
		return stored, nil
	case pr == nil: // GitHub knows no PR of the branch, whatever is stored for it
		return storedPR(ctx, d, s, targetPR, "")
	}
	return workPROf(pr), nil
}

// askGh is the PR of branch as gh reads it in dir, under one limit. gh needs
// git to know the repository, and a macOS with no git answers with its
// install dialog, so with no git it is not started.
func askGh(ctx context.Context, deps ToolDeps, dir, branch string) (*watchmanact.PRWork, error) {
	if _, err := deps.gitIn(dir); err != nil {
		return nil, err
	}
	lctx, cancel := deps.limited(ctx, ghReadLimit)
	defer cancel()
	pr, err := watchmanact.ReadPRWork(lctx, deps.RunGh, dir, branch)
	if lctx.Err() != nil {
		late := fmt.Errorf("gh did not answer within %s", ghReadLimit)
		if err != nil {
			err = late
		} else if pr != nil && pr.LineCommentsErr != nil {
			pr.LineCommentsErr = late
		}
	}
	return pr, err //nolint:wrapcheck // it names the branch
}

// storedPR is what the database knows with no GitHub: the PR on the
// session's target, else the one last found for branch, with its cached
// state (workbench_pr_states of the session's folder). nil = none.
func storedPR(ctx context.Context, d *db.DB, s *db.TerminalSession, targetPR, branch string) (*workPR, error) {
	ref, number := db.PRCacheRef(targetPR)
	if !number.Valid {
		if branch == "" {
			return nil, nil
		}
		ref = db.BranchCacheRef(branch)
	}
	var row db.PRState
	folder, err := d.SessionFolderID(ctx, s.ID)
	if err == nil {
		var rows map[string]db.PRState
		if rows, err = d.PRStatesContext(ctx, s.WorkbenchID.Int64, folder); err == nil {
			row = rows[ref]
		}
	}
	if err != nil && !errors.Is(err, db.ErrWorkbenchNotFound) { // no folder row, nothing cached
		return nil, err //nolint:wrapcheck // it names the session or the workbench
	}
	if !number.Valid {
		number = row.PRNumber
	}
	if !number.Valid {
		return nil, nil
	}
	out := &workPR{Number: number.Int64, Stale: true}
	switch row.State {
	case "open", "merged", "closed":
		out.State = strings.ToUpper(row.State) // as gh spells it
	}
	return out, nil
}

func workPROf(pr *watchmanact.PRWork) *workPR {
	states := map[watchmanact.CIState]string{watchmanact.CIGreen: "green", watchmanact.CIPending: "pending",
		watchmanact.CIRed: "red", watchmanact.CINone: "none"}
	checks := &workChecks{State: states[pr.CI], Total: len(pr.Checks)}
	_, failed := watchmanact.ClassifyChecks(pr.Checks)
	for _, c := range failed {
		checks.Failed = append(checks.Failed, c.Name)
	}
	out := &workPR{Number: int64(pr.Number), State: pr.State, Checks: checks, ReviewDecision: pr.ReviewDecision, CommentCount: pr.CommentCount}
	if pr.LineCommentsErr != nil {
		out.LineCommentsError = logredact.Full(pr.LineCommentsErr)
	}
	for _, c := range pr.Comments {
		out.Comments = append(out.Comments, workComment{Author: c.Author, Path: c.Path, At: c.At.Format(time.RFC3339), Body: c.Body})
	}
	return out
}

func readSessionFile(ctx context.Context, deps ToolDeps, s *db.TerminalSession, a sessionFileArgs) (any, error) {
	there, err := folderThere(s.FolderPath)
	if err != nil {
		return nil, err
	}
	if !there {
		return nil, errFolderGone
	}
	lines, more, err := filePage(ctx, deps, s, a)
	if err != nil {
		if ctx.Err() == nil && folderGone(s.FolderPath) {
			err = errFolderGone // removed meanwhile
		}
		return nil, err
	}
	size := 0
	for i, l := range lines {
		if size += len(l); size > fileBytes && i > 0 {
			lines, more = lines[:i], true
			break
		}
	}
	out := sessionFile{Path: a.Path, Mode: a.Mode, Offset: a.Offset, Lines: append([]string{}, lines...), More: more}
	if more {
		out.NextOffset = a.Offset + len(lines)
	}
	return out, nil
}

// filePage is up to fileLines lines of the file or of its diff.
func filePage(ctx context.Context, deps ToolDeps, s *db.TerminalSession, a sessionFileArgs) (lines []string, more bool, err error) {
	folder, err := foldertools.Open(s.FolderPath)
	if err != nil {
		return nil, false, err //nolint:wrapcheck // it says what it opened
	}
	defer func() { _ = folder.Close() }()
	if a.Mode == "diff" {
		return diffLines(ctx, deps, folder, s, a)
	}
	err = deps.judged(ctx, func(ctx context.Context) error {
		lines, more, err = folder.ReadLines(ctx, a.Path, a.Offset, fileLines)
		return err //nolint:wrapcheck // the folder tools' own refusal
	})
	return lines, more, err
}

// judged runs one call of the folder tools, whose own git has the limit of
// ours.
func (d ToolDeps) judged(ctx context.Context, call func(context.Context) error) error {
	lctx, cancel := d.limited(gitbin.WithProcessGroup(ctx), d.gitLimit())
	defer cancel()
	err := call(lctx)
	if err != nil && lctx.Err() != nil && ctx.Err() == nil {
		return fmt.Errorf("the file was not read within %s", d.gitLimit())
	}
	return err
}

// diffLines is the page of the diff from the base commit to the file on
// disk, so uncommitted changes are in it; a deleted file has one too. The
// path passes the same sandbox as a read, before git goes by it and after:
// what may not be read is not compared.
func diffLines(ctx context.Context, deps ToolDeps, folder *foldertools.Folder, s *db.TerminalSession, a sessionFileArgs) (lines []string, more bool, err error) {
	var file foldertools.Found
	err = deps.judged(ctx, func(ctx context.Context) error {
		file, err = folder.Find(ctx, a.Path)
		return err //nolint:wrapcheck // the folder tools' own refusal
	})
	if err != nil {
		return nil, false, err
	}
	if !gitbin.InsideRepository(s.FolderPath) {
		return nil, false, errNoRepo
	}
	g, err := deps.gitIn(s.FolderPath)
	if err != nil {
		return nil, false, err
	}
	base, err := g.base(ctx, s.WorktreeBase)
	if err != nil {
		return nil, false, err
	}
	if base.commit == "" {
		return nil, false, errNoBase
	}
	// A path that was a folder would have git compare every file that was
	// under it, and none of those was judged.
	pathspec := ":(literal)" + file.Rel
	entry, err := g.run(ctx, "ls-tree", "-z", base.commit, "--", pathspec)
	meta, _, _ := strings.Cut(entry, "\t") // mode, type and object, then the path
	kind := strings.Fields(meta)
	switch {
	case err != nil:
		return nil, false, err
	case entry == "" && file.Missing:
		return nil, false, errNoFile
	case entry != "" && (len(kind) != 3 || kind[1] != "blob"):
		return nil, false, errWasFolder
	}
	page := linePage{skip: a.Offset}
	err = g.stream(ctx, &page, "diff", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames", "--ignore-submodules=all", "--relative",
		base.commit, "--", pathspec)
	if err != nil && !page.more {
		return nil, false, err
	}
	page.end()
	err = deps.judged(ctx, func(ctx context.Context) error {
		return folder.StillFound(ctx, a.Path, file) //nolint:wrapcheck // the folder tools' own refusal
	})
	if err != nil {
		return nil, false, err
	}
	return page.lines, page.more, nil
}

// linePage is a writer that keeps fileLines lines after the first skip, each
// cut as the folder tools cut one, and fails once there is more.
type linePage struct {
	skip  int
	lines []string
	more  bool

	line []byte // the open line, up to lineBytes
	cut  bool   // the open line had more
}

// lineBytes holds MaxLineChars characters and the one that shows a cut.
const lineBytes = utf8.UTFMax * (foldertools.MaxLineChars + 1)

func (p *linePage) Write(b []byte) (int, error) {
	for rest := b; len(rest) > 0; {
		if p.skip == 0 && len(p.lines) == fileLines {
			p.more = true
			return len(b) - len(rest), errPageFull
		}
		part, after, ended := bytes.Cut(rest, []byte("\n"))
		if p.skip == 0 {
			room := min(len(part), lineBytes-len(p.line))
			p.line, p.cut = append(p.line, part[:room]...), p.cut || room < len(part)
		}
		if ended {
			p.endLine()
		}
		rest = after
	}
	return len(b), nil
}

func (p *linePage) endLine() {
	if p.skip > 0 {
		p.skip--
		return
	}
	text := textutil.Truncate(strings.ToValidUTF8(string(p.line), "\uFFFD"), foldertools.MaxLineChars, "…")
	if p.cut && !strings.HasSuffix(text, "…") {
		text += "…"
	}
	p.lines, p.line, p.cut = append(p.lines, text), p.line[:0], false
}

// end takes a last line with no newline.
func (p *linePage) end() {
	if len(p.line) > 0 && len(p.lines) < fileLines {
		p.endLine()
	}
}

func (d ToolDeps) gitLimit() time.Duration {
	if d.GitLimit > 0 {
		return d.GitLimit
	}
	return gitReadLimit
}

func (d ToolDeps) limited(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	if d.limit != nil {
		return d.limit(ctx, limit)
	}
	return context.WithTimeout(ctx, limit)
}

// gitIn reads the repository of dir. Its configuration is the session's to
// write, so every command is a guarded read (gitbin.ReadArgsIn).
type gitIn struct {
	bin, dir string
	deps     ToolDeps
}

func (d ToolDeps) gitIn(dir string) (gitIn, error) {
	locate := d.git
	if locate == nil {
		locate = gitbin.Locate
	}
	bin, ok := locate()
	if !ok {
		return gitIn{}, gitbin.ErrUnavailable
	}
	return gitIn{bin: bin, dir: dir, deps: d}, nil
}

// stream is one git command under the limit, killed at it with its children,
// its output written to w. It never reaches the network: in a partial clone
// a missing blob is an error.
func (g gitIn) stream(ctx context.Context, w io.Writer, args ...string) error {
	lctx, cancel := g.deps.limited(gitbin.WithProcessGroup(ctx), g.deps.gitLimit())
	defer cancel()
	argv, err := gitbin.ReadArgsIn(lctx, g.bin, g.dir, args...)
	var stderr []byte
	if err == nil {
		stderr, err = gitbin.ExecTo(lctx, g.dir, gitbin.NoLazyFetchEnv(), w, g.bin, argv...)
	}
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err() //nolint:wrapcheck // the call itself was cut off
	case lctx.Err() != nil:
		return fmt.Errorf("git %s did not answer within %s", args[0], g.deps.gitLimit())
	case len(stderr) > 0:
		return fmt.Errorf("git %s: %w: %s", args[0], err, textutil.Truncate(string(stderr), 500, "…"))
	}
	return fmt.Errorf("git %s: %w", args[0], err)
}

// run is stream's whole output, for a command whose output is small.
func (g gitIn) run(ctx context.Context, args ...string) (string, error) {
	var out bytes.Buffer
	if err := g.stream(ctx, &out, args...); err != nil {
		return "", err
	}
	return out.String(), nil
}

// ask is run for a command that answers no with exit code 1.
func (g gitIn) ask(ctx context.Context, args ...string) (out string, yes bool, err error) {
	out, err = g.run(ctx, args...)
	var exit *osexec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", false, nil
	}
	return strings.TrimSpace(out), err == nil, err
}

// readWork fills w with the branch, the commits and files since the base and
// the count of uncommitted files.
func (g gitIn) readWork(ctx context.Context, worktreeBase string, w *sessionWork) error {
	var err error
	if w.Branch, _, err = g.ask(ctx, "symbolic-ref", "--quiet", "--short", "HEAD"); err != nil { // no = detached
		return err
	}
	status, err := g.run(ctx, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames", "--ignore-submodules=all", "--", ".")
	if err != nil {
		return err
	}
	w.Uncommitted = strings.Count(status, "\x00")
	from, err := g.base(ctx, worktreeBase)
	if err != nil {
		return err
	}
	base := from.commit
	w.BaseBranch, w.BaseCommit, w.FromWorktreeStart = from.branch, base, from.worktree
	if base == "" {
		return nil
	}
	log, err := g.run(ctx, "log", "--format=%s", "--max-count="+strconv.Itoa(workCommits+1), base+".."+from.head)
	if err != nil {
		return err
	}
	for subject := range strings.Lines(log) {
		if w.MoreCommits = len(w.Commits) == workCommits; w.MoreCommits {
			break
		}
		w.Commits = append(w.Commits, textutil.Truncate(strings.TrimSuffix(subject, "\n"), workSubjectRunes, "…"))
	}
	stat, err := g.run(ctx, "diff", "--numstat", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", "--relative", base, from.head)
	if err != nil {
		return err
	}
	for rec := range strings.SplitSeq(strings.TrimSuffix(stat, "\x00"), "\x00") {
		added, rest, _ := strings.Cut(rec, "\t")
		removed, path, ok := strings.Cut(rest, "\t")
		if !ok {
			continue // no file at all: one empty record
		}
		if w.FilesTotal++; len(w.Files) == workFiles {
			continue
		}
		f := workedFile{Path: path}
		f.Added, _ = strconv.Atoi(added) // "-" for a binary file reads as 0
		f.Removed, _ = strconv.Atoi(removed)
		w.Files = append(w.Files, f)
	}
	return nil
}

// workBase is what a session's work is measured from: a commit, "" = no
// commit yet or nothing to measure against. branch is the default branch's
// name; worktree says commit is where the worktree was cut, on whatever
// branch that was. head is HEAD as it was when the base was found.
type workBase struct {
	branch, commit, head string
	worktree             bool
}

// base finds the default branch (origin/HEAD's, else main, else master;
// origin's branch before the local one) and the base, so that the work is what
// the default branch does not hold yet. While HEAD holds worktreeBase, where
// the worktree was cut, that goes by every merge-base of HEAD with every ref
// of that branch:
//   - worktreeBase or older: nothing came in or went out since the cut.
//   - HEAD: the branch holds all of the work. The base is worktreeBase.
//   - later than worktreeBase: it is the base; of several, the latest, or the
//     first where none is.
//   - neither older nor later (a topic from before the cut, merged into both):
//     something came in, but what is before worktreeBase is not the session's,
//     so that stays the base.
//
// worktreeBase is marked when all of them are the first. Without a
// worktreeBase that HEAD holds, the base is the plain merge-base, unmarked.
//
// Limits: commits the default branch took already, a local one forwarded to
// them included, are not counted while the session has later work. After a
// squash merge they still are. Once the default branch holds everything, the
// work runs from the cut, with what the branch took in or was rebased onto,
// hence no mark. Another feature branch merged only into the session's counts
// as its work, and so does what came in with a topic from before the cut.
// After a crosswise merge with the default branch, where no merge-base is
// later than the other, git's first is taken, so the default branch's commits
// can be counted, unmarked.
func (g gitIn) base(ctx context.Context, worktreeBase string) (workBase, error) {
	head, ok, err := g.commit(ctx, "HEAD")
	if err != nil || !ok {
		return workBase{}, err
	}
	b, shared, err := g.mergeBases(ctx, head)
	b.head = head // also when there is no default branch to measure against
	if err != nil || worktreeBase == "" || strings.Trim(worktreeBase, "0123456789abcdef") != "" {
		return b, err
	}
	cut, ok, err := g.commit(ctx, worktreeBase)
	if err != nil || !ok {
		return b, err
	}
	if ok, err := g.holds(ctx, head, cut); err != nil || !ok {
		return b, err // the branch was rewritten since
	}
	b.commit, b.worktree = cut, true
	later := ""
	for _, mb := range shared {
		if old, err := g.holds(ctx, cut, mb); err != nil {
			return workBase{}, err
		} else if old {
			continue
		}
		b.worktree = false
		if mb == head {
			return b, nil
		}
		than := cut
		if later != "" {
			than = later // which is later than cut
		}
		if newer, err := g.holds(ctx, mb, than); err != nil {
			return workBase{}, err
		} else if newer {
			later = mb
		}
	}
	if later != "" {
		b.commit = later
	}
	return b, nil
}

// holds reports whether commit is rev or one before it.
func (g gitIn) holds(ctx context.Context, rev, commit string) (bool, error) {
	_, ok, err := g.ask(ctx, "merge-base", "--is-ancestor", commit, rev)
	return ok, err
}

// mergeBases is the default branch with head's merge-base with it, and all
// merge-bases of each ref that branch has here: histories merged crosswise
// have several. A ref is resolved once: a fetch can move it meanwhile.
func (g gitIn) mergeBases(ctx context.Context, head string) (b workBase, shared []string, err error) {
	names := []string{"main", "master"}
	remote, ok, err := g.ask(ctx, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD")
	if err != nil {
		return workBase{}, nil, err
	}
	if ok {
		names = append([]string{strings.TrimPrefix(remote, "refs/remotes/origin/")}, names...)
	}
	for _, n := range names {
		for _, ref := range []string{"refs/remotes/origin/" + n, "refs/heads/" + n} {
			sha, ok, err := g.commit(ctx, ref)
			if err == nil && ok {
				sha, ok, err = g.ask(ctx, "merge-base", "--all", head, sha)
			}
			if err != nil {
				return workBase{}, nil, err
			}
			if ok {
				shared = append(shared, strings.Fields(sha)...)
			}
		}
		if len(shared) > 0 {
			return workBase{branch: n, commit: shared[0]}, shared, nil
		}
	}
	return workBase{}, nil, nil
}

// commit is the commit rev names; no when there is none.
func (g gitIn) commit(ctx context.Context, rev string) (string, bool, error) {
	return g.ask(ctx, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
}
