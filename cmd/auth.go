package cmd

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"regexp"
	"strings"

	"watchtower/internal/auth"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/oauthpage"
	"watchtower/internal/slackmode"

	"github.com/spf13/cobra"
)

var authCmd = &cobra.Command{
	Use:   "auth",
	Short: "Authenticate with Slack via OAuth",
}

var authLoginCmd = &cobra.Command{
	Use:   "login",
	Short: "Log in to Slack via browser-based OAuth flow",
	Long: `Starts a browser-based OAuth flow to obtain a Slack user token.

Uses the built-in Watchtower Slack app by default. Override with
WATCHTOWER_OAUTH_CLIENT_ID and WATCHTOWER_OAUTH_CLIENT_SECRET env vars.`,
	RunE: runAuthLogin,
}

var authLogoutCmd = &cobra.Command{
	Use:   "logout",
	Short: "Disconnect account #1's Slack workspace (revokes its token; synced data kept for now)",
	Long: `Legacy alias for "slack remove" on account #1: revokes the account's token at
Slack, deletes its stored OAuth token and marks it removed so it stops syncing.
Its synced messages, channels, digests, tracks, situations, and memory are kept
by the remove itself; with account data deletion on they are deleted after its
notice (72 hours unless your organization sets another) from Watchtower's next
pass. Use "slack accounts"/"slack
remove <id>" for multi-account control.`,
	RunE: runAuthLogout,
}

var authTrustCertCmd = &cobra.Command{
	Use:   "trust-cert",
	Short: "Trust the localhost HTTPS certificate (one-time macOS setup)",
	Long: `Generates a persistent localhost TLS certificate (if needed) and adds it
to the macOS user trust store. This triggers a system authorization dialog
(Touch ID or password). After this, localhost HTTPS works without browser warnings.`,
	RunE: runAuthTrustCert,
}

var authCheckCertCmd = &cobra.Command{
	Use:   "check-cert",
	Short: "Check if the localhost certificate is trusted",
	RunE:  runAuthCheckCert,
}

func init() {
	rootCmd.AddCommand(authCmd)
	authCmd.AddCommand(authLoginCmd)
	authCmd.AddCommand(authLogoutCmd)
	authCmd.AddCommand(authTrustCertCmd)
	authCmd.AddCommand(authCheckCertCmd)

	authLoginCmd.Flags().Bool("no-open", false, "Don't open the browser automatically (print the URL instead)")
	authLoginCmd.Flags().Bool("app-return", false, "bring the Watchtower app back to the front when done")
}

func runAuthLogin(cmd *cobra.Command, _ []string) error {
	if err := refuseAuthLoginOffBuiltinApp(flagConfig); err != nil {
		return err
	}
	oauthCfg, err := resolveOAuthConfig()
	if err != nil {
		return err
	}

	noOpen, _ := cmd.Flags().GetBool("no-open")
	appReturn, _ := cmd.Flags().GetBool("app-return")
	out := cmd.OutOrStdout()
	result, err := auth.Login(cmd.Context(), oauthCfg, out, auth.LoginOptions{SkipBrowserOpen: noOpen, AppReturn: appReturn})
	oauthpage.ReturnAfterLogin(appReturn, err, cmd.ErrOrStderr())
	if err != nil {
		return fmt.Errorf("oauth login: %w", err)
	}

	info, err := saveAuthResult(cmd, result, oauthCfg.ClientID)
	if err != nil {
		return err
	}

	// H1: auth login prints human-readable text only (no JSON)
	fmt.Fprintf(out, "\nLogged in to workspace %q (team: %s, user: %s)\n", info.Workspace, info.TeamID, info.UserID)
	fmt.Fprintf(out, "Config written to: %s\n", flagConfig)
	fmt.Fprintf(out, "Run 'watchtower sync' to start syncing.\n")

	return nil
}

func runAuthTrustCert(_ *cobra.Command, _ []string) error {
	// Ensure cert exists (generates if needed)
	if _, err := auth.EnsureCert(); err != nil {
		return fmt.Errorf("generating certificate: %w", err)
	}

	if auth.IsCertTrusted() {
		fmt.Println("Certificate is already trusted.")
		return nil
	}

	fmt.Println("Adding localhost certificate to macOS trust store...")
	if err := auth.TrustCert(); err != nil {
		return err
	}
	fmt.Println("Done! Localhost HTTPS will now work without browser warnings.")
	return nil
}

func runAuthCheckCert(_ *cobra.Command, _ []string) error {
	if _, err := auth.EnsureCert(); err != nil {
		return fmt.Errorf("generating certificate: %w", err)
	}
	if auth.IsCertTrusted() {
		fmt.Println("trusted")
	} else {
		fmt.Println("untrusted")
	}
	return nil
}

// runAuthLogout is the legacy single-account alias for `slack remove 1`: it
// disconnects account #1 (the implicit account every single-account install
// has). Non-destructive, matching the multi-account model — the token file is
// deleted and the row marked removed so it stops syncing, but synced Slack data
// is kept (use a fresh sync or `slack remove` semantics; a full purge is no
// longer part of logout). Create-if-absent does NOT apply to logout: with no
// account #1 (nothing ever connected) it is a clean no-op, matching today's
// `auth logout` with no token set.
func runAuthLogout(cmd *cobra.Command, _ []string) error {
	cfg, database, err := openSlackCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()

	accounts, err := database.ListSlackAccounts()
	if err != nil {
		return fmt.Errorf("listing accounts: %w", err)
	}

	// Also blank any lingering legacy config token so a re-login starts clean
	// and the config source can never silently re-grant access.
	logger := log.New(cmd.ErrOrStderr(), "[slack] ", log.LstdFlags)
	blankLegacySlackConfigToken(cfg, logger)

	out := cmd.OutOrStdout()
	if len(accounts) == 0 {
		fmt.Fprintln(out, "No Slack account connected — nothing to disconnect.")
		return nil
	}

	id := accounts[0].ID
	if err := removeSlackAccount(cmd.Context(), cfg, database, id, out, cmd.ErrOrStderr()); err != nil {
		return fmt.Errorf("removing account: %w", err)
	}

	fmt.Fprintf(out, "Slack disconnected: account %d token removed (synced data kept). %s\n", id, slackRemovedDataDeletion())
	fmt.Fprintln(out, "Restart the sync daemon if it is running so it stops syncing Slack.")
	return nil
}

// resolveOAuthConfig reads OAuth credentials from env or build-time defaults.
func resolveOAuthConfig() (auth.OAuthConfig, error) {
	cfg, ok := auth.BuiltinApp()
	if !ok {
		return auth.OAuthConfig{}, fmt.Errorf("OAuth credentials not configured. Set WATCHTOWER_OAUTH_CLIENT_ID and WATCHTOWER_OAUTH_CLIENT_SECRET environment variables, or use an official release build")
	}
	return cfg, nil
}

// authResultInfo holds the workspace info after saving config.
type authResultInfo struct {
	Workspace string `json:"workspace"`
	TeamID    string `json:"team_id"`
	UserID    string `json:"user_id"`
}

// saveAuthResult persists an OAuth login result onto a slack_accounts row and
// its per-account token file (slack_token_<id>.json) — NOT into config.yaml.
// It still writes the workspace scaffolding (active_workspace + sensible
// defaults) so a fresh install has a resolvable workspace/DB path, but the
// Slack token itself now lives only in the DB row + token file.
//
// The workspace is the config's existing one when slackLoginWorkspace says a
// login belongs there; otherwise it is named after the Slack team.
//
// Behaves as the legacy single-account alias: it seeds account #1 from any
// pre-multi-account config token, then re-consents account #1 when one already
// exists (like `slack login --account 1`) or creates it when none does (like
// `slack add` with an empty label). clientID is the app the sign-in went
// through (connectSlackAccount).
func saveAuthResult(cmd *cobra.Command, result *auth.OAuthResult, clientID string) (*authResultInfo, error) {
	if result.ExpiresIn > 0 {
		fmt.Fprintf(os.Stderr, "Warning: token expires in %d seconds. Token rotation is not yet supported.\n", result.ExpiresIn)
	}

	configPath := flagConfig
	workspace, err := slackLoginWorkspace(configPath, result.TeamID)
	if err != nil {
		return nil, err
	}
	if workspace == "" {
		workspace = sanitizeWorkspaceName(result.TeamName)
		if workspace == "" {
			workspace = result.TeamID
		}
	}

	if err := writeWorkspaceScaffold(configPath, workspace, true, nil); err != nil {
		return nil, err
	}

	cfg, err := config.Load(configPath)
	if err != nil {
		return nil, fmt.Errorf("reloading config: %w", err)
	}
	cfg.ActiveWorkspace = workspace

	if err := os.MkdirAll(cfg.WorkspaceDir(), 0o700); err != nil {
		return nil, fmt.Errorf("creating database directory: %w", err)
	}

	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return nil, fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()

	logger := log.New(cmd.ErrOrStderr(), "[slack] ", log.LstdFlags)
	id, err := ensureLegacySlackAccount(cmd.Context(), cfg, database, logger)
	if err != nil {
		return nil, fmt.Errorf("seeding legacy account: %w", err)
	}
	isNewRow := false
	if id == 0 {
		id, err = database.CreateSlackAccount(db.SlackAccount{})
		if err != nil {
			return nil, fmt.Errorf("creating account: %w", err)
		}
		isNewRow = true
	}

	if _, err := connectSlackAccount(cmd.Context(), cfg, database, id, result, isNewRow, clientID, cmd.ErrOrStderr()); err != nil {
		return nil, err
	}

	return &authResultInfo{workspace, result.TeamID, result.UserID}, nil
}

// refuseAuthLoginOffBuiltinApp refuses `auth login` when the account it
// re-consents (#1 of the active workspace) does not sign in through the
// build's app (slackmode.Relogin connect or move): the legacy login would
// overwrite a company app's client id and rotating token with the build's
// (review m6). No workspace or database yet, or no account #1, lets it run.
func refuseAuthLoginOffBuiltinApp(configPath string) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
	}
	if err := cfg.ValidateWorkspace(); err != nil {
		if errors.Is(err, config.ErrNoWorkspace) {
			return nil
		}
		return err
	}
	if _, err := os.Stat(cfg.DBPath()); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()
	acct, err := database.GetSlackAccount(1)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading slack account 1: %w", err)
	}
	return slackBuiltinSignInRefusal(acct, slackBuiltinClientID())
}

// slackBuiltinSignInRefusal refuses a sign-in through the build's app
// (auth.Login, client id signInClientID) onto acct when acct is on another
// app it must sign in again through (slackmode.Relogin connect or move):
// saving the build's token would overwrite that app's client id and
// rotating token. A hidden row (removed or purged: its token is gone,
// slackRowHidden), or one with no client id yet, is open.
// The auth login preflight and connectSlackAccount (under the token lock,
// on the account it actually writes) both apply it.
func slackBuiltinSignInRefusal(acct db.SlackAccount, signInClientID string) error {
	if slackRowHidden(acct.Status) || acct.ClientID == "" || acct.ClientID == signInClientID {
		return nil
	}
	switch slackmode.Relogin(acct, auth.RetiredSharedClientID, slackBuiltinClientID()) {
	case slackmode.ReloginConnect:
		return fmt.Errorf("slack account %d signs in through its workspace's own Slack app; "+
			"run `watchtower slack login --account %d` instead", acct.ID, acct.ID)
	case slackmode.ReloginMove:
		return fmt.Errorf("slack account %d is on the retired shared Slack app; move it to its workspace's own app "+
			"with the link or code from that app (`watchtower slack connect --code ...` or Connections → Slack)", acct.ID)
	}
	return nil
}

// slackLoginWorkspace returns the existing workspace a Slack login into team
// teamID must reuse, or "" to name the workspace after the team (the
// pre-onboarding-v2 behavior). A workspace named with --workspace is always
// used, created when it has no database yet. Otherwise an existing workspace
// is the one the config selects (explicitly, or as the single workspace
// holding a database) whose database already exists. It is reused when its database
// has no Slack account yet — `workspace init` created it, or the owner started
// with Google or Jira — or when account #1 (the account this login
// re-consents) is already this team, so connecting Slack later never forks a
// second database. Account #1 with no team id yet (a legacy row seeded while
// offline) counts as this team: it is this install's own Slack connection.
// A login into a different team while account #1 is live is refused with a
// pointer to `slack add` (owner decision 2026-10-03): re-consenting account #1
// with another team's token would mix two teams' data under one namespace,
// and silently forking a team-named workspace hid everything already synced.
// With --workspace, or onto a removed account #1 or a legacy config token not
// migrated yet, it keeps the team-named workspace. Only "no workspace yet"
// and "no database yet" (without --workspace) fall back to the team name; any
// other failure (several workspaces and none selected, an unreadable
// database) fails the login rather than guessing.
func slackLoginWorkspace(configPath, teamID string) (string, error) {
	cfg, err := config.Load(configPath)
	if err != nil {
		return "", fmt.Errorf("loading config: %w", err)
	}
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
	}
	if err := cfg.ValidateWorkspace(); err != nil {
		if errors.Is(err, config.ErrNoWorkspace) {
			return "", nil
		}
		return "", err
	}
	if _, err := os.Stat(cfg.DBPath()); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if flagWorkspace != "" {
				return cfg.ActiveWorkspace, nil
			}
			return "", nil
		}
		return "", fmt.Errorf("checking database: %w", err)
	}
	return reusableSlackWorkspace(cfg, teamID, flagWorkspace != "")
}

// reusableSlackWorkspace is slackLoginWorkspace's decision for a workspace
// whose database exists: cfg.ActiveWorkspace when the login into teamID may
// reuse it, "" to fall back to the team-named workspace, or an error when the
// login targets a second team and was not pinned with --workspace (explicit).
func reusableSlackWorkspace(cfg *config.Config, teamID string, explicit bool) (string, error) {
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return "", fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()
	accounts, err := database.ListSlackAccounts()
	if err != nil {
		return "", fmt.Errorf("listing slack accounts: %w", err)
	}
	if len(accounts) == 0 {
		if legacySlackConfigToken(cfg) == "" {
			return cfg.ActiveWorkspace, nil
		}
		return "", nil
	}
	for _, a := range accounts {
		if a.ID != 1 {
			continue
		}
		home, err := database.SlackAccountHomeTeam(a)
		if err != nil {
			return "", err
		}
		if !home.Conflicts(teamID) {
			return cfg.ActiveWorkspace, nil
		}
		if !explicit && a.Status != "removed" {
			return "", secondSlackTeamError(home)
		}
	}
	return "", nil
}

// secondSlackTeamError refuses an `auth login` into a team other than
// account #1's, actionable part first and short: the Desktop's Reconnect
// shows only the first 200 characters of stderr.
func secondSlackTeamError(home db.SlackHomeTeam) error {
	name := home.DisplayName()
	return fmt.Errorf("slack team %q is already connected here; add another team with "+
		"`watchtower slack add` (Settings → Add Slack Workspace), or log in with --workspace <new-name>", name)
}

var sanitizeRe = regexp.MustCompile(`[^a-z0-9_-]+`)

// sanitizeWorkspaceName converts a team name to a safe config key:
// lowercase, special characters replaced with hyphens.
func sanitizeWorkspaceName(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	name = sanitizeRe.ReplaceAllString(name, "-")
	name = strings.Trim(name, "-")
	return name
}
