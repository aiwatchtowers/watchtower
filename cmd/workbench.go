package cmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/fsutil"
	"watchtower/internal/kb"
	"watchtower/internal/sessioncleanup"
	"watchtower/internal/sessionstart"
	"watchtower/internal/tools"
	"watchtower/internal/workbenchfiles"
	"watchtower/internal/workbenchfolders"
	"watchtower/internal/workbenchgit"
)

var workbenchCmd = &cobra.Command{
	Use:   "workbench",
	Short: "Manage workbenches: folder-bound boards (board, comments)",
	Long: "A workbench binds a folder (e.g. a repository) to a board of targets and\n" +
		"owner<->agent comments. Claude Code works on it through\n" +
		"`watchtower mcp --workbench N`, installed by `watchtower integrate claude-code --workbench N`.",
}

var workbenchCreateCmd = &cobra.Command{
	Use:   "create",
	Short: "Create a workbench bound to a folder",
	Long: "Binds --folder (symlinks resolved) to a new workbench. Refuses a missing directory\nor a folder already bound to a workbench. The name defaults to the folder's base name.\n" +
		"Then indexes the folder's .md/.markdown/.txt files for search from the workbench's\n" +
		"sessions (skipped when knowledge search is off; a failure is a warning, the workbench stays).",
	RunE: runWorkbenchCreate,
}

var workbenchListCmd = &cobra.Command{
	Use:   "list",
	Short: "List workbenches",
	RunE:  runWorkbenchList,
}

var workbenchShowCmd = &cobra.Command{
	Use:   "show <id>",
	Short: "Show a workbench: folder, description, archive setting, sources, target counts",
	Args:  cobra.ExactArgs(1),
	RunE:  runWorkbenchShow,
}

var workbenchBoardCmd = &cobra.Command{
	Use:   "board <id>",
	Short: "Print a workbench's target tree (status, priority; siblings by priority) with comment counters; archived targets only with --archived",
	Args:  cobra.ExactArgs(1),
	RunE:  runWorkbenchBoard,
}

var workbenchDeleteCmd = &cobra.Command{
	Use:   "delete <id>",
	Short: "Delete a workbench, its board and comments, and Watchtower's install in its folder",
	Long:  "Removes what `integrate claude-code --workbench N` installed in the folder first; a\nremoval failure is reported and the workbench is deleted anyway.",
	Args:  cobra.ExactArgs(1),
	RunE:  runWorkbenchDelete,
}

var (
	workbenchFlagJSON          bool
	workbenchCreateFlagFolder  string
	workbenchCreateFlagName    string
	workbenchBoardFlagArchived bool
)

// workbenchRemoveInstall undoes what `integrate claude-code --workbench N` put
// into the workbench's folder. integrate.go's init points it at
// removeWorkbenchInstall (devpack.RemoveWorkbench); a package var so tests can
// observe and fail it.
var workbenchRemoveInstall = func(context.Context, *config.Config, *db.Workbench) error { return nil }

// workbenchRemoveDeletedBrowser is the browser step of a workbench delete
// for one of its folders (removeWorkbenchBrowser with wholeWorkbench), the
// sibling of workbenchRemoveInstall: integrate.go's init points it at the
// real one; a package var so tests stand in for it.
var workbenchRemoveDeletedBrowser = func(context.Context, *config.Config, *db.Workbench) error { return nil }

func init() {
	workbenchCreateCmd.Flags().StringVar(&workbenchCreateFlagFolder, "folder", "", "workbench folder (required; symlinks are resolved)")
	workbenchCreateCmd.Flags().StringVar(&workbenchCreateFlagName, "name", "", "workbench name (default: the folder's base name)")
	for _, c := range []*cobra.Command{workbenchCreateCmd, workbenchListCmd, workbenchShowCmd, workbenchBoardCmd, workbenchDeleteCmd} {
		c.Flags().BoolVar(&workbenchFlagJSON, "json", false, "output JSON")
	}
	workbenchBoardCmd.Flags().BoolVar(&workbenchBoardFlagArchived, "archived", false, "also print archived targets (closed long enough ago, or archived with Archive Now)")
	workbenchCmd.AddCommand(workbenchCreateCmd, workbenchListCmd, workbenchShowCmd, workbenchBoardCmd, workbenchDeleteCmd)
	rootCmd.AddCommand(workbenchCmd)
}

type workbenchJSON struct {
	ID          int64  `json:"id"`
	Folder      string `json:"folder"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	CreatedAt   string `json:"created_at,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
}

type workbenchSourceJSON struct {
	ID    int64  `json:"id"`
	Kind  string `json:"kind"`
	Ref   string `json:"ref"`
	Label string `json:"label"`
}

type workbenchViewJSON struct {
	workbenchJSON
	ArchiveAfterDays int                   `json:"archive_after_days"`         // 0 = never (PROJ-15)
	ArchivedThrough  string                `json:"archived_through,omitempty"` // the Archive Now moment (UTC); omitted when never pressed
	Sources          []workbenchSourceJSON `json:"sources"`
	Counts           map[string]int        `json:"counts"` // targets per status, archived ones included
}

type boardNodeJSON struct {
	ID             int     `json:"id"`
	Title          string  `json:"title"`
	Intent         string  `json:"intent"`
	Status         string  `json:"status"`
	StatusSince    string  `json:"status_since"` // when it entered its status (UTC); "" = unknown
	Priority       string  `json:"priority"`
	Progress       float64 `json:"progress"`
	Branch         string  `json:"branch"` // the git branch carrying the work; "" = none
	PR             string  `json:"pr"`     // the pull request, a number or URL; "" = none
	NewForAgent    int     `json:"new_for_agent"`
	UnreadForOwner int     `json:"unread_for_owner"`
	Archived       bool    `json:"archived"` // listed with --archived only (PROJ-15)
	// ArchivedChildren counts the direct children left out as archived.
	ArchivedChildren int             `json:"archived_children"`
	Children         []boardNodeJSON `json:"children"`
}

func toWorkbenchJSON(p db.Workbench) workbenchJSON {
	return workbenchJSON{ID: p.ID, Folder: p.FolderPath, Name: p.Name, Description: p.Description,
		CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt}
}

func nullableID(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}

func toBoardJSON(nodes []db.BoardNode) []boardNodeJSON {
	out := make([]boardNodeJSON, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, boardNodeJSON{ID: n.Target.ID, Title: n.Target.Text, Intent: n.Target.Intent,
			Status: n.Target.Status, StatusSince: n.StatusSince, Priority: n.Target.Priority, Progress: n.Target.Progress,
			Branch: n.Target.Branch, PR: n.Target.PR, NewForAgent: n.NewForAgent,
			UnreadForOwner: n.UnreadForOwner, Archived: n.Archived, ArchivedChildren: n.ArchivedChildren,
			Children: toBoardJSON(n.Children)})
	}
	return out
}

// countBoardStatuses counts every target of the board by status.
func countBoardStatuses(nodes []db.BoardNode) map[string]int {
	counts := map[string]int{}
	var walk func([]db.BoardNode)
	walk = func(level []db.BoardNode) {
		for _, n := range level {
			counts[n.Target.Status]++
			walk(n.Children)
		}
	}
	walk(nodes)
	return counts
}

func parseWorkbenchID(arg string) (int64, error) {
	id, err := strconv.ParseInt(arg, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid workbench id %q", arg)
	}
	return id, nil
}

// workbenchProtectedDirs lists Watchtower's own state directories
// (workbenchfolders.ProtectedDirs, shared with suggest_workbench_folder).
func workbenchProtectedDirs() []string { return workbenchfolders.ProtectedDirs() }

func runWorkbenchCreate(cmd *cobra.Command, _ []string) error {
	if workbenchCreateFlagFolder == "" {
		return errors.New("--folder is required")
	}
	folder, err := db.ResolveWorkbenchFolder(workbenchCreateFlagFolder, workbenchProtectedDirs())
	if err != nil {
		return err
	}
	name := workbenchCreateFlagName
	if strings.TrimSpace(name) == "" {
		name = filepath.Base(folder)
	}
	cfg, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()
	id, err := database.CreateWorkbench(name, folder)
	if errors.Is(err, db.ErrWorkbenchFolderTaken) {
		return folderTakenError(database, folder, err)
	}
	if err != nil {
		return err
	}
	idx := indexWorkbenchDocs(cmd, cfg.Knowledge.Enabled, database, id)
	if workbenchFlagJSON {
		return writeJSON(cmd.OutOrStdout(), workbenchCreateJSON{workbenchJSON: workbenchJSON{ID: id, Folder: folder, Name: name}, workbenchIndexJSON: idx})
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Created workbench %d %q at %s\n", id, name, folder)
	return nil
}

// folderTakenError is create's refusal of a folder already on a bench, home
// or not (multi-folder workbench, spec 2026-11-18 §6.1, D25): it keeps
// db.ErrWorkbenchFolderTaken (the Desktop matches its text) and names the
// bench, `(workbench <id> "<name>")`, so Open Folder… opens that bench.
func folderTakenError(database *db.DB, folder string, err error) error {
	p, lerr := database.WorkbenchByFolder(folder)
	if lerr != nil {
		return err
	}
	return fmt.Errorf("%w (workbench %d %q)", err, p.ID, p.Name)
}

// workbenchCreateJSON is `workbench create --json`'s envelope. The search
// index is best-effort, so it has its own ok/error fields (the recap_ok
// precedent): the workbench exists either way.
type workbenchCreateJSON struct {
	workbenchJSON
	workbenchIndexJSON
}

// indexWorkbenchDocs indexes the workbench folder's text files for search
// (PROJ-08) on `workbench create`, so they are searchable from the
// workbench's sessions at once. The daemon's knowledge phase never reads a
// folder under ~/Documents, ~/Desktop and the like, so for such a workbench
// this explicit trigger is the only one (the `workbench resync` precedent).
// Best-effort: the workbench exists, so a failure is never an error — it is a
// stderr warning (in JSON mode too) and the returned outcome, which create
// puts in its JSON (resync's index_* fields). Skipped when knowledge search
// is off.
func indexWorkbenchDocs(cmd *cobra.Command, knowledgeEnabled bool, database *db.DB, id int64) workbenchIndexJSON {
	if !knowledgeEnabled {
		return workbenchIndexJSON{IndexOK: true, IndexSkipped: true}
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	if _, _, err := kb.IndexWorkbenchDocs(ctx, database, id); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: indexing the workbench's documents for search failed: %v (retry: watchtower workbench resync %d)\n", err, id)
		return workbenchIndexJSON{IndexError: err.Error()}
	}
	return workbenchIndexJSON{IndexOK: true}
}

// workbenchIndexJSON is the search-index outcome in `create --json`, named as
// in `workbench resync --json`.
type workbenchIndexJSON struct {
	IndexOK      bool   `json:"index_ok"`
	IndexError   string `json:"index_error"`
	IndexSkipped bool   `json:"index_skipped"`
}

func runWorkbenchList(cmd *cobra.Command, _ []string) error {
	_, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()
	workbenches, err := database.ListWorkbenches()
	if err != nil {
		return err
	}
	if workbenchFlagJSON {
		out := make([]workbenchJSON, 0, len(workbenches))
		for _, p := range workbenches {
			out = append(out, toWorkbenchJSON(p))
		}
		return writeJSON(cmd.OutOrStdout(), out)
	}
	if len(workbenches) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "No workbenches.")
	}
	for _, p := range workbenches {
		fmt.Fprintf(cmd.OutOrStdout(), "#%d  %s  %s\n", p.ID, p.Name, p.FolderPath)
	}
	return nil
}

func runWorkbenchShow(cmd *cobra.Command, args []string) error {
	id, err := parseWorkbenchID(args[0])
	if err != nil {
		return err
	}
	_, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()
	view, err := loadWorkbenchView(database, id)
	if err != nil {
		return err
	}
	if workbenchFlagJSON {
		return writeJSON(cmd.OutOrStdout(), view)
	}
	printWorkbenchView(cmd.OutOrStdout(), view)
	return nil
}

func loadWorkbenchView(database *db.DB, id int64) (workbenchViewJSON, error) {
	p, err := database.GetWorkbench(id)
	if err != nil {
		return workbenchViewJSON{}, err
	}
	sources, err := database.ListWorkbenchSources(id)
	if err != nil {
		return workbenchViewJSON{}, err
	}
	board, err := database.GetWorkbenchBoard(id)
	if err != nil {
		return workbenchViewJSON{}, err
	}
	view := workbenchViewJSON{workbenchJSON: toWorkbenchJSON(*p),
		ArchiveAfterDays: p.ArchiveAfterDays, ArchivedThrough: p.ArchivedThrough,
		Sources: make([]workbenchSourceJSON, 0, len(sources)), Counts: countBoardStatuses(board)}
	for _, s := range sources {
		view.Sources = append(view.Sources, workbenchSourceJSON{ID: s.ID, Kind: s.Kind, Ref: s.Ref, Label: s.Label})
	}
	return view, nil
}

func printWorkbenchView(w io.Writer, v workbenchViewJSON) {
	fmt.Fprintf(w, "Workbench #%d %q\nFolder: %s\n", v.ID, v.Name, v.Folder)
	if v.Description != "" {
		fmt.Fprintf(w, "Description: %s\n", v.Description)
	}
	fmt.Fprintln(w, tools.BoardLanguageLine)
	fmt.Fprintf(w, "Archive after: %s\n", archiveAfterText(v.ArchiveAfterDays))
	if v.ArchivedThrough != "" {
		fmt.Fprintf(w, "Archived through: %s\n", v.ArchivedThrough)
	}
	fmt.Fprintf(w, "Targets: %d in progress, %d in review, %d blocked, %d todo, %d done\n",
		v.Counts["in_progress"], v.Counts["in_review"], v.Counts["blocked"], v.Counts["todo"], v.Counts["done"])
	for _, s := range v.Sources {
		fmt.Fprintf(w, "Source #%d %s %s %s\n", s.ID, s.Kind, s.Ref, s.Label)
	}
}

// archiveAfterText renders the archive setting: "14 days", or "never" for 0.
func archiveAfterText(days int) string {
	switch days {
	case 0:
		return "never"
	case 1:
		return "1 day"
	}
	return fmt.Sprintf("%d days", days)
}

func runWorkbenchBoard(cmd *cobra.Command, args []string) error {
	id, err := parseWorkbenchID(args[0])
	if err != nil {
		return err
	}
	_, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()
	if _, err := database.GetWorkbench(id); err != nil {
		return err
	}
	board, err := database.GetWorkbenchBoard(id)
	if err != nil {
		return err
	}
	archived := 0
	if !workbenchBoardFlagArchived {
		archived = db.CountArchived(board)
		board = db.WithoutArchived(board)
	}
	if workbenchFlagJSON {
		return writeJSON(cmd.OutOrStdout(), toBoardJSON(board))
	}
	printBoard(cmd.OutOrStdout(), board, 0, time.Now())
	printArchivedFooter(cmd.OutOrStdout(), archived)
	return nil
}

// printArchivedFooter says how many archived targets the text board left out,
// so a board whose roots are all archived does not read as empty (PROJ-15).
func printArchivedFooter(w io.Writer, archived int) {
	if archived > 0 {
		fmt.Fprintf(w, "(%d archived; --archived lists them)\n", archived)
	}
}

func printBoard(w io.Writer, nodes []db.BoardNode, depth int, now time.Time) {
	for _, n := range nodes {
		fmt.Fprintf(w, "%s#%d [%s, %s] %s%s%s\n", strings.Repeat("  ", depth), n.Target.ID,
			statusWithAge(n, now), n.Target.Priority, n.Target.Text, gitLinks(n.Target), archiveMarks(n))
		printBoard(w, n.Children, depth+1, now)
	}
}

// archiveMarks renders a board node's archive state (PROJ-15): " (archived)"
// for an archived target, " (+k archived)" for the archived children left out.
func archiveMarks(n db.BoardNode) string {
	out := ""
	if n.Archived {
		out += " (archived)"
	}
	if n.ArchivedChildren > 0 {
		out += fmt.Sprintf(" (+%d archived)", n.ArchivedChildren)
	}
	return out
}

// gitLinks renders a project target's branch and pull request, if any, as
// " (branch x, PR #12)".
func gitLinks(t db.Target) string {
	var parts []string
	if t.Branch != "" {
		parts = append(parts, "branch "+t.Branch)
	}
	if t.PR != "" {
		parts = append(parts, "PR "+t.PR)
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, ", ") + ")"
}

// statusWithAge renders a board target's status with how long it has held
// it ("in_review 3h"), or the bare status when its history has no time.
func statusWithAge(n db.BoardNode, now time.Time) string {
	if age := statusAge(n.StatusSince, now); age != "" {
		return n.Target.Status + " " + age
	}
	return n.Target.Status
}

// statusAge is the time elapsed since the given UTC ISO-8601 time in its largest whole
// unit — "<1m", "12m", "5h", "3d" — or "" when since is empty or unparsable.
func statusAge(since string, now time.Time) string {
	at, err := time.Parse(time.RFC3339, since)
	if err != nil {
		return ""
	}
	d := now.Sub(at)
	switch {
	case d < time.Minute:
		return "<1m"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	default:
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	}
}

// sessionDirRuns is the session host's running rows for a delete's
// sessionstart.RemoveSessionDirs; a seam for tests.
var sessionDirRuns = func(cfg *config.Config, database *db.DB) sessionstart.LiveRows {
	return sessionstart.HostRuns(sessionStartDeps(cfg, database))
}

func runWorkbenchDelete(cmd *cobra.Command, args []string) error {
	id, err := parseWorkbenchID(args[0])
	if err != nil {
		return err
	}
	cfg, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()
	// The folder removals run in step with folder add/remove/resync, so no
	// install lands in a folder of the bench after its removal ran; the
	// bench and its folders are read under the lock.
	unlock, err := lockFolders(cmdContext(cmd), cfg)
	if err != nil {
		return err
	}
	defer unlock()
	p, err := database.GetWorkbench(id)
	if err != nil {
		return err
	}
	// The placement lock is held from before the placed-session snapshot
	// through the row delete: a start of this workbench waits a few seconds
	// rather than place a worktree between the snapshot and the delete, where
	// its row would cascade away and its worktree be orphaned.
	releasePlacement, lockNote := lockWorkbenchPlacement(cmd.Context(), cfg.DBPath(), id)
	defer releasePlacement()
	kept := cleanPlacedWorktrees(cmd.Context(), cmd.ErrOrStderr(), database, id)
	// The held branches are read while the rows still exist: a session row
	// that holds the spare's branch keeps the spare.
	held, heldErr := database.HeldWorktreeBranches(cmd.Context())
	// The folders are read while their rows exist.
	folders := installFolders(cmd.Context(), cmd.ErrOrStderr(), database, p)
	// PROJ-02's order, spare first: the spare goes while the shared exclude
	// lines still hide its own install files (else a clean spare reads as
	// dirty and stays), then the folder installs, then the row. The
	// placement lock is held from the spare through the row delete (a start
	// of this workbench waits a few seconds), and the folder lock held above
	// keeps a prep from installing meanwhile. An interruption after the
	// spare step leaves a live workbench without a spare, which the next
	// prep rebuilds.
	spare := removeWorkbenchSpare(cmd.Context(), cfg.DBPath(), p, held, heldErr, false)
	if lockNote != "" {
		spare.Notes = append([]string{lockNote}, spare.Notes...)
	}
	if spare.Kept != "" && !slices.Contains(kept, spare.Kept) {
		kept = append(kept, spare.Kept)
	}
	for _, n := range spare.Notes {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", n)
	}
	rerr := removeFolderInstalls(cmd.Context(), cmd.ErrOrStderr(), cfg, folders, p)
	rerr = errors.Join(rerr, removeDeletedWorkbenchBrowser(cmd.Context(), cmd.ErrOrStderr(), cfg, folders, p))
	// A file or directory linked outside the folder is never written through
	// (PROJ-04), so what Watchtower put there stays: name it and what to
	// remove by hand (PROJ-02's exception, ask #118).
	hints := devpack.OutsideFolderHints(rerr)
	for _, h := range hints {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", h)
	}
	sessions, sessionsErr := database.WorkbenchSessionIDs(cmd.Context(), id)
	chats, err := database.DeleteWorkbenchChats(id)
	if err != nil {
		return err
	}
	releasePlacement() // the row is gone: a prep that takes the lock now marks nothing ready
	// Its sessions went with it: their own folders (an agent's config, which
	// may hold provider keys) go now, a running one's at a later daemon sweep.
	if sessionsErr == nil {
		sessionsErr = sessionstart.RemoveSessionDirs(cmd.Context(), database, filepath.Dir(cfg.DBPath()), sessions, sessionDirRuns(cfg, database))
	}
	if sessionsErr != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: removing the workbench's session folders failed: %v (the daemon removes them later)\n", sessionsErr)
	}
	// Its code questions, spec review threads and "Not clear?" chats went
	// with it: their own chat-work folders go now (only theirs). A CLI run
	// does not wait for a chat still running in one (the daemon's start-up
	// sweep takes it).
	if werr := chat.RemoveFreeChatWorkDirs(database, chats); werr != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: removing the workbench's chat folders failed: %v (the workbench is deleted anyway)\n", werr)
	}
	// The rows are gone; the target images' stored copies go next (PROJ-02).
	// A failure leaves only files no row names — reported, never undoing the
	// delete.
	ferr := workbenchfiles.New(cfg.WorkspaceDir()).RemoveWorkbench(id)
	if ferr != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: removing the workbench's stored images failed: %v (the workbench is deleted anyway)\n", ferr)
	}
	if workbenchFlagJSON {
		out := workbenchDeleteJSON{ID: id, Deleted: true, RemovalOK: rerr == nil, RemovalHints: hints, FilesOK: ferr == nil, KeptWorktrees: kept, CleanupNotes: spare.Notes}
		// The hints already say what the link refusals left; the error
		// carries every other failure, so none is hidden behind them.
		if rest := devpack.WithoutHinted(rerr); rest != nil {
			out.RemovalError = rest.Error()
		}
		if ferr != nil {
			out.FilesError = ferr.Error()
		}
		return writeJSON(cmd.OutOrStdout(), out)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Deleted workbench %d %q.\n", id, p.Name)
	return nil
}

// installFolders is every live folder of the workbench, home first (PROJ-02
// extends to every folder; a removed folder's install went with its
// Remove). A folder list that cannot be read falls back to the home folder
// alone, warned on stderr.
func installFolders(ctx context.Context, stderr io.Writer, database *db.DB, p *db.Workbench) []string {
	paths := []string{p.FolderPath}
	if folders, err := database.WorkbenchFolders(ctx, p.ID, false); err != nil {
		fmt.Fprintf(stderr, "warning: listing the workbench's folders failed: %v (only %s is cleaned)\n", err, p.FolderPath)
	} else if len(folders) > 0 {
		paths = paths[:0]
		for _, f := range folders {
			paths = append(paths, f.FolderPath)
		}
	}
	return paths
}

// removeFolderInstalls runs the folder removal in each of paths and joins
// the failures, each warned on stderr.
func removeFolderInstalls(ctx context.Context, stderr io.Writer, cfg *config.Config, paths []string, p *db.Workbench) error {
	var errs []error
	for _, path := range paths {
		in := *p
		in.FolderPath = path
		if err := workbenchRemoveInstall(ctx, cfg, &in); err != nil {
			fmt.Fprintf(stderr, "warning: removing Watchtower's install from %s failed: %v (the delete continues)\n", path, err)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// discardTargetImages removes the stored copies of images (rows of a target
// already deleted) that no remaining row of workbench workbenchID names.
func discardTargetImages(cfg *config.Config, database *db.DB, workbenchID int64, images []db.WorkbenchTargetImage) error {
	if len(images) == 0 {
		return nil
	}
	keep, err := database.WorkbenchImagePaths(workbenchID)
	if err != nil {
		return err
	}
	paths := make([]string, 0, len(images))
	for _, img := range images {
		paths = append(paths, img.Path)
	}
	return workbenchfiles.New(cfg.WorkspaceDir()).Discard(paths, keep)
}

// workbenchDeleteJSON is `project delete --json`'s envelope; the Desktop
// decodes these exact keys (WorkbenchCLI.WorkbenchDeleted) to surface a failed folder or image cleanup.
type workbenchDeleteJSON struct {
	ID           int64  `json:"id"`
	Deleted      bool   `json:"deleted"`
	RemovalOK    bool   `json:"removal_ok"`
	RemovalError string `json:"removal_error"`
	// RemovalHints names what a removal refused through a link leaving the
	// folder left there, and what to remove by hand (devpack.OutsideFolderHints).
	RemovalHints []string `json:"removal_hints,omitempty"`
	FilesOK      bool     `json:"files_ok"` // the target images' stored copies were removed
	FilesError   string   `json:"files_error"`
	// KeptWorktrees are the placed sessions' worktrees the session cleanup
	// kept (uncommitted or unpushed work, in use, or a cleanup error): they
	// stay on disk. Never null.
	KeptWorktrees []string `json:"kept_worktrees"`
	// CleanupNotes are sentences the Desktop shows beside the delete's other
	// warnings: what of the workbench's spare worktree stayed, and why.
	CleanupNotes []string `json:"cleanup_notes,omitempty"`
}

// cleanPlacedWorktrees runs the session cleanup (PROJ-18) for every placed
// session of the workbench before it is deleted, on exactly the session's
// worktree and wt/ branch, and returns the worktree paths it kept. Every
// placed session's local MCP entry is unregistered (best effort), a kept
// worktree's too — its files stay, but the workbench it points at is gone.
// Nothing here stops the delete: a failure is a warning and the path is kept.
func cleanPlacedWorktrees(ctx context.Context, stderr io.Writer, database *db.DB, id int64) []string {
	kept := []string{}
	placed, err := database.PlacedSessions(id)
	if err != nil {
		fmt.Fprintf(stderr, "warning: listing the workbench's session worktrees failed: %v (the delete continues)\n", err)
		return kept
	}
	for _, s := range placed {
		root, removed, err := cleanPlacedSession(ctx, database, id, s)
		if err != nil {
			fmt.Fprintf(stderr, "warning: cleaning up session %d's worktree %s failed: %v (the delete continues)\n", s.ID, s.FolderPath, err)
		}
		if err != nil || !removed {
			if root == "" {
				root = s.FolderPath
			}
			kept = append(kept, root)
		}
		// A throwaway row: the options need only the id and the folder.
		o, err := workbenchInstallOptions(&db.Workbench{ID: id, FolderPath: s.FolderPath})
		if err == nil {
			err = devpack.UnregisterWorkbenchMCP(ctx, o)
		}
		if err != nil {
			fmt.Fprintf(stderr, "warning: unregistering the MCP server of %s failed: %v\n", s.FolderPath, err)
		}
	}
	return kept
}

// spareLockWait bounds the wait for the placement lock; a test seam.
var spareLockWait = 60 * time.Second

// lockSparePlacement is fsutil.LockFile, a seam for the tests that watch the
// order of the lock and the removal.
var lockSparePlacement = fsutil.LockFile

// lockWorkbenchPlacement takes the workbench's placement lock, the one a
// spare's prep holds while it re-checks that the workbench still exists and
// marks the spare ready. A delete holds it from the spare's removal through
// the folder installs and the row delete, so a prep that gets it afterwards
// always finds the workbench gone and marks nothing ready, and one that held
// it first has finished marking before the removal reads the spare. A lock
// that cannot be taken within spareLockWait is a note and the delete goes on
// without it (best effort). The returned release is safe to call twice.
func lockWorkbenchPlacement(ctx context.Context, dbPath string, id int64) (release func(), note string) {
	lctx, cancel := context.WithTimeout(ctx, spareLockWait)
	defer cancel()
	unlock, err := lockSparePlacement(lctx, sessionstart.PlacementLockPath(dbPath, id))
	if err != nil {
		return func() {}, fmt.Sprintf("The workbench's spare worktree was handled without the placement lock: %v.", err)
	}
	var once sync.Once
	return func() { once.Do(unlock) }, ""
}

// removeWorkbenchSpare removes the workbench's own spare worktree
// (spare-<id> on wt/spare-<id>, made ahead of its next session; PROJ-02,
// ask #2028), looking at nothing else in the repository: only a checkout of
// that branch, and only its own registration (workbenchgit.DeleteSpare).
// A ready spare is unlocked and removed; one with work in it, or one a
// session row holds, stays and is reported in Kept and Notes. The caller
// holds the placement lock (lockWorkbenchPlacement); the repository's
// worktree lock inside DeleteSpare orders it against a claim of the same
// spare. When the held branches could not be read (heldErr) nothing is
// removed and an existing spare is only named.
//
// A spare whose build a prep is running (the workbench's builder flock is
// held) and that is still marked "building" is left to that prep, whose own
// re-checks of the workbench and its home remove it. ownedBranchOnly (a
// folder remove) also keeps a wt/spare-<id> branch the build did not make.
func removeWorkbenchSpare(ctx context.Context, dbPath string, p *db.Workbench, held []string, heldErr error, ownedBranchOnly bool) workbenchgit.SpareRemoval {
	o := workbenchgit.Options{Folder: p.FolderPath}
	if heldErr != nil {
		var out workbenchgit.SpareRemoval
		where := ""
		if path, state, ferr := workbenchgit.FindSpare(ctx, o, p.ID); ferr == nil && state != workbenchgit.SpareNone {
			if _, serr := os.Lstat(path); serr == nil {
				out.Kept = path
				where = " " + path
			}
		}
		out.Notes = append(out.Notes, fmt.Sprintf("The workbench's spare worktree%s was not touched: listing the held branches failed: %v.", where, heldErr))
		return out
	}
	opt := workbenchgit.SpareRetireOptions{OwnedBranchOnly: ownedBranchOnly}
	// Held across the removal, so no prep starts a build meanwhile. A lock
	// held is a prep running; one that cannot be read at all is not taken
	// for one, but a "building" spare is still left (nothing proves no
	// build runs) and the failure is a note.
	var lockNote string
	switch unlock, free, err := fsutil.TryLockFile(spareLockPath(dbPath, p.ID)); {
	case err != nil:
		opt.BuildRunning = true
		lockNote = fmt.Sprintf("Whether a prep is building the workbench's spare worktree could not be checked: %v.", err)
	case free:
		defer unlock()
	default:
		opt.BuildRunning = true
	}
	out := workbenchgit.RetireSpare(ctx, o, p.ID, held, opt)
	if lockNote != "" && out.Kept != "" {
		// Only when something stayed: the note says why it may have.
		out.Notes = append(out.Notes, lockNote)
	}
	return out
}

// cleanPlacedSession plans the session's cleanup, finds its worktree (the
// longest listed root containing the row's folder) and applies just that
// worktree and the row's branch. root is "" when the plan lists no worktree
// of the row; removed is whether the worktree is gone (or was already).
func cleanPlacedSession(ctx context.Context, database *db.DB, workbenchID int64, s db.PlacedSession) (root string, removed bool, err error) {
	deps := cleanupDeps(database)
	req := sessioncleanup.Request{WorkbenchID: workbenchID, SessionID: s.ID, NoSize: true}
	plan, err := sessioncleanup.PlanResult(ctx, deps, req)
	if err != nil {
		return "", false, err
	}
	var wtKey string
	for _, it := range plan.Items {
		r, ok := strings.CutPrefix(it.Key, "worktree:")
		if ok && len(r) > len(root) && (s.FolderPath == r || strings.HasPrefix(s.FolderPath, r+string(filepath.Separator))) {
			root, wtKey = r, it.Key
		}
	}
	if wtKey == "" {
		// Not listed: gone, or on disk but not the session's by record
		// (born after the row) — only a missing folder counts as removed.
		_, statErr := os.Stat(s.FolderPath)
		return "", errors.Is(statErr, fs.ErrNotExist), nil
	}
	res, err := sessioncleanup.Apply(ctx, deps, req, []string{wtKey, "branch:" + s.Branch})
	if err != nil {
		return root, false, err
	}
	for _, it := range res.Items {
		if it.Key == wtKey {
			return root, it.Done, nil
		}
	}
	return root, false, nil
}
