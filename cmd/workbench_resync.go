package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/harness/codex"
	"watchtower/internal/kb"
	"watchtower/internal/tools"
)

var workbenchResyncCmd = &cobra.Command{
	Use:   "resync <id>",
	Short: "Bring an existing workbench up to the current setup, adding only what is missing",
	Long: "Additive only: re-installs the Claude Code integration — skill, hooks, exclude\n" +
		"lines where missing or out of date, and a fresh MCP registration (the\n" +
		"`integrate claude-code --workbench` rules: a skill you edited is left alone), then\n" +
		"indexes the folder's .md/.markdown/.txt files for search from this workbench's\n" +
		"sessions (skipped when knowledge search is off).\n" +
		"Never deletes or changes targets, their statuses, comments, sources or the\n" +
		"description, and never creates targets: it prints suggestions for\n" +
		"you to take to the agent instead.\n" +
		"Each step runs even when another failed. Without --json a failed step exits\n" +
		"non-zero; --json always exits 0 once the workbench is found, its *_ok/*_error\n" +
		"fields say which step failed (the `workbench create --json` precedent).",
	Args: cobra.ExactArgs(1),
	RunE: runWorkbenchResync,
}

func init() {
	workbenchResyncCmd.Flags().BoolVar(&workbenchFlagJSON, "json", false, "output JSON")
	workbenchCmd.AddCommand(workbenchResyncCmd)
}

// workbenchResyncJSON is `workbench resync --json`, read by the Desktop's
// Re-run Setup. Keys keep their pre-rename spelling (spec 2026-10-02 A2);
// new ones are only added.
type workbenchResyncJSON struct {
	ID int64 `json:"id"`

	IntegrationOK    bool   `json:"integration_ok"`
	IntegrationError string `json:"integration_error"`
	Skill            string `json:"skill"` // a devpack state: installed, updated, unchanged, drifted, foreign; "" = not installed
	// Flow is the watchtower-flow preset's devpack state (spec 2026-10-15
	// §4.3): installed, updated, unchanged, removed (preset none), drifted
	// or foreign (kept), missing (beside a single-file core); "" = not
	// reached. SingleFileLayout: the core is an owner-edited pre-v10 single
	// file, kept with no preset. Both additive.
	Flow             string `json:"flow"`
	SingleFileLayout bool   `json:"single_file_layout"`
	HooksAdded       bool   `json:"hooks_added"`
	// CleanupPermissionAdded: the cleanup allow rule was added or repaired
	// (session cleanup §10); reported apart from hooks_added. Additive.
	CleanupPermissionAdded bool     `json:"cleanup_permission_added"`
	Excluded               []string `json:"excluded"`
	MCPRegistered          bool     `json:"mcp_registered"`
	MCPCommand             string   `json:"mcp_command"` // the manual registration when MCPRegistered is false

	// The migration of a folder set up before the Workbench rename (spec
	// 2026-10-02 §5.4). LegacySkill is a devpack state: removed, drifted or
	// foreign (both kept), "" = there was none. Until 2026-10-16 it could
	// also be unchanged (the old setup was kept when the registration
	// failed); the files now migrate either way (ask #312).
	LegacySkill           string `json:"legacy_skill"`
	LegacyMCPRemoved      bool   `json:"legacy_mcp_removed"`
	LegacyHooksReplaced   bool   `json:"legacy_hooks_replaced"`
	LegacyPermissionRules int    `json:"legacy_permission_rules"`

	// The agent browser's first engine (up to v0.34) registered an MCP entry.
	// OldBrowserRemoved: it went out of one folder at least; OldBrowserError:
	// the folders it could not be taken out of. Neither makes the resync a
	// failed one: the entry can only fail to start. Additive.
	OldBrowserRemoved bool   `json:"old_browser_removed"`
	OldBrowserError   string `json:"old_browser_error"`

	// The search index of the folder's text files (PROJ-08: searchable from
	// this workbench's sessions only). IndexSkipped: knowledge search is off.
	IndexOK      bool   `json:"index_ok"`
	IndexError   string `json:"index_error"`
	Indexed      int    `json:"indexed"` // this project's index entries written or removed
	IndexSkipped bool   `json:"index_skipped"`

	Suggestions      []string `json:"suggestions"`
	SuggestionsError string   `json:"suggestions_error"` // the suggestions may be incomplete

	// Codex is the codex part's refresh (spec §4.1): run when a codex binary
	// is found or the folder already has the codex skill copy; absent
	// otherwise.
	Codex *resyncCodexJSON `json:"codex,omitempty"`
	// FolderAgents is the refresh of each other agent with files of its own
	// in the folder: run when its CLI is found or the folder already has
	// them; absent otherwise. Additive.
	FolderAgents []resyncFolderAgentJSON `json:"folder_agents,omitempty"`

	// Folders is the install in each other live folder of the workbench
	// (multi-folder workbench, spec 2026-11-18 §6.14); the fields above are
	// the home folder's, integration_ok included; a failure in another folder
	// lives only in its entry here. Never null. Additive. FoldersError: the
	// folder list could not be read, so no other folder was set up.
	Folders      []resyncFolderJSON `json:"folders"`
	FoldersError string             `json:"folders_error"`

	install    devpack.WorkbenchInstallReport // for the text report
	installErr error
	codex      codex.CodexStatus
	codexErr   error
}

// resyncCodexJSON: ok/error as the other steps; found, skill (a devpack
// state), hooks_trusted (null: codex could not be asked) and
// duplicates_removed as the codex install reported them.
type resyncCodexJSON struct {
	OK                bool   `json:"ok"`
	Error             string `json:"error"`
	Found             bool   `json:"found"`
	Skill             string `json:"skill"`
	Flow              string `json:"flow"`
	HooksTrusted      *bool  `json:"hooks_trusted"`
	DuplicatesRemoved bool   `json:"duplicates_removed"`
}

// resyncFolderJSON is one other folder's install outcome.
type resyncFolderJSON struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Path  string `json:"path"`
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

func (r workbenchResyncJSON) failed() bool {
	failed := !r.IntegrationOK || !r.IndexOK || r.SuggestionsError != "" || (r.Codex != nil && !r.Codex.OK) || r.FoldersError != ""
	for _, f := range r.Folders {
		failed = failed || !f.OK
	}
	for _, a := range r.FolderAgents {
		failed = failed || !a.OK
	}
	return failed
}

func runWorkbenchResync(cmd *cobra.Command, args []string) error {
	id, err := parseWorkbenchID(args[0])
	if err != nil {
		return err
	}
	cfg, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	// It installs into the bench's folders: in step with folder add/remove
	// and delete. The bench is read under the lock, so a resync queued
	// behind a delete or a folder change sees what that one left.
	unlock, err := lockFolders(ctx, cfg)
	if err != nil {
		return err
	}
	p, err := database.GetWorkbench(id)
	if err != nil {
		unlock()
		return fmt.Errorf("workbench %d: %w", id, err)
	}
	res, stepErr := resyncWorkbench(ctx, database, p, cfg.Knowledge.Enabled)
	unlock()
	if workbenchFlagJSON {
		return writeJSON(cmd.OutOrStdout(), res)
	}
	printResyncReport(cmd.OutOrStdout(), p, res)
	return stepErr
}

// resyncWorkbench runs the folder install and the search index, and collects
// the suggestions; the error joins every failure (each also recorded in the
// result).
func resyncWorkbench(ctx context.Context, database *db.DB, p *db.Workbench, knowledgeEnabled bool) (workbenchResyncJSON, error) {
	res := workbenchResyncJSON{ID: p.ID, Excluded: []string{}, Folders: []resyncFolderJSON{}}
	var errs []error

	if err := resyncIntegration(ctx, p, &res); err != nil {
		res.IntegrationError, res.installErr = err.Error(), err
		errs = append(errs, fmt.Errorf("installing the Claude Code integration: %w", err))
	} else {
		res.IntegrationOK = true
	}
	if err := resyncCodex(ctx, p, &res); err != nil {
		errs = append(errs, fmt.Errorf("installing the codex integration: %w", err))
	}
	if err := resyncFolderAgents(ctx, p, &res); err != nil {
		errs = append(errs, fmt.Errorf("installing in the folder: %w", err))
	}
	if err := resyncOtherFolders(ctx, database, p, &res); err != nil {
		errs = append(errs, err)
	}
	resyncOldBrowserEntries(ctx, database, p, &res)

	// The folder's files are searchable at once rather than after the daemon's
	// next knowledge cycle, which skips a privacy-protected folder entirely.
	if !knowledgeEnabled {
		res.IndexOK, res.IndexSkipped = true, true
	} else if _, changed, err := kb.IndexWorkbenchDocs(ctx, database, p.ID); err != nil {
		res.IndexError = err.Error()
		errs = append(errs, fmt.Errorf("indexing the folder for search: %w", err))
	} else {
		res.IndexOK, res.Indexed = true, changed
	}

	suggestions, err := resyncSuggestions(database, p, res.install.MCPRegistered)
	if note := legacyPermissionNote(res.install); note != "" {
		suggestions = append(suggestions, note)
	}
	if res.SingleFileLayout {
		suggestions = append(suggestions, singleFileLayoutNote)
	}
	res.Suggestions = suggestions
	if err != nil {
		res.SuggestionsError = err.Error()
		errs = append(errs, fmt.Errorf("working out suggestions: %w", err))
	}
	return res, errors.Join(errs...)
}

// resyncOtherFolders installs in every live folder but the home one (the
// same steps, PROJ-04 rules) and records each outcome in res.Folders only:
// integration_ok stays the home folder's.
func resyncOtherFolders(ctx context.Context, database *db.DB, p *db.Workbench, res *workbenchResyncJSON) error {
	folders, err := database.WorkbenchFolders(ctx, p.ID, false)
	if err != nil {
		err = fmt.Errorf("listing the workbench's folders: %w", err)
		res.FoldersError = err.Error()
		return err
	}
	var errs []error
	for _, f := range folders {
		if strings.EqualFold(f.FolderPath, p.FolderPath) {
			continue
		}
		out := resyncFolderJSON{ID: f.ID, Name: f.Name, Path: f.FolderPath, OK: true}
		if ferr := folderInstall(ctx, folderBench(p, f)); ferr != nil {
			out.OK, out.Error = false, ferr.Error()
			errs = append(errs, fmt.Errorf("installing in %s: %w", f.Name, ferr))
		}
		res.Folders = append(res.Folders, out)
	}
	return errors.Join(errs...)
}

func resyncIntegration(ctx context.Context, p *db.Workbench, res *workbenchResyncJSON) error {
	o, err := workbenchSetupOptions(p)
	if err != nil {
		return err
	}
	rep, err := devpack.InstallWorkbench(ctx, o)
	res.install = rep
	res.Skill = string(rep.Skill.State)
	res.Flow = string(rep.Flow.State)
	res.SingleFileLayout = rep.SingleFileLayout
	res.HooksAdded = rep.HookChanged
	res.CleanupPermissionAdded = rep.CleanupPermissionChanged
	if rep.Excluded != nil {
		res.Excluded = rep.Excluded
	}
	res.MCPRegistered = rep.MCPRegistered
	res.LegacySkill = legacySkillState(rep.LegacySkill)
	res.LegacyMCPRemoved, res.LegacyHooksReplaced = rep.LegacyMCPRemoved, rep.LegacyHooksReplaced
	res.LegacyPermissionRules = rep.LegacyPermissionRules
	if !rep.MCPRegistered {
		res.MCPCommand = rep.MCPCommand
	}
	return err
}

// resyncCodex refreshes the codex part when codex is found or the folder
// already has it (D5). With neither, res.Codex stays nil, unless the config
// did not load: codex may then be reachable only through the ignored
// codex_path, so res.Codex carries the config error.
func resyncCodex(ctx context.Context, p *db.Workbench, res *workbenchResyncJSON) error {
	// A missing binary path or folder: the Claude step already reported it.
	if !isExistingDir(p.FolderPath) {
		return nil
	}
	o, err := workbenchSetupOptions(p)
	if err != nil {
		return err
	}
	cfg, cfgErr := config.Load(flagConfig)
	if cfgErr != nil {
		// The lookup still finds codex on PATH, but codex_path is ignored,
		// so the run reports the config error too.
		cfg = &config.Config{}
		cfgErr = fmt.Errorf("loading config (codex_path ignored, codex looked up on PATH): %w", cfgErr)
	}
	if !codex.CodexFound(cfg, codexFindBinary) && !codex.CodexSkillInstalled(p.FolderPath) {
		if cfgErr != nil { // codex may be reachable only through the ignored codex_path
			res.codexErr = cfgErr
			res.Codex = &resyncCodexJSON{Error: cfgErr.Error()}
			return cfgErr
		}
		return nil
	}
	ctx, cancel := codexShutdownContext(ctx)
	defer cancel()
	st, err := codex.InstallCodex(ctx, o, codexAppServerFor(ctx, cfg, o))
	err = errors.Join(cfgErr, err)
	res.codex, res.codexErr = st, err
	res.Codex = &resyncCodexJSON{OK: err == nil, Found: st.Found, Skill: string(st.SkillState), Flow: string(st.FlowState),
		HooksTrusted: st.HooksTrusted, DuplicatesRemoved: st.DuplicatesRemoved}
	res.SingleFileLayout = res.SingleFileLayout || st.SingleFileLayout
	if err != nil {
		res.Codex.Error = err.Error()
	}
	return err
}

// resyncSuggestions names what the owner may want the agent to do next;
// resync itself never creates targets (the agent proposes, the owner
// agrees). toolsKnown says our server is registered for the folder: without
// it no session of the folder lists our tools, so no tool is named.
func resyncSuggestions(database *db.DB, p *db.Workbench, toolsKnown bool) ([]string, error) {
	out := []string{}
	if strings.TrimSpace(p.Description) == "" {
		out = append(out, "The workbench has no description yet: ask Claude Code to run the "+devpack.WorkbenchSkillName+" skill's setup.")
	}
	sources, err := database.ListWorkbenchSources(p.ID)
	if err != nil {
		return out, fmt.Errorf("listing sources: %w", err)
	}
	if len(sources) == 0 {
		tool := ""
		if toolsKnown {
			tool = " (" + tools.AddWorkbenchSourceTool + ")"
		}
		out = append(out, "The workbench has no sources: ask Claude Code to add the Slack channels, Jira projects and Confluence spaces its docs name"+
			tool+" — search and the session brief then prefer them.")
	}
	// The full board: one whose targets are all archived is not empty.
	board, err := database.GetWorkbenchBoard(p.ID)
	if err != nil {
		return out, fmt.Errorf("reading the board: %w", err)
	}
	if len(board) == 0 {
		out = append(out, "The board is empty: ask Claude Code to propose a first board — it creates targets only after you agree.")
	}
	return out, nil
}

func printResyncReport(w io.Writer, p *db.Workbench, res workbenchResyncJSON) {
	outcome := "re-synced"
	if res.failed() {
		outcome = "re-synced with errors"
	}
	fmt.Fprintf(w, "Workbench %d (%s) %s:\n", p.ID, p.FolderPath, outcome)
	switch {
	case res.IndexSkipped:
		fmt.Fprintln(w, "Search index: skipped (knowledge search is off)")
	case res.IndexOK:
		fmt.Fprintf(w, "Search index: %d file(s) (re)indexed, searchable from this workbench's sessions\n", res.Indexed)
	default:
		fmt.Fprintf(w, "Search index: FAILED — %s (retry: watchtower workbench resync %d)\n", res.IndexError, p.ID)
	}
	fmt.Fprintln(w, "Claude Code integration:")
	if res.install.MCPCommand != "" { // set once the installer got past its folder checks
		printWorkbenchInstallBody(w, res.install, res.installErr)
	}
	if !res.IntegrationOK {
		fmt.Fprintf(w, "  FAILED — %s\n", res.IntegrationError)
	}
	if len(res.Folders) > 0 {
		fmt.Fprintln(w, "Other folders:")
		for _, f := range res.Folders {
			if f.OK {
				fmt.Fprintf(w, "  %s (%s): set up\n", f.Name, f.Path)
			} else {
				fmt.Fprintf(w, "  %s (%s): FAILED — %s\n", f.Name, f.Path, f.Error)
			}
		}
	}
	if res.FoldersError != "" {
		fmt.Fprintf(w, "Other folders: FAILED — %s\n", res.FoldersError)
	}
	if res.OldBrowserRemoved {
		fmt.Fprintln(w, "Old agent browser: its MCP server entry was removed")
	}
	if res.OldBrowserError != "" {
		fmt.Fprintf(w, "Old agent browser: not removed — %s\n", res.OldBrowserError)
	}
	if res.Codex != nil {
		fmt.Fprintln(w, "Codex integration:")
		printCodexInstallBody(w, res.codex, res.codexErr)
		if !res.Codex.OK {
			fmt.Fprintf(w, "  FAILED — %s\n", res.Codex.Error)
		}
	}
	for _, a := range res.FolderAgents {
		if a.OK {
			fmt.Fprintf(w, "%s integration: set up\n", a.ID)
		} else {
			fmt.Fprintf(w, "%s integration: FAILED — %s\n", a.ID, a.Error)
		}
	}
	if len(res.Suggestions) > 0 || res.SuggestionsError != "" {
		fmt.Fprintln(w, "Suggestions:")
		for _, s := range res.Suggestions {
			fmt.Fprintf(w, "  - %s\n", s)
		}
		if res.SuggestionsError != "" {
			fmt.Fprintf(w, "  incomplete — %s\n", res.SuggestionsError)
		}
	}
}

// resyncOldBrowserEntries takes the old `watchtower-browser` MCP entry out
// of every live folder of the workbench, once per folder (the home folder
// and each other one; removeOldBrowserEntry). A failure is named in the
// result, never a failed resync: the entry can only fail to start, and the
// install steps are already done.
func resyncOldBrowserEntries(ctx context.Context, database *db.DB, p *db.Workbench, res *workbenchResyncJSON) {
	var failed []string
	paths := []string{p.FolderPath}
	folders, err := database.WorkbenchFolders(ctx, p.ID, false)
	if err != nil {
		failed = append(failed, fmt.Sprintf("listing the workbench's folders: %v", err))
	}
	for _, f := range folders {
		if !strings.EqualFold(f.FolderPath, p.FolderPath) {
			paths = append(paths, f.FolderPath)
		}
	}
	for _, path := range paths {
		in := *p
		in.FolderPath = path
		removed, err := removeOldBrowserEntry(ctx, &in)
		res.OldBrowserRemoved = res.OldBrowserRemoved || removed
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", path, err))
		}
	}
	res.OldBrowserError = strings.Join(failed, "; ")
}
