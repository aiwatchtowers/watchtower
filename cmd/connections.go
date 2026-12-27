package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	neturl "net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"watchtower/internal/chat/connectorpolicy"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/externalmcp"
	"watchtower/internal/mcpoauth"
	"watchtower/internal/netsec"
	"watchtower/internal/oauthpage"
	"watchtower/internal/policy"
	"watchtower/internal/secretstore"
)

// connectionNamePattern constrains --name to characters that are safe to
// comma-join into --allowedTools as mcp__<Name> (see buildArgs in
// internal/ai/client.go): an unconstrained name could inject an extra
// allowlist token (e.g. a comma) or otherwise break the server-key↔token
// match used to gate which external tools the model may call.
var connectionNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// connectionsCmd is the parent for the "Quick Connections" external MCP
// server family: add/list/enable/disable/remove, the slack.go account
// subcommand shape.
var connectionsCmd = &cobra.Command{
	Use:   "connections",
	Short: "Manage external MCP connections (Quick Connections)",
	Long: "Owner-managed external MCP servers whose read-only tools can be surfaced\n" +
		"in the assistant chat on demand. A connection is created disabled — the\n" +
		"owner enables it explicitly (per-connection consent). Only tools known to be\n" +
		"read-only reach the chat unless the owner allows others ('connections tools').",
}

var connectionsAddCmd = &cobra.Command{
	Use:   "add",
	Short: "Add a new external MCP connection (created disabled)",
	Long: "Inserts a new external_connections row, always disabled — the owner enables\n" +
		"it explicitly with 'connections enable'. With --secret-stdin, reads a JSON\n" +
		"object {\"env\":{...},\"headers\":{...}} from stdin and stores it via the\n" +
		"connection's SecretStore; the secret is never a flag/argv value.",
	RunE: runConnectionsAdd,
}

var connectionsListCmd = &cobra.Command{
	Use:   "list",
	Short: "List external MCP connections",
	RunE:  runConnectionsList,
}

var connectionsEnableCmd = &cobra.Command{
	Use:   "enable <id>",
	Short: "Enable an external MCP connection",
	Args:  cobra.ExactArgs(1),
	RunE:  runConnectionsEnable,
}

var connectionsDisableCmd = &cobra.Command{
	Use:   "disable <id>",
	Short: "Disable an external MCP connection",
	Args:  cobra.ExactArgs(1),
	RunE:  runConnectionsDisable,
}

var connectionsRemoveCmd = &cobra.Command{
	Use:   "remove <id>",
	Short: "Remove an external MCP connection and its stored secret",
	Args:  cobra.ExactArgs(1),
	RunE:  runConnectionsRemove,
}

var connectionsOAuthCmd = &cobra.Command{
	Use:   "oauth <id>",
	Short: "Sign in to an http Quick Connection via OAuth",
	Long: "Runs an OAuth 2.1 + PKCE loopback sign-in against an http connection's\n" +
		"server (discovery, dynamic client registration or a BYO client id,\n" +
		"authorization, code exchange), persists the resulting grant to the\n" +
		"connection's secret store, and enables the connection.",
	Args: cobra.ExactArgs(1),
	RunE: runConnectionsOAuth,
}

var (
	connectionsFlagJSON bool

	// connectionsAddCmd's flags are bound to package vars (the imapAddFlag*
	// precedent) rather than read via cmd.Flags().GetX — a *cobra.Command is
	// a package-level singleton reused by every test in this binary, and a
	// pflag StringArray in particular APPENDS on Set rather than replacing,
	// so tests must be able to reset these vars directly between runs.
	connectionsAddFlagName        string
	connectionsAddFlagKind        string
	connectionsAddFlagCommand     string
	connectionsAddFlagArgs        []string
	connectionsAddFlagURL         string
	connectionsAddFlagSecretStdin bool

	connectionsOAuthFlagAppReturn         bool
	connectionsOAuthFlagNoOpen            bool
	connectionsOAuthFlagClientID          string
	connectionsOAuthFlagClientSecretStdin bool
	connectionsOAuthFlagScope             string
)

func init() {
	connectionsAddCmd.Flags().StringVar(&connectionsAddFlagName, "name", "", "connection name (required)")
	connectionsAddCmd.Flags().StringVar(&connectionsAddFlagKind, "kind", "", `connection kind: "stdio" or "http" (required)`)
	connectionsAddCmd.Flags().StringVar(&connectionsAddFlagCommand, "command", "", "command to run (required for --kind stdio)")
	connectionsAddCmd.Flags().StringArrayVar(&connectionsAddFlagArgs, "arg", nil, "argument for the command (repeatable, stdio kind)")
	connectionsAddCmd.Flags().StringVar(&connectionsAddFlagURL, "url", "", "server URL (required for --kind http)")
	connectionsAddCmd.Flags().BoolVar(&connectionsAddFlagSecretStdin, "secret-stdin", false,
		`read a {"env":{...},"headers":{...}} JSON object from stdin and store it as this connection's secret`)

	connectionsListCmd.Flags().BoolVar(&connectionsFlagJSON, "json", false, "output JSON")

	connectionsOAuthCmd.Flags().BoolVar(&connectionsOAuthFlagAppReturn, "app-return", false,
		"bring the Watchtower app back to the front when done")
	connectionsOAuthCmd.Flags().BoolVar(&connectionsOAuthFlagNoOpen, "no-open", false,
		"don't open the browser automatically (print the authorize URL instead)")
	connectionsOAuthCmd.Flags().StringVar(&connectionsOAuthFlagClientID, "client-id", "",
		"BYO OAuth client id (required when the server publishes no registration_endpoint)")
	connectionsOAuthCmd.Flags().BoolVar(&connectionsOAuthFlagClientSecretStdin, "client-secret-stdin", false,
		"read the BYO OAuth client secret from stdin")
	connectionsOAuthCmd.Flags().StringVar(&connectionsOAuthFlagScope, "scope", "",
		"space-separated OAuth scope(s) to request (e.g. an offline_access scope some servers require to issue a refresh token); omit to request none")

	connectionsCmd.AddCommand(connectionsAddCmd)
	connectionsCmd.AddCommand(connectionsListCmd)
	connectionsCmd.AddCommand(connectionsEnableCmd)
	connectionsCmd.AddCommand(connectionsDisableCmd)
	connectionsCmd.AddCommand(connectionsRemoveCmd)
	connectionsCmd.AddCommand(connectionsOAuthCmd)
	rootCmd.AddCommand(connectionsCmd)
}

// openConnectionsCmdDB is the shared preamble for the connections
// subcommands — the openSlackCmdDB/openJiraCmdDB precedent: loads config,
// applies the --workspace override, validates the workspace, and opens the
// database. The caller is responsible for closing the returned DB.
func openConnectionsCmdDB(_ *cobra.Command) (*config.Config, *db.DB, error) {
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return nil, nil, fmt.Errorf("loading config: %w", err)
	}
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
	}
	if err := cfg.ValidateWorkspace(); err != nil {
		return nil, nil, err
	}
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return nil, nil, fmt.Errorf("opening database: %w", err)
	}
	return cfg, database, nil
}

// connectionJSON is the wire shape of one row for `connections list --json`.
type connectionJSON struct {
	ID        int64    `json:"id"`
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	Command   string   `json:"command,omitempty"`
	Args      []string `json:"args,omitempty"`
	URL       string   `json:"url,omitempty"`
	Enabled   bool     `json:"enabled"`
	Status    string   `json:"status"`
	Error     string   `json:"error,omitempty"`
	CreatedAt string   `json:"created_at"`
	Auth      string   `json:"auth"`
}

func toConnectionJSON(c db.ExternalConnection, auth string) connectionJSON {
	return connectionJSON{ID: c.ID, Name: c.Name, Kind: c.Kind, Command: c.Command,
		Args: c.Args, URL: c.URL, Enabled: c.Enabled, Status: c.Status, Error: c.Error,
		CreatedAt: c.CreatedAt, Auth: auth}
}

// connectionAuthState reports how id authenticates, for `connections list`:
// "oauth" when an OAuth grant is on file, "static" when the secret carries
// plain env/headers, "none" when there is no secret at all. A secret-load
// error (corrupt file, permissions) renders "?" in the column so the whole
// listing doesn't fail, but the reason is still surfaced once on errW as a
// "warning:" line — never the secret content, just the load error — so the
// owner isn't left guessing why a connection shows "?".
func connectionAuthState(cfg *config.Config, id int64, errW io.Writer) string {
	secret, err := externalmcp.NewSecretStore(cfg.WorkspaceDir(), id).Load()
	if err != nil {
		fmt.Fprintf(errW, "warning: connection %d: loading secret: %v\n", id, err)
		return "?"
	}
	if secret == nil {
		return "none"
	}
	if secret.OAuth != nil {
		return "oauth"
	}
	if len(secret.Env) > 0 || len(secret.Headers) > 0 {
		return "static"
	}
	return "none"
}

// validateConnectionAddFlags checks `connections add`'s name and kind flags.
func validateConnectionAddFlags(name, kind, command, url string) error {
	if name == "" {
		return fmt.Errorf("--name is required")
	}
	if !connectionNamePattern.MatchString(name) {
		return fmt.Errorf("--name %q is invalid: must match %s (letters, digits, underscore, hyphen only)",
			name, connectionNamePattern.String())
	}
	if externalmcp.ReservedName(name) {
		return fmt.Errorf(`--name %q is reserved: "watchtower" and names starting with "watchtower_" belong to the built-in MCP server; choose another name`, name)
	}
	// The CLI names a Quick Connection's tools mcp__<name>__…, the same
	// namespace as the account's claude.ai connectors (mcp__claude_ai_Gmail__…):
	// a connection named claude_ai_Gmail would share their token (#737).
	if connectorpolicy.ReservedServerToken(name) {
		return fmt.Errorf(`--name %q is reserved: names starting with "claude_ai" belong to claude.ai connectors; choose another name`, name)
	}
	switch kind {
	case "stdio":
		if command == "" {
			return fmt.Errorf(`--command is required for --kind "stdio"`)
		}
	case "http":
		if url == "" {
			return fmt.Errorf(`--url is required for --kind "http"`)
		}
		return validateHTTPURL(url)
	default:
		return fmt.Errorf(`--kind must be "stdio" or "http" (got %q)`, kind)
	}
	return nil
}

// validateHTTPURL refuses an --url that is not an absolute http(s) URL.
func validateHTTPURL(url string) error {
	u, err := neturl.Parse(url)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("--url %q is not an http(s) URL", url)
	}
	return nil
}

// readConnectionAddSecret parses --secret-stdin's JSON (nil without the
// flag) and refuses headers bound for a plain-http URL that is not loopback
// (netsec).
func readConnectionAddSecret(cmd *cobra.Command, secretStdin bool, kind, url string) (*externalmcp.Secret, error) {
	if !secretStdin {
		return nil, nil
	}
	data, err := io.ReadAll(cmd.InOrStdin())
	if err != nil {
		return nil, fmt.Errorf("reading secret from stdin: %w", err)
	}
	var sec externalmcp.Secret
	if err := json.Unmarshal(data, &sec); err != nil {
		return nil, fmt.Errorf("parsing secret JSON from stdin: %w", err)
	}
	if err := requireSecretTransport(kind, url, &sec); err != nil {
		return nil, err
	}
	return &sec, nil
}

// requireSecretTransport refuses headers bound for a plain-http URL that is
// not loopback (netsec) — `connections add` and `connections import`.
func requireSecretTransport(kind, url string, sec *externalmcp.Secret) error {
	if kind == "http" && sec != nil && len(sec.Headers) > 0 {
		if err := netsec.RequireSecureURL(url, "a connection with headers"); err != nil {
			return fmt.Errorf("--url: %w", err)
		}
	}
	return nil
}

func runConnectionsAdd(cmd *cobra.Command, _ []string) error {
	name := connectionsAddFlagName
	kind := connectionsAddFlagKind
	command := connectionsAddFlagCommand
	args := connectionsAddFlagArgs
	url := connectionsAddFlagURL
	secretStdin := connectionsAddFlagSecretStdin

	if err := validateConnectionAddFlags(name, kind, command, url); err != nil {
		return err
	}
	if err := connectionPolicyError(name, kind, url, command); err != nil {
		return err
	}
	// Parse the secret before touching the database, so a malformed
	// --secret-stdin payload never leaves behind a disabled row with no
	// secret to show for it.
	secret, err := readConnectionAddSecret(cmd, secretStdin, kind, url)
	if err != nil {
		return err
	}

	cfg, database, err := openConnectionsCmdDB(cmd)
	if err != nil {
		return err
	}
	defer database.Close()

	id, err := database.InsertExternalConnection(db.ExternalConnection{
		Name: name, Kind: kind, Command: command, Args: args, URL: url, Enabled: false,
	})
	if err != nil {
		return fmt.Errorf("creating connection: %w", err)
	}

	if secret != nil {
		if err := externalmcp.NewSecretStore(cfg.WorkspaceDir(), id).Save(secret); err != nil {
			return fmt.Errorf("saving secret: %w", err)
		}
	}

	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "Added connection #%d %q (%s), disabled.\n", id, name, kind)
	fmt.Fprintf(out, "Run 'watchtower connections enable %d' to enable it.\n", id)
	return nil
}

// connectionPolicyError refuses a Quick Connection outside the
// organization's AllowedQuickConnections (#608); nil when it may be used.
func connectionPolicyError(name, kind, url, command string) error {
	if p := policy.Current(); !p.ConnectionAllowed(kind, url, command) {
		return p.ConnectionError(name)
	}
	return nil
}

func runConnectionsList(cmd *cobra.Command, _ []string) error {
	cfg, database, err := openConnectionsCmdDB(cmd)
	if err != nil {
		return err
	}
	defer database.Close()

	conns, err := database.ListExternalConnections()
	if err != nil {
		return fmt.Errorf("listing connections: %w", err)
	}

	out := cmd.OutOrStdout()
	errOut := cmd.ErrOrStderr()
	if connectionsFlagJSON {
		wire := make([]connectionJSON, 0, len(conns))
		for _, c := range conns {
			wire = append(wire, toConnectionJSON(c, connectionAuthState(cfg, c.ID, errOut)))
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(wire)
	}

	if len(conns) == 0 {
		fmt.Fprintln(out, "No external connections configured.")
		fmt.Fprintln(out, "Run 'watchtower connections add' to add one.")
		return nil
	}
	for _, c := range conns {
		state := "enabled"
		if !c.Enabled {
			state = "disabled"
		}
		target := c.Command
		if c.Kind == "http" {
			target = c.URL
		}
		fmt.Fprintf(out, "#%d %s [%s] %s (%s) [%s] auth=%s\n",
			c.ID, c.Name, c.Kind, target, c.Status, state, connectionAuthState(cfg, c.ID, errOut))
	}
	return nil
}

func parseConnectionID(arg string) (int64, error) {
	id, err := strconv.ParseInt(arg, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid connection id %q: %w", arg, err)
	}
	return id, nil
}

func runConnectionsEnable(cmd *cobra.Command, args []string) error {
	return setConnectionEnabled(cmd, args[0], true)
}

func runConnectionsDisable(cmd *cobra.Command, args []string) error {
	return setConnectionEnabled(cmd, args[0], false)
}

func setConnectionEnabled(cmd *cobra.Command, idArg string, enabled bool) error {
	id, err := parseConnectionID(idArg)
	if err != nil {
		return err
	}
	cfg, database, err := openConnectionsCmdDB(cmd)
	if err != nil {
		return err
	}
	defer database.Close()

	if enabled {
		c, err := database.GetExternalConnection(id)
		if err != nil {
			return err
		}
		if err := connectionPolicyError(c.Name, c.Kind, c.URL, c.Command); err != nil {
			return err
		}
	}
	if err := database.SetExternalConnectionEnabled(id, enabled); err != nil {
		return fmt.Errorf("updating connection: %w", err)
	}
	out := cmd.OutOrStdout()
	if enabled {
		fmt.Fprintf(out, "Connection %d enabled.\n", id)
		refreshToolsAfterEnable(cmd.OutOrStdout(), cmd.ErrOrStderr(), cfg, database, id)
	} else {
		fmt.Fprintf(out, "Connection %d disabled.\n", id)
	}
	return nil
}

func runConnectionsRemove(cmd *cobra.Command, args []string) error {
	id, err := parseConnectionID(args[0])
	if err != nil {
		return err
	}
	cfg, database, err := openConnectionsCmdDB(cmd)
	if err != nil {
		return err
	}
	defer database.Close()

	if err := removeConnection(cmd.Context(), cfg.WorkspaceDir(), database, id, false, cmd.ErrOrStderr()); err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Removed connection %d.\n", id)
	return nil
}

// mcpRevoke is a var for the tests.
var mcpRevoke = mcpoauth.Revoke

// removeConnection revokes connection id's grant (best effort: a failure is a
// warning and never blocks the removal), deletes its secret, then its row, all
// under the secret's lock. The row is off before the secret goes: a chat launch
// would mount a connection without its secret as one that needs none. A secret
// that cannot be deleted leaves the row as it was. A launch that listed the
// rows earlier may still mount this one, once. strict: strictStop.
func removeConnection(ctx context.Context, workspaceDir string, database *db.DB, id int64, strict bool, warnOut io.Writer) error {
	store := externalmcp.NewSecretStore(workspaceDir, id)
	err := removeSignIn(ctx, store.Lock, func() error {
		secret, loadErr := store.Load()
		if err := strictStop(strict, loadErr); err != nil {
			return err
		}
		conn, err := database.GetExternalConnection(id)
		if err != nil {
			return err
		}
		if conn.Enabled {
			if err := database.SetExternalConnectionEnabled(id, false); err != nil {
				return err
			}
		}
		if loadErr != nil {
			fmt.Fprintf(warnOut, "warning: token revocation failed: %v\n", loadErr)
		} else if secret != nil && secret.OAuth != nil && secret.OAuth.RevocationEndpoint != "" {
			revokeCtx, cancel := revokeContext(ctx)
			if err := mcpRevoke(revokeCtx, secret.OAuth.RevocationEndpoint,
				secret.OAuth.ClientID, secret.OAuth.ClientSecret, secret.OAuth.RefreshToken); err != nil {
				fmt.Fprintf(warnOut, "warning: token revocation failed: %v\n", err)
			}
			cancel()
		}
		if err := store.Delete(); err != nil {
			err = fmt.Errorf("deleting its sign-in: %w", err)
			if conn.Enabled {
				err = errors.Join(err, database.SetExternalConnectionEnabled(id, true))
			}
			return err
		}
		return database.RemoveExternalConnection(id)
	})
	if err != nil {
		return fmt.Errorf("removing connection: %w", err)
	}
	return nil
}

// runConnectionsOAuth signs in to an http Quick Connection's server: OAuth
// 2.1 + PKCE discovery/registration/authorization/exchange via
// mcpoauth.Login, then persists the resulting grant and enables the
// connection. The client secret (BYO registration only) travels via stdin,
// never a flag, so it can never land on argv or in a process listing.
func runConnectionsOAuth(cmd *cobra.Command, args []string) error {
	id, err := parseConnectionID(args[0])
	if err != nil {
		return err
	}

	clientSecret, err := readOAuthClientSecret(cmd)
	if err != nil {
		return err
	}

	cfg, database, err := openConnectionsCmdDB(cmd)
	if err != nil {
		return err
	}
	defer database.Close()

	conn, err := database.GetExternalConnection(id)
	if err != nil {
		return fmt.Errorf("getting connection: %w", err)
	}
	// Signing in contacts the server: never for one the policy forbids (#608).
	if err := connectionPolicyError(conn.Name, conn.Kind, conn.URL, conn.Command); err != nil {
		return err
	}
	if conn.Kind != "http" {
		return fmt.Errorf("connection %d is %q; OAuth sign-in applies to http servers only", id, conn.Kind)
	}
	if externalmcp.ReservedName(conn.Name) {
		recordReservedName(database, conn)
		return fmt.Errorf("connection %d: %w — remove it and add it again under another name", id, errReservedName)
	}

	// Before the consent: with a secret that cannot be read, the grant could
	// not be saved.
	if _, err := loadOrInitSecret(externalmcp.NewSecretStore(cfg.WorkspaceDir(), id)); err != nil {
		return err
	}

	grant, err := mcpoauth.Login(cmd.Context(), mcpoauth.LoginConfig{
		ServerURL:    conn.URL,
		ClientID:     connectionsOAuthFlagClientID,
		ClientSecret: clientSecret,
		Scope:        connectionsOAuthFlagScope,
	}, cmd.OutOrStdout(), mcpoauth.LoginOptions{
		SkipBrowserOpen: connectionsOAuthFlagNoOpen,
		AppReturn:       connectionsOAuthFlagAppReturn,
	})
	oauthpage.ReturnAfterLogin(connectionsOAuthFlagAppReturn, err, cmd.ErrOrStderr())
	if err != nil {
		return fmt.Errorf("oauth sign-in: %w", err)
	}

	if err := saveConnectionGrant(cmd.Context(), database, cfg.WorkspaceDir(), id, grant); err != nil {
		return err
	}
	if err := database.SetExternalConnectionEnabled(id, true); err != nil {
		return fmt.Errorf("enabling connection: %w", err)
	}
	if err := database.SetExternalConnectionStatus(id, "ok", ""); err != nil {
		return fmt.Errorf("updating connection status: %w", err)
	}

	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "Connection %d signed in and enabled.\n", id)
	refreshToolsAfterEnable(cmd.OutOrStdout(), cmd.ErrOrStderr(), cfg, database, id)
	return nil
}

// readOAuthClientSecret reads the BYO client secret from stdin when
// --client-secret-stdin was passed. The secret only ever travels this way, so
// it can never appear in argv where any local process could read it (QC-03).
func readOAuthClientSecret(cmd *cobra.Command) (string, error) {
	if !connectionsOAuthFlagClientSecretStdin {
		return "", nil
	}
	data, err := io.ReadAll(cmd.InOrStdin())
	if err != nil {
		return "", fmt.Errorf("reading client secret from stdin: %w", err)
	}
	return strings.TrimSpace(string(data)), nil
}

// loadOrInitSecret returns the connection's existing secret, or an empty one
// when the connection has none yet. Loading rather than starting fresh is what
// keeps a manually-entered header or env var alive across an OAuth sign-in.
// Only for a new sign-in: a secret that never opens again (its key is lost, its
// row is damaged) reads as none, and the sign-in replaces it. One that cannot
// be read now is an error.
func loadOrInitSecret(store *externalmcp.SecretStore) (*externalmcp.Secret, error) {
	secret, err := store.Load()
	if errors.Is(err, secretstore.ErrSignInAgain) {
		return &externalmcp.Secret{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("loading existing secret: %w", err)
	}
	if secret == nil {
		return &externalmcp.Secret{}, nil
	}
	return secret, nil
}
