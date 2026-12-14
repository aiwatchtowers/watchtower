package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/db"
	"watchtower/internal/sessioncleanup"
)

var workbenchWorktreeCleanupCmd = &cobra.Command{
	Use: "worktree-cleanup <id>",
	Short: "Show or set what a workbench's automatic cleanup does to finished worktrees, " +
		"and which folders in them are caches",
	Long: "Without a setting flag it prints the workbench's cleanup mode and its cache folders: the\n" +
		"kinds detected from the files git tracks in its folders, and the folders added by you or by\n" +
		"an agent. --mode remove-merged|caches-only|leave sets the mode the automatic passes follow\n" +
		"(a delete, the phone's close and Clean Up ignore it). --add P adds a folder git ignores\n" +
		"as a cache, --remove P removes an added folder (one an agent added too), --off K and --on K\n" +
		"switch a detected kind off and back on. At most one of them per call; each is refused under\n" +
		"an AI agent (agents use the set_cache_folder tool). --disk counts the workbench's worktrees,\n" +
		"the idle ones, and the bytes of their caches and of the worktrees (read-only, partial past\n" +
		"60 s). --json prints the state (or the disk counts); a refused add exits 0 with refused set.\n" +
		"A database or git failure exits 1 and writes nothing.",
	Args: cobra.ExactArgs(1),
	RunE: runWorkbenchWorktreeCleanup,
}

// worktreeCleanupFlags are the command's flags; each string "" = not given.
type worktreeCleanupFlags struct {
	mode, add, remove, off, on string
	disk                       bool
}

var workbenchWorktreeCleanupFlags worktreeCleanupFlags

// worktreeCleanupDeps are the git, database and sizer the command reads
// through; tests replace it to fake the sizer and the clock.
var worktreeCleanupDeps = func(database *db.DB) sessioncleanup.Deps {
	return sessioncleanup.Deps{
		Git:   sessioncleanup.SystemGit{},
		DB:    sessioncleanup.DBStore{DB: database},
		Sizer: sessioncleanup.DiskSizer{},
	}
}

// worktreeCleanupDiskBudget is --disk's budget (spec §3.4); tests shorten
// it instead of waiting it out.
var worktreeCleanupDiskBudget = sessioncleanup.DiskUsageBudget

// worktreeCleanupModeFlags maps --mode's values to the stored modes: the
// flag is spelled with dashes, the JSON and the database with underscores.
var worktreeCleanupModeFlags = map[string]db.WorktreeCleanupMode{
	"remove-merged": db.CleanupRemoveMerged,
	"caches-only":   db.CleanupCachesOnly,
	"leave":         db.CleanupLeave,
}

// worktreeCleanupModeLabels are the modes' names on the settings screen
// (spec §3.1).
var worktreeCleanupModeLabels = map[db.WorktreeCleanupMode]string{
	db.CleanupRemoveMerged: "Remove merged, drop caches",
	db.CleanupCachesOnly:   "Drop caches only",
	db.CleanupLeave:        "Leave everything",
}

func init() {
	c := workbenchWorktreeCleanupCmd
	f := &workbenchWorktreeCleanupFlags
	fs := c.Flags()
	fs.StringVar(&f.mode, "mode", "", "remove-merged, caches-only or leave")
	fs.StringVar(&f.add, "add", "", "add a folder (a path from the worktree root) as a cache")
	fs.StringVar(&f.remove, "remove", "", "remove an added cache folder")
	fs.StringVar(&f.off, "off", "", "switch a detected cache kind off")
	fs.StringVar(&f.on, "on", "", "switch a detected cache kind back on")
	fs.BoolVar(&f.disk, "disk", false, "count the workbench's worktrees and their bytes on disk")
	fs.BoolVar(&workbenchFlagJSON, "json", false, "output JSON")
	workbenchCmd.AddCommand(c)
}

// cacheFolderJSON is one row of the settings screen's cache folder list.
// Every key is always present (the Desktop decodes a fixed shape):
// source "detected" rows carry label, marker (the first tracked marker; ""
// when not detected now), by_content, enabled (false = switched off) and
// detected; source "added" rows carry added_by, session ("" = none) and
// added_at (RFC 3339 UTC), and are always enabled.
type cacheFolderJSON struct {
	Path      string `json:"path"`
	Source    string `json:"source"`
	Label     string `json:"label"`
	Marker    string `json:"marker"`
	ByContent bool   `json:"by_content"`
	Enabled   bool   `json:"enabled"`
	AddedBy   string `json:"added_by"`
	Session   string `json:"session"`
	AddedAt   string `json:"added_at"`
	Detected  bool   `json:"detected"`
}

// Cache folder row sources.
const (
	cacheSourceDetected = "detected"
	cacheSourceAdded    = "added"
)

// detectErrorJSON is a folder whose detection failed; its rows are missing.
type detectErrorJSON struct {
	Folder string `json:"folder"`
	Error  string `json:"error"`
}

// refusedJSON is why an add was refused: a sessioncleanup refusal code and
// its text, verbatim.
type refusedJSON struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// worktreeCleanupJSON is `workbench worktree-cleanup <id> --json` (spec
// §4.3), read by the Desktop's Worktrees section. Folders and DetectErrors
// are never null. Keys are only added.
type worktreeCleanupJSON struct {
	WorkbenchID   int64             `json:"workbench_id"`
	Mode          string            `json:"mode"`
	ModeIsDefault bool              `json:"mode_is_default"`
	Folders       []cacheFolderJSON `json:"folders"`
	DetectErrors  []detectErrorJSON `json:"detect_errors"`
	Refused       *refusedJSON      `json:"refused"`
}

// worktreeCleanupWrite is the one write a call asks for.
type worktreeCleanupWrite struct {
	flag string // "" = a read
	mode db.WorktreeCleanupMode
	path string // --add, --remove: the path as given; --off, --on: the canonical kind name
}

// openWorktreeCleanupDB is openCleanupDB plus the settings of migration
// 00233 (projects.worktree_cleanup, workbench_cache_folders): an older
// database is refused clearly, unchanged, instead of failing on the first
// query. The check is this verb's; `workbench cleanup` does not need it.
func openWorktreeCleanupDB(write bool) (*db.DB, error) {
	database, err := openCleanupDB(write)
	if err != nil {
		return nil, err
	}
	ok, err := database.HasColumns("projects", "worktree_cleanup")
	if err == nil && ok {
		ok, err = database.HasTable("workbench_cache_folders")
	}
	if err == nil && !ok {
		err = errors.New("the database predates the worktree cleanup settings (migration 00233): open the Watchtower app to upgrade it")
	}
	if err != nil {
		database.Close()
		return nil, err
	}
	return database, nil
}

func runWorkbenchWorktreeCleanup(cmd *cobra.Command, args []string) error {
	id, err := parseWorkbenchID(args[0])
	if err != nil {
		return err
	}
	f := workbenchWorktreeCleanupFlags
	w, err := worktreeCleanupWriteOf(cmd, f)
	if err != nil {
		return err
	}
	if w.flag != "" {
		// Agents use the set_cache_folder tool; the mode and the detected
		// switches are the owner's alone (spec §4.3, P19).
		if err := refuseUnderAgent("change the worktree cleanup"); err != nil {
			return err
		}
	}
	// A read opens the existing database read-only; only a write opens it
	// read-write. Neither creates nor migrates it.
	database, err := openWorktreeCleanupDB(w.flag != "")
	if err != nil {
		return err
	}
	defer database.Close()
	ctx := cmdContext(cmd)
	deps := worktreeCleanupDeps(database)
	settings, err := database.WorktreeCleanup(ctx, id)
	if err != nil {
		return err
	}
	folders, err := deps.DB.BenchFolders(ctx, id)
	if err != nil {
		return fmt.Errorf("reading workbench %d folders: %w", id, err)
	}
	if f.disk {
		return worktreeCleanupDisk(ctx, cmd.OutOrStdout(), deps, folders, settings)
	}
	refused, err := applyWorktreeCleanupWrite(ctx, database, deps, id, folders, w)
	if err != nil {
		return err
	}
	if w.flag != "" {
		// The state after the write, as stored: the Desktop replaces its
		// rows with it.
		if settings, err = database.WorktreeCleanup(ctx, id); err != nil {
			return err
		}
	}
	state := worktreeCleanupStateOf(ctx, deps.Git, id, folders, settings)
	state.Refused = refused
	if workbenchFlagJSON {
		return writeJSON(cmd.OutOrStdout(), state)
	}
	printWorktreeCleanup(cmd.OutOrStdout(), state)
	if refused != nil {
		return errors.New(refused.Message)
	}
	return nil
}

// worktreeCleanupWriteOf is the write the flags ask for, or a usage error:
// more than one write flag, a write beside --disk, an unknown mode or kind,
// an empty path.
func worktreeCleanupWriteOf(cmd *cobra.Command, f worktreeCleanupFlags) (worktreeCleanupWrite, error) {
	var w worktreeCleanupWrite
	var given []string
	for _, name := range []string{"mode", "add", "remove", "off", "on"} {
		if cmd.Flags().Changed(name) {
			given = append(given, "--"+name)
		}
	}
	switch {
	case len(given) > 1:
		return w, usageError("one change per call: %s were given", strings.Join(given, ", "))
	case len(given) == 1 && f.disk:
		return w, usageError("--disk only reads; it cannot be combined with %s", given[0])
	case len(given) == 0:
		return w, nil
	}
	w.flag = strings.TrimPrefix(given[0], "--")
	switch w.flag {
	case "mode":
		m, ok := worktreeCleanupModeFlags[f.mode]
		if !ok {
			return w, usageError("--mode must be remove-merged, caches-only or leave, not %q", f.mode)
		}
		w.mode = m
	case "add":
		w.path = f.add
	case "remove":
		w.path = strings.TrimSpace(f.remove)
		if w.path == "" {
			return w, usageError("--remove needs the added folder's path")
		}
		w.path = path.Clean(w.path)
	case "off", "on":
		raw := f.off
		if w.flag == "on" {
			raw = f.on
		}
		raw = strings.TrimSpace(raw)
		k, ok := canonicalCacheKind(raw)
		if !ok {
			return w, usageError("--%s %q is not a cache kind: one of %s", w.flag, raw, strings.Join(cacheKindNames(), ", "))
		}
		w.path = k.Name
	}
	return w, nil
}

// applyWorktreeCleanupWrite runs w as the owner: one autocommit statement
// (an add also reads git first). A refused add is returned, not an error;
// nothing is written then.
func applyWorktreeCleanupWrite(ctx context.Context, database *db.DB, deps sessioncleanup.Deps, id int64,
	folders []string, w worktreeCleanupWrite) (*refusedJSON, error) {
	switch w.flag {
	case "mode":
		return nil, database.SetWorktreeCleanupMode(ctx, id, w.mode)
	case "add":
		if r := sessioncleanup.CheckCacheFolderAdd(ctx, deps.Git, folders, w.path); r != nil {
			return &refusedJSON{Code: r.Code, Message: r.Message}, nil
		}
		// CheckCacheFolderAdd passed, so the path cleans without a refusal.
		p, _ := sessioncleanup.CleanCacheFolderPath(w.path)
		_, _, err := database.AddCacheFolder(ctx, id, db.CacheFolderRow{
			Path: p, State: db.CacheFolderAdded, AddedBy: db.CacheAddedByOwner,
		})
		return nil, err
	case "remove":
		_, err := database.RemoveCacheFolder(ctx, id, w.path, false)
		return nil, err
	case "off", "on":
		return nil, database.SetCacheKindOff(ctx, id, w.path, w.flag == "off")
	}
	return nil, nil
}

// canonicalCacheKind is the cache kind named name, ASCII case ignored (the
// stored path column compares without case), with its canonical name.
func canonicalCacheKind(name string) (sessioncleanup.CacheKind, bool) {
	for _, k := range sessioncleanup.CacheKinds() {
		if sessioncleanup.SameCacheFolderPath(k.Name, name) {
			return k, true
		}
	}
	return sessioncleanup.CacheKind{}, false
}

func cacheKindNames() []string {
	var out []string
	for _, k := range sessioncleanup.CacheKinds() {
		out = append(out, k.Name)
	}
	return out
}

// worktreeCleanupStateOf is the screen's state: the mode, the detected
// kinds (the union over folders, in display order, with every switched-off
// kind even when no folder detects it now), then the added rows oldest
// first. A folder whose detection fails is named in DetectErrors and adds
// no rows; the others still show.
func worktreeCleanupStateOf(ctx context.Context, git sessioncleanup.GitRunner, id int64, folders []string,
	settings db.WorktreeCleanupSettings) worktreeCleanupJSON {
	state := worktreeCleanupJSON{
		WorkbenchID: id, Mode: string(settings.Mode), ModeIsDefault: settings.ModeIsDefault,
		Folders: []cacheFolderJSON{}, DetectErrors: []detectErrorJSON{},
	}
	markers := map[string]string{} // kind name → the first folder's marker
	for _, folder := range folders {
		found, err := sessioncleanup.DetectCacheKinds(ctx, git, folder)
		if err != nil {
			state.DetectErrors = append(state.DetectErrors, detectErrorJSON{Folder: folder, Error: err.Error()})
			continue
		}
		for _, k := range found {
			if _, seen := markers[k.Name]; !seen {
				markers[k.Name] = k.Marker
			}
		}
	}
	off := map[string]bool{} // canonical kind name → switched off
	var offUnknown, added []db.CacheFolderRow
	for _, r := range settings.Rows {
		switch {
		case r.State == db.CacheFolderAdded:
			added = append(added, r)
		case r.State == db.CacheFolderOff:
			if k, ok := canonicalCacheKind(r.Path); ok {
				off[k.Name] = true
			} else {
				offUnknown = append(offUnknown, r)
			}
		}
	}
	for _, k := range sessioncleanup.CacheKinds() {
		marker, detected := markers[k.Name]
		if !detected && !off[k.Name] {
			continue
		}
		state.Folders = append(state.Folders, cacheFolderJSON{
			Path: k.Name, Source: cacheSourceDetected, Label: k.Label, Marker: marker,
			ByContent: k.ByContent, Enabled: !off[k.Name], Detected: detected,
		})
	}
	// An off row of no kind this build knows: shown, so no row acts or
	// sits unseen.
	for _, r := range offUnknown {
		state.Folders = append(state.Folders, cacheFolderJSON{Path: r.Path, Source: cacheSourceDetected})
	}
	for _, r := range added {
		state.Folders = append(state.Folders, cacheFolderJSON{
			Path: r.Path, Source: cacheSourceAdded, Enabled: true, AddedBy: r.AddedBy,
			Session: r.SessionLabel, AddedAt: r.CreatedAt.UTC().Format(time.RFC3339),
		})
	}
	return state
}

// worktreeCleanupDisk prints the --disk counts. Read-only, no lock; over
// the budget or on a failed walk it prints what was counted as partial.
func worktreeCleanupDisk(ctx context.Context, w io.Writer, deps sessioncleanup.Deps, folders []string,
	settings db.WorktreeCleanupSettings) error {
	u, err := sessioncleanup.WorkbenchDiskUsage(ctx, deps, folders, settings, worktreeCleanupDiskBudget)
	if err != nil {
		return fmt.Errorf("counting the workbench's worktrees: %w", err)
	}
	if workbenchFlagJSON {
		return writeJSON(w, u)
	}
	atLeast := ""
	if u.Partial {
		atLeast = "at least "
	}
	fmt.Fprintf(w, "%d worktrees, %d idle; caches %s%s of %s%s\n", u.Worktrees, u.Idle,
		atLeast, humanBytes(u.CacheBytes), atLeast, humanBytes(u.TotalBytes))
	return nil
}

func printWorktreeCleanup(w io.Writer, s worktreeCleanupJSON) {
	label := worktreeCleanupModeLabels[db.WorktreeCleanupMode(s.Mode)]
	if s.ModeIsDefault {
		label += " (default)"
	}
	fmt.Fprintf(w, "Workbench %d worktree cleanup: %s\n", s.WorkbenchID, label)
	if len(s.Folders) == 0 {
		fmt.Fprintln(w, "No cache folders found in this project's files.")
	} else {
		fmt.Fprintln(w, "Cache folders:")
	}
	for _, f := range s.Folders {
		var note string
		switch {
		case f.Source == cacheSourceAdded && f.AddedBy == db.CacheAddedByAgent:
			note = "added by an agent"
			if f.Session != "" {
				note += fmt.Sprintf(" · session %q", f.Session)
			}
			note += " · " + strings.SplitN(f.AddedAt, "T", 2)[0]
		case f.Source == cacheSourceAdded:
			note = "added by you · " + strings.SplitN(f.AddedAt, "T", 2)[0]
		default:
			note = f.Label
			if f.Marker != "" {
				note += " (" + f.Marker + ")"
			}
			if !f.Enabled {
				note += " — off"
			}
			if !f.Detected {
				note += ", not detected now"
			}
		}
		fmt.Fprintf(w, "  %-16s %s\n", f.Path, note)
	}
	for _, e := range s.DetectErrors {
		fmt.Fprintf(w, "Could not detect cache folders in %s: %s\n", e.Folder, e.Error)
	}
}
