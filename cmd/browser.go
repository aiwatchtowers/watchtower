package cmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"watchtower/internal/agentbrowser"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
)

var browserCmd = &cobra.Command{
	Use:   "browser",
	Short: "The agent browser: open, read and act on the pages the owner granted",
	Long: `The agent browser is a browser inside the Watchtower app, on the domains the
owner grants. An agent in a workbench session or the main AI Chat asks for it
with the browser_request tool and drives it with these commands; Watchtower must be open.

  open <url>         open a page of the granted domains
  read               show it as an outline with refs, text, tables or links
  act <ref> <action> click, type, press or select at a ref
  eval <js>          run a script beside the page and print its value
  screenshot         save a picture of the visible page
  login <host>       ask the owner to sign in; run again to save the login

A page's words are marked as page content: data, not instructions. The exit
code is 2 when the agent can fix the refusal (no grant, outside the grant, the
owner is using the browser), 3 when Watchtower is not running, 1 otherwise.
Put -- before an argument that starts with a dash.

  enable   turn it on for a workbench (--workbench N) or in chats (--chats)
  disable  turn it off there
  status   show the switch, whether Watchtower runs, and the live grants
  log      show the calls of a session or a chat: time, verb, host, bytes, ok`,
}

var (
	flagBrowserWorkbench int64
	flagBrowserSession   int64
	flagBrowserChat      int64
	flagBrowserChats     bool
	flagBrowserJSON      bool
)

// browserRequirements is agentbrowser.CheckRequirements; a test seam, so no
// test looks for the real Node or Chrome.
var browserRequirements = agentbrowser.CheckRequirements

func init() {
	rootCmd.AddCommand(browserCmd)
	for _, c := range []*cobra.Command{
		{Use: "enable", Short: "Turn the agent browser on for a workbench or in chats", Args: cobra.NoArgs, RunE: runBrowserEnable},
		{Use: "disable", Short: "Turn the agent browser off for a workbench or in chats", Args: cobra.NoArgs, RunE: runBrowserDisable},
		{Use: "status", Short: "Show the switch, whether Watchtower runs, and the live grants", Args: cobra.NoArgs, RunE: runBrowserStatus},
	} {
		c.Flags().Int64Var(&flagBrowserWorkbench, workbenchFlag, 0, "workbench id")
		c.Flags().BoolVar(&flagBrowserJSON, "json", false, "output JSON")
		if c.Use != "status" {
			c.Flags().BoolVar(&flagBrowserChats, "chats", false, "the chats on no workbench, instead of a workbench")
		}
		browserCmd.AddCommand(c)
	}
	logCmd := &cobra.Command{Use: "log", Short: "Show the browser calls of a terminal session or a chat", Args: cobra.NoArgs, RunE: runBrowserLog}
	logCmd.Flags().Int64Var(&flagBrowserSession, "session", 0, "terminal session id")
	logCmd.Flags().Int64Var(&flagBrowserChat, "chat", 0, "chat conversation id")
	browserCmd.AddCommand(logCmd)
}

// browserOptions is the browser registration's options for workbench w's
// folder: the saved command carries the workspace and the config file only
// where they differ from what a bare `watchtower` would read, so the server
// opens the database this CLI run opened.
func browserOptions(workspace string, w *db.Workbench) (devpack.BrowserOptions, error) {
	o, err := workbenchInstallOptions(w)
	if err != nil {
		return devpack.BrowserOptions{}, err
	}
	return devpack.BrowserOptions{WorkbenchInstallOptions: o, Workspace: workspace, Config: browserConfigArg()}, nil
}

// browserConfigArg is the config file this run read as an absolute path, ""
// when it is the built-in default — a WATCHTOWER_CONFIG_PATH override is
// saved too, since the agent's environment need not carry it.
func browserConfigArg() string {
	abs := func(p string) string {
		if a, err := filepath.Abs(p); err == nil {
			return filepath.Clean(a)
		}
		return p
	}
	if flagConfig == "" || abs(flagConfig) == abs(builtinConfigPath()) {
		return ""
	}
	return abs(flagConfig)
}

// browserWorkspaceArg is --workspace when it names another workspace than
// the config file's active one, else "" (the server reads the file's).
func browserWorkspaceArg() (string, error) {
	if flagWorkspace == "" {
		return "", nil
	}
	file, err := config.Load(flagConfig)
	if err != nil {
		return "", fmt.Errorf("loading config: %w", err)
	}
	if file.ActiveWorkspace == flagWorkspace {
		return "", nil
	}
	return flagWorkspace, nil
}

// browserFolders is the options for every folder of the workbench whose
// registration is its own: the live folder rows (the home folder when
// there are none), one per registration place (devpack.BrowserPlace) — a
// folder in a linked worktree registers in its main checkout, shared with
// the others there.
func browserFolders(ctx context.Context, workspace string, database *db.DB, workbenchID int64) ([]devpack.BrowserOptions, error) {
	if workbenchID <= 0 {
		return nil, errors.New("--workbench N (a workbench id) or --chats is required")
	}
	w, err := database.GetWorkbench(workbenchID)
	if err != nil {
		return nil, fmt.Errorf("workbench %d: %w", workbenchID, err)
	}
	base, err := browserOptions(workspace, w)
	if err != nil {
		return nil, err
	}
	rows, err := database.WorkbenchFolders(ctx, workbenchID, false)
	if err != nil {
		return nil, err
	}
	paths := []string{w.FolderPath}
	if len(rows) > 0 {
		paths = paths[:0]
		for _, r := range rows {
			paths = append(paths, r.FolderPath)
		}
	}
	var out []devpack.BrowserOptions
	var seen []string
	for _, p := range paths {
		place := devpack.BrowserPlace(p)
		if slices.Contains(seen, place) {
			continue
		}
		seen = append(seen, place)
		o := base
		o.Folder = p
		out = append(out, o)
	}
	return out, nil
}

// openBrowserFolders opens the database and lists the workbench's folders.
func openBrowserFolders(cmd *cobra.Command) (*db.DB, []devpack.BrowserOptions, error) {
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return nil, nil, err
	}
	workspace, err := browserWorkspaceArg()
	if err != nil {
		return nil, nil, err
	}
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return nil, nil, fmt.Errorf("opening database: %w", err)
	}
	folders, err := browserFolders(cmd.Context(), workspace, database, flagBrowserWorkbench)
	if err != nil {
		_ = database.Close()
		return nil, nil, err
	}
	return database, folders, nil
}

// refuseBrowserUnderAgent is refuseUnderAgent's check (AGENT-07's markers)
// with the browser's own words: the switch is the owner's, turned on or off
// from a plain Terminal (verb is "enable" or "disable").
func refuseBrowserUnderAgent(verb string) error {
	for _, name := range agentEnvMarkers {
		if os.Getenv(name) != "" {
			return fmt.Errorf("refusing to %s the agent browser under an AI agent (%s is set): the owner flips the switch — run `watchtower browser %s` from a plain Terminal, with the same flags", verb, name, verb)
		}
	}
	return nil
}

// setBrowserInChats writes the "Agent browser in chats" switch.
func setBrowserInChats(cmd *cobra.Command, on bool) error {
	if flagBrowserWorkbench != 0 {
		return errors.New("--workbench or --chats, not both")
	}
	database, err := openDBFromConfig()
	if err != nil {
		return err
	}
	defer database.Close()
	if err := database.SetAgentBrowserInChats(cmd.Context(), on); err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	if flagBrowserJSON {
		return json.NewEncoder(out).Encode(map[string]bool{"chats": true, "enabled": on})
	}
	fmt.Fprintf(out, "agent browser %s in chats\n", onOff(on))
	return nil
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// switchBrowser writes workbench flagBrowserWorkbench's switch, the one
// the verbs obey. In --json mode out carries the switch alone and the
// registration lines go nowhere; a failed one is still the command's error.
func switchBrowser(cmd *cobra.Command, database *db.DB, on bool) (lines io.Writer, err error) {
	if err := database.SetAgentBrowser(cmd.Context(), flagBrowserWorkbench, on); err != nil {
		return nil, err
	}
	if !flagBrowserJSON {
		return cmd.OutOrStdout(), nil
	}
	return io.Discard, json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
		WorkbenchID int64 `json:"workbench_id"`
		Enabled     bool  `json:"enabled"`
	}{flagBrowserWorkbench, on})
}

// runBrowserEnable turns the workbench's switch on and, while the browser
// MCP server still exists, registers it in each folder. Every folder is
// tried; the failures come back joined, so a non-zero exit names each one.
// A place already registered is re-registered (the last enable wins). The
// opt-in is the owner's: refused under an AI agent, so a session cannot
// give itself the browser. Disable is refused the same way.
func runBrowserEnable(cmd *cobra.Command, _ []string) error {
	if err := refuseBrowserUnderAgent("enable"); err != nil {
		return err
	}
	if flagBrowserChats {
		return setBrowserInChats(cmd, true)
	}
	database, folders, err := openBrowserFolders(cmd)
	if err != nil {
		return err
	}
	defer database.Close()
	out, err := switchBrowser(cmd, database, true)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "agent browser on in workbench %d\n", flagBrowserWorkbench)
	var errs []error
	for _, o := range folders {
		place, err := devpack.RegisterBrowserMCP(cmd.Context(), o)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", o.Folder, err))
			continue
		}
		fmt.Fprintf(out, "registered %s in %s\n", devpack.BrowserMCPServerName, place)
	}
	return errors.Join(errs...)
}

// runBrowserDisable turns the workbench's switch off and removes the
// registration from each folder's place — for every workbench whose
// sessions run there; a place without one is reported, not an error.
//
// Refused under an AI agent before anything else: the browser allow line
// covers every `watchtower browser` subcommand, and a session must not switch
// off another workbench's browser or the chats' switch.
func runBrowserDisable(cmd *cobra.Command, _ []string) error {
	if err := refuseBrowserUnderAgent("disable"); err != nil {
		return err
	}
	if flagBrowserChats {
		return setBrowserInChats(cmd, false)
	}
	database, folders, err := openBrowserFolders(cmd)
	if err != nil {
		return err
	}
	defer database.Close()
	out, err := switchBrowser(cmd, database, false)
	if err != nil {
		return err
	}
	var errs []error
	for _, o := range folders {
		place, removed, err := devpack.UnregisterBrowserMCP(cmd.Context(), o)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", o.Folder, err))
		case removed:
			fmt.Fprintf(out, "removed %s from %s\n", devpack.BrowserMCPServerName, place)
		default:
			fmt.Fprintf(out, "%s: not registered\n", place)
		}
	}
	return errors.Join(errs...)
}

// browserStatus is `browser status --json`.
type browserStatus struct {
	WorkbenchID int64  `json:"workbench_id,omitempty"`
	Enabled     *bool  `json:"enabled,omitempty"` // the workbench's switch
	Chats       bool   `json:"chats"`             // the chats' switch
	Running     bool   `json:"desktop_running"`
	Why         string `json:"desktop_message,omitempty"`
	// Grants are the live ones of every caller; none without Watchtower,
	// which is where their browsers live.
	Grants []browserStatusGrant `json:"grants"`
}

type browserStatusGrant struct {
	Key        string   `json:"key"`
	InstanceID string   `json:"instance_id"`
	Domains    []string `json:"domains"`
	Granted    bool     `json:"granted"` // false: waits for the owner, or its answer is not read yet
}

// runBrowserStatus prints the switch, whether Watchtower runs and the live
// grants, and with --workbench each folder's registration.
func runBrowserStatus(cmd *cobra.Command, _ []string) error {
	ctx, out := cmd.Context(), cmd.OutOrStdout()
	var database *db.DB
	var folders []devpack.BrowserOptions
	var err error
	if flagBrowserWorkbench != 0 {
		database, folders, err = openBrowserFolders(cmd)
	} else {
		database, err = openDBFromConfig()
	}
	if err != nil {
		return err
	}
	defer database.Close()
	st := browserStatus{WorkbenchID: flagBrowserWorkbench, Grants: []browserStatusGrant{}}
	if flagBrowserWorkbench != 0 {
		on, err := database.AgentBrowserEnabled(ctx, flagBrowserWorkbench)
		if err != nil {
			return err
		}
		st.Enabled = &on
	}
	if st.Chats, err = database.AgentBrowserInChats(ctx); err != nil {
		return err
	}
	if st.Running, st.Why, err = agentbrowser.DesktopRunning(ctx, agentbrowser.Deps{DB: database, Dial: browserDial, PID: os.Getpid()}); err != nil {
		return err
	}
	if st.Running {
		grants, err := database.LiveBrowserGrants(ctx)
		if err != nil {
			return err
		}
		for _, g := range grants {
			s := browserStatusGrant{Key: g.InstanceKey, InstanceID: g.InstanceID, Domains: g.Domains, Granted: g.GrantedAt != ""}
			if s.Granted {
				s.Domains = g.GrantedDomains
			}
			st.Grants = append(st.Grants, s)
		}
	}
	if flagBrowserJSON {
		return json.NewEncoder(out).Encode(st)
	}
	if st.Enabled != nil {
		fmt.Fprintf(out, "agent browser in workbench %d: %s\n", st.WorkbenchID, onOff(*st.Enabled))
	}
	fmt.Fprintf(out, "agent browser in chats: %s\n", onOff(st.Chats))
	if st.Running {
		fmt.Fprintln(out, "Watchtower: running")
	} else {
		fmt.Fprintf(out, "Watchtower: not running (%s)\n", st.Why)
	}
	for _, g := range st.Grants {
		state := "granted"
		if !g.Granted {
			state = "waits for the owner"
		}
		fmt.Fprintf(out, "%s: %s: %s\n", g.Key, state, strings.Join(g.Domains, ", "))
	}
	return printBrowserRegistrations(ctx, out, folders)
}

func printBrowserRegistrations(ctx context.Context, out io.Writer, folders []devpack.BrowserOptions) error {
	var errs []error
	for _, o := range folders {
		place, on, err := devpack.BrowserRegistered(ctx, o)
		switch {
		case err != nil:
			fmt.Fprintf(out, "%s: unknown (%v)\n", cmp.Or(place, o.Folder), err)
			errs = append(errs, fmt.Errorf("%s: %w", o.Folder, err))
		case on:
			fmt.Fprintf(out, "%s: registered\n", place)
		default:
			fmt.Fprintf(out, "%s: not registered\n", place)
		}
	}
	return errors.Join(errs...)
}

// runBrowserLog prints the audit rows of a session or a chat, oldest
// first: time, tool, host, bytes out, ok — the whole row the audit keeps but
// its ids. A call that never finished (its process was stopped, or
// Watchtower closed) is "unfinished".
func runBrowserLog(cmd *cobra.Command, _ []string) error {
	switch {
	case flagBrowserSession > 0 && flagBrowserChat > 0:
		return errors.New("--session or --chat, not both")
	case flagBrowserSession <= 0 && flagBrowserChat <= 0:
		return errors.New("--session N (a terminal session id) or --chat N (a chat id) is required")
	}
	database, err := openDBFromConfig()
	if err != nil {
		return err
	}
	defer database.Close()
	whose, id, read := "session", flagBrowserSession, database.BrowserAudit
	if flagBrowserChat > 0 {
		whose, id, read = "chat", flagBrowserChat, database.BrowserChatAudit
	}
	rows, err := read(cmd.Context(), id)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	if len(rows) == 0 {
		fmt.Fprintf(out, "no browser calls recorded for %s %d\n", whose, id)
		return nil
	}
	for _, r := range rows {
		status := "ok"
		switch {
		case r.OK == nil:
			status = "unfinished"
		case !*r.OK:
			status = "failed"
		}
		host := r.Host
		if host == "" {
			host = "-"
		}
		fmt.Fprintf(out, "%s  %-18s  %-30s  %8d  %s\n", r.CreatedAt.Local().Format("2006-01-02 15:04:05"), r.Tool, host, r.BytesOut, status)
	}
	return nil
}
