package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/db"
	"watchtower/internal/foldertools"
	"watchtower/internal/gitbin"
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
	Folder       string       `json:"folder"`
	FolderGone   bool         `json:"folder_gone,omitempty"`
	NoRepository bool         `json:"no_repository,omitempty"`
	Branch       string       `json:"branch"`
	BaseBranch   string       `json:"base_branch"`
	Commits      []string     `json:"commits"`
	MoreCommits  bool         `json:"more_commits,omitempty"`
	Files        []workedFile `json:"files"`
	FilesTotal   int          `json:"files_total"`
	Uncommitted  int          `json:"uncommitted"`
	PR           *workPR      `json:"pr"`
}

type workedFile struct {
	Path    string `json:"path"`
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
}

// workPR is the branch's pull request. Stale: GitHub gave no answer for it,
// so the number is the one stored on the session's target and nothing else
// is known; Error is why, when gh failed.
type workPR struct {
	Number         int64         `json:"number,omitempty"`
	State          string        `json:"state,omitempty"`
	Checks         *workChecks   `json:"checks,omitempty"`
	ReviewDecision string        `json:"review_decision,omitempty"`
	Comments       []workComment `json:"comments,omitempty"`
	CommentCount   int           `json:"comment_count,omitempty"`
	Stale          bool          `json:"stale,omitempty"`
	Error          string        `json:"error,omitempty"`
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
		"What a session of this goal has done: its branch, the commits and changed files since the base branch, how many files are uncommitted, "+
			"and its pull request with checks, review decision and newest comments. pr.stale: only the stored PR number is known. "+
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
			"When more is true, call again with next_offset. A new file git does not track yet has an empty diff: read its content.",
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
			if err := goalSessionIn(ctx, d, call.Binding, id); err != nil {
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
	w := sessionWork{Folder: s.FolderPath, Commits: []string{}, Files: []workedFile{}}
	there, err := folderThere(s.FolderPath)
	if err != nil {
		return nil, err
	}
	switch {
	case !there:
		w.FolderGone = true
	case !gitbin.InsideRepository(s.FolderPath):
		w.NoRepository = true
	default:
		g, err := deps.gitIn(s.FolderPath)
		if err != nil {
			return nil, err
		}
		if err := g.readWork(ctx, s.WorktreeBase, &w); err != nil {
			return nil, err
		}
	}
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

// readWorkPR is the pull request of branch, read by gh from the session's
// folder. In a removed folder it is the branch the session's rows name, read
// from the folder it was started for. With no answer from gh the PR stored on
// the session's target stands in, stale. nil = no PR is known.
func readWorkPR(ctx context.Context, d *db.DB, deps ToolDeps, s *db.TerminalSession, branch string, there bool) (*workPR, error) {
	var stored *workPR
	if branch == "" {
		branch = s.WorktreeBranch.String
	}
	if s.TargetID > 0 {
		t, err := d.GetTargetByID(int(s.TargetID))
		if err != nil {
			return nil, err //nolint:wrapcheck // it names the target
		}
		if _, n := db.PRCacheRef(t.PR); n.Valid {
			stored = &workPR{Number: n.Int64, Stale: true}
		}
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
	if deps.RunGh == nil || branch == "" || !there {
		return stored, nil
	}
	lctx, cancel := deps.limited(ctx, ghReadLimit)
	defer cancel()
	pr, err := watchmanact.ReadPRWork(lctx, deps.RunGh, dir, branch)
	if ctx.Err() != nil {
		return nil, ctx.Err() //nolint:wrapcheck // the call itself was cut off
	}
	if err != nil {
		if lctx.Err() != nil {
			err = fmt.Errorf("gh did not answer within %s", ghReadLimit)
		}
		if stored == nil {
			stored = &workPR{Stale: true}
		}
		stored.Error = err.Error()
		return stored, nil
	}
	if pr == nil {
		return stored, nil
	}
	return workPROf(pr), nil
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
	folder, err := foldertools.Open(s.FolderPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errFolderGone
	}
	if err != nil {
		return nil, err //nolint:wrapcheck // it says what it opened
	}
	defer func() { _ = folder.Close() }()

	// A diff passes the same sandbox: what may not be read is not compared.
	lctx, cancel := deps.limited(gitbin.WithProcessGroup(ctx), deps.gitLimit())
	defer cancel()
	lines, more, err := folder.ReadLines(lctx, a.Path, a.Offset, fileLines)
	if err != nil {
		if lctx.Err() != nil && ctx.Err() == nil {
			err = fmt.Errorf("the file was not read within %s", deps.gitLimit())
		}
		return nil, err //nolint:wrapcheck // the folder tools' own refusal
	}
	if a.Mode == "diff" {
		if lines, more, err = diffLines(ctx, deps, s, a); err != nil {
			return nil, err
		}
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

// diffLines is the page of the diff from the base commit to the file on
// disk, so uncommitted changes are in it.
func diffLines(ctx context.Context, deps ToolDeps, s *db.TerminalSession, a sessionFileArgs) (lines []string, more bool, err error) {
	if !gitbin.InsideRepository(s.FolderPath) {
		return nil, false, errNoRepo
	}
	g, err := deps.gitIn(s.FolderPath)
	if err != nil {
		return nil, false, err
	}
	_, base, err := g.base(ctx, s.WorktreeBase)
	if err != nil {
		return nil, false, err
	}
	if base == "" {
		return nil, false, errNoBase
	}
	out, err := g.run(ctx, "diff", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames", "--ignore-submodules=all", "--relative",
		base, "--", ":(literal)"+filepath.ToSlash(filepath.Clean(a.Path)))
	if err != nil || out == "" {
		return nil, false, err
	}
	all := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	all = all[min(a.Offset, len(all)):]
	for _, l := range all[:min(fileLines, len(all))] {
		lines = append(lines, textutil.Truncate(strings.ToValidUTF8(l, "\uFFFD"), foldertools.MaxLineChars, "…"))
	}
	return lines, len(all) > fileLines, nil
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
	bin := d.git
	if bin == "" {
		var ok bool
		if bin, ok = gitbin.Locate(); !ok {
			return gitIn{}, gitbin.ErrUnavailable
		}
	}
	return gitIn{bin: bin, dir: dir, deps: d}, nil
}

// run is one git command under the limit, killed at it with its children.
func (g gitIn) run(ctx context.Context, args ...string) (string, error) {
	lctx, cancel := g.deps.limited(gitbin.WithProcessGroup(ctx), g.deps.gitLimit())
	defer cancel()
	argv, err := gitbin.ReadArgsIn(lctx, g.bin, g.dir, args...)
	var out, stderr []byte
	if err == nil {
		out, stderr, err = gitbin.Exec(lctx, g.dir, nil, g.bin, argv...)
	}
	switch {
	case err == nil:
		return string(out), nil
	case ctx.Err() != nil:
		return "", ctx.Err() //nolint:wrapcheck // the call itself was cut off
	case lctx.Err() != nil:
		return "", fmt.Errorf("git %s did not answer within %s", args[0], g.deps.gitLimit())
	case len(stderr) > 0:
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, textutil.Truncate(string(stderr), 500, "…"))
	}
	return "", fmt.Errorf("git %s: %w", args[0], err)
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
	name, base, err := g.base(ctx, worktreeBase)
	if err != nil {
		return err
	}
	w.BaseBranch = name
	if base == "" {
		return nil
	}
	log, err := g.run(ctx, "log", "--format=%s", "--max-count="+strconv.Itoa(workCommits+1), base+"..HEAD")
	if err != nil {
		return err
	}
	for subject := range strings.Lines(log) {
		if w.MoreCommits = len(w.Commits) == workCommits; w.MoreCommits {
			break
		}
		w.Commits = append(w.Commits, textutil.Truncate(strings.TrimSuffix(subject, "\n"), workSubjectRunes, "…"))
	}
	stat, err := g.run(ctx, "diff", "--numstat", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", "--relative", base, "HEAD")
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

// base is the default branch's name (origin/HEAD's, else main, else master;
// origin's branch before the local one) and the commit the work is measured
// from: HEAD's merge-base with it, or worktreeBase when that is nearer, for a
// worktree cut from another branch. "" = no commit yet, or nothing to
// measure against.
func (g gitIn) base(ctx context.Context, worktreeBase string) (name, sha string, err error) {
	if _, ok, err := g.commit(ctx, "HEAD"); err != nil || !ok {
		return "", "", err
	}
	names := []string{"main", "master"}
	remote, ok, err := g.ask(ctx, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD")
	if err != nil {
		return "", "", err
	}
	if ok {
		names = append([]string{strings.TrimPrefix(remote, "refs/remotes/origin/")}, names...)
	}
	for _, n := range names {
		for _, ref := range []string{"refs/remotes/origin/" + n, "refs/heads/" + n} {
			if sha != "" {
				break
			}
			_, ok, err := g.commit(ctx, ref)
			if err == nil && ok {
				name = n
				sha, _, err = g.ask(ctx, "merge-base", "HEAD", ref)
			}
			if err != nil {
				return "", "", err
			}
		}
	}
	if sha == "" {
		name = ""
	}
	if worktreeBase == "" || strings.Trim(worktreeBase, "0123456789abcdef") != "" {
		return name, sha, nil
	}
	if _, ok, err := g.commit(ctx, worktreeBase); err != nil || !ok {
		return name, sha, err
	}
	if _, ok, err := g.ask(ctx, "merge-base", "--is-ancestor", worktreeBase, "HEAD"); err != nil || !ok {
		return name, sha, err // the branch was rewritten since
	}
	if sha != "" {
		if _, older, err := g.ask(ctx, "merge-base", "--is-ancestor", worktreeBase, sha); err != nil || older {
			return name, sha, err
		}
	}
	return name, worktreeBase, nil
}

// commit is the commit rev names; no when there is none.
func (g gitIn) commit(ctx context.Context, rev string) (string, bool, error) {
	return g.ask(ctx, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
}
