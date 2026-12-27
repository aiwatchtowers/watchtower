package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strconv"
	"time"

	"watchtower/internal/auth"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/oauthpage"
	"watchtower/internal/purge"
	"watchtower/internal/secretstore"
	"watchtower/internal/slackauth"
	"watchtower/internal/slackmode"

	watchtowerslack "watchtower/internal/slack"
	"watchtower/internal/slackconnect"

	slackgo "github.com/slack-go/slack"
	"github.com/spf13/cobra"
)

var slackCmd = &cobra.Command{
	Use:   "slack",
	Short: "Slack workspace integration (multiple workspaces supported)",
}

var slackAddCmd = &cobra.Command{
	Use:   "add",
	Short: "Connect a new Slack workspace via OAuth",
	Long: "Runs a browser-based OAuth flow, creates a new slack_accounts row, and\n" +
		"records the resolved team info. Each connected workspace syncs independently.",
	RunE: runSlackAdd,
}

var slackLoginCmd = &cobra.Command{
	Use:   "login",
	Short: "Re-consent (re-authorize) a connected Slack workspace",
	Long: "Runs the OAuth flow again for an existing account and overwrites its token.\n\n" +
		"Without --account, operates on account #1 — the implicit account every\n" +
		"single-account install already has, created on first use if it doesn't exist yet.",
	RunE: runSlackLogin,
}

var slackAccountsCmd = &cobra.Command{
	Use:   "accounts",
	Short: "List connected Slack workspaces",
	RunE:  runSlackAccounts,
}

var slackEnableCmd = &cobra.Command{
	Use:   "enable <account-id>",
	Short: "Resume syncing a Slack workspace",
	Args:  cobra.ExactArgs(1),
	RunE:  runSlackEnable,
}

var slackDisableCmd = &cobra.Command{
	Use:   "disable <account-id>",
	Short: "Pause syncing a Slack workspace (keeps its data)",
	Args:  cobra.ExactArgs(1),
	RunE:  runSlackDisable,
}

var slackRemoveCmd = &cobra.Command{
	Use:   "remove <account-id>",
	Short: "Disconnect a Slack workspace (revokes its token; synced data kept for now)",
	Long: "Revokes the account's token at Slack, deletes its stored OAuth token and\n" +
		"marks it removed so it stops syncing. Its synced messages, channels, digests,\n" +
		"tracks, situations, and memory are kept by the remove itself; with account\n" +
		"data deletion on they are deleted after its notice (72 hours unless your\n" +
		"organization sets another) from Watchtower's next pass, unless the workspace\n" +
		"is added again.",
	Args: cobra.ExactArgs(1),
	RunE: runSlackRemove,
}

func init() {
	slackLoginCmd.Flags().Bool("no-open", false, "print the authorize URL instead of opening a browser")
	slackLoginCmd.Flags().Bool("app-return", false, "bring the Watchtower app back to the front when done")
	slackLoginCmd.Flags().Int64("account", 0, "existing account id to re-consent (default: account #1, created if it doesn't exist)")

	slackAccountsCmd.Flags().Bool("json", false, "print the accounts as one JSON document")

	slackAddCmd.Flags().String("label", "", "display name for this workspace")
	slackAddCmd.Flags().Bool("no-open", false, "print the authorize URL instead of opening a browser")
	slackAddCmd.Flags().Bool("app-return", false, "bring the Watchtower app back to the front when done")

	slackCmd.AddCommand(slackAddCmd)
	slackCmd.AddCommand(slackLoginCmd)
	slackCmd.AddCommand(slackAccountsCmd)
	slackCmd.AddCommand(slackEnableCmd)
	slackCmd.AddCommand(slackDisableCmd)
	slackCmd.AddCommand(slackRemoveCmd)
	rootCmd.AddCommand(slackCmd)
}

// newSlackClientForToken builds a Slack API client from a raw access token.
// It is a package var seam so tests can point identity resolution at an
// httptest server instead of the live Slack API.
var newSlackClientForToken = func(token string) *watchtowerslack.Client {
	return watchtowerslack.NewClient(token)
}

// slackIdentity is the workspace + owner identity resolved from a Slack token.
type slackIdentity struct {
	TeamID     string
	TeamName   string
	TeamDomain string
	UserID     string
}

// resolveSlackIdentity identifies the token's workspace and owner via auth.test
// (required — also validates the token) plus team.info (best-effort — supplies
// the human-readable name/domain). A team.info failure is non-fatal: name and
// domain are cosmetic and fill in on the next successful call.
func resolveSlackIdentity(ctx context.Context, accessToken string) (slackIdentity, error) {
	client := newSlackClientForToken(accessToken)
	authResp, err := client.AuthTest(ctx)
	if err != nil {
		return slackIdentity{}, fmt.Errorf("auth.test: %w", err)
	}
	id := slackIdentity{TeamID: authResp.TeamID, UserID: authResp.UserID}
	if info, infoErr := client.GetTeamInfo(ctx); infoErr == nil && info != nil {
		id.TeamName = info.Name
		id.TeamDomain = info.Domain
		if info.ID != "" {
			id.TeamID = info.ID
		}
	}
	return id, nil
}

// connectSlackAccount records a freshly-obtained access token onto account row
// id: resolves its Slack identity, writes the namespaced current_user_id +
// team info onto the row, saves the account's token, and clears any
// prior auth-error state. When isNewRow is true, any failure rolls the row
// back (soft delete) so a failed connect never leaves an un-loginable ghost
// account — mirrors createEmailAccountWithCredentials. Returns the resolved
// identity on success.
//
// clientID is the Slack app the sign-in went through; it goes into the token
// file and onto the row (the saved token first, A6). An empty one writes
// nothing, so it never blanks a recorded id.
//
// A sign-in into another team than the one the account's data belongs to is
// refused before anything is written (checkSlackLoginTeam, #915), and a
// sign-in that brings a moved account back to its home team rewinds its
// search watermark first (rewindMovedSlackAccount).
func connectSlackAccount(ctx context.Context, cfg *config.Config, database *db.DB, id int64, grant *auth.OAuthResult, isNewRow bool, clientID string, warnOut io.Writer) (slackIdentity, error) {
	identity, err := resolveSlackIdentity(ctx, grant.AccessToken)
	if err != nil {
		if isNewRow {
			rollbackSlackAccount(database, id, warnOut)
		}
		return slackIdentity{}, fmt.Errorf("resolving slack identity: %w", err)
	}
	if err := signInSlackAccount(ctx, cfg, database, id, grant, identity, isNewRow, clientID, warnOut); err != nil {
		return slackIdentity{}, err
	}
	return identity, nil
}

// signInSlackAccount is connectSlackAccount once the grant's identity is
// known: every check and write after the identity call.
func signInSlackAccount(ctx context.Context, cfg *config.Config, database *db.DB, id int64, grant *auth.OAuthResult, identity slackIdentity, isNewRow bool, clientID string, warnOut io.Writer) error {
	accessToken := grant.AccessToken
	moved, err := checkSlackLoginTeam(database, id, identity, isNewRow)
	if err != nil {
		if isNewRow {
			rollbackSlackAccount(database, id, warnOut)
		}
		return err
	}
	// Before the lock wait; checked again under the lock below, since then.
	since, err := refuseLoginDuringPurge(database, "slack", id)
	if err != nil {
		return err
	}
	store := watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id)
	if !isNewRow {
		// Before the lock wait; checked again under the lock below.
		if err := refuseSlackBuiltinSignIn(database, store, id, clientID); err != nil {
			return err
		}
	}

	// Every write — the watermark rewind, the connection, the saved token and
	// the row's client id — runs under the account's token lock after the
	// locked refusal, so a refused sign-in changes nothing and a refresh or
	// repair in another process (slackauth.LoadFresh) never sees the token
	// without its client id.
	namespacedUser := watchtowerslack.Namespace(id, identity.UserID)
	err = withSlackTokenLock(ctx, store, func() error {
		if !isNewRow {
			// A connect flow may have moved the account to a company app since.
			if err := refuseSlackBuiltinSignIn(database, store, id, clientID); err != nil {
				return err
			}
		}
		// Right before the first write (#2521): a purge that started since
		// the check above — even one that ran to its end while this login
		// waited — refuses it before it writes anything (a newer login's
		// token stays); one that starts after this refuses the ok below.
		checkedAt, err := refuseLoginDuringPurgeSince(database, "slack", id, since)
		if err != nil {
			return err
		}
		// First of the writes, so a failure leaves the row moved and the
		// next sign-in tries again; once the row is home, nothing would.
		if moved {
			if err := rewindMovedSlackAccountOrWarn(database, id, warnOut); err != nil {
				return err
			}
		}
		if err := database.UpdateSlackAccountConnection(id, identity.TeamID, identity.TeamName, identity.TeamDomain, namespacedUser); err != nil {
			return fmt.Errorf("recording connection: %w", err)
		}
		if err := store.Save(&watchtowerslack.Token{
			AccessToken: accessToken,
			TeamID:      identity.TeamID,
			TeamName:    identity.TeamName,
			UserID:      identity.UserID,
			Scope:       grant.Scope,
			ClientID:    clientID,
		}); err != nil {
			return fmt.Errorf("saving token: %w", err)
		}
		if err := recordSlackClientID(database, id, clientID); err != nil {
			if isNewRow {
				// The token was saved for this row only: a rolled-back row keeps no token.
				if delErr := store.Delete(); delErr != nil {
					err = errors.Join(err, fmt.Errorf("removing the token of rolled-back slack account %d: %w", id, delErr))
				}
			}
			return err
		}
		// Last, still under the lock: a purge that started since the check
		// above refuses it (#2521). Its token delete may already have run
		// (it precedes FinishAccountPurge), so the refused login deletes the
		// file it saved — its own, as it has held the lock since.
		if err := recordLoginOK(database, "slack", id, checkedAt); err != nil {
			// A new row is rolled back below: it keeps no token either.
			if errors.Is(err, errLoginDuringPurge) || isNewRow {
				if delErr := store.Delete(); delErr != nil {
					err = errors.Join(err, fmt.Errorf("removing the token of slack account %d: %w", id, delErr))
				}
			}
			// Any other failure fails the sign-in: without the ok's
			// access_ok_at a due purge could still start.
			return err
		}
		return nil
	})
	if err != nil {
		if isNewRow {
			rollbackSlackAccount(database, id, warnOut)
		}
		return err
	}
	// A17: other rows still without a client id get one at every connect.
	if _, err := slackmode.BackfillClientIDs(database); err != nil {
		fmt.Fprintf(warnOut, "warning: %v\n", err)
	}
	warnSlackSendScope(grant.Scope, warnOut)
	return nil
}

// warnSlackSendScope warns on warn when a grant's recorded scope lacks the
// send scope. Signing in again will not change this: the Slack app (or the
// workspace admin) does not allow the send permission yet.
func warnSlackSendScope(scope string, warn io.Writer) {
	if scope != "" && !(&watchtowerslack.Token{Scope: scope}).HasScope(watchtowerslack.SendScope) {
		fmt.Fprintf(warn, "warning: Slack did not grant %s, so sending from the assistant will not work for this "+
			"workspace; the Slack app's user scopes (or the workspace admin) must allow it first\n", watchtowerslack.SendScope)
	}
}

// refuseSlackBuiltinSignIn is slackBuiltinSignInRefusal on account id: a
// sign-in through the build's app (`auth login`, `slack login` on its
// builtin route) never replaces a company app's token, whichever row it
// resolved to (review verify rounds 1–2). The saved token's non-empty
// client_id wins over the row's — a connect that saved its token and stopped
// before the row update left the row naming the old app (A6, the recovery
// contract of slackauth.LoadFresh). An unreadable token falls back to the row;
// a store that is not available now refuses, since nothing can be saved.
func refuseSlackBuiltinSignIn(database *db.DB, store *watchtowerslack.TokenStore, id int64, clientID string) error {
	acct, err := database.GetSlackAccount(id)
	if err != nil {
		return err
	}
	tok, err := store.Load()
	if errors.Is(err, secretstore.ErrUnavailable) {
		return err
	}
	if err == nil && tok != nil && tok.ClientID != "" {
		acct.ClientID = tok.ClientID
	}
	return slackBuiltinSignInRefusal(acct, clientID)
}

// recordSlackClientID writes clientID onto account id's row in one statement
// (db.SetSlackAccountClientID: the App ID stays for the same app and is
// dropped for another one). An empty id writes nothing, so it never blanks a
// recorded one.
func recordSlackClientID(database *db.DB, id int64, clientID string) error {
	if clientID == "" {
		return nil
	}
	if err := database.SetSlackAccountClientID(id, clientID); err != nil {
		return fmt.Errorf("recording client id: %w", err)
	}
	return nil
}

// slackTokenRefresher builds the refresher every token read uses; a test
// seam.
var slackTokenRefresher = slackauth.DefaultRefresher

// loadSlackToken reads account id's token through slackauth.LoadFresh, so a
// rotated token is refreshed first when it is due. A missing file is
// (nil, nil).
func loadSlackToken(ctx context.Context, cfg *config.Config, database *db.DB, id int64) (*watchtowerslack.Token, error) {
	return slackauth.LoadFresh(ctx, cfg.WorkspaceDir(), database, id, slackTokenRefresher(), time.Now)
}

// withSlackTokenLock runs fn under the account's cross-process token lock
// (TokenStore.Lock): every write or delete of an account's saved token does, so
// it never interleaves with a refresh (slackauth.LoadFresh).
func withSlackTokenLock(ctx context.Context, store *watchtowerslack.TokenStore, fn func() error) error {
	unlock, err := lockSignIn(ctx, store.Lock)
	if err != nil {
		return err
	}
	defer unlock()
	return fn()
}

// checkSlackLoginTeam decides whether a sign-in as identity may be recorded
// on account id. It refuses a team other than the home team of the account's
// stored data (db.SlackAccountHomeTeam) — re-consenting with it would mix two
// teams under one "<id>:" namespace — and, for a row a command just created
// (`slack add`), a team another live account already holds. An account with
// no team yet accepts any team. moved reports that the row had been moved to
// another team (a Re-login before #915) and this sign-in brings it home.
func checkSlackLoginTeam(database *db.DB, id int64, identity slackIdentity, isNewRow bool) (moved bool, err error) {
	acct, err := database.GetSlackAccount(id)
	if err != nil {
		return false, err
	}
	home, err := database.SlackAccountHomeTeam(acct)
	if err != nil {
		return false, err
	}
	if home.Conflicts(identity.TeamID) {
		return false, slackOtherTeamError(identity, home)
	}
	if isNewRow {
		return false, refuseDuplicateSlackTeam(database, id, identity)
	}
	return acct.TeamID != "" && acct.TeamID != identity.TeamID, nil
}

// slackOtherTeamError is checkSlackLoginTeam's refusal, actionable part first
// and short: the Desktop shows only the first 200 characters of stderr under
// "Re-login failed".
func slackOtherTeamError(identity slackIdentity, home db.SlackHomeTeam) error {
	got := identity.TeamName
	if got == "" {
		got = identity.TeamID
	}
	return &slackTeamMismatchError{msg: fmt.Sprintf("sign in to %q, this account's Slack workspace (you chose %q); "+
		"to also connect the one you chose, use Add Slack Workspace (`watchtower slack add`)", home.DisplayName(), got)}
}

// refuseDuplicateSlackTeam refuses a new account for a team another visible
// account already holds: both would sync the same team. A hidden row
// (removed or purged, slackRowHidden) is skipped: a refusal never names a
// row the Connections list does not show. It
// compares home teams, so the other team a moved account #1 was signed in to
// can still be added.
func refuseDuplicateSlackTeam(database *db.DB, id int64, identity slackIdentity) error {
	accounts, err := database.ListSlackAccounts()
	if err != nil {
		return err
	}
	for _, a := range accounts {
		if a.ID == id || slackRowHidden(a.Status) {
			continue
		}
		home, err := database.SlackAccountHomeTeam(a)
		if err != nil {
			return err
		}
		if home.ID != "" && home.ID == identity.TeamID {
			return fmt.Errorf("slack workspace %q is already connected as account %d; use Re-login on it instead",
				home.DisplayName(), a.ID)
		}
	}
	return nil
}

// rewindMovedSlackAccountOrWarn rewinds a moved account's search
// (rewindMovedSlackAccount) and warns on warnOut when the missed days may
// stay missing.
func rewindMovedSlackAccountOrWarn(database *db.DB, id int64, warnOut io.Writer) error {
	covered, err := rewindMovedSlackAccount(database, id)
	if err != nil {
		return fmt.Errorf("rewinding the search of slack account %d: %w", id, err)
	}
	if !covered {
		// Nothing to rewind to (rewindMovedSlackAccount): the days the
		// other team's searches passed over may stay missing.
		fmt.Fprintf(warnOut, "warning: slack account %d is back on its workspace, but the next sync may not fetch "+
			"the days it missed; fetch them with `watchtower slack backfill --account %d --from YYYY-MM-DD --to YYYY-MM-DD`\n", id, id)
	}
	return nil
}

// rewindMovedSlackAccount moves a repaired account's search watermark back to
// the day of its newest stored message when that is earlier, so the next
// search sync fetches the days the wrong team's empty searches marked as done.
// The search window clamps a gap over 30 days and records it on the account.
// An account with no stored message or no watermark is left as it is.
// covered reports that the next sync searches the missed days: the watermark
// moved back, it already sits before the newest message, or there is none (a
// first sync). It is false when there is nothing to rewind to — no stored
// message, or the newest one on the watermark's own day (possibly the other
// team's, stored under the account after its move).
func rewindMovedSlackAccount(database *db.DB, id int64) (covered bool, err error) {
	current, err := database.GetSlackAccountSearchWatermark(id)
	if err != nil {
		return false, err
	}
	if current == "" {
		return true, nil
	}
	newest, ok, err := database.LatestSlackMessageTime(id)
	if err != nil || !ok {
		return false, err
	}
	switch day := newest.Format("2006-01-02"); {
	case day == current:
		return false, nil
	case day > current:
		return true, nil
	default:
		return true, database.SetSlackAccountSearchWatermark(id, day)
	}
}

// rollbackSlackAccount soft-removes a row a command just created after its
// connect failed. There is deliberately no DeleteSlackAccount (accounts are
// never hard-deleted in v1 — see the plan's non-destructive decision), so the
// rollback marks the row removed/disabled: it stops syncing and drops out of
// the enabled set, achieving the goal (no un-loginable ghost account that
// still looks connected) without a hard delete. Best-effort.
func rollbackSlackAccount(database *db.DB, id int64, warnOut io.Writer) {
	if err := database.SetSlackAccountRemoved(id); err != nil {
		fmt.Fprintf(warnOut, "warning: failed to roll back orphaned slack account %d: %v\n", id, err)
	}
}

// openSlackCmdDB is the shared preamble for the slack subcommands: loads
// config, applies the --workspace override, validates the workspace, and opens
// the database. The caller is responsible for closing the returned DB.
func openSlackCmdDB() (*config.Config, *db.DB, error) {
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

func runSlackAdd(cmd *cobra.Command, _ []string) error {
	cfg, database, err := openSlackCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()

	label, _ := cmd.Flags().GetString("label")
	logger := log.New(cmd.ErrOrStderr(), "[slack] ", log.LstdFlags)

	// Seed account #1 from a pre-multi-account legacy config token, if one
	// exists and no account row does yet — closes the narrow window where an
	// onboarding entry point could call `slack add` before the daemon/CLI has
	// ever run the same seed, creating a duplicate for the same login. This
	// only SEEDS legacy state; `add` always creates a NEW account below.
	if _, err := ensureLegacySlackAccount(cmd.Context(), cfg, database, logger); err != nil {
		logger.Printf("failed to seed legacy account: %v", err)
	}

	noOpen, _ := cmd.Flags().GetBool("no-open")
	appReturn, _ := cmd.Flags().GetBool("app-return")
	out := cmd.OutOrStdout()
	result, clientID, err := slackOAuthLogin(cmd, noOpen, appReturn)
	if err != nil {
		return err
	}

	id, identity, restored, err := addSlackAccount(cmd.Context(), cfg, database, result, clientID, label, cmd.ErrOrStderr())
	if err != nil {
		return err
	}

	printSlackConnectionResult(out, id, identity)
	if restored {
		fmt.Fprintln(out, "This workspace was connected before as the same Slack user: its account and kept data are back.")
	}
	return nil
}

// addSlackAccount stores an Add Slack Workspace grant (#2519). The grant's
// identity is resolved first; a hidden row (removed or purged, slackRowHidden)
// of the same team signed in as the same Slack user comes back through the
// PKCE connect flow's writer (teamRowForConnect, writeSlackGrant, #2508): the
// same-user check, the purge check under the token lock, then the token
// file, the row and `ok` plus the enable under that lock, every failure
// returned. The id and kept data stay; the `ok` write stamps access_ok_at,
// which cancels its scheduled purge on the next pass (PURGE-01, adding it
// back). Then the row's company tie goes: the build's app is not that
// company's (a crash between the two leaves a row tied to a company but
// signed in through the build's app; Re-login then offers the company's
// sign-in). Two sign-ins racing for the row are the same Slack user's: the
// token lock orders their writes and the later one wins. label, when set,
// renames it. restored reports this
// case. Otherwise a new row is created as before (a visible row of the team
// refuses it, refuseDuplicateSlackTeam; a hidden row of another user is left
// alone).
func addSlackAccount(ctx context.Context, cfg *config.Config, database *db.DB, grant *auth.OAuthResult, clientID, label string, warn io.Writer) (id int64, identity slackIdentity, restored bool, err error) {
	identity, err = resolveSlackIdentity(ctx, grant.AccessToken)
	if err != nil {
		return 0, slackIdentity{}, false, fmt.Errorf("resolving slack identity: %w", err)
	}
	row, err := teamRowForConnect(database, identity.TeamID, 0, identity.UserID)
	if err != nil {
		return 0, slackIdentity{}, false, err
	}
	var acct db.SlackAccount
	if row != 0 {
		if acct, err = database.GetSlackAccount(row); err != nil {
			return 0, slackIdentity{}, false, err
		}
	}
	if row == 0 || !slackRowHidden(acct.Status) {
		// Before the row: a refused add leaves no rolled-back row behind.
		if err := refuseDuplicateSlackTeam(database, 0, identity); err != nil {
			return 0, slackIdentity{}, false, err
		}
		id, err = database.CreateSlackAccount(db.SlackAccount{Label: label})
		if err != nil {
			return 0, slackIdentity{}, false, fmt.Errorf("creating account: %w", err)
		}
		if err := signInSlackAccount(ctx, cfg, database, id, grant, identity, true, clientID, warn); err != nil {
			return 0, slackIdentity{}, false, err
		}
		return id, identity, false, nil
	}
	// Early, before the lock wait; writeSlackGrant checks again under it.
	since, err := refuseLoginDuringPurge(database, "slack", row)
	if err != nil {
		return 0, slackIdentity{}, false, err
	}
	g := slackconnect.Grant{AccessToken: grant.AccessToken, ExpiresIn: int64(grant.ExpiresIn), ClientID: clientID,
		TeamID: identity.TeamID, TeamName: identity.TeamName, UserID: identity.UserID, Scope: grant.Scope}
	if _, err := writeSlackGrant(ctx, cfg, database, row, identity, g, "", since, warn); err != nil {
		return 0, slackIdentity{}, false, err
	}
	if acct.CompanySlug != "" {
		if err := database.SetAccountCompany("slack", row, ""); err != nil {
			return 0, slackIdentity{}, false, err
		}
	}
	afterSlackConnect(database, identity.TeamID, warn)
	warnSlackSendScope(grant.Scope, warn)
	if label != "" {
		if err := database.RenameAccount("slack_accounts", row, label); err != nil {
			fmt.Fprintf(warn, "warning: %v\n", err)
		}
	}
	return row, identity, true, nil
}

func runSlackLogin(cmd *cobra.Command, _ []string) error {
	cfg, database, err := openSlackCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()

	accountFlag, _ := cmd.Flags().GetInt64("account")
	logger := log.New(cmd.ErrOrStderr(), "[slack] ", log.LstdFlags)

	var accountID int64
	isNewRow := false
	if accountFlag != 0 {
		if _, err := database.GetSlackAccount(accountFlag); err != nil {
			return fmt.Errorf("account %d not found: %w", accountFlag, err)
		}
		accountID = accountFlag
	} else {
		accountID, isNewRow, err = resolveSlackAccountOneForLogin(cmd, cfg, database, logger)
		if err != nil {
			return err
		}
	}
	if !isNewRow {
		acct, err := database.GetSlackAccount(accountID)
		if err != nil {
			return fmt.Errorf("account %d not found: %w", accountID, err)
		}
		// An account on a company app signs in again through that app's
		// connect flow (PKCE, no secret), never through the build's app.
		if slackmode.Relogin(acct, auth.RetiredSharedClientID, slackBuiltinClientID()) == slackmode.ReloginConnect {
			return slackLoginConnect(cmd, cfg, database, acct)
		}
	}

	noOpen, _ := cmd.Flags().GetBool("no-open")
	appReturn, _ := cmd.Flags().GetBool("app-return")
	out := cmd.OutOrStdout()
	result, clientID, err := slackOAuthLogin(cmd, noOpen, appReturn)
	if err != nil {
		if isNewRow {
			rollbackSlackAccount(database, accountID, cmd.ErrOrStderr())
		}
		return err
	}

	identity, err := connectSlackAccount(cmd.Context(), cfg, database, accountID, result, isNewRow, clientID, cmd.ErrOrStderr())
	if err != nil {
		return err
	}

	printSlackConnectionResult(out, accountID, identity)
	return nil
}

func runSlackAccounts(cmd *cobra.Command, _ []string) error {
	_, database, err := openSlackCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()

	// A17: rows connected before the client id was recorded get it here.
	if _, err := slackmode.BackfillClientIDs(database); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: %v\n", err)
	}

	accounts, err := database.ListSlackAccounts()
	if err != nil {
		return fmt.Errorf("listing accounts: %w", err)
	}

	out := cmd.OutOrStdout()
	if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
		return writeSlackAccountsJSON(out, database, accounts)
	}
	if len(accounts) == 0 {
		fmt.Fprintln(out, "No Slack accounts connected.")
		fmt.Fprintln(out, "Run 'watchtower slack add' to connect one.")
		return nil
	}
	printSlackAccounts(out, accounts)
	return nil
}

// slackAccountsDoc is the `slack accounts --json` document.
type slackAccountsDoc struct {
	// BuiltinApp is true when the build has a Slack app to sign in with (a
	// baked or env client id and secret, auth.BuiltinApp).
	BuiltinApp bool                   `json:"builtin_app"`
	Accounts   []slackAccountJSONItem `json:"accounts"`
}

type slackAccountJSONItem struct {
	ID       int64  `json:"id"`
	TeamID   string `json:"team_id"`
	TeamName string `json:"team_name"`
	Label    string `json:"label"`
	Status   string `json:"status"`
	Enabled  bool   `json:"enabled"`
	ClientID string `json:"client_id"`
	// SharedApp: the account is on the retired shared app
	// (slackmode.SharedApp); false for a removed row.
	SharedApp bool `json:"shared_app"`
	// Relogin is slackmode.Relogin: "builtin" | "connect" | "move".
	Relogin string `json:"relogin"`
	// HomeTeamID is the team a connect re-login signs into
	// (slackAccountConnectTeam): the home team of the account's stored
	// data, else team_id. The Desktop's Re-login start targets it.
	HomeTeamID string `json:"home_team_id"`
}

// writeSlackAccountsJSON writes every account, removed rows included (the
// Desktop filters them).
func writeSlackAccountsJSON(out io.Writer, database *db.DB, accounts []db.SlackAccount) error {
	builtinID := slackBuiltinClientID()
	retired := auth.RetiredSharedClientID
	doc := slackAccountsDoc{BuiltinApp: builtinID != "", Accounts: make([]slackAccountJSONItem, 0, len(accounts))}
	for _, a := range accounts {
		home, err := slackAccountConnectTeam(database, a)
		if err != nil {
			return fmt.Errorf("reading the home team of slack account %d: %w", a.ID, err)
		}
		doc.Accounts = append(doc.Accounts, slackAccountJSONItem{
			ID:         a.ID,
			TeamID:     a.TeamID,
			TeamName:   a.TeamName,
			Label:      a.Label,
			Status:     a.Status,
			Enabled:    a.Enabled,
			ClientID:   a.ClientID,
			SharedApp:  a.Status != "removed" && slackmode.SharedApp(a, retired),
			Relogin:    slackmode.Relogin(a, retired, builtinID),
			HomeTeamID: home,
		})
	}
	enc := json.NewEncoder(out)
	if err := enc.Encode(doc); err != nil {
		return fmt.Errorf("writing accounts: %w", err)
	}
	return nil
}

// printSlackAccounts writes one line per account. An ok account can still
// carry a note in its error column (the search catch-up gap: messages beyond
// the cap were not fetched), printed under its line so it is not lost.
func printSlackAccounts(out io.Writer, accounts []db.SlackAccount) {
	for _, a := range accounts {
		state := "enabled"
		if !a.Enabled {
			state = "disabled"
		}
		fmt.Fprintf(out, "#%d %s %s [%s]\n", a.ID, slackAccountDisplayName(a), a.Status, state)
		if a.Status == "ok" && a.Error != "" {
			fmt.Fprintf(out, "    note: %s\n", a.Error)
		}
	}
}

func runSlackEnable(cmd *cobra.Command, args []string) error {
	return setSlackAccountEnabled(cmd, args[0], true)
}

func runSlackDisable(cmd *cobra.Command, args []string) error {
	return setSlackAccountEnabled(cmd, args[0], false)
}

func setSlackAccountEnabled(cmd *cobra.Command, idArg string, enabled bool) error {
	id, err := strconv.ParseInt(idArg, 10, 64)
	if err != nil {
		return fmt.Errorf("invalid account id %q: %w", idArg, err)
	}
	_, database, err := openSlackCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()

	if enabled {
		acct, err := database.GetSlackAccount(id)
		if err != nil {
			return fmt.Errorf("account %d not found: %w", id, err)
		}
		if acct.Status == "removed" {
			return fmt.Errorf("account %d was removed — run \"slack add\" to reconnect it, enable has no effect on a removed account", id)
		}
	}

	if err := database.SetSlackAccountEnabled(id, enabled); err != nil {
		return fmt.Errorf("updating account: %w", err)
	}
	out := cmd.OutOrStdout()
	if enabled {
		fmt.Fprintf(out, "Account %d enabled.\n", id)
	} else {
		fmt.Fprintf(out, "Account %d disabled.\n", id)
	}
	return nil
}

func runSlackRemove(cmd *cobra.Command, args []string) error {
	id, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil {
		return fmt.Errorf("invalid account id %q: %w", args[0], err)
	}
	cfg, database, err := openSlackCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()

	out := cmd.OutOrStdout()
	if err := removeSlackAccount(cmd.Context(), cfg, database, id, false, out, cmd.ErrOrStderr()); err != nil {
		return fmt.Errorf("removing account: %w", err)
	}
	fmt.Fprintf(out, "Removed account %d. Its synced data was kept. %s\n", id, slackRemovedDataDeletion())
	return nil
}

// slackRevokeAPIURL is the Slack Web API base `slack remove` revokes the token
// at; tests point it at a local server.
var slackRevokeAPIURL = slackgo.APIURL

// slackRevokeWarning is printed when Slack did not confirm the revoke. The
// Desktop finds it in the output by this exact text
// (SlackRevokeNotice.cliWarning, pinned by TestSlackRevokeWarning_MatchesDesktopModel).
const slackRevokeWarning = "Slack did not confirm the token was revoked; it may stay valid until a workspace admin removes the app"

// slackRemovedDataDeletion says when a removed workspace's kept data goes
// with the purge on (A2: zero lease, the notice after the next pass). A
// zero notice: the row is scheduled by the pass after a cycle's syncs and
// runs only after a later cycle's syncs (purge.NoNotice).
func slackRemovedDataDeletion() string {
	hours := int(purge.EffectiveGrace().Hours())
	if hours == 0 {
		return "With account data deletion on, it is deleted after a later Watchtower sync."
	}
	return fmt.Sprintf("With account data deletion on, it is deleted %d hours after Watchtower's next pass.", hours)
}

// removeSlackAccount disconnects account id, all under its token lock. First
// what is local: the first account's old token in config.yaml goes, and the
// account's scheduled purge rows are cancelled when it was not removed yet (a
// lease row scheduled while it was live would keep its old due date and cut
// the notice; the next pass schedules a fresh one; a retry keeps the removed
// account's row). So neither an unwritable config.yaml nor a crash in the
// network calls leaves them behind. Then it revokes the OAuth token at Slack
// (auth.revoke; a failure prints slackRevokeWarning to warnOut, logs the cause
// to logOut and never stops the remove, A25), deletes the saved token, and
// marks the row removed/disabled so it stops syncing. A token, or the one in
// config.yaml, that cannot be deleted, or a lock that is not free in time, is
// an error and the account stays. strict: strictStop. Deliberately non-destructive — the
// account's synced messages/channels/digests/tracks/situations/memory are
// kept (SetSlackAccountRemoved, NOT a cascade delete), per the plan's v1
// decision.
func removeSlackAccount(ctx context.Context, cfg *config.Config, database *db.DB, id int64, strict bool, warnOut, logOut io.Writer) error {
	if _, err := database.GetSlackAccount(id); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// The load, the revoke and the delete are one section under the
	// account's token lock: a refresh in another process can neither rotate
	// the token between the revoke and the delete (leaving a replacement
	// that was never revoked) nor write the file back afterwards.
	store := watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id)
	logger := log.New(logOut, "[slack] ", log.LstdFlags)
	err := withSlackTokenLock(ctx, store, func() error {
		// Another remove may have ended before this lock.
		acct, err := database.GetSlackAccount(id)
		if err != nil {
			return err
		}
		if _, err := store.Load(); err != nil {
			if err := strictStop(strict, err); err != nil {
				return err
			}
		}
		// The token from before there were accounts would become this
		// account's again (ensureLegacySlackAccount seeds the first row).
		accounts, err := database.ListSlackAccounts()
		if err != nil {
			return err
		}
		if len(accounts) > 0 && accounts[0].ID == id {
			if err := clearSlackConfigToken(cfg, ""); err != nil {
				return fmt.Errorf("clearing the old token in config.yaml (make the file writable and run it again): %w", err)
			}
		}
		// Only the live → removed transition cancels: a retry on a removed
		// account keeps its zero-lease row and due date, or repeated removes
		// would postpone the deletion forever.
		if acct.Status != "removed" {
			if _, err := database.CancelScheduledAccountPurges("slack", id); err != nil {
				return err
			}
		}
		// A rotating token is refreshed first when due, so the revoke goes
		// out with an access token Slack still accepts (review m8). A failed
		// refresh revokes what is saved.
		tok, loadErr := slackauth.LoadFreshHeld(ctx, store, database, id, slackTokenRefresher(), time.Now)
		if loadErr != nil {
			logger.Printf("revoking slack account %d: refreshing its token: %v", id, loadErr)
			tok, loadErr = store.Load()
		}
		if err := strictStop(strict, loadErr); err != nil {
			return err
		}
		switch {
		case loadErr != nil:
			logger.Printf("revoking slack account %d: reading its token: %v", id, loadErr)
			fmt.Fprintln(warnOut, slackRevokeWarning)
		case tok != nil && tok.AccessToken != "":
			rctx, cancel := revokeContext(ctx)
			err := watchtowerslack.NewClientWithAPIURL(tok.AccessToken, slackRevokeAPIURL).RevokeToken(rctx)
			cancel()
			if err != nil {
				logger.Printf("revoking slack account %d: %v", id, err)
				fmt.Fprintln(warnOut, slackRevokeWarning)
			}
		}
		if err := store.Delete(); err != nil {
			return fmt.Errorf("deleting the sign-in: %w", err)
		}
		return database.SetSlackAccountRemoved(id)
	})
	if err != nil {
		return fmt.Errorf("removing the token of slack account %d: %w", id, err)
	}
	return nil
}

// resolveSlackAccountOneForLogin resolves the legacy "account #1" — the single
// implicit account every pre-multi-account install already has — creating it
// if this is the very first Slack login ever. Shared by `slack login` (without
// --account) and the `auth login` alias.
func resolveSlackAccountOneForLogin(cmd *cobra.Command, cfg *config.Config, database *db.DB, logger *log.Logger) (accountID int64, isNewRow bool, err error) {
	id, err := ensureLegacySlackAccount(cmd.Context(), cfg, database, logger)
	if err != nil {
		return 0, false, fmt.Errorf("seeding legacy account: %w", err)
	}
	if id != 0 {
		return id, false, nil
	}
	id, err = database.CreateSlackAccount(db.SlackAccount{})
	if err != nil {
		return 0, false, fmt.Errorf("creating account: %w", err)
	}
	return id, true, nil
}

// slackOAuthLogin runs the built-in app's sign-in and returns the grant with
// the client id it went through.
func slackOAuthLogin(cmd *cobra.Command, noOpen, appReturn bool) (*auth.OAuthResult, string, error) {
	oauthCfg, err := resolveOAuthConfig()
	if err != nil {
		return nil, "", err
	}
	result, err := auth.Login(cmd.Context(), oauthCfg, cmd.OutOrStdout(), auth.LoginOptions{SkipBrowserOpen: noOpen, AppReturn: appReturn})
	oauthpage.ReturnAfterLogin(appReturn, err, cmd.ErrOrStderr())
	if err != nil {
		return nil, "", fmt.Errorf("oauth login: %w", err)
	}
	return result, oauthCfg.ClientID, nil
}

func printSlackConnectionResult(out io.Writer, id int64, identity slackIdentity) {
	fmt.Fprintln(out)
	name := identity.TeamName
	if name == "" {
		name = identity.TeamID
	}
	fmt.Fprintf(out, "Connected Slack workspace %q (team: %s, user: %s)\n", name, identity.TeamID, identity.UserID)
	fmt.Fprintf(out, "Account id: %d\n", id)
	fmt.Fprintf(out, "Run 'watchtower sync' to start syncing.\n")
}

func slackAccountDisplayName(a db.SlackAccount) string {
	if a.Label != "" {
		return a.Label
	}
	if a.TeamName != "" {
		return a.TeamName
	}
	if a.TeamID != "" {
		return a.TeamID
	}
	return "(unnamed)"
}
