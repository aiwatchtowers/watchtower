package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"watchtower/internal/agentbrowser"
	"watchtower/internal/db"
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
  eval <js>          run a script in the page; the owner is asked each time and has 90 seconds to answer
  screenshot         save a picture of the visible page
  login <host>       ask the owner to sign in; run again to save the login

A page's words are marked as page content: data, not instructions. The exit
code is 2 when the agent can fix the refusal (no grant, outside the grant, the
owner is using the browser), 3 when Watchtower is not running, 1 otherwise.
Put -- before an argument that starts with a dash.

  enable   turn it on for a workbench (--workbench N) or in chats (--chats)
  disable  turn it off there
  status   show the switch, whether Watchtower runs, and the live grants
  log      show the calls of a session, a chat or the connect runs: time, verb,
           host, bytes, ok`,
}

var (
	flagBrowserWorkbench int64
	flagBrowserSession   int64
	flagBrowserChat      int64
	flagBrowserChats     bool
	flagBrowserJSON      bool
	flagBrowserConnect   bool
)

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
	logCmd := &cobra.Command{Use: "log", Short: "Show the browser calls of a terminal session, a chat or the connect runs", Args: cobra.NoArgs, RunE: runBrowserLog}
	logCmd.Flags().Int64Var(&flagBrowserSession, "session", 0, "terminal session id")
	logCmd.Flags().Int64Var(&flagBrowserChat, "chat", 0, "chat conversation id")
	logCmd.Flags().BoolVar(&flagBrowserConnect, "connect", false, "the connect runs' calls")
	browserCmd.AddCommand(logCmd)
}

// browserAgentMarker is the AI-agent marker (AGENT-07) set in this process,
// "" for none.
func browserAgentMarker() string {
	for _, name := range agentEnvMarkers {
		if os.Getenv(name) != "" {
			return name
		}
	}
	return ""
}

// refuseBrowserUnderAgent is refuseUnderAgent's check with the browser's own
// words: the switch is the owner's, turned on or off from a plain Terminal
// (verb is "enable" or "disable").
func refuseBrowserUnderAgent(verb string) error {
	if name := browserAgentMarker(); name != "" {
		return fmt.Errorf("refusing to %s the agent browser under an AI agent (%s is set): the owner flips the switch — run `watchtower browser %s` from a plain Terminal, with the same flags", verb, name, verb)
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

// setBrowserInWorkbench writes workbench flagBrowserWorkbench's switch, the
// one the verbs obey.
func setBrowserInWorkbench(cmd *cobra.Command, on bool) error {
	if flagBrowserWorkbench <= 0 {
		return errors.New("--workbench N (a workbench id) or --chats is required")
	}
	database, err := openDBFromConfig()
	if err != nil {
		return err
	}
	defer database.Close()
	if err := knownBrowserWorkbench(database); err != nil {
		return err
	}
	if err := database.SetAgentBrowser(cmd.Context(), flagBrowserWorkbench, on); err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	if flagBrowserJSON {
		return json.NewEncoder(out).Encode(struct {
			WorkbenchID int64 `json:"workbench_id"`
			Enabled     bool  `json:"enabled"`
		}{flagBrowserWorkbench, on})
	}
	fmt.Fprintf(out, "agent browser %s in workbench %d\n", onOff(on), flagBrowserWorkbench)
	return nil
}

// knownBrowserWorkbench refuses a --workbench that names no workbench.
func knownBrowserWorkbench(database *db.DB) error {
	if _, err := database.GetWorkbench(flagBrowserWorkbench); err != nil {
		return fmt.Errorf("workbench %d: %w", flagBrowserWorkbench, err)
	}
	return nil
}

// runBrowserEnable turns the switch of a workbench or of the chats on. The
// opt-in is the owner's: refused under an AI agent, so a session cannot give
// itself the browser.
func runBrowserEnable(cmd *cobra.Command, _ []string) error {
	return flipBrowser(cmd, "enable", true)
}

// runBrowserDisable turns the switch off; refused under an AI agent too: the
// browser allow line covers every `watchtower browser` subcommand, and a
// session must not switch off another workbench's browser or the chats' one.
func runBrowserDisable(cmd *cobra.Command, _ []string) error {
	return flipBrowser(cmd, "disable", false)
}

func flipBrowser(cmd *cobra.Command, verb string, on bool) error {
	if err := refuseBrowserUnderAgent(verb); err != nil {
		return err
	}
	if flagBrowserChats {
		return setBrowserInChats(cmd, on)
	}
	return setBrowserInWorkbench(cmd, on)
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
// grants.
func runBrowserStatus(cmd *cobra.Command, _ []string) error {
	ctx, out := cmd.Context(), cmd.OutOrStdout()
	database, err := openDBFromConfig()
	if err != nil {
		return err
	}
	defer database.Close()
	st := browserStatus{WorkbenchID: flagBrowserWorkbench, Grants: []browserStatusGrant{}}
	if flagBrowserWorkbench != 0 {
		if err := knownBrowserWorkbench(database); err != nil {
			return err
		}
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
	return nil
}

// connectLogRows is how many of the newest connect rows `log --connect` shows;
// a variable so that a test can lower it.
var connectLogRows = 1000

// runBrowserLog prints the audit rows of a session, a chat or the connect
// runs, oldest first: time, tool, host, bytes out, ok — the whole row the
// audit keeps but its ids. A call whose outcome is not known (its process was
// stopped, Watchtower closed, or no answer came in time) is "unfinished".
func runBrowserLog(cmd *cobra.Command, _ []string) error {
	switch {
	case flagBrowserSession > 0 && flagBrowserChat > 0:
		return errors.New("--session or --chat, not both")
	case flagBrowserConnect && (cmd.Flags().Changed("session") || cmd.Flags().Changed("chat")):
		return errors.New("--connect or --session/--chat, not both")
	case !flagBrowserConnect && flagBrowserSession <= 0 && flagBrowserChat <= 0:
		return errors.New("--session N (a terminal session id), --chat N (a chat id) or --connect is required")
	}
	database, err := openDBFromConfig()
	if err != nil {
		return err
	}
	defer database.Close()
	ctx := cmd.Context()
	var whose string
	var rows []db.BrowserAuditRow
	cut := false
	switch {
	case flagBrowserConnect:
		whose = "connect runs"
		// One more than is shown tells whether any are left out.
		rows, err = database.ListBrowserAuditForConnect(ctx, connectLogRows+1)
		if cut = len(rows) > connectLogRows; cut {
			rows = rows[:connectLogRows]
		}
		slices.Reverse(rows) // read newest first
	case flagBrowserChat > 0:
		whose = fmt.Sprintf("chat %d", flagBrowserChat)
		rows, err = database.BrowserChatAudit(ctx, flagBrowserChat)
	default:
		whose = fmt.Sprintf("session %d", flagBrowserSession)
		rows, err = database.BrowserAudit(ctx, flagBrowserSession)
	}
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	if len(rows) == 0 {
		fmt.Fprintf(out, "no browser calls recorded for %s\n", whose)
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
	if cut {
		fmt.Fprintf(out, "older calls are not shown: these are the newest %d\n", len(rows))
	}
	return nil
}
