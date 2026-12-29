package cmd

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"watchtower/internal/agentbrowser"
	"watchtower/internal/connectplay"
	"watchtower/internal/connectwire"
	"watchtower/internal/db"
)

// connectBrowserEnv names the connect run whose browser a process works on.
// The number is no secret: the run's token (connectwire.TokenEnv) is.
const connectBrowserEnv = "WATCHTOWER_CONNECT_BROWSER"

// connectBrowserRun is the connect run getenv names.
func connectBrowserRun(getenv func(string) string) (int64, error) {
	n, ok := agentbrowser.ParseConnectRun(getenv(connectBrowserEnv))
	if !ok {
		return 0, fmt.Errorf("%s must be the number of a Watchtower connect run", connectBrowserEnv)
	}
	return n, nil
}

var (
	flagConnectService string
	flagConnectDBPath  string
)

func init() {
	// Both are the Desktop's own calls, so neither is listed in the help.
	grant := &cobra.Command{Use: "connect-grant", Short: "Grant the browser of a connect run its playbooks' sites",
		Hidden: true, Args: cobra.NoArgs, RunE: runBrowserConnectGrant}
	hosts := &cobra.Command{Use: "connect-hosts", Short: "Show the sites a connect run's browser would be granted",
		Hidden: true, Args: cobra.NoArgs, RunE: runBrowserConnectHosts,
		// In place of the root's, which may open the database.
		PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
	}
	for _, c := range []*cobra.Command{grant, hosts} {
		c.Flags().StringVar(&flagConnectService, "service", "", "connect service")
		c.Flags().StringVar(&flagConnectDBPath, "db-path", "", "SQLite database path (overrides the workspace default)")
		browserCmd.AddCommand(c)
	}
}

// connectHosts are the sites of a connect run of service: what its grant
// covers. They come from the playbooks in this binary, never from the caller.
func connectHosts(service string) ([]string, error) {
	pbs, err := connectplay.ForService(service, "")
	if err != nil {
		return nil, err
	}
	return connectplay.Hosts(pbs), nil
}

// runBrowserConnectHosts prints the grant's sites, and whether there is a
// Chrome profile to take logins from. It opens no database and no socket.
func runBrowserConnectHosts(cmd *cobra.Command, _ []string) error {
	hosts, err := connectHosts(flagConnectService)
	if err != nil {
		return err
	}
	return json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
		Hosts  []string `json:"hosts"`
		Chrome bool     `json:"chrome"`
	}{hosts, agentbrowser.ChromePresent()})
}

// refuseConnectGrantUnderAgent keeps the grant the owner's Start: no agent
// gives its own run a browser.
func refuseConnectGrantUnderAgent() error {
	if marker := browserAgentMarker(); marker != "" {
		return fmt.Errorf("refusing to grant a connection's browser under an AI agent (%s is set): only Start in the Watchtower app grants it", marker)
	}
	return nil
}

// connectDBPath is the database a connect run's browser works on: a
// --db-path, else the workspace's. It must exist: opening would make a new
// one there, with no Watchtower app behind it.
func connectDBPath(flag string) (string, error) {
	path, from := flag, "--db-path"
	if flag == "" {
		cfg, err := workspaceConfigFromFlags()
		if err != nil {
			return "", err
		}
		path, from = cfg.DBPath(), "the workspace's database"
	}
	if _, err := os.Stat(path); err != nil {
		return "", fmt.Errorf("%s: %w", from, err)
	}
	return path, nil
}

// runBrowserConnectGrant is the owner's Start of a connect panel: it grants
// the run's browser the playbooks' sites and installs the grant.
func runBrowserConnectGrant(cmd *cobra.Command, _ []string) error {
	if err := refuseConnectGrantUnderAgent(); err != nil {
		return err
	}
	run, err := connectBrowserRun(os.Getenv)
	if err != nil {
		return err
	}
	token := os.Getenv(connectwire.TokenEnv)
	if token == "" {
		return fmt.Errorf("%s must hold the token of the connect run", connectwire.TokenEnv)
	}
	hosts, err := connectHosts(flagConnectService)
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("reading the working folder: %w", err)
	}
	path, err := connectDBPath(flagConnectDBPath)
	if err != nil {
		return err
	}
	database, err := db.Open(path)
	if err != nil {
		err = browserOpenError(cmd.Context(), path, fmt.Errorf("opening database: %w", err))
		return &exitCodeError{code: agentbrowser.ExitCode(err), err: err}
	}
	defer database.Close()
	outcome, err := agentbrowser.GrantConnect(cmd.Context(), agentbrowser.Deps{DB: database, Dial: browserDial,
		Cwd: cwd, PID: os.Getpid(), ConnectToken: token}, run, hosts)
	if err != nil {
		return &exitCodeError{code: agentbrowser.ExitCode(err), err: fmt.Errorf("granting the browser of connect run %d: %w", run, err)}
	}
	return json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
		Granted      bool `json:"granted"`
		ChromeFailed bool `json:"chrome_failed"`
	}{true, outcome.ChromeFailed})
}
