package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"path/filepath"
	"strconv"
	"strings"

	"time"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/jira"
	"watchtower/internal/logredact"
	"watchtower/internal/oauthclient"
	"watchtower/internal/oauthpage"

	"github.com/spf13/cobra"
)

var (
	jiraSyncFlagBoard        int
	jiraSyncFlagProgressJSON bool
	jiraFlagAccount          int64
)

var jiraCmd = &cobra.Command{
	Use:   "jira",
	Short: "Jira Cloud integration (multiple Atlassian sites supported)",
	// A subcommand is matched before Args runs; anything left over is an
	// unknown verb (e.g. the retired workload/blockers/project-map/releases)
	// and must fail instead of falling through to the status screen.
	Args: cobra.NoArgs,
	RunE: runJiraStatus,
}

var jiraAddCmd = &cobra.Command{
	Use:   "add",
	Short: "Connect a new Jira Cloud site via OAuth",
	Long: "Runs a browser-based OAuth flow, creates a new jira_accounts row, and\n" +
		"records the selected site. Each connected site syncs independently.",
	RunE: runJiraAdd,
}

var jiraLoginCmd = &cobra.Command{
	Use:   "login",
	Short: "Re-consent (re-authorize) a connected Jira site",
	Long: "Runs the OAuth flow again for an existing account and overwrites its token.\n\n" +
		"Without --account, operates on account #1 — the implicit account every\n" +
		"single-account install already has, created on first use if it doesn't exist yet.",
	RunE: runJiraLogin,
}

var jiraLogoutCmd = &cobra.Command{
	Use:   "logout",
	Short: "Disconnect Jira account #1 (non-destructive: keeps synced data)",
	RunE:  runJiraLogout,
}

var jiraAccountsCmd = &cobra.Command{
	Use:   "accounts",
	Short: "List connected Jira sites",
	RunE:  runJiraAccounts,
}

var jiraEnableCmd = &cobra.Command{
	Use:   "enable <account-id>",
	Short: "Resume syncing a Jira site",
	Args:  cobra.ExactArgs(1),
	RunE:  runJiraEnable,
}

var jiraDisableCmd = &cobra.Command{
	Use:   "disable <account-id>",
	Short: "Pause syncing a Jira site (keeps its data)",
	Args:  cobra.ExactArgs(1),
	RunE:  runJiraDisable,
}

var jiraRemoveCmd = &cobra.Command{
	Use:   "remove <account-id>",
	Short: "Disconnect a Jira site (non-destructive: keeps synced data)",
	Long: "Deletes the account's stored OAuth token and marks it removed so it stops\n" +
		"syncing. Its synced issues, boards, releases, and links are deliberately\n" +
		"kept — removal is a soft delete, not a purge (the Slack precedent).",
	Args: cobra.ExactArgs(1),
	RunE: runJiraRemove,
}

var jiraStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show Jira connection status",
	RunE:  runJiraStatus,
}

var jiraBoardsCmd = &cobra.Command{
	Use:   "boards",
	Short: "List Jira boards",
	RunE:  runJiraBoards,
}

var jiraBoardsSelectCmd = &cobra.Command{
	Use:   "select [board-ids...]",
	Short: "Select boards for sync",
	Args:  cobra.MinimumNArgs(1),
	RunE:  runJiraBoardsSelect,
}

var jiraBoardsDeselectCmd = &cobra.Command{
	Use:   "deselect [board-ids...]",
	Short: "Deselect boards from sync",
	Args:  cobra.MinimumNArgs(1),
	RunE:  runJiraBoardsDeselect,
}

var jiraUsersCmd = &cobra.Command{
	Use:   "users",
	Short: "Show Jira-to-Slack user mappings",
	RunE:  runJiraUsers,
}

var jiraUsersMapCmd = &cobra.Command{
	Use:   "map <jira_account_id> <slack_user_id>",
	Short: "Manually map a Jira user to a Slack user",
	Args:  cobra.ExactArgs(2),
	RunE:  runJiraUsersMap,
}

var jiraUsersResolveCmd = &cobra.Command{
	Use:   "resolve",
	Short: "Auto-resolve Jira users to Slack users (email + fuzzy name match)",
	RunE:  runJiraUsersResolve,
}

var jiraSyncCmd = &cobra.Command{
	Use:   "sync",
	Short: "Manually sync Jira issues",
	RunE:  runJiraSync,
}

var jiraFeaturesCmd = &cobra.Command{
	Use:   "features",
	Short: "Show Jira feature toggles",
	// PersistentPreRunE runs the one-time jira.features key repair before
	// any `jira features` subcommand reads or writes the config. The order
	// is load-bearing: an enable that wrote first would be followed by a
	// migration reading a file it no longer describes, and the repaired key
	// would be the one the migration then skipped as "already present".
	// Log-only on error, like the feature-gate migration's own call sites,
	// so a migration hiccup never blocks list/enable/disable/reset.
	//
	// It calls rootCmd's hook itself because cobra runs only the CLOSEST
	// PersistentPreRunE in the command chain (EnableTraverseRunHooks is
	// unset): declaring one here REPLACES the root's rather than adding to
	// it, so without this line every `jira features` subcommand would
	// silently skip ensureSchemaFormat.
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		if err := ensureSchemaFormat(cmd, args); err != nil {
			return err
		}
		if _, err := config.MigrateJiraFeatureKeys(flagConfig); err != nil {
			log.Printf("warning: jira feature-key migration failed: %v", err)
		}
		return nil
	},
	RunE: runJiraFeatures,
}

var jiraFeaturesEnableCmd = &cobra.Command{
	Use:   "enable <feature>",
	Short: "Enable a Jira feature",
	Args:  cobra.ExactArgs(1),
	RunE:  runJiraFeaturesEnable,
}

var jiraFeaturesDisableCmd = &cobra.Command{
	Use:   "disable <feature>",
	Short: "Disable a Jira feature",
	Args:  cobra.ExactArgs(1),
	RunE:  runJiraFeaturesDisable,
}

var jiraFeaturesResetCmd = &cobra.Command{
	Use:   "reset",
	Short: "Reset feature toggles to role defaults",
	RunE:  runJiraFeaturesReset,
}

var jiraBoardsAnalyzeCmd = &cobra.Command{
	Use:   "analyze [board-ids...]",
	Short: "Analyze board workflow with LLM",
	RunE:  runJiraBoardsAnalyze,
}

var jiraBoardsOverrideCmd = &cobra.Command{
	Use:   "override <boardID>",
	Short: "Set user overrides for a board",
	Args:  cobra.ExactArgs(1),
	RunE:  runJiraBoardsOverride,
}

var jiraFieldsCmd = &cobra.Command{
	Use:   "fields",
	Short: "List discovered custom fields",
	RunE:  runJiraFields,
}

var jiraFieldsDiscoverCmd = &cobra.Command{
	Use:   "discover",
	Short: "Force re-discover and classify custom fields via LLM",
	RunE:  runJiraFieldsDiscover,
}

var jiraFieldsMapCmd = &cobra.Command{
	Use:   "map <board-id>",
	Short: "Show or generate field mapping for a board",
	Args:  cobra.ExactArgs(1),
	RunE:  runJiraFieldsMap,
}

func init() {
	rootCmd.AddCommand(jiraCmd)
	jiraCmd.AddCommand(jiraAddCmd)
	jiraCmd.AddCommand(jiraLoginCmd)
	jiraCmd.AddCommand(jiraLogoutCmd)
	jiraAccountsCmd.Flags().Bool("json", false, "print JSON (with each account's company and shared-app flags, and the shared app's cutoff day)")
	jiraCmd.AddCommand(jiraAccountsCmd)
	jiraCmd.AddCommand(jiraEnableCmd)
	jiraCmd.AddCommand(jiraDisableCmd)
	jiraCmd.AddCommand(jiraRemoveCmd)
	jiraCmd.AddCommand(jiraStatusCmd)
	jiraCmd.AddCommand(jiraBoardsCmd)
	jiraBoardsCmd.AddCommand(jiraBoardsSelectCmd)
	jiraBoardsCmd.AddCommand(jiraBoardsDeselectCmd)
	jiraBoardsCmd.AddCommand(jiraBoardsAnalyzeCmd)
	jiraBoardsCmd.AddCommand(jiraBoardsOverrideCmd)
	jiraCmd.AddCommand(jiraUsersCmd)
	jiraUsersCmd.AddCommand(jiraUsersMapCmd)
	jiraUsersCmd.AddCommand(jiraUsersResolveCmd)
	jiraCmd.AddCommand(jiraSyncCmd)
	jiraCmd.AddCommand(jiraFeaturesCmd)
	jiraFeaturesCmd.AddCommand(jiraFeaturesEnableCmd)
	jiraFeaturesCmd.AddCommand(jiraFeaturesDisableCmd)
	jiraFeaturesCmd.AddCommand(jiraFeaturesResetCmd)
	jiraCmd.AddCommand(jiraFieldsCmd)
	jiraFieldsCmd.AddCommand(jiraFieldsDiscoverCmd)
	jiraFieldsCmd.AddCommand(jiraFieldsMapCmd)

	jiraFieldsCmd.Flags().Bool("useful", false, "Show only useful fields")
	jiraFieldsCmd.Flags().Bool("json", false, "Output as JSON")
	jiraFieldsMapCmd.Flags().Bool("force", false, "Regenerate mapping even if one exists")

	jiraCmd.PersistentFlags().Int64Var(&jiraFlagAccount, "account", 0,
		"Jira account id to operate on (default: the single enabled account)")
	jiraLoginCmd.Flags().Bool("no-open", false, "don't open the browser automatically")
	jiraLoginCmd.Flags().Bool("app-return", false, "bring the Watchtower app back to the front when done")
	jiraLoginCmd.Flags().String("site", "", "select Jira site by URL (e.g. https://mysite.atlassian.net)")
	jiraLoginCmd.Flags().Bool("with-confluence", false, "also request Confluence scopes (requires the Confluence API enabled on this OAuth app)")
	jiraLoginCmd.Flags().Bool("with-confluence-write", false, "also request Confluence write scopes, so the assistant can edit pages (implies --with-confluence; requires the Confluence API with its write scopes enabled on this OAuth app in its Atlassian developer console, or the login fails)")
	jiraAddCmd.Flags().Bool("no-open", false, "don't open the browser automatically")
	jiraAddCmd.Flags().Bool("app-return", false, "bring the Watchtower app back to the front when done")
	jiraAddCmd.Flags().String("site", "", "select Jira site by URL (e.g. https://mysite.atlassian.net)")
	jiraAddCmd.Flags().String("label", "", "display name for this site")
	jiraAddCmd.Flags().String("company", "", "sign in through this stored company's Atlassian app (its slug, see 'watchtower company list'); the account is tied to the company")
	jiraAddCmd.Flags().Bool("app-site-picker", false, "with several sites, print them as one [jira-sites] JSON line and read the chosen URL from stdin (the Desktop's connect sheet)")
	_ = jiraAddCmd.Flags().MarkHidden("app-site-picker")
	jiraAddCmd.Flags().Bool("with-confluence", false, "also request Confluence scopes (requires the Confluence API enabled on this OAuth app)")
	jiraAddCmd.Flags().Bool("with-confluence-write", false, "also request Confluence write scopes, so the assistant can edit pages (implies --with-confluence; requires the Confluence API with its write scopes enabled on this OAuth app in its Atlassian developer console, or the login fails)")
	jiraFeaturesCmd.Flags().Bool("json", false, "output as JSON (for Swift integration)")
	jiraBoardsAnalyzeCmd.Flags().Bool("force", false, "re-analyze even if config hash unchanged")
	jiraBoardsAnalyzeCmd.Flags().Bool("auto", false, "auto re-analyze boards with changed config (respects 24h cooldown)")
	jiraBoardsOverrideCmd.Flags().String("stale", "", "stale thresholds (e.g. 'Code Review=1,QA=2')")
	jiraBoardsOverrideCmd.Flags().String("terminal", "", "terminal stage overrides (e.g. 'Done=true,Declined=false')")
	jiraBoardsOverrideCmd.Flags().String("phase", "", "phase overrides (e.g. 'Triage=backlog,Declined=done')")

	jiraSyncCmd.Flags().IntVar(&jiraSyncFlagBoard, "board", 0, "sync only this board ID")
	jiraSyncCmd.Flags().BoolVar(&jiraSyncFlagProgressJSON, "progress-json", false, "output progress as JSON lines to stdout")
}

// openJiraCmdDB is the shared command preamble: load config, apply the
// --workspace override, validate, open the DB (the openSlackCmdDB pattern).
func openJiraCmdDB() (*config.Config, *db.DB, error) {
	cfg, err := loadCmdConfig()
	if err != nil {
		return nil, nil, err
	}
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return nil, nil, fmt.Errorf("opening database: %w", err)
	}
	return cfg, database, nil
}

// loadCmdConfig is openJiraCmdDB's config: the active workspace's, validated.
func loadCmdConfig() (*config.Config, error) {
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return nil, fmt.Errorf("loading config: %w", err)
	}
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
	}
	if err := cfg.ValidateWorkspace(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// jiraCmdLogger returns the command-scoped logger the legacy seed writes
// through, so its progress lines follow the command's stderr instead of the
// process-wide default (the `slack add` precedent).
func jiraCmdLogger(cmd *cobra.Command) *log.Logger {
	return log.New(cmd.ErrOrStderr(), "[jira] ", log.LstdFlags)
}

// errJiraAccountRemoved is the shared refusal for operating on a soft-removed
// account: its token is deleted, so anything that would sync or re-enable it
// can only fail against Atlassian. Reconnecting mints a fresh account.
func errJiraAccountRemoved(id int64) error {
	return fmt.Errorf("jira account %d was removed; run 'watchtower jira add' to connect the site again", id)
}

// resolveJiraAccount resolves the --account flag to a connected account.
// Without the flag it picks the single enabled account; zero or multiple
// enabled accounts require an explicit --account. A removed account is
// refused even when named explicitly — it has no token left to work with.
func resolveJiraAccount(database *db.DB, accountID int64) (db.JiraAccount, error) {
	if accountID > 0 {
		account, err := database.GetJiraAccount(accountID)
		if err != nil {
			return db.JiraAccount{}, err
		}
		if account.Status == "removed" {
			return db.JiraAccount{}, errJiraAccountRemoved(accountID)
		}
		return account, nil
	}
	accounts, err := database.ListEnabledJiraAccounts()
	if err != nil {
		return db.JiraAccount{}, err
	}
	switch len(accounts) {
	case 0:
		return db.JiraAccount{}, fmt.Errorf("no Jira site connected, run 'watchtower jira add' first")
	case 1:
		return accounts[0], nil
	default:
		return db.JiraAccount{}, fmt.Errorf("multiple Jira sites connected — pass --account <id> (see 'watchtower jira accounts')")
	}
}

// jiraAccountDisplayName renders an account for human-readable output:
// label, else site name, else site URL, else "(unnamed)".
func jiraAccountDisplayName(a db.JiraAccount) string {
	switch {
	case a.Label != "":
		return a.Label
	case a.SiteName != "":
		return a.SiteName
	case a.SiteURL != "":
		return a.SiteURL
	default:
		return "(unnamed)"
	}
}

// jiraSiteURLs lists the site URLs of a grant, for error messages that must
// name the sites inline (the Desktop sheet surfaces only stderr, so pointing
// at a printed list would name a list the user cannot see).
func jiraSiteURLs(resources []jira.CloudResource) []string {
	urls := make([]string, len(resources))
	for i, r := range resources {
		urls[i] = r.URL
	}
	return urls
}

// selectJiraSite picks one accessible site: --site substring match, auto if
// exactly one, else an interactive numeric prompt (under --app-site-picker,
// the Desktop's list: pickJiraSiteForApp). preferCloudID, when
// non-empty, is the re-login path: the account already has a site, so the
// grant must reach it — a hit short-circuits the choice without prompting and
// a miss is an error, never a silent re-point onto some other site.
func selectJiraSite(cmd *cobra.Command, resources []jira.CloudResource, siteFlag, preferCloudID string) (jira.CloudResource, error) {
	out := cmd.OutOrStdout()
	if siteFlag != "" {
		for _, r := range resources {
			if strings.Contains(r.URL, siteFlag) || strings.Contains(r.Name, siteFlag) {
				return r, nil
			}
		}
		fmt.Fprintln(out, "Available sites:")
		for _, r := range resources {
			fmt.Fprintf(out, "  - %s (%s)\n", r.Name, r.URL)
		}
		return jira.CloudResource{}, fmt.Errorf("site %q not found", siteFlag)
	}
	if preferCloudID != "" {
		for _, r := range resources {
			if r.ID == preferCloudID {
				return r, nil
			}
		}
		// The account's own site is not in this grant — almost always a
		// different Atlassian identity in the browser. Auto-selecting or
		// prompting here would silently re-point the account (and every issue,
		// board and release already synced under it) at another site, so a
		// re-login refuses and the move has to be asked for with --site.
		return jira.CloudResource{}, fmt.Errorf(
			"this Atlassian grant does not reach the account's site (cloud id %s); it reaches: %s — "+
				"check which Atlassian identity is signed in, or re-run with --site <url> to move the account to another site deliberately",
			preferCloudID, strings.Join(jiraSiteURLs(resources), ", "))
	}
	if len(resources) == 1 {
		return resources[0], nil
	}
	if f := cmd.Flags().Lookup("app-site-picker"); f != nil && f.Value.String() == "true" {
		return pickJiraSiteForApp(cmd, resources)
	}
	return promptJiraSite(cmd, resources)
}

// promptJiraSite is the terminal's numbered site prompt over several sites.
func promptJiraSite(cmd *cobra.Command, resources []jira.CloudResource) (jira.CloudResource, error) {
	out := cmd.OutOrStdout()
	fmt.Fprintln(out, "\nAvailable Jira Cloud sites:")
	for i, r := range resources {
		fmt.Fprintf(out, "  [%d] %s (%s)\n", i+1, r.Name, r.URL)
	}
	fmt.Fprintf(out, "\nSelect site [1-%d]: ", len(resources))
	var choice int
	if _, err := fmt.Fscan(cmd.InOrStdin(), &choice); err != nil {
		// No usable stdin (a run without a terminal and without
		// --app-site-picker): say what to do next instead of dying on
		// "invalid selection". The site names are inlined rather than
		// pointed at, so the error alone is enough to act on.
		return jira.CloudResource{}, fmt.Errorf(
			"this Atlassian grant reaches %d sites and no site was chosen; re-run with --site set to one of: %s",
			len(resources), strings.Join(jiraSiteURLs(resources), ", "))
	}
	if choice < 1 || choice > len(resources) {
		return jira.CloudResource{}, fmt.Errorf("invalid selection %d: choose 1-%d", choice, len(resources))
	}
	return resources[choice-1], nil
}

// jiraSitesMarker starts the one stdout line `jira add --app-site-picker`
// prints when a grant reaches several sites (#574, dual path: WatchtowerCore
// `JiraSitePrompt`): the marker, a space, then {"sites":[{"url","name"}]}.
// The Desktop's connect sheet shows the sites as a list and writes the
// chosen URL back on stdin, so the owner picks a site instead of typing one.
const jiraSitesMarker = "[jira-sites]"

// jiraSiteChoice is one entry of the jiraSitesMarker line.
type jiraSiteChoice struct {
	URL  string `json:"url"`
	Name string `json:"name"`
}

// pickJiraSiteForApp prints the sites as a jiraSitesMarker line and reads
// the chosen site's URL from one stdin line. An empty answer, a closed stdin
// or a URL outside the grant chooses nothing.
func pickJiraSiteForApp(cmd *cobra.Command, resources []jira.CloudResource) (jira.CloudResource, error) {
	choices := make([]jiraSiteChoice, len(resources))
	for i, r := range resources {
		choices[i] = jiraSiteChoice{URL: r.URL, Name: r.Name}
	}
	payload, err := json.Marshal(struct {
		Sites []jiraSiteChoice `json:"sites"`
	}{choices})
	if err != nil {
		return jira.CloudResource{}, fmt.Errorf("encoding the site list: %w", err)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%s %s\n", jiraSitesMarker, payload)
	line, err := readJiraSiteAnswer(cmd.InOrStdin(), jiraSitePickTimeout)
	if err != nil {
		return jira.CloudResource{}, err
	}
	if chosen := strings.TrimSpace(line); chosen != "" {
		for _, r := range resources {
			if r.URL == chosen {
				return r, nil
			}
		}
	}
	return jira.CloudResource{}, fmt.Errorf("this Atlassian grant reaches %d sites and no site was chosen", len(resources))
}

// jiraSitePickTimeout bounds the wait for the app's site answer, so a sheet
// that went away can never leave `jira add` blocked; a var for tests.
var jiraSitePickTimeout = 5 * time.Minute

// readJiraSiteAnswer reads one line from in within timeout. A closed stdin
// (EOF) is an empty answer; any other read error, and the timeout, fail.
func readJiraSiteAnswer(in io.Reader, timeout time.Duration) (string, error) {
	type answer struct {
		line string
		err  error
	}
	done := make(chan answer, 1)
	go func() {
		line, err := bufio.NewReader(in).ReadString('\n')
		done <- answer{line, err}
	}()
	select {
	case a := <-done:
		if a.err != nil && !errors.Is(a.err, io.EOF) {
			return "", fmt.Errorf("reading the chosen site: %w", a.err)
		}
		return a.line, nil
	case <-time.After(timeout):
		return "", fmt.Errorf("no site was chosen within %s", timeout)
	}
}

// jiraFetchResources is jira.FetchAccessibleResources; a var so tests can
// script the grant's sites.
var jiraFetchResources = jira.FetchAccessibleResources

// chooseJiraSite resolves the sites a fresh grant reaches and picks one
// (selectJiraSite). It writes nothing, so `jira add` asks before any row
// exists (#574): a cancelled or failed choice leaves no account behind.
func chooseJiraSite(cmd *cobra.Command, token *jira.OAuthToken, siteFlag, preferCloudID string) (jira.CloudResource, error) {
	resources, err := jiraFetchResources(cmd.Context(), token.AccessToken)
	if err != nil {
		return jira.CloudResource{}, fmt.Errorf("fetching accessible resources: %w", err)
	}
	if len(resources) == 0 {
		return jira.CloudResource{}, fmt.Errorf("no Jira Cloud sites found for this account")
	}
	return selectJiraSite(cmd, resources, siteFlag, preferCloudID)
}

// rollbackNewJiraAccount soft-removes a row this connect created and drops
// its token, so a failed connect never leaves an un-loginable ghost.
func rollbackNewJiraAccount(cfg *config.Config, database *db.DB, accountID int64) {
	_ = jira.NewTokenStore(cfg.WorkspaceDir(), accountID).Delete()
	_ = oauthclient.NewStore(cfg.WorkspaceDir(), jiraClientVendor, accountID).Delete()
	_ = database.SetJiraAccountRemoved(accountID)
}

// jiraConnectIdentity is a connect's /myself, asked with the grant's access
// token in memory — never through the token store, whose client could
// refresh and save a token before the locked write (#2521). Best effort: a
// failure (a scope, a flaky network) warns on w and reports false; the
// identity is retried on the next daemon start (wireJiraSyncers' lazy
// fill). A var so connect tests make no /myself call.
var jiraConnectIdentity = func(ctx context.Context, w io.Writer, accessToken, cloudID string) (jira.Myself, bool) {
	me, err := jiraFetchMyself(ctx, accessToken, cloudID)
	if err != nil {
		fmt.Fprintf(w, "warning: could not read your Jira identity (/myself): %v; it will be retried on the next sync\n", err)
		return jira.Myself{}, false
	}
	return me, true
}

// connectJiraAccount finishes an OAuth flow for accountID on the chosen
// site: asks /myself with the grant in memory (best effort), then in one
// token-lock hold (lockedLogin) records the site on the row, saves the
// client record and the token, and marks the account ok — a purge since
// since, the caller's first purge check ("" for none), refuses it and the
// saved files go — and, in the same hold once the ok is written, records
// the connecting person, so a refused connect leaves the old owner. On any failure for a newly created
// row the account is rolled back (rollbackNewJiraAccount).
func connectJiraAccount(cmd *cobra.Command, cfg *config.Config, database *db.DB, accountID int64, jiraCfg jira.JiraOAuthConfig, recordClient bool, token *jira.OAuthToken, site jira.CloudResource, isNewRow bool, since string) (jira.CloudResource, error) {
	rollback := func() {
		if isNewRow {
			rollbackNewJiraAccount(cfg, database, accountID)
		}
	}

	checkedAt, err := refuseLoginDuringPurgeSince(database, "jira", accountID, since)
	if err != nil {
		rollback()
		return jira.CloudResource{}, err
	}
	me, haveMe := jiraConnectIdentity(cmd.Context(), cmd.ErrOrStderr(), token.AccessToken, site.ID)
	store := jira.NewTokenStore(cfg.WorkspaceDir(), accountID)
	// Under the token lock, so a daemon refresh of the previous grant that is
	// in flight cannot write it back over this new one. A tied account's
	// client record (recordClient) changes in the same critical section: a
	// refresh never pairs one grant with the other grant's client.
	save := func() error {
		if err := database.UpdateJiraAccountConnection(accountID, site.ID, site.URL, site.Name); err != nil {
			return fmt.Errorf("recording site: %w", err)
		}
		var beforeSave func() (func(), error)
		if recordClient {
			beforeSave = func() (func(), error) { return replaceJiraAccountClient(cfg.WorkspaceDir(), accountID, jiraCfg) }
		}
		return saveJiraToken(store, token, beforeSave)
	}
	drop := func() error {
		return errors.Join(store.Delete(), oauthclient.NewStore(cfg.WorkspaceDir(), jiraClientVendor, accountID).Delete())
	}
	// The owner goes with this login's token: under the same lock hold, once
	// the ok is written (a refusal leaves the old owner).
	recordOwner := func() error {
		if !haveMe {
			return nil
		}
		if err := database.SetJiraAccountOwner(accountID, me.AccountID, me.EmailAddress, me.DisplayName); err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: could not save your Jira identity (/myself): %v; it will be retried on the next sync\n", err)
		}
		return nil // best effort, as the lazy fill retries it
	}
	if err := lockedLogin(cmd.Context(), store.Lock, database, "jira", accountID, checkedAt, save, drop, recordOwner); err != nil {
		rollback()
		return jira.CloudResource{}, err
	}
	return site, nil
}

// jiraLoginOptionsFromFlags builds jira.LoginOptions from the flags shared by
// `jira login` and `jira add` — with-confluence is opt-in (default false):
// an Atlassian OAuth app that hasn't enabled the Confluence API in its
// developer console rejects the wider scope set outright, so requesting it
// unconditionally would break every login/add for such an app.
// --with-confluence-write implies --with-confluence: setting only the write
// flag must still widen WithConfluence, since jiraReloginOptions decides
// whether to keep read scopes by checking opts.WithConfluence alone.
func jiraLoginOptionsFromFlags(cmd *cobra.Command) jira.LoginOptions {
	noOpen, _ := cmd.Flags().GetBool("no-open")
	appReturn, _ := cmd.Flags().GetBool("app-return")
	withConfluence, _ := cmd.Flags().GetBool("with-confluence")
	withConfluenceWrite, _ := cmd.Flags().GetBool("with-confluence-write")
	if withConfluenceWrite {
		withConfluence = true
	}
	return jira.LoginOptions{
		SkipBrowserOpen:     noOpen,
		AppReturn:           appReturn,
		WithConfluence:      withConfluence,
		WithConfluenceWrite: withConfluenceWrite,
	}
}

// jiraReloginOptions is jiraLoginOptionsFromFlags for a re-consent of an
// existing account: without --with-confluence it still requests the
// Confluence scopes when the account already uses Confluence — its stored
// grant carries them, or it owns selected spaces — because a new grant
// replaces the old one, and a plain Re-login (e.g. recovering a revoked
// Jira) would otherwise silently strip Confluence access. kept reports that
// default kicking in. --with-confluence stays the opt-in for a first grant.
// Only a failed selected-spaces lookup fails the login: an unreadable token
// is warned about and decided from the selected spaces alone (see
// accountUsesConfluence), so a corrupt token never blocks re-login.
//
// The write scopes get the same carry-over, checked independently:
// without --with-confluence-write, a re-login still requests the write
// scopes when the stored token already has them (accountUsesConfluenceWrite).
// Unlike the read scopes, there is no ext_sources-equivalent fallback for
// write access, so a token-read error there never auto-adds write — see
// accountUsesConfluenceWrite's own doc comment.
func jiraReloginOptions(cmd *cobra.Command, workspaceDir string, database *db.DB, accountID int64) (opts jira.LoginOptions, kept bool, err error) {
	opts = jiraLoginOptionsFromFlags(cmd)
	if !opts.WithConfluence {
		uses, uerr := accountUsesConfluence(workspaceDir, database, accountID, cmd.ErrOrStderr())
		if uerr != nil {
			return opts, false, fmt.Errorf("checking whether jira account %d uses Confluence: %w", accountID, uerr)
		}
		if uses {
			opts.WithConfluence = true
			kept = true
		}
	}
	if !opts.WithConfluenceWrite && accountUsesConfluenceWrite(workspaceDir, accountID, cmd.ErrOrStderr()) {
		opts.WithConfluenceWrite = true
	}
	return opts, kept, nil
}

// accountUsesConfluence reports whether a Jira account's grant carries the
// Confluence scopes or the account has selected Confluence spaces. A token
// that cannot be read (a missing file is simply "no scopes") is written to
// warn and the answer falls back to the selected spaces — the re-login is
// what replaces that token, so it must not be blocked by it. Only a failed
// selected-spaces lookup is an error.
func accountUsesConfluence(workspaceDir string, database *db.DB, accountID int64, warn io.Writer) (bool, error) {
	granted, tokenErr := confluenceScopesOK(workspaceDir, accountID)
	if tokenErr != nil {
		fmt.Fprintf(warn, "Warning: %v; deciding Confluence access from the selected spaces\n", tokenErr)
	}
	if granted {
		return true, nil
	}
	srcs, err := database.ListExtSourcesForJiraAccount(providerConfluence, accountID)
	if err != nil {
		return false, fmt.Errorf("listing selected Confluence spaces: %w", err)
	}
	return len(srcs) > 0, nil
}

// accountUsesConfluenceWrite reports whether a Jira account's stored grant
// already carries the Confluence write scopes, so jiraReloginOptions can
// keep them across a re-login without repeating --with-confluence-write.
// Unlike accountUsesConfluence, there is no ext_sources-equivalent signal
// for write access — selected spaces say nothing about whether write scopes
// were ever granted — so a token-read error here never auto-adds write: it
// only warns (when the error is not simply "no saved token yet") and answers
// false, the same "missing file is not granted" rule confluenceScopesOK
// uses, just without a selected-spaces fallback on top.
func accountUsesConfluenceWrite(workspaceDir string, accountID int64, warn io.Writer) bool {
	tok, err := jira.NewTokenStore(workspaceDir, accountID).Load()
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(warn, "Warning: reading jira account %d token: %v; not requesting Confluence write scopes\n", accountID, err)
		}
		return false
	}
	return jira.HasConfluenceWriteScopes(tok)
}

// enableJiraPhase flips the global jira.enabled daemon-phase switch on in
// config.yaml (the per-account on/off lives on the jira_accounts row).
func enableJiraPhase() error {
	return config.WithWriteLock(flagConfig, func(lk *config.WriteLock) error {
		v, err := readConfigForWrite(flagConfig)
		if err != nil {
			return err
		}
		v.Set("jira.enabled", true)
		return writeConfigAtomic(lk, v, flagConfig)
	})
}

// jiraLogin is jira.Login; a var so tests can script the OAuth outcome.
var jiraLogin = jira.Login

// jiraConfluenceNotEnabled is what `jira add --with-confluence` prints when
// the grant came back without the Confluence scopes (#573).
const jiraConfluenceNotEnabled = "Jira connected; Confluence isn't enabled for this Atlassian app."

// jiraAddLogin is `jira add`'s consent (#573): with --with-confluence, a
// refusal of the wider scope set (Atlassian's invalid_scope — an app without
// the Confluence API) is retried once with the Jira scopes only, so asking
// for Confluence never costs a Jira connect. The retry opens the browser a
// second time; any other failure is returned as is.
func jiraAddLogin(ctx context.Context, cfg jira.JiraOAuthConfig, out io.Writer, opts jira.LoginOptions) (*jira.OAuthToken, error) {
	token, err := jiraLoginWithoutRefusedReport(ctx, cfg, out, opts)
	if err == nil || !opts.WithConfluence || !errors.Is(err, jira.ErrScopeRefused) {
		return token, err
	}
	fmt.Fprintln(out, jiraOnlyRetryMarker+" Atlassian refused the Confluence access; connecting Jira only…")
	opts.WithConfluence, opts.WithConfluenceWrite, opts.WithPersonalDataReporting = false, false, false
	return jiraLogin(ctx, cfg, out, opts)
}

// jiraLoginWithoutRefusedReport is jiraLogin that, when the report scope
// (WithPersonalDataReporting, #1887 §6) is refused — a company app without
// the report permission — signs in once more without it and with every
// other option kept: the account connects and shows pdr_scope_missing
// instead of failing its add or Re-login.
func jiraLoginWithoutRefusedReport(ctx context.Context, cfg jira.JiraOAuthConfig, out io.Writer, opts jira.LoginOptions) (*jira.OAuthToken, error) {
	token, err := jiraLogin(ctx, cfg, out, opts)
	if err == nil || !opts.WithPersonalDataReporting || !errors.Is(err, jira.ErrScopeRefused) {
		return token, err
	}
	fmt.Fprintln(out, "Atlassian refused the personal data reporting access; signing in without it…")
	opts.WithPersonalDataReporting = false
	return jiraLogin(ctx, cfg, out, opts)
}

// Stable markers the Desktop's connect sheet reads (#573, dual path:
// WatchtowerCore `ConfluenceConnectStep`): the stdout token of the Jira-only
// retry, and `jira add`'s exit code when nobody completed the consent in
// time (an Atlassian error page that never redirects back looks like that).
const (
	jiraOnlyRetryMarker       = "[jira-only-retry]"
	jiraLoginTimedOutExitCode = 75
)

// jiraAddLoginError wraps a failed consent; a login timeout exits with
// jiraLoginTimedOutExitCode so the Desktop can tell it from other failures.
func jiraAddLoginError(err error) error {
	wrapped := fmt.Errorf("jira login: %w", err)
	if errors.Is(err, oauthpage.ErrLoginTimedOut) {
		return &exitCodeError{code: jiraLoginTimedOutExitCode, err: wrapped}
	}
	return wrapped
}

func runJiraAdd(cmd *cobra.Command, _ []string) error {
	cfg, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()

	if useAPIToken(cmd) {
		return addJiraAPITokenAccount(cmd, cfg, database)
	}
	// The client comes first: an unknown company (or no client at all) fails
	// here, before any row, seed or browser.
	slug, _ := cmd.Flags().GetString("company")
	target := jiraAddTarget{Slug: slug}
	if slug != "" {
		a, err := companyAtlassian(cfg.WorkspaceDir(), slug)
		if err != nil {
			return err
		}
		target.OAuth = jira.JiraOAuthConfig{ClientID: a.ClientID, ClientSecret: a.ClientSecret}
		target.Site, target.Confluence = a.Site, a.Confluence
	} else if target.OAuth, _, err = resolveJiraOAuthConfigForCompany(cfg.WorkspaceDir(), ""); err != nil {
		return fmt.Errorf("%w: open your company's Watchtower link, or set WATCHTOWER_JIRA_CLIENT_ID for development", err)
	}
	return addJiraAccount(cmd, cfg, database, target)
}

// jiraAddTarget is the Atlassian app a `jira add` signs in through.
type jiraAddTarget struct {
	OAuth jira.JiraOAuthConfig
	// Slug ties the new account to a company ("" = none); with it the
	// client is written to the account's client file.
	Slug string
	// Site is the company app's site: validated as Atlassian Cloud before
	// the browser opens, and the only site the sign-in may pick.
	Site string
	// Confluence implies --with-confluence (the bundle's confluence: true).
	Confluence bool
	// ConfluenceWrite implies --with-confluence-write (a check re-logging
	// an account that has the write scopes).
	ConfluenceWrite bool
}

// sameJiraSite compares two site URLs ignoring case and a trailing slash.
func sameJiraSite(a, b string) bool {
	return strings.EqualFold(strings.TrimSuffix(strings.TrimSpace(a), "/"), strings.TrimSuffix(strings.TrimSpace(b), "/"))
}

// replaceJiraAccountClient is saveJiraAccountClient that returns how to put
// the previous record (or its absence) back. The restore is best effort (a
// failed connect has already failed the command; a failed restore only
// means the old grant's mismatch goes undetected until Atlassian refuses it).
func replaceJiraAccountClient(workspaceDir string, accountID int64, c jira.JiraOAuthConfig) (func(), error) {
	store := oauthclient.NewStore(workspaceDir, jiraClientVendor, accountID)
	prev, had, err := store.Load()
	if err != nil {
		had = false // a damaged record is not worth restoring
	}
	if err := saveJiraAccountClient(workspaceDir, accountID, c); err != nil {
		return nil, err
	}
	return func() {
		if had {
			_ = store.Save(prev)
		} else {
			_ = store.Delete()
		}
	}, nil
}

// chooseCompanyJiraSite picks the company app's site from the grant by exact
// URL — never a substring match, which could bind another tenant the same
// person can reach.
func chooseCompanyJiraSite(cmd *cobra.Command, token *jira.OAuthToken, site string) (jira.CloudResource, error) {
	resources, err := jiraFetchResources(cmd.Context(), token.AccessToken)
	if err != nil {
		return jira.CloudResource{}, fmt.Errorf("fetching accessible resources: %w", err)
	}
	for _, r := range resources {
		if sameJiraSite(r.URL, site) {
			return r, nil
		}
	}
	return jira.CloudResource{}, fmt.Errorf("%w %s; it reaches: %s — check which Atlassian identity is signed in",
		errCompanySiteNotReached, site, strings.Join(jiraSiteURLs(resources), ", "))
}

// errCompanySiteNotReached is a sign-in whose grant does not reach the
// company app's site.
var errCompanySiteNotReached = errors.New("this Atlassian sign-in does not reach the company's site")

// saveJiraAccountClient records the client accountID's grant was issued to
// with: what the resolver compares a company's app with.
func saveJiraAccountClient(workspaceDir string, accountID int64, c jira.JiraOAuthConfig) error {
	return oauthclient.NewStore(workspaceDir, jiraClientVendor, accountID).
		Save(oauthclient.Client{ClientID: c.ClientID, ClientSecret: c.ClientSecret})
}

// jiraValidateSite is jira.ValidateCloudSite; a var so tests answer it.
var jiraValidateSite = jira.ValidateCloudSite

// addJiraAccount is `jira add` through target: sign in, choose the site,
// create the row (tied to target.Slug in the same insert), write the
// company's client file, save the token. The wizard's Atlassian check
// (company check atlassian) calls it with the draft's client.
func addJiraAccount(cmd *cobra.Command, cfg *config.Config, database *db.DB, target jiraAddTarget) error {
	label, _ := cmd.Flags().GetString("label")
	out := cmd.OutOrStdout()
	token, chosen, err := jiraSignIn(cmd, cfg, database, target)
	if err != nil {
		return err
	}
	accountID, err := database.CreateJiraAccount(db.JiraAccount{Label: label, CompanySlug: target.Slug})
	if err != nil {
		return fmt.Errorf("creating jira account: %w", err)
	}
	site, err := connectJiraAccount(cmd, cfg, database, accountID, target.OAuth, target.Slug != "", token, chosen, true, "")
	if err != nil {
		return err
	}
	if err := enableJiraPhase(); err != nil {
		return fmt.Errorf("saving jira config: %w", err)
	}

	fmt.Fprintf(out, "\nJira Cloud connected as account %d!\n", accountID)
	fmt.Fprintf(out, "Site: %s (%s)\n", site.Name, site.URL)
	fmt.Fprintf(out, "\nRun 'watchtower jira boards --account %d' to see available boards.\n", accountID)
	fmt.Fprintf(out, "Run 'watchtower jira sync --account %d' to sync issues.\n", accountID)
	return nil
}

// jiraSignIn is `jira add`'s sign-in through target: the company site's
// check, the consent and the site choice. It stores no account, token or
// client; a legacy single-account install is seeded only once a site is
// chosen.
func jiraSignIn(cmd *cobra.Command, cfg *config.Config, database *db.DB, target jiraAddTarget) (*jira.OAuthToken, jira.CloudResource, error) {
	siteFlag, _ := cmd.Flags().GetString("site")
	out := cmd.OutOrStdout()
	opts := jiraLoginOptionsFromFlags(cmd)
	if target.Site != "" {
		if siteFlag != "" && !sameJiraSite(siteFlag, target.Site) {
			return nil, jira.CloudResource{}, fmt.Errorf("the company's Atlassian app is for %s, not %s", target.Site, siteFlag)
		}
		if err := jiraValidateSite(cmd.Context(), nil, target.Site); err != nil {
			return nil, jira.CloudResource{}, fmt.Errorf("company Atlassian site: %w", err)
		}
	}
	if target.Confluence || target.ConfluenceWrite {
		opts.WithConfluence = true
	}
	if target.ConfluenceWrite {
		opts.WithConfluenceWrite = true
	}
	// A company's app has the report permission (its setup guide enables
	// it), so the grant carries the scope Personal Data Reporting needs.
	opts.WithPersonalDataReporting = target.Slug != ""

	token, err := jiraAddLogin(cmd.Context(), target.OAuth, out, opts)
	oauthpage.ReturnAfterLogin(opts.AppReturn, err, cmd.ErrOrStderr())
	if err != nil {
		return nil, jira.CloudResource{}, jiraAddLoginError(err)
	}
	if opts.WithConfluence && !jira.HasConfluenceScopes(token) {
		fmt.Fprintln(out, jiraConfluenceNotEnabled)
	}

	var chosen jira.CloudResource
	if target.Site != "" {
		chosen, err = chooseCompanyJiraSite(cmd, token, target.Site)
	} else {
		chosen, err = chooseJiraSite(cmd, token, siteFlag, "")
	}
	if err != nil {
		return nil, jira.CloudResource{}, err
	}
	// Seed the legacy single-account install before any new row so it never
	// collides with the implicit account #1 (the `slack add` precedent).
	if _, err := ensureLegacyJiraAccount(cfg, database, jiraCmdLogger(cmd)); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "Warning: legacy account seed failed: %v\n", err)
	}
	return token, chosen, nil
}

// resolveJiraAccountForLogin resolves the account a bare `jira login`
// re-consents: --account if given, else account #1 — seeded from a legacy
// install when possible, created empty otherwise (the
// resolveSlackAccountOneForLogin pattern).
func resolveJiraAccountForLogin(cfg *config.Config, database *db.DB, accountID int64, logger *log.Logger) (int64, bool, error) {
	if accountID > 0 {
		if _, err := database.GetJiraAccount(accountID); err != nil {
			return 0, false, err
		}
		return accountID, false, nil
	}
	seeded, err := ensureLegacyJiraAccount(cfg, database, logger)
	if err != nil {
		return 0, false, fmt.Errorf("seeding legacy account: %w", err)
	}
	if seeded != 0 {
		return seeded, false, nil
	}
	accounts, err := database.ListJiraAccounts()
	if err != nil {
		return 0, false, err
	}
	if len(accounts) > 0 {
		return accounts[0].ID, false, nil
	}
	id, err := database.CreateJiraAccount(db.JiraAccount{})
	if err != nil {
		return 0, false, err
	}
	return id, true, nil
}

func runJiraLogin(cmd *cobra.Command, _ []string) error {
	cfg, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()

	if useAPIToken(cmd) {
		account, err := resolveJiraAccount(database, jiraFlagAccount)
		if err != nil {
			return err
		}
		return reauthJiraAPIToken(cmd, cfg, database, account)
	}
	accountID, isNewRow, err := resolveJiraAccountForLogin(cfg, database, jiraFlagAccount, jiraCmdLogger(cmd))
	if err != nil {
		return err
	}
	account, err := database.GetJiraAccount(accountID)
	if err != nil {
		return err
	}
	if account.AuthKind == jira.AuthKindAPIToken {
		// An OAuth grant would overwrite the saved token of an account that
		// stays an API-token account.
		return fmt.Errorf("jira account %d connects with an API token: paste a new one with 'watchtower jira login --account %d --api-token-stdin'", accountID, accountID)
	}

	jiraCfg, err := jiraLoginOAuthConfig(cfg.WorkspaceDir(), account)
	if err != nil {
		if isNewRow {
			rollbackNewJiraAccount(cfg, database, accountID)
		}
		return err
	}
	siteFlag, _ := cmd.Flags().GetString("site")
	out := cmd.OutOrStdout()

	opts, kept, err := jiraReloginOptions(cmd, cfg.WorkspaceDir(), database, accountID)
	if err != nil {
		return err
	}
	if kept {
		fmt.Fprintln(out, "This account uses Confluence; keeping its Confluence access in the new grant.")
	}
	// A company account's Re-login also finishes the setup: it requests the
	// report scope its app has (pdr_scope_missing).
	opts.WithPersonalDataReporting = account.CompanySlug != ""
	token, err := jiraLoginWithoutRefusedReport(cmd.Context(), jiraCfg, out, opts)
	oauthpage.ReturnAfterLogin(opts.AppReturn, err, cmd.ErrOrStderr())
	if err != nil {
		return fmt.Errorf("jira login: %w", err)
	}

	chosen, err := chooseJiraSite(cmd, token, siteFlag, account.CloudID)
	if err != nil {
		if isNewRow {
			rollbackNewJiraAccount(cfg, database, accountID)
		}
		return err
	}
	site, err := connectJiraAccount(cmd, cfg, database, accountID, jiraCfg, account.CompanySlug != "", token, chosen, isNewRow, "")
	if err != nil {
		return err
	}
	if err := enableJiraPhase(); err != nil {
		return fmt.Errorf("saving jira config: %w", err)
	}

	fmt.Fprintf(out, "\nJira Cloud connected!\n")
	fmt.Fprintf(out, "Account: %d\n", accountID)
	fmt.Fprintf(out, "Site: %s (%s)\n", site.Name, site.URL)
	fmt.Fprintf(out, "\nRun 'watchtower jira boards' to see available boards.\n")
	fmt.Fprintf(out, "Run 'watchtower jira sync' to sync issues.\n")
	return nil
}

// removeJiraAccount soft-removes an account: saved token deleted, row marked
// removed. Synced data is deliberately kept (non-destructive, the Slack
// precedent — NOT Google's cascade). All of it is under the account's lock,
// and what cannot be deleted is an error: the account stays.
func removeJiraAccount(ctx context.Context, cfg *config.Config, database *db.DB, accountID int64) error {
	if _, err := database.GetJiraAccount(accountID); err != nil {
		return err
	}
	store := jira.NewTokenStore(cfg.WorkspaceDir(), accountID)
	return removeSignIn(ctx, store.Lock, func() error {
		// The sign-in from before there were accounts would become this
		// account's again (ensureLegacyJiraAccount seeds the first row).
		accounts, err := database.ListJiraAccounts()
		if err != nil {
			return err
		}
		if len(accounts) > 0 && accounts[0].ID == accountID {
			if err := legacyFile(filepath.Join(cfg.WorkspaceDir(), "jira_token.json")).Delete(); err != nil {
				return fmt.Errorf("deleting the old Jira sign-in: %w", err)
			}
		}
		if err := store.Delete(); err != nil {
			return fmt.Errorf("deleting token: %w", err)
		}
		// The company client's secret goes with the token; a re-login of a
		// tied account writes it again.
		if err := oauthclient.NewStore(cfg.WorkspaceDir(), jiraClientVendor, accountID).Delete(); err != nil {
			return fmt.Errorf("deleting the account's Atlassian client: %w", err)
		}
		return database.SetJiraAccountRemoved(accountID)
	})
}

func runJiraLogout(cmd *cobra.Command, _ []string) error {
	cfg, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()

	if _, err := ensureLegacyJiraAccount(cfg, database, jiraCmdLogger(cmd)); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "Warning: legacy account seed failed: %v\n", err)
	}
	accounts, err := database.ListJiraAccounts()
	if err != nil {
		return err
	}
	if len(accounts) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "No Jira site connected.")
		return nil
	}
	if err := removeJiraAccount(cmd.Context(), cfg, database, accounts[0].ID); err != nil {
		return err
	}
	fmt.Fprintln(cmd.OutOrStdout(), "Jira Cloud disconnected. Token removed; synced data kept.")
	printKeptConfluenceSpaces(cmd, database, accounts[0].ID)
	return nil
}

func runJiraAccounts(cmd *cobra.Command, _ []string) error {
	cfg, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()

	// A pre-multi-account install has its account only after the seed runs, so
	// the listing seeds too — otherwise `jira accounts` is the one command that
	// reports "none connected" on a perfectly connected legacy workspace.
	if _, err := ensureLegacyJiraAccount(cfg, database, jiraCmdLogger(cmd)); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "Warning: legacy account seed failed: %v\n", err)
	}
	accounts, err := database.ListJiraAccounts()
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
		return writeJiraAccountsJSON(out, cfg.WorkspaceDir(), accounts, jiraPurgeLeases(cfg, database, time.Now()))
	}
	if len(accounts) == 0 {
		fmt.Fprintln(out, "No Jira sites connected. Run 'watchtower jira add' to connect one.")
		return nil
	}
	fmt.Fprintf(out, "%-4s %-24s %-36s %-8s %-8s %s\n", "ID", "Name", "Site", "Status", "Enabled", "Error")
	for _, a := range accounts {
		enabled := "yes"
		if !a.Enabled {
			enabled = "no"
		}
		fmt.Fprintf(out, "%-4d %-24s %-36s %-8s %-8s %s\n",
			a.ID, truncate(jiraAccountDisplayName(a), 24), truncate(a.SiteURL, 36), a.Status, enabled, truncate(a.Error, 40))
	}
	return nil
}

func runJiraEnable(cmd *cobra.Command, args []string) error {
	return setJiraAccountEnabled(cmd, args[0], true)
}

func runJiraDisable(cmd *cobra.Command, args []string) error {
	return setJiraAccountEnabled(cmd, args[0], false)
}

func setJiraAccountEnabled(cmd *cobra.Command, arg string, enabled bool) error {
	id, err := strconv.ParseInt(arg, 10, 64)
	if err != nil {
		return fmt.Errorf("invalid account id %q: %w", arg, err)
	}
	_, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()
	account, err := database.GetJiraAccount(id)
	if err != nil {
		return err
	}
	if account.Status == "removed" {
		return errJiraAccountRemoved(id)
	}
	if err := database.SetJiraAccountEnabled(id, enabled); err != nil {
		return err
	}
	action := "enabled"
	if !enabled {
		action = "disabled"
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Jira account %d %s.\n", id, action)
	return nil
}

func runJiraRemove(cmd *cobra.Command, args []string) error {
	id, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil {
		return fmt.Errorf("invalid account id %q: %w", args[0], err)
	}
	cfg, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()
	if err := removeJiraAccount(cmd.Context(), cfg, database, id); err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Jira account %d removed. Token deleted; synced data kept.\n", id)
	printKeptConfluenceSpaces(cmd, database, id)
	return nil
}

// printKeptConfluenceSpaces tells the user how to drop the Confluence spaces
// a removed account still owns: remove is non-destructive, the Desktop hides
// removed accounts, and the spaces' documents stay searchable until they are
// unselected. A listing failure only warns — the remove itself succeeded.
func printKeptConfluenceSpaces(cmd *cobra.Command, database *db.DB, accountID int64) {
	srcs, err := database.ListExtSourcesForJiraAccount(providerConfluence, accountID)
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "Warning: listing Confluence spaces: %v\n", err)
		return
	}
	if len(srcs) == 0 {
		return
	}
	keys := make([]string, 0, len(srcs))
	for _, s := range srcs {
		keys = append(keys, s.ContainerKey)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%d Confluence space(s) kept; run `watchtower confluence unselect --account %d %s` to remove them.\n",
		len(srcs), accountID, strings.Join(keys, " "))
}

func runJiraStatus(cmd *cobra.Command, _ []string) error {
	cfg, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()

	out := cmd.OutOrStdout()

	if _, err := ensureLegacyJiraAccount(cfg, database, jiraCmdLogger(cmd)); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "Warning: legacy account seed failed: %v\n", err)
	}
	accounts, err := database.ListJiraAccounts()
	if err != nil {
		return err
	}
	if len(accounts) == 0 {
		fmt.Fprintln(out, "Jira Cloud: not connected")
		fmt.Fprintln(out, "Run 'watchtower jira add' to connect.")
		return nil
	}

	fmt.Fprintf(out, "Jira Cloud: %d account(s) connected\n", len(accounts))
	fmt.Fprintf(out, "Enabled: %v\n", cfg.Jira.Enabled)
	for _, a := range accounts {
		enabled := ""
		if !a.Enabled {
			enabled = ", disabled"
		}
		fmt.Fprintf(out, "  [%d] %s (%s) — %s%s\n", a.ID, jiraAccountDisplayName(a), a.SiteURL, a.Status, enabled)
	}

	boards, _ := database.ListSelectedJiraBoards()
	if len(boards) > 0 {
		names := make([]string, len(boards))
		for i, b := range boards {
			names[i] = b.Name
		}
		fmt.Fprintf(out, "Selected boards: %s\n", strings.Join(names, ", "))
	}

	issueCount, _ := database.GetJiraIssueCount()
	fmt.Fprintf(out, "Issues synced: %d\n", issueCount)

	states, _ := database.GetJiraSyncStates()
	printJiraSyncStates(out, states)

	return nil
}

// printJiraSyncStates renders the per-project sync rows.
//
// Two things were invisible here. A project that has never synced successfully
// printed nothing at all — its last_synced_at is empty, so the line was
// skipped, which reads exactly like "that project is not configured" rather
// than "it has failed every pass since you added it". And the failure itself
// was never shown, so a project that succeeded once and has failed ever since
// showed a stale timestamp with nothing to say it was stale.
//
// The error text is truncated because it can carry a whole HTTP response body
// (see Client.do); the untruncated text is in the daemon log.
func printJiraSyncStates(out io.Writer, states []db.JiraSyncState) {
	for _, s := range states {
		lastSync := s.LastSyncedAt
		if lastSync == "" {
			lastSync = "never"
		}
		fmt.Fprintf(out, "Last sync (%d:%s): %s\n", s.AccountID, s.ProjectKey, lastSync)
		if s.LastError != "" {
			oneLine := strings.Join(strings.Fields(s.LastError), " ")
			fmt.Fprintf(out, "  Last error (%s): %s\n", s.LastErrorAt, truncate(oneLine, 200))
		}
	}
}

func runJiraBoards(cmd *cobra.Command, _ []string) error {
	cfg, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()

	account, err := resolveJiraAccount(database, jiraFlagAccount)
	if err != nil {
		return err
	}
	store := jira.NewTokenStore(cfg.WorkspaceDir(), account.ID)
	if has, err := store.Exists(); err != nil {
		return err
	} else if !has {
		fmt.Fprintln(cmd.OutOrStdout(), "Jira not connected. Run 'watchtower jira add' first.")
		return nil
	}

	// Fetch boards from API and update DB.
	client, err := newJiraClientForAccount(cfg, account)
	if err != nil {
		return err
	}
	if account.CloudID != "" {
		boards, err := client.FetchAllBoards(cmd.Context())
		if err != nil {
			return fmt.Errorf("fetching boards: %w", err)
		}

		for _, b := range boards {
			dbBoard := db.JiraBoard{
				AccountID:  account.ID,
				ID:         b.ID,
				Name:       b.Name,
				ProjectKey: b.Location.ProjectKey,
				BoardType:  b.Type,
				SyncedAt:   "now",
			}
			_ = database.UpsertJiraBoard(dbBoard)
		}
	}

	boards, err := database.GetJiraBoards()
	if err != nil {
		return fmt.Errorf("querying boards: %w", err)
	}

	out := cmd.OutOrStdout()
	if len(boards) == 0 {
		fmt.Fprintln(out, "No boards found.")
		return nil
	}

	fmt.Fprintf(out, "%-5s %-6s %-30s %-12s %-10s %-8s %-8s\n", "Acct", "#", "Name", "Project", "Type", "Issues", "Selected")
	fmt.Fprintf(out, "%-5s %-6s %-30s %-12s %-10s %-8s %-8s\n", "-----", "------", "------------------------------", "------------", "----------", "--------", "--------")
	for _, b := range boards {
		selected := " "
		if b.IsSelected {
			selected = "*"
		}
		fmt.Fprintf(out, "%-5d %-6d %-30s %-12s %-10s %-8d %-8s\n",
			b.AccountID, b.ID, truncate(b.Name, 30), b.ProjectKey, b.BoardType, b.IssueCount, selected)
	}
	return nil
}

func runJiraBoardsSelect(cmd *cobra.Command, args []string) error {
	return setJiraBoardSelection(cmd, args, true)
}

func runJiraBoardsDeselect(cmd *cobra.Command, args []string) error {
	return setJiraBoardSelection(cmd, args, false)
}

func setJiraBoardSelection(cmd *cobra.Command, args []string, selected bool) error {
	_, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()

	account, err := resolveJiraAccount(database, jiraFlagAccount)
	if err != nil {
		return err
	}

	for _, arg := range args {
		id, err := strconv.Atoi(arg)
		if err != nil {
			return fmt.Errorf("invalid board ID %q: %w", arg, err)
		}
		if err := database.SetJiraBoardSelected(account.ID, id, selected); err != nil {
			return fmt.Errorf("updating board %d: %w", id, err)
		}
		action := "selected"
		if !selected {
			action = "deselected"
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Board %d %s.\n", id, action)
	}
	return nil
}

func runJiraUsers(cmd *cobra.Command, _ []string) error {
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
	}
	if err := cfg.ValidateWorkspace(); err != nil {
		return err
	}

	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()

	maps, err := database.GetJiraUserMaps()
	if err != nil {
		return fmt.Errorf("querying user maps: %w", err)
	}

	out := cmd.OutOrStdout()
	if len(maps) == 0 {
		fmt.Fprintln(out, "No Jira user mappings. Run 'watchtower jira sync' first.")
		return nil
	}

	fmt.Fprintf(out, "%-25s %-30s %-15s %-10s %-10s\n", "Jira Name", "Email", "Slack User", "Match", "Confidence")
	fmt.Fprintf(out, "%-25s %-30s %-15s %-10s %-10s\n", "-------------------------", "------------------------------", "---------------", "----------", "----------")
	for _, m := range maps {
		confidence := ""
		if m.MatchConfidence > 0 {
			confidence = fmt.Sprintf("%.0f%%", m.MatchConfidence*100)
		}
		slackUser := m.SlackUserID
		if slackUser == "" {
			slackUser = "-"
		}
		fmt.Fprintf(out, "%-25s %-30s %-15s %-10s %-10s\n",
			truncate(m.DisplayName, 25), truncate(m.Email, 30), slackUser, m.MatchMethod, confidence)
	}
	return nil
}

func runJiraUsersMap(cmd *cobra.Command, args []string) error {
	jiraAccountID := args[0]
	slackUserID := args[1]

	cfg, err := config.Load(flagConfig)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
	}
	if err := cfg.ValidateWorkspace(); err != nil {
		return err
	}

	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()

	resolved, err := mapJiraUserToSlack(database, jiraAccountID, slackUserID)
	if err != nil {
		return err
	}

	fmt.Fprintf(cmd.OutOrStdout(), "Mapped Jira user %s → Slack user %s (manual, confidence=1.0)\n", jiraAccountID, resolved)
	return nil
}

// mapJiraUserToSlack records a manual Jira→Slack mapping, resolving the typed
// Slack id to the users.id it names first.
//
// The argument is whatever an operator read off the Slack UI, which is a bare
// "U0123ABCD" — a form that has matched no column in this database since
// migration 00048 namespaced every Slack id. Stored verbatim it produced a
// mapping that looked right in `jira users` and then propagated onto every one
// of that person's issues on the next upsert, where every reader comparing
// against an external identity saw nothing. An id naming no synced user is
// refused rather than stored.
func mapJiraUserToSlack(database *db.DB, jiraAccountID, slackUserID string) (string, error) {
	resolved, err := database.ResolveSlackUserID(slackUserID)
	if err != nil {
		return "", fmt.Errorf("resolving slack user: %w", err)
	}

	mapping := db.JiraUserMap{
		JiraAccountID:   jiraAccountID,
		SlackUserID:     resolved,
		MatchMethod:     "manual",
		MatchConfidence: 1.0,
		ResolvedAt:      time.Now().UTC().Format(time.RFC3339),
	}
	if err := database.UpsertJiraUserMap(mapping); err != nil {
		return "", fmt.Errorf("upserting user map: %w", err)
	}
	return resolved, nil
}

func runJiraUsersResolve(cmd *cobra.Command, _ []string) error {
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
	}
	if err := cfg.ValidateWorkspace(); err != nil {
		return err
	}

	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()

	mapper := jira.NewUserMapper(nil, database)
	if err := mapper.ResolveAll(cmd.Context(), cfg.Jira.UserMap); err != nil {
		return fmt.Errorf("resolving users: %w", err)
	}

	// Backfill assignee_slack_id on existing issues.
	assignees, reporters, err := database.BackfillJiraSlackIDs()
	if err != nil {
		return fmt.Errorf("backfilling slack IDs: %w", err)
	}

	out := cmd.OutOrStdout()
	if assignees > 0 || reporters > 0 {
		fmt.Fprintf(out, "Re-derived Slack ids on %d assignee and %d reporter rows.\n", assignees, reporters)
	}
	maps, _ := database.GetJiraUserMaps()
	matched := 0
	for _, m := range maps {
		if m.SlackUserID != "" {
			matched++
		}
	}
	fmt.Fprintf(out, "Resolved %d/%d Jira users to Slack.\n", matched, len(maps))
	return nil
}

func runJiraSync(cmd *cobra.Command, _ []string) error {
	cfg, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()

	if _, err := ensureLegacyJiraAccount(cfg, database, jiraCmdLogger(cmd)); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "Warning: legacy account seed failed: %v\n", err)
	}
	account, err := resolveJiraAccount(database, jiraFlagAccount)
	if err != nil {
		return err
	}
	if account.CloudID == "" {
		return fmt.Errorf("jira account %d has no site, run 'watchtower jira login --account %d' first", account.ID, account.ID)
	}

	store := jira.NewTokenStore(cfg.WorkspaceDir(), account.ID)
	if has, err := store.Exists(); err != nil {
		return err
	} else if !has {
		return fmt.Errorf("jira account %d not connected, run 'watchtower jira login --account %d' first", account.ID, account.ID)
	}

	client, err := newJiraClientForAccount(cfg, account)
	if err != nil {
		return err
	}
	mapper := jira.NewUserMapper(client, database)

	// Get selected board IDs.
	boards, err := database.GetJiraSelectedBoards(account.ID)
	if err != nil {
		return fmt.Errorf("getting selected boards: %w", err)
	}

	boardIDs := make([]int, len(boards))
	for i, b := range boards {
		boardIDs[i] = b.ID
	}

	syncer := jira.NewSyncer(client, database, mapper, boardIDs, account.ID)

	out := cmd.OutOrStdout()

	// Wire progress JSON output.
	if jiraSyncFlagProgressJSON {
		start := time.Now()
		syncer.OnProgress = func(p jira.SyncProgress) {
			data, _ := json.Marshal(jiraSyncProgressJSON{
				Pipeline:   "jira-sync",
				Done:       p.Done,
				Total:      p.Total,
				Status:     p.Phase,
				ElapsedSec: time.Since(start).Seconds(),
			})
			fmt.Fprintln(out, string(data))
		}
	}

	// Single-board sync.
	if jiraSyncFlagBoard > 0 {
		if !jiraSyncFlagProgressJSON {
			fmt.Fprintf(out, "Syncing board %d...\n", jiraSyncFlagBoard)
		}
		count, err := syncer.SyncBoard(cmd.Context(), jiraSyncFlagBoard)
		if err != nil {
			if jiraSyncFlagProgressJSON {
				data, _ := json.Marshal(jiraSyncProgressJSON{Pipeline: "jira-sync", Finished: true, Error: err.Error()})
				fmt.Fprintln(out, string(data))
				return nil
			}
			return fmt.Errorf("syncing board: %w", err)
		}
		if jiraSyncFlagProgressJSON {
			data, _ := json.Marshal(jiraSyncProgressJSON{Pipeline: "jira-sync", Done: count, Total: count, Finished: true, ItemsFound: count})
			fmt.Fprintln(out, string(data))
		} else {
			fmt.Fprintf(out, "Synced %d issues.\n", count)
		}
		return nil
	}

	if !jiraSyncFlagProgressJSON {
		fmt.Fprintln(out, "Syncing Jira issues...")
	}

	count, err := syncer.Sync(cmd.Context())
	if err != nil {
		return fmt.Errorf("syncing: %w", err)
	}

	if !jiraSyncFlagProgressJSON {
		fmt.Fprintf(out, "Synced %d Jira issues.\n", count)
	}

	// Resolve users after sync.
	if err := mapper.ResolveAll(cmd.Context(), cfg.Jira.UserMap); err != nil {
		if !jiraSyncFlagProgressJSON {
			fmt.Fprintf(out, "Warning: user mapping failed: %v\n", err)
		}
	}

	// Backfill slack IDs on issues that were synced before user mapping was
	// resolved. The counts belong to `jira users resolve`, whose whole job this
	// is; here it is a tail step, so only a failure is worth a line.
	if _, _, berr := database.BackfillJiraSlackIDs(); berr != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "Warning: backfilling slack IDs failed: %v\n", berr)
	}

	return nil
}

// jiraSyncProgressJSON matches the InsightProgressData format used by other pipelines.
type jiraSyncProgressJSON struct {
	Pipeline   string  `json:"pipeline"`
	Done       int     `json:"done"`
	Total      int     `json:"total"`
	Status     string  `json:"status,omitempty"`
	ElapsedSec float64 `json:"elapsed_sec,omitempty"`
	Finished   bool    `json:"finished"`
	ItemsFound int     `json:"items_found,omitempty"`
	Error      string  `json:"error,omitempty"`
}

// featureToggleRef returns a pointer to a feature toggle field by name.
func featureToggleRef(f *config.JiraFeatureToggles, name string) (*bool, bool) {
	switch name {
	case "my_issues", "my_issues_in_briefing":
		return &f.MyIssuesInBriefing, true
	case "awaiting_input", "awaiting_my_input":
		return &f.AwaitingMyInput, true
	case "track_linking", "track_jira_linking":
		return &f.TrackJiraLinking, true
	case "iteration_progress":
		return &f.IterationProgress, true
	case "epic_progress":
		return &f.EpicProgress, true
	case "without_jira", "without_jira_detection":
		return &f.WithoutJiraDetection, true
	default:
		return nil, false
	}
}

// featureNames is the ordered list of feature toggle short names.
var featureNames = []string{
	"my_issues", "awaiting_input", "track_linking",
	"iteration_progress", "epic_progress", "without_jira",
}

// jiraFeatureConfigKeys maps every feature name this CLI accepts — the short
// spelling and, where it differs, the long one — to the key the toggle is
// written under inside `jira.features`. That key is the field's mapstructure
// tag, which is the only spelling config.Load decodes and the only one the
// two Swift readers of the raw yaml look for.
//
// The accepted names must stay in step with featureToggleRef; the keys must
// stay in step with config.JiraFeatureToggles' mapstructure tags.
// TestJiraFeatureConfigKeys_MatchStructAndToggleRef pins both.
var jiraFeatureConfigKeys = map[string]string{
	"my_issues":              "my_issues_in_briefing",
	"my_issues_in_briefing":  "my_issues_in_briefing",
	"awaiting_input":         "awaiting_my_input",
	"awaiting_my_input":      "awaiting_my_input",
	"track_linking":          "track_jira_linking",
	"track_jira_linking":     "track_jira_linking",
	"iteration_progress":     "iteration_progress",
	"epic_progress":          "epic_progress",
	"without_jira":           "without_jira_detection",
	"without_jira_detection": "without_jira_detection",
}

func runJiraFeatures(cmd *cobra.Command, _ []string) error {
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
	}
	if err := cfg.ValidateWorkspace(); err != nil {
		return err
	}

	// Determine role from DB user profile.
	role := config.DefaultJiraFeaturesRole
	database, err := db.Open(cfg.DBPath())
	if err == nil {
		defer database.Close()
		role = ownerJiraFeaturesRole(database, role)
	}

	features := cfg.Jira.Features
	defaults := config.DefaultJiraFeatures(role)

	jsonFlag, _ := cmd.Flags().GetBool("json")
	if jsonFlag {
		roleDisplay := config.RoleDisplayNames[role]
		if roleDisplay == "" {
			roleDisplay = role
		}
		output := map[string]any{
			"role":         role,
			"role_display": roleDisplay,
			"features":     features,
			"defaults":     defaults,
		}
		data, _ := json.MarshalIndent(output, "", "  ")
		fmt.Fprintln(cmd.OutOrStdout(), string(data))
		return nil
	}

	out := cmd.OutOrStdout()
	roleDisplay := config.RoleDisplayNames[role]
	if roleDisplay == "" {
		roleDisplay = role
	}
	fmt.Fprintf(out, "Role: %s (%s)\n\n", role, roleDisplay)
	fmt.Fprintf(out, "%-22s %-10s %-10s\n", "Feature", "Enabled", "Default")
	fmt.Fprintf(out, "%-22s %-10s %-10s\n", "----------------------", "----------", "----------")

	for _, name := range featureNames {
		ptr, _ := featureToggleRef(&features, name)
		defPtr, _ := featureToggleRef(&defaults, name)
		enabled := "false"
		defVal := "false"
		if ptr != nil && *ptr {
			enabled = "true"
		}
		if defPtr != nil && *defPtr {
			defVal = "true"
		}
		fmt.Fprintf(out, "%-22s %-10s %-10s\n", name, enabled, defVal)
	}
	return nil
}

func runJiraFeaturesEnable(cmd *cobra.Command, args []string) error {
	return setJiraFeatureToggle(cmd, args[0], true)
}

func runJiraFeaturesDisable(cmd *cobra.Command, args []string) error {
	return setJiraFeatureToggle(cmd, args[0], false)
}

// setJiraFeatureToggle writes one toggle as a scalar `jira.features.<key>`
// entry, the same shape setConfigKey uses for every other feature toggle in
// the product. It deliberately does NOT write the whole
// config.JiraFeatureToggles struct: viper serializes through yaml.v3, the
// struct carries no yaml tags, and yaml.v3 therefore falls back to the
// lowercased Go field name — so every toggle the CLI wrote landed as
// `myissuesinbriefing`, which matches no mapstructure tag and read back as
// false forever. Writing one scalar key also leaves every other toggle alone,
// instead of cementing explicit falses read out of an all-false struct.
func setJiraFeatureToggle(cmd *cobra.Command, name string, value bool) error {
	key, ok := jiraFeatureConfigKeys[name]
	if !ok {
		return fmt.Errorf("unknown feature %q; valid: %s", name, strings.Join(featureNames, ", "))
	}

	if err := setConfigKey(flagConfig, "jira.features."+key, value); err != nil {
		return fmt.Errorf("saving config: %w", err)
	}

	action := "enabled"
	if !value {
		action = "disabled"
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Feature %q %s.\n", name, action)
	return nil
}

func runJiraFeaturesReset(cmd *cobra.Command, _ []string) error {
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
	}
	if err := cfg.ValidateWorkspace(); err != nil {
		return err
	}

	role := config.DefaultJiraFeaturesRole
	database, err := db.Open(cfg.DBPath())
	if err == nil {
		defer database.Close()
		role = ownerJiraFeaturesRole(database, role)
	}

	defaults := config.DefaultJiraFeatures(role)

	// One scalar key per toggle in a single write, for the reason setJiraFeatureToggle
	// documents: the struct has no yaml tags, so writing it produces keys no
	// reader can see.
	if err := config.WithWriteLock(flagConfig, func(lk *config.WriteLock) error {
		v, err := readConfigForWrite(flagConfig)
		if err != nil {
			return err
		}
		for _, name := range featureNames {
			ptr, _ := featureToggleRef(&defaults, name)
			v.Set("jira.features."+jiraFeatureConfigKeys[name], ptr != nil && *ptr)
		}
		return writeConfigAtomic(lk, v, flagConfig)
	}); err != nil {
		return fmt.Errorf("saving config: %w", err)
	}

	roleDisplay := config.RoleDisplayNames[role]
	if roleDisplay == "" {
		roleDisplay = role
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Feature toggles reset to %s (%s) defaults.\n", role, roleDisplay)
	return nil
}

func runJiraBoardsAnalyze(cmd *cobra.Command, args []string) error {
	cfg, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()

	account, err := resolveJiraAccount(database, jiraFlagAccount)
	if err != nil {
		return err
	}
	if account.CloudID == "" {
		return fmt.Errorf("jira account %d has no site, run 'watchtower jira login --account %d' first", account.ID, account.ID)
	}
	store := jira.NewTokenStore(cfg.WorkspaceDir(), account.ID)
	if has, err := store.Exists(); err != nil {
		return err
	} else if !has {
		return fmt.Errorf("jira account %d not connected, run 'watchtower jira login --account %d' first", account.ID, account.ID)
	}

	client, err := newJiraClientForAccount(cfg, account)
	if err != nil {
		return err
	}

	if err := applyProviderOverride(cfg); err != nil {
		return err
	}
	aiProvider := newAIClient(cfg, cfg.DBPath())
	defer cancelAIChildOnSignal(cmd)()

	analyzer := jira.NewBoardAnalyzer(client, database, aiProvider, account.ID)
	analyzer.SetLanguage(cfg.Digest.Language)

	force, _ := cmd.Flags().GetBool("force")
	autoRefresh, _ := cmd.Flags().GetBool("auto")
	out := cmd.OutOrStdout()

	runID, _ := database.CreatePipelineRun("jira-boards", "cli", "auto")

	var analyzeErr error
	analyzed := 0

	// --auto mode: check for changed configs and re-analyze with cooldown.
	if autoRefresh {
		results, err := analyzer.CheckAndRefreshProfiles(cmd.Context(), true)
		if err != nil {
			analyzeErr = fmt.Errorf("auto-refresh: %w", err)
		} else {
			for _, r := range results {
				if r.Refreshed {
					fmt.Fprintf(out, "Refreshed board %d (%s)\n", r.BoardID, r.BoardName)
					analyzed++
				} else if r.Skipped {
					fmt.Fprintf(out, "Skipped board %d (%s): cooldown not elapsed\n", r.BoardID, r.BoardName)
				} else if r.Error != nil {
					fmt.Fprintf(out, "Warning: board %d (%s): %v\n", r.BoardID, r.BoardName, r.Error)
				}
			}
			if analyzed == 0 && len(results) == 0 {
				fmt.Fprintln(out, "No boards need re-analysis.")
			} else {
				fmt.Fprintf(out, "Auto-refreshed %d board(s).\n", analyzed)
			}
		}
	} else if len(args) > 0 {
		// Analyze specific boards.
		for _, arg := range args {
			boardID, err := strconv.Atoi(arg)
			if err != nil {
				analyzeErr = fmt.Errorf("invalid board ID %q: %w", arg, err)
				break
			}
			board, err := database.GetJiraBoardProfile(account.ID, boardID)
			if err != nil {
				analyzeErr = fmt.Errorf("getting board %d: %w", boardID, err)
				break
			}
			if board == nil {
				analyzeErr = fmt.Errorf("board %d not found", boardID)
				break
			}
			if force {
				board.ConfigHash = ""
			}
			profile, err := analyzer.AnalyzeBoard(cmd.Context(), *board)
			if err != nil {
				analyzeErr = fmt.Errorf("analyzing board %d: %w", boardID, err)
				break
			}
			analyzed++
			fmt.Fprintf(out, "Board %d (%s): %s\n", boardID, board.Name, profile.WorkflowSummary)
		}
	} else {
		// Analyze all selected boards.
		if force {
			boards, err := database.GetJiraSelectedBoards(account.ID)
			if err != nil {
				analyzeErr = fmt.Errorf("getting selected boards: %w", err)
			} else {
				for _, b := range boards {
					full, err := database.GetJiraBoardProfile(account.ID, b.ID)
					if err != nil || full == nil {
						full = &b
					}
					full.ConfigHash = ""
					profile, err := analyzer.AnalyzeBoard(cmd.Context(), *full)
					if err != nil {
						fmt.Fprintf(out, "Warning: failed to analyze board %d (%s): %v\n", b.ID, b.Name, err)
						continue
					}
					analyzed++
					fmt.Fprintf(out, "Board %d (%s): %s\n", b.ID, b.Name, profile.WorkflowSummary)
				}
			}
		} else {
			count, err := analyzer.AnalyzeAllSelected(cmd.Context())
			if err != nil {
				analyzeErr = fmt.Errorf("analyzing boards: %w", err)
			} else {
				analyzed = count
				fmt.Fprintf(out, "Analyzed %d boards.\n", count)
			}
		}
	}

	// Record pipeline run with accumulated usage.
	if runID > 0 {
		errMsg := ""
		if analyzeErr != nil {
			errMsg = logredact.Full(analyzeErr)
		}
		inTok, outTok, totalAPI := analyzer.AccumulatedUsage()
		_ = database.CompletePipelineRun(runID, analyzed, inTok, outTok, 0, totalAPI, nil, nil, errMsg)
	}

	return analyzeErr
}

func runJiraBoardsOverride(cmd *cobra.Command, args []string) error {
	boardID, err := strconv.Atoi(args[0])
	if err != nil {
		return fmt.Errorf("invalid board ID %q: %w", args[0], err)
	}

	_, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()

	account, err := resolveJiraAccount(database, jiraFlagAccount)
	if err != nil {
		return err
	}

	staleFlag, _ := cmd.Flags().GetString("stale")
	terminalFlag, _ := cmd.Flags().GetString("terminal")
	phaseFlag, _ := cmd.Flags().GetString("phase")

	if staleFlag == "" && terminalFlag == "" && phaseFlag == "" {
		return fmt.Errorf("at least one of --stale, --terminal, or --phase is required")
	}

	// Read existing overrides and merge new values on top.
	board, err := database.GetJiraBoardProfile(account.ID, boardID)
	if err != nil {
		return fmt.Errorf("getting board %d: %w", boardID, err)
	}

	var overrides jira.UserOverrides
	if board != nil && board.UserOverridesJSON != "" {
		if err := json.Unmarshal([]byte(board.UserOverridesJSON), &overrides); err != nil {
			return fmt.Errorf("parsing existing overrides for board %d: %w", boardID, err)
		}
	}

	if staleFlag != "" {
		if overrides.StaleThresholds == nil {
			overrides.StaleThresholds = make(map[string]int)
		}
		for part := range strings.SplitSeq(staleFlag, ",") {
			kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
			if len(kv) != 2 {
				return fmt.Errorf("invalid stale threshold format: %q (expected 'Name=days')", part)
			}
			days, err := strconv.Atoi(strings.TrimSpace(kv[1]))
			if err != nil {
				return fmt.Errorf("invalid days value %q: %w", kv[1], err)
			}
			overrides.StaleThresholds[strings.TrimSpace(kv[0])] = days
		}
	}

	if terminalFlag != "" {
		if overrides.TerminalStages == nil {
			overrides.TerminalStages = make(map[string]bool)
		}
		for part := range strings.SplitSeq(terminalFlag, ",") {
			kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
			if len(kv) != 2 {
				return fmt.Errorf("invalid terminal format: %q (expected 'StageName=true|false')", part)
			}
			val := strings.TrimSpace(kv[1]) == "true"
			overrides.TerminalStages[strings.TrimSpace(kv[0])] = val
		}
	}

	validPhases := map[string]bool{"backlog": true, "active_work": true, "review": true, "testing": true, "done": true, "other": true}
	if phaseFlag != "" {
		if overrides.PhaseOverrides == nil {
			overrides.PhaseOverrides = make(map[string]string)
		}
		for part := range strings.SplitSeq(phaseFlag, ",") {
			kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
			if len(kv) != 2 {
				return fmt.Errorf("invalid phase format: %q (expected 'StatusName=phase')", part)
			}
			phase := strings.TrimSpace(kv[1])
			if !validPhases[phase] {
				return fmt.Errorf("invalid phase %q; must be one of: backlog, active_work, review, testing, done, other", phase)
			}
			overrides.PhaseOverrides[strings.TrimSpace(kv[0])] = phase
		}
	}
	overridesJSON, err := json.Marshal(overrides)
	if err != nil {
		return fmt.Errorf("marshaling overrides: %w", err)
	}

	if err := database.UpdateJiraBoardUserOverrides(account.ID, boardID, string(overridesJSON)); err != nil {
		return fmt.Errorf("updating overrides: %w", err)
	}

	fmt.Fprintf(cmd.OutOrStdout(), "Board %d overrides updated.\n", boardID)
	return nil
}

// ---------------------------------------------------------------------------
// jira fields commands
// ---------------------------------------------------------------------------

func runJiraFields(cmd *cobra.Command, _ []string) error {
	_, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()

	account, err := resolveJiraAccount(database, jiraFlagAccount)
	if err != nil {
		return err
	}

	usefulOnly, _ := cmd.Flags().GetBool("useful")
	asJSON, _ := cmd.Flags().GetBool("json")
	out := cmd.OutOrStdout()

	var fields []db.JiraCustomField
	if usefulOnly {
		fields, err = database.GetUsefulJiraCustomFields(account.ID)
	} else {
		fields, err = database.GetJiraCustomFields(account.ID)
	}
	if err != nil {
		return fmt.Errorf("fetching custom fields: %w", err)
	}

	if len(fields) == 0 {
		fmt.Fprintln(out, "No custom fields discovered yet. Run 'watchtower jira fields discover' first.")
		return nil
	}

	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(fields)
	}

	// Group by usage_hint for display.
	grouped := make(map[string][]db.JiraCustomField)
	var order []string
	for _, f := range fields {
		hint := f.UsageHint
		if hint == "" {
			hint = "(unclassified)"
		}
		if _, ok := grouped[hint]; !ok {
			order = append(order, hint)
		}
		grouped[hint] = append(grouped[hint], f)
	}

	fmt.Fprintf(out, "Custom Fields (%d total)\n\n", len(fields))
	fmt.Fprintf(out, "%-22s %-30s %-14s %-7s %s\n", "ID", "Name", "Type", "Useful", "Hint")
	fmt.Fprintln(out, strings.Repeat("-", 90))

	for _, hint := range order {
		for _, f := range grouped[hint] {
			useful := "no"
			if f.IsUseful {
				useful = "yes"
			}
			name := f.Name
			if len(name) > 28 {
				name = name[:25] + "..."
			}
			fmt.Fprintf(out, "%-22s %-30s %-14s %-7s %s\n",
				f.ID, name, f.FieldType, useful, f.UsageHint)
		}
	}
	return nil
}

func runJiraFieldsDiscover(cmd *cobra.Command, _ []string) error {
	cfg, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()

	account, err := resolveJiraAccount(database, jiraFlagAccount)
	if err != nil {
		return err
	}
	if account.CloudID == "" {
		return fmt.Errorf("jira account %d has no site, run 'watchtower jira login --account %d' first", account.ID, account.ID)
	}
	store := jira.NewTokenStore(cfg.WorkspaceDir(), account.ID)
	if has, err := store.Exists(); err != nil {
		return err
	} else if !has {
		return fmt.Errorf("jira account %d not connected, run 'watchtower jira login --account %d' first", account.ID, account.ID)
	}

	client, err := newJiraClientForAccount(cfg, account)
	if err != nil {
		return err
	}

	if err := applyProviderOverride(cfg); err != nil {
		return err
	}
	aiProvider := newAIClient(cfg, cfg.DBPath())
	defer cancelAIChildOnSignal(cmd)()

	out := cmd.OutOrStdout()
	fmt.Fprintln(out, "Discovering custom fields from Jira API...")

	fd := jira.NewFieldDiscovery(client, database, aiProvider, account.ID)
	if err := fd.DiscoverAndClassify(cmd.Context()); err != nil {
		return fmt.Errorf("field discovery: %w", err)
	}

	// Report results.
	all, _ := database.GetJiraCustomFields(account.ID)
	useful, _ := database.GetUsefulJiraCustomFields(account.ID)
	fmt.Fprintf(out, "Discovered %d custom fields, %d classified as useful.\n", len(all), len(useful))
	fmt.Fprintln(out, "Run 'watchtower jira fields' to see the full list.")
	return nil
}

func runJiraFieldsMap(cmd *cobra.Command, args []string) error {
	boardID, err := strconv.Atoi(args[0])
	if err != nil {
		return fmt.Errorf("invalid board ID %q: %w", args[0], err)
	}

	cfg, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()

	account, err := resolveJiraAccount(database, jiraFlagAccount)
	if err != nil {
		return err
	}
	if account.CloudID == "" {
		return fmt.Errorf("jira account %d has no site, run 'watchtower jira login --account %d' first", account.ID, account.ID)
	}
	store := jira.NewTokenStore(cfg.WorkspaceDir(), account.ID)
	if has, err := store.Exists(); err != nil {
		return err
	} else if !has {
		return fmt.Errorf("jira account %d not connected, run 'watchtower jira login --account %d' first", account.ID, account.ID)
	}

	force, _ := cmd.Flags().GetBool("force")
	out := cmd.OutOrStdout()

	// If mapping exists and not forcing, just show it.
	if !force {
		existing, err := database.GetJiraBoardFieldMap(account.ID, boardID)
		if err == nil && len(existing) > 0 {
			fmt.Fprintf(out, "Field mapping for board %d (%d fields):\n\n", boardID, len(existing))
			fmt.Fprintf(out, "%-22s %-20s\n", "Field ID", "Role")
			fmt.Fprintln(out, strings.Repeat("-", 44))
			for _, m := range existing {
				fmt.Fprintf(out, "%-22s %-20s\n", m.FieldID, m.Role)
			}
			fmt.Fprintln(out, "\nUse --force to regenerate.")
			return nil
		}
	}

	// Need to generate — create client + AI provider.
	client, err := newJiraClientForAccount(cfg, account)
	if err != nil {
		return err
	}

	if err := applyProviderOverride(cfg); err != nil {
		return err
	}
	aiProvider := newAIClient(cfg, cfg.DBPath())
	defer cancelAIChildOnSignal(cmd)()

	fd := jira.NewFieldDiscovery(client, database, aiProvider, account.ID)

	board, err := database.GetJiraBoardProfile(account.ID, boardID)
	if err != nil {
		return fmt.Errorf("fetching board: %w", err)
	}
	if board == nil {
		return fmt.Errorf("board %d not found, run 'watchtower jira boards' first", boardID)
	}

	fmt.Fprintf(out, "Generating field mapping for board %d (%s)...\n", board.ID, board.Name)
	mappings, err := fd.MapFieldsForBoard(cmd.Context(), *board)
	if err != nil {
		return fmt.Errorf("field mapping: %w", err)
	}

	if len(mappings) == 0 {
		fmt.Fprintln(out, "No useful custom fields found for this board.")
		return nil
	}

	fmt.Fprintf(out, "\nField mapping for board %d (%d fields):\n\n", boardID, len(mappings))
	fmt.Fprintf(out, "%-22s %-20s\n", "Field ID", "Role")
	fmt.Fprintln(out, strings.Repeat("-", 44))
	for _, m := range mappings {
		fmt.Fprintf(out, "%-22s %-20s\n", m.FieldID, m.Role)
	}
	return nil
}

// truncate shortens a string to maxLen, appending "..." if needed.
func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	if maxLen <= 3 {
		return s[:maxLen]
	}
	return s[:maxLen-3] + "..."
}

// ownerJiraFeaturesRole is the owner profile's role when one is set, else
// fallback. No owner or no profile is not an error here: picking Jira feature
// defaults does not need to know who the owner is.
func ownerJiraFeaturesRole(database *db.DB, fallback string) string {
	owner, err := database.ResolveOwner()
	if err != nil {
		return fallback
	}
	if profile, _ := database.GetOwnerProfile(owner); profile != nil && profile.Role != "" {
		return profile.Role
	}
	return fallback
}

// saveJiraToken saves token to store, with beforeSave (when not nil) run
// first — the tied account's client record — and undone when the save
// fails. The caller holds the token lock.
func saveJiraToken(store *jira.TokenStore, token *jira.OAuthToken, beforeSave func() (undo func(), err error)) error {
	undo := func() {}
	if beforeSave != nil {
		var err error
		if undo, err = beforeSave(); err != nil {
			return fmt.Errorf("saving the account's Atlassian client: %w", err)
		}
	}
	if err := store.Save(token); err != nil {
		undo()
		return fmt.Errorf("saving token: %w", err)
	}
	return nil
}
