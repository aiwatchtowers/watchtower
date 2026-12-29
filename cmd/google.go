package cmd

import (
	"bufio"
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"watchtower/internal/calendar"
	"watchtower/internal/company"
	"watchtower/internal/companybundle"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/gmail"
	"watchtower/internal/oauthpage"
	"watchtower/internal/policy"
	"watchtower/internal/purge"
	"watchtower/internal/secretstore"

	"github.com/spf13/cobra"
)

var googleCmd = &cobra.Command{
	Use:   "google",
	Short: "Google account integration",
}

var googleLoginCmd = &cobra.Command{
	Use:   "login",
	Short: "Connect (or re-consent) a Google account's Calendar and/or Gmail access",
	Long: "Runs one OAuth flow requesting exactly the scopes for the selected services,\n" +
		"so Google shows a single consent screen listing precisely what access is granted.\n" +
		"With both services selected Google shows one checkbox per permission — a partial\n" +
		"grant connects only the approved services.\n\n" +
		"Without --account, operates on account #1 — the implicit account every\n" +
		"single-account install already has, created on first use if it doesn't exist yet.\n" +
		"With --account <id>, re-consents an existing account: --calendar/--gmail widen its\n" +
		"access, otherwise the account's currently enabled services are re-requested as-is.",
	RunE: runGoogleLogin,
}

var googleAddCmd = &cobra.Command{
	Use:   "add",
	Short: "Connect a new Google account (Calendar and/or Gmail)",
	Long: "Creates a new google_accounts row and runs the OAuth consent flow for it.\n" +
		"Pass --client-id together with --client-secret-stdin to sign in through your own\n" +
		"Google Cloud project instead of Watchtower's build-time default: the client is\n" +
		"stored as your personal company (see 'watchtower company list') and an account\n" +
		"of the same Gmail address moves onto it. Refused when your organization's\n" +
		"policy sets AllowOwnGoogleProject to false.",
	RunE: runGoogleAdd,
}

var googleAccountsCmd = &cobra.Command{
	Use:   "accounts",
	Short: "List connected Google accounts",
	RunE:  runGoogleAccounts,
}

var googleRemoveCmd = &cobra.Command{
	Use:   "remove <account-id>",
	Short: "Disconnect a Google account",
	Args:  cobra.ExactArgs(1),
	RunE:  runGoogleRemove,
}

func init() {
	googleLoginCmd.Flags().Bool("calendar", false, "request Google Calendar access")
	googleLoginCmd.Flags().Bool("gmail", false, "request Gmail access")
	googleLoginCmd.Flags().Bool("no-open", false, "print the authorize URL instead of opening a browser")
	googleLoginCmd.Flags().Bool("app-return", false, "bring the Watchtower app back to the front when done")
	googleLoginCmd.Flags().Int64("account", 0, "existing account id to re-consent (default: account #1, created if it doesn't exist)")

	googleAddCmd.Flags().Bool("calendar", false, "request Google Calendar access")
	googleAddCmd.Flags().Bool("gmail", false, "request Gmail access")
	googleAddCmd.Flags().String("label", "", "display name for this account")
	googleAddCmd.Flags().String("client-id", "", "bring your own Google OAuth client id (non-secret half)")
	googleAddCmd.Flags().Bool("client-secret-stdin", false, "read the OAuth client secret from stdin (required with --client-id)")
	googleAddCmd.Flags().String("company", "", "sign in through this stored company's Google app (its slug, see 'watchtower company list'); the account is tied to the company")
	googleAddCmd.Flags().Bool("no-open", false, "print the authorize URL instead of opening a browser")
	googleAddCmd.Flags().Bool("app-return", false, "bring the Watchtower app back to the front when done")
	googleAddCmd.Flags().Bool("json", false, "with --client-id: end with one JSON result line (ok|rejected|network|cancelled, the account and its address)")
	googleAddCmd.Flags().Int64("account", 0, "with --client-id: move this existing account onto your own Google project (the sign-in must be its Google login)")

	googleCmd.AddCommand(googleLoginCmd)
	googleCmd.AddCommand(googleAddCmd)
	googleAccountsCmd.Flags().Bool("json", false, "print JSON (with each account's company and shared-client flags)")
	googleCmd.AddCommand(googleAccountsCmd)
	googleCmd.AddCommand(googleRemoveCmd)
	rootCmd.AddCommand(googleCmd)
}

func runGoogleLogin(cmd *cobra.Command, _ []string) error {
	wantCalendarFlag, _ := cmd.Flags().GetBool("calendar")
	wantGmailFlag, _ := cmd.Flags().GetBool("gmail")
	accountFlag, _ := cmd.Flags().GetInt64("account")

	if accountFlag == 0 && !wantCalendarFlag && !wantGmailFlag {
		return fmt.Errorf("select at least one service: --calendar and/or --gmail")
	}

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

	var accountID int64
	isNewRow := false
	if accountFlag != 0 {
		if _, err := database.GetGoogleAccount(accountFlag); err != nil {
			return fmt.Errorf("account %d not found: %w", accountFlag, err)
		}
		accountID = accountFlag
	} else {
		accountID, isNewRow, err = resolveAccountOneForLogin(cmd, cfg, database)
		if err != nil {
			return err
		}
	}

	acct, err := database.GetGoogleAccount(accountID)
	if err != nil {
		return fmt.Errorf("loading account %d: %w", accountID, err)
	}

	wantCalendar := wantCalendarFlag || acct.CalendarEnabled
	wantGmail := wantGmailFlag || acct.GmailEnabled
	if !wantCalendar && !wantGmail {
		return fmt.Errorf("select at least one service: --calendar and/or --gmail")
	}

	return connectGoogleAccount(cmd, cfg, database, accountID, wantCalendar, wantGmail, isNewRow)
}

func runGoogleAdd(cmd *cobra.Command, _ []string) error {
	wantCalendar, _ := cmd.Flags().GetBool("calendar")
	wantGmail, _ := cmd.Flags().GetBool("gmail")
	if !wantCalendar && !wantGmail {
		return fmt.Errorf("select at least one service: --calendar and/or --gmail")
	}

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

	label, _ := cmd.Flags().GetString("label")
	clientID, _ := cmd.Flags().GetString("client-id")
	clientSecretStdin, _ := cmd.Flags().GetBool("client-secret-stdin")
	if clientID != "" && !clientSecretStdin {
		return fmt.Errorf("--client-id requires --client-secret-stdin")
	}
	if asJSON, _ := cmd.Flags().GetBool("json"); asJSON && clientID == "" {
		return usageError("--json is for --client-id (your own Google project)")
	}
	accountID, _ := cmd.Flags().GetInt64("account")
	if cmd.Flags().Changed("account") {
		if clientID == "" {
			return usageError("--account is for --client-id (moving that account onto your own Google project)")
		}
		if accountID <= 0 {
			return usageError("--account needs an account id (see 'watchtower google accounts')")
		}
	}
	// The company's client comes first: an unknown company fails here,
	// before any row, seed or browser.
	slug, _ := cmd.Flags().GetString("company")
	var companyClient *companybundle.Google
	if slug != "" {
		if clientID != "" {
			return fmt.Errorf("--company and --client-id cannot be combined")
		}
		if err := refusePersonalCompany(cfg.WorkspaceDir(), slug); err != nil {
			return err
		}
		if companyClient, err = companyGoogle(cfg.WorkspaceDir(), slug); err != nil {
			return err
		}
	}
	// An own Google project (#1887 §4): refused by the policy before the
	// secret is read, a malformed client before the browser opens.
	var ownClient *companybundle.Google
	if clientID != "" {
		if !policy.Current().OwnGoogleProjectAllowed() {
			return errOwnGoogleProjectForbidden
		}
		secret, err := readLineFromStdin(cmd)
		if err != nil {
			return fmt.Errorf("reading client secret: %w", err)
		}
		g, err := company.CheckPersonalGoogle(companybundle.Google{ClientID: clientID, ClientSecret: secret})
		if err != nil {
			return err
		}
		ownClient = &g
	}

	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()

	// Seed account #1 from a pre-multi-account legacy token file, if one
	// exists and no account row does yet — closes the narrow window where an
	// onboarding entry point could call `google add` before the daemon/CLI
	// has ever run the same seed, creating a duplicate for the same login.
	// This only SEEDS legacy state; `google add` always creates a NEW account
	// below regardless of whether a seed happened.
	logger := log.New(cmd.ErrOrStderr(), "[google] ", log.LstdFlags)
	if _, err := ensureLegacyGoogleAccount(cmd.Context(), cfg, database, logger); err != nil {
		logger.Printf("failed to seed legacy account: %v", err)
	}

	if companyClient != nil {
		return addGoogleAccountForCompany(cmd, cfg, database, companyClient, slug, label, wantCalendar, wantGmail)
	}
	if ownClient != nil {
		// The account to move must exist: checked before the browser opens.
		if accountID != 0 {
			if _, err := database.GetGoogleAccount(accountID); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return fmt.Errorf("google account %d not found (see 'watchtower google accounts')", accountID)
				}
				return err
			}
		}
		return addOwnGoogleProject(cmd, cfg, database, ownClient, label, accountID, wantCalendar, wantGmail)
	}

	id, err := database.CreateGoogleAccount(db.GoogleAccount{Label: label})
	if err != nil {
		return fmt.Errorf("creating account: %w", err)
	}
	return connectGoogleAccount(cmd, cfg, database, id, wantCalendar, wantGmail, true)
}

// addOwnGoogleProject is `google add --client-id`: the company path
// (googleCompanyConsent → recordGoogleCompanyGrant) with the own project g
// stored as a personal bundle named after the signed-in address
// (company.SavePersonal) once the consent succeeded and the row's checks
// passed (googleCompanyGrantRow): a cancelled consent or a refused re-tie
// stores nothing. A failure after it (the token write) leaves the bundle,
// which the next add of the same client reuses. accountID (--account, #2519)
// names the row to move instead of finding it by address: a Calendar-only
// row has no address on record. Without it, a Calendar-only row whose own
// token signs in as the grant's address is the row (googleGrantCalendarRow,
// #2522).
//
// With --json (the Desktop's own-project page, #1887 C4) a failed sign-in or
// a refused re-tie is a result line in `company check`'s shape (rejected
// with the vendor's code, network, cancelled) and exit 0, as a success is
// (ok, the account and its address); any other failure stays an error.
func addOwnGoogleProject(cmd *cobra.Command, cfg *config.Config, database *db.DB, g *companybundle.Google, label string, accountID int64, wantCalendar, wantGmail bool) error {
	asJSON, _ := cmd.Flags().GetBool("json")
	// The Desktop's page stops this by terminating the process: as in
	// `company check`, the sign-in and the row lookup end as a cancel (the
	// cancelled result line under --json), and nothing is stored.
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cmd.SetContext(ctx)
	// A named row (--account) is checked before the consent opens: a purge
	// running refuses at once, and one that starts during the consent is
	// held against this check (#2559).
	var since string
	var err error
	if accountID != 0 {
		if since, err = refuseLoginDuringPurge(database, "google", accountID); err != nil {
			if res, rerr := refusedGrant(err); asJSON && rerr == nil {
				return writeCompanyResult(cmd, res, nil)
			}
			return err
		}
	}
	grant, err := googleCompanyConsent(cmd, g, wantCalendar, wantGmail, since)
	if err != nil {
		if asJSON {
			return writeCompanyResult(cmd, classifySignInError(cmd.Context(), err), nil)
		}
		return err
	}
	if accountID, err = googleGrantCalendarRow(cmd.Context(), cfg.WorkspaceDir(), database, grant, accountID, cmd.ErrOrStderr()); err != nil {
		// A stopped command (SIGTERM) is the cancelled result line; a
		// database error stays the command's.
		if asJSON && cmd.Context().Err() != nil {
			return writeCompanyResult(cmd, classifySignInError(cmd.Context(), err), nil)
		}
		return err
	}
	matched, checkedAt, err := googleCompanyGrantRow(database, grant, accountID, grant.since)
	if err != nil {
		if res, rerr := refusedGrant(err); asJSON && rerr == nil {
			return writeCompanyResult(cmd, res, nil)
		}
		return err
	}
	// Asked again: IT may have forbidden own projects during the consent.
	if !policy.Current().OwnGoogleProjectAllowed() {
		return errOwnGoogleProjectForbidden
	}
	// Stopped since (a SIGTERM during a lookup that still answered): end
	// before the first write, as a cancel.
	if err := cmd.Context().Err(); err != nil {
		if asJSON {
			return writeCompanyResult(cmd, classifySignInError(cmd.Context(), err), nil)
		}
		return err
	}
	slug, err := company.SavePersonal(company.NewStore(cfg.WorkspaceDir()), companyForcedBundle(), grant.result.email, *g)
	if err != nil {
		return fmt.Errorf("saving your own Google project: %w", err)
	}
	id, err := recordGoogleCompanyGrant(cmd, cfg, database, grant, slug, label, matched, accountID == 0 && matched != 0, checkedAt)
	if err != nil {
		// A late refusal (a purge started since the check above) is the
		// same result line; the bundle saved above stays (#2521).
		if res, rerr := refusedGrant(err); asJSON && rerr == nil {
			return writeCompanyResult(cmd, res, nil)
		}
		return err
	}
	if !asJSON {
		return nil
	}
	return writeCompanyResult(cmd, companyCheckResult{Result: checkOK, Slug: slug, AccountID: id, Email: grant.result.email,
		NotGranted: grant.result.notGranted()}, nil)
}

// notGranted names the requested services the consent left unapproved
// ("calendar", "gmail"); nil when every one was granted.
func (r googleConnectResult) notGranted() []string {
	var missing []string
	if r.wantCalendar && !r.calEnabled {
		missing = append(missing, "calendar")
	}
	if r.wantGmail && !r.gmEnabled {
		missing = append(missing, "gmail")
	}
	return missing
}

func runGoogleAccounts(cmd *cobra.Command, _ []string) error {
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

	accounts, err := database.ListGoogleAccounts()
	if err != nil {
		return fmt.Errorf("listing accounts: %w", err)
	}

	out := cmd.OutOrStdout()
	if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
		return writeGoogleAccountsJSON(out, cfg.WorkspaceDir(), accounts)
	}
	if len(accounts) == 0 {
		fmt.Fprintln(out, "No Google accounts connected.")
		fmt.Fprintln(out, "Run 'watchtower google add' to connect one.")
		return nil
	}
	for _, a := range accounts {
		fmt.Fprintf(out, "#%d %s [%s] %s\n", a.ID, googleAccountDisplayName(a), googleAccountServiceBadges(a), a.Status)
	}
	return nil
}

func runGoogleRemove(cmd *cobra.Command, args []string) error {
	id, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil {
		return fmt.Errorf("invalid account id %q: %w", args[0], err)
	}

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

	removed, err := removeGoogleAccount(cmd.Context(), cfg, database, id, cmd.ErrOrStderr())
	if err != nil {
		return fmt.Errorf("removing account: %w", err)
	}

	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "Removed account %d.\n", id)
	if len(removed) > 0 {
		fmt.Fprintf(out, "Deleted: %s\n", strings.Join(removed, ", "))
	}
	return nil
}

// removeGoogleAccount removes account id, all under its token lock (#2559) so
// it never lands inside a login's check → save → ok; a login whose consent ran
// meanwhile finds the row gone under the lock and writes nothing. The sign-in
// goes first: the old one-account files that would become this account's again
// (ensureLegacyGoogleAccount seeds the first row), the token, the account's
// own client. Then the Gmail data that has no FK back to the account row, and
// last the row (cascading its calendars/events/messages — an event a recording
// or recap references is kept, its calendar detached; see
// db.DeleteGoogleAccount).
//
// Whatever cannot be deleted is an error and the row stays: the next run
// deletes the rest. When the lock cannot be taken, or the token cannot be read
// now (secretstore.ErrUnavailable: it could not be revoked), nothing changes;
// a damaged token does not stop the removal. Only the remote revoke runs once
// the lock is released: as soon as the token was deleted, whatever failed
// after it and also when ctx has ended (revokeGoogleGrant), since a second run
// has no token left to revoke with. A revoke failure is a warning: a stale grant on Google's side never blocks the local
// removal.
func removeGoogleAccount(ctx context.Context, cfg *config.Config, database *db.DB, id int64, warnOut io.Writer) ([]string, error) {
	tokenStore := calendar.NewAccountTokenStore(cfg.WorkspaceDir(), id)
	var removed []string
	drop := func(store fileStore, label string) error {
		deleted, err := deleteFileStore(store)
		if err != nil {
			return fmt.Errorf("deleting the %s: %w", label, err)
		}
		if deleted {
			removed = append(removed, label)
		}
		return nil
	}
	var toRevoke string
	err := removeSignIn(ctx, tokenStore.Lock, func() error {
		refreshToken, err := googleTokenToRevoke(tokenStore)
		if err != nil {
			return err
		}
		accounts, err := database.ListGoogleAccounts()
		if err != nil {
			return err
		}
		if len(accounts) > 0 && accounts[0].ID == id {
			if err := drop(legacyFile(calendar.LegacyTokenFile(cfg.WorkspaceDir())), "legacy calendar token"); err != nil {
				return err
			}
			if err := drop(legacyFile(gmail.LegacyTokenFile(cfg.WorkspaceDir())), "legacy gmail token"); err != nil {
				return err
			}
		}
		if err := drop(tokenStore, "sign-in"); err != nil {
			return err
		}
		toRevoke = refreshToken
		if err := drop(calendar.NewCredentialStore(cfg.WorkspaceDir(), id), "sign-in client"); err != nil {
			return err
		}
		// Before the row goes: the Gmail inbox items, their situations and
		// the learned rules keyed to them hang off the "gmail:<id>:"
		// channel-id convention, not off a foreign key, so nothing cascades
		// them. They also become unreachable once the account row is gone —
		// `gmail purge` resolves its account first — so a failure here must
		// abort the removal rather than leave orphans no command can ever
		// clean up. ClearGmailData is transactional and idempotent: the user
		// can just retry.
		if err := database.ClearGmailData(id); err != nil {
			return err
		}
		return database.DeleteGoogleAccount(id)
	})
	if toRevoke != "" {
		if revokeErr := revokeGoogleGrant(ctx, toRevoke); revokeErr != nil {
			fmt.Fprintf(warnOut, "warning: could not revoke the grant at Google: %v\n", revokeErr)
		}
	}
	if err != nil {
		return nil, err
	}
	return removed, nil
}

// googleTokenToRevoke is the refresh token a removal revokes; "" when there is
// none, or a damaged one. Only a store that is not available now is an error:
// the grant may be fine, and could not be revoked.
func googleTokenToRevoke(store *calendar.TokenStore) (string, error) {
	token, err := store.Load()
	switch {
	case errors.Is(err, secretstore.ErrUnavailable):
		return "", fmt.Errorf("reading its sign-in, so nothing was removed: %w", err)
	case err != nil:
		return "", nil //nolint:nilerr // a damaged token does not stop the removal
	}
	return token.RefreshToken, nil
}

// lockGoogleToken takes store's token lock (calendar.TokenStore.Lock),
// waiting at most purge.TokenLockTimeout, and returns its release. Every
// write or delete of the account's sign-in and every write of its row
// that must pair with them runs under it: a login's check → save → ok, a
// purge's delete, `google remove`, a logout and the legacy migration
// (#2559). A caller that cannot take it changes nothing.
func lockGoogleToken(ctx context.Context, store *calendar.TokenStore) (func(), error) {
	lockCtx, cancel := context.WithTimeout(ctx, purge.TokenLockTimeout)
	defer cancel()
	return store.Lock(lockCtx)
}

// fileStore is the common shape of calendar.TokenStore, CredentialStore and
// legacyFile: enough to delete one sign-in generically.
type fileStore interface {
	Exists() (bool, error)
	Delete() error
}

// deleteFileStore deletes what store holds and reports whether there was
// anything. Not being able to tell is an error, like a failed delete: a
// sign-in may still be there.
func deleteFileStore(store fileStore) (deleted bool, err error) {
	has, err := store.Exists()
	if err != nil || !has {
		return false, err
	}
	if err := store.Delete(); err != nil {
		return false, err
	}
	return true, nil
}

// resolveAccountOneForLogin resolves the legacy "account #1" — the single
// implicit account every pre-multi-account install already has — creating it
// if this is the very first Google login ever. Shared by `google login`
// (without --account), `gmail login`, and `calendar login`: all three keep
// working unmodified against a single-account install.
func resolveAccountOneForLogin(cmd *cobra.Command, cfg *config.Config, database *db.DB) (accountID int64, isNewRow bool, err error) {
	logger := log.New(cmd.ErrOrStderr(), "[google] ", log.LstdFlags)
	id, err := ensureLegacyGoogleAccount(cmd.Context(), cfg, database, logger)
	if err != nil {
		return 0, false, fmt.Errorf("seeding legacy account: %w", err)
	}
	if id != 0 {
		return id, false, nil
	}
	id, err = database.CreateGoogleAccount(db.GoogleAccount{})
	if err != nil {
		return 0, false, fmt.Errorf("creating account: %w", err)
	}
	return id, true, nil
}

// googleOAuthLogin is calendar.Login; a var so tests can script the grant.
var googleOAuthLogin = calendar.Login

// googleLoginConsent runs the OAuth consent flow for accountID's own row
// and stores nothing. The row's first purge check (checkedAt) comes before
// any network, so a purge that starts — or runs to its end — while the
// consent is open refuses the login's save under the token lock
// (lockedGoogleLogin, #2559). When isNewRow is true, a failure rolls back
// the just-created row (and any saved client) — mirrors
// createEmailAccountWithCredentials (cmd/imap.go): a caller-visible account
// id must never be created and then left un-loginable.
func googleLoginConsent(cmd *cobra.Command, cfg *config.Config, database *db.DB, accountID int64, googleCfg calendar.GoogleOAuthConfig, scopes []string, noOpen, appReturn, isNewRow bool) (token *calendar.OAuthToken, checkedAt string, err error) {
	if checkedAt, err = refuseLoginDuringPurge(database, "google", accountID); err != nil {
		if isNewRow {
			rollbackNewGoogleRowLocked(cmd.Context(), database, cfg.WorkspaceDir(), accountID, cmd.ErrOrStderr())
		}
		return nil, "", err
	}
	if token, err = runGoogleConsent(cmd, googleCfg, scopes, noOpen, appReturn); err != nil {
		if isNewRow {
			rollbackNewGoogleRowLocked(cmd.Context(), database, cfg.WorkspaceDir(), accountID, cmd.ErrOrStderr())
		}
		return nil, "", err
	}
	return token, checkedAt, nil
}

// rollbackNewGoogleRowLocked rolls back a new row whose login failed before
// its lock hold (the purge check, the consent) — conditionally
// (rollbackNewGoogleRow): another login that confirmed the row or saved its
// token meanwhile keeps both. It takes the row's token lock, even after a
// stop (a rollback must still run), so the row's files go with the row; a
// lock it cannot take rolls back the row only, touching no file.
func rollbackNewGoogleRowLocked(ctx context.Context, database *db.DB, workspaceDir string, accountID int64, warnOut io.Writer) {
	unlock, err := lockGoogleToken(context.WithoutCancel(ctx), calendar.NewAccountTokenStore(workspaceDir, accountID))
	if err != nil {
		fmt.Fprintf(warnOut, "warning: rolling back account %d without its token lock: %v\n", accountID, err)
		rollbackNewGoogleRow(database, workspaceDir, accountID, false, false, warnOut)
		return
	}
	defer unlock()
	rollbackNewGoogleRow(database, workspaceDir, accountID, false, true, warnOut)
}

// runGoogleConsent runs one Google consent through googleCfg.
func runGoogleConsent(cmd *cobra.Command, googleCfg calendar.GoogleOAuthConfig, scopes []string, noOpen, appReturn bool) (*calendar.OAuthToken, error) {
	token, err := googleOAuthLogin(cmd.Context(), googleCfg, cmd.OutOrStdout(), calendar.LoginOptions{
		SkipBrowserOpen: noOpen,
		Scopes:          scopes,
		AppReturn:       appReturn,
	})
	oauthpage.ReturnAfterLogin(appReturn, err, cmd.ErrOrStderr())
	if err != nil {
		return nil, fmt.Errorf("google login: %w", err)
	}
	return token, nil
}

// saveGoogleGrant writes accountID's new token and, with recordClient, first
// the client it was issued to (its credentials, the record the
// resolver compares a company's app with, #1887 P4). A failed token write
// puts the previous credentials back, so the record never names a client the
// stored token was not issued to. The caller holds the account's token lock
// (lockedGoogleLogin): only a sign-in writes either (Google never
// rotates the refresh token), and the daemon keeps the pair it was wired
// with.
func saveGoogleGrant(workspaceDir string, accountID int64, googleCfg calendar.GoogleOAuthConfig, recordClient bool, token *calendar.OAuthToken) error {
	restore := func() error { return nil }
	if recordClient {
		var err error
		if restore, err = replaceGoogleCredentials(workspaceDir, accountID, googleCfg); err != nil {
			return fmt.Errorf("saving the account's Google client: %w", err)
		}
	}
	if err := calendar.NewAccountTokenStore(workspaceDir, accountID).Save(token); err != nil {
		return errors.Join(fmt.Errorf("saving token: %w", err), restore())
	}
	return nil
}

// replaceGoogleCredentials writes googleCfg as accountID's credentials and
// returns how to put the previous ones (or their absence) back. When the
// previous ones cannot be read now it writes nothing: they could not be put
// back.
func replaceGoogleCredentials(workspaceDir string, accountID int64, googleCfg calendar.GoogleOAuthConfig) (func() error, error) {
	store := calendar.NewCredentialStore(workspaceDir, accountID)
	prev, err := store.Load()
	switch {
	case errors.Is(err, secretstore.ErrUnavailable):
		return nil, err
	case err != nil:
		prev = nil // none, or damaged ones: not worth restoring
	}
	if err := store.Save(&calendar.Credentials{ClientID: googleCfg.ClientID, ClientSecret: googleCfg.ClientSecret}); err != nil {
		return nil, err
	}
	return func() error {
		var err error
		if prev != nil {
			err = store.Save(prev)
		} else {
			err = store.Delete()
		}
		if err != nil {
			return fmt.Errorf("restoring the account's previous Google client: %w", err)
		}
		return nil
	}, nil
}

// googleGrantEmail is the Gmail profile's address for a fresh grant; a var
// so tests answer it without Google.
var googleGrantEmail = func(ctx context.Context, googleCfg calendar.GoogleOAuthConfig, refreshToken string) (string, error) {
	client, err := gmail.NewClient(ctx, refreshToken,
		gmail.GoogleOAuthConfig{ClientID: googleCfg.ClientID, ClientSecret: googleCfg.ClientSecret})
	if err != nil {
		return "", err
	}
	profile, err := client.GetProfile(ctx)
	if err != nil {
		return "", err
	}
	return profile.EmailAddress, nil
}

// resolveGoogleConnectionResult derives which of the requested services
// actually got granted from token's scopes and, when Gmail was granted,
// best-effort fetches the account's email via the Gmail profile API — any
// lookup failure just leaves email blank, it never fails the connect.
func resolveGoogleConnectionResult(ctx context.Context, googleCfg calendar.GoogleOAuthConfig, token *calendar.OAuthToken, wantCalendar, wantGmail bool) (calEnabled, gmEnabled bool, email string) {
	calEnabled = wantCalendar && token.GrantsScope(calendar.ScopeCalendarReadonly)
	gmEnabled = wantGmail && token.GrantsScope(gmail.ScopeGmailReadonly)
	if !gmEnabled {
		return calEnabled, gmEnabled, ""
	}
	email, err := googleGrantEmail(ctx, googleCfg, token.RefreshToken)
	if err != nil {
		return calEnabled, gmEnabled, ""
	}
	return calEnabled, gmEnabled, email
}

// printGoogleConnectionResult reports which of the requested services
// actually got granted — a partial consent leaves one unapproved on the
// consent screen — plus the account id.
func printGoogleConnectionResult(out io.Writer, wantCalendar, wantGmail, calEnabled, gmEnabled bool, accountID int64) {
	fmt.Fprintln(out)
	if wantCalendar {
		if calEnabled {
			fmt.Fprintln(out, "Google Calendar: connected")
		} else {
			fmt.Fprintln(out, "Google Calendar: NOT granted — its permission was left unapproved on the consent screen")
		}
	}
	if wantGmail {
		if gmEnabled {
			fmt.Fprintln(out, "Gmail: connected")
		} else {
			fmt.Fprintln(out, "Gmail: NOT granted — its permission was left unapproved on the consent screen")
		}
	}
	fmt.Fprintf(out, "Account id: %d\n", accountID)
}

// connectGoogleAccount runs the OAuth consent flow for accountID and records
// the result: which services actually got granted, the account's email
// (best-effort via the Gmail profile API when Gmail access was granted), and
// auth state. An account tied to a company signs in through the company's
// app as it stands and records it as the account's client (#1887).
func connectGoogleAccount(cmd *cobra.Command, cfg *config.Config, database *db.DB, accountID int64, wantCalendar, wantGmail, isNewRow bool) error {
	out := cmd.OutOrStdout()
	noOpen, _ := cmd.Flags().GetBool("no-open")
	appReturn, _ := cmd.Flags().GetBool("app-return")

	acct, err := database.GetGoogleAccount(accountID)
	if err != nil {
		return fmt.Errorf("loading account %d: %w", accountID, err)
	}
	if err := refuseStoppedOwnProject(cfg.WorkspaceDir(), acct); err != nil {
		return err
	}
	googleCfg, err := googleLoginOAuthConfig(cfg.WorkspaceDir(), acct)
	if err != nil {
		if isNewRow {
			rollbackGoogleAccount(database, cfg.WorkspaceDir(), accountID, cmd.ErrOrStderr())
		}
		return fmt.Errorf("%w: open your company's Watchtower link, or set WATCHTOWER_GOOGLE_CLIENT_ID for development", err)
	}
	scopes, err := googleScopesFor(googleCfg.ClientID, wantCalendar, wantGmail)
	if err != nil {
		if isNewRow {
			rollbackGoogleAccount(database, cfg.WorkspaceDir(), accountID, cmd.ErrOrStderr())
		}
		return fmt.Errorf("google account %d: %w", accountID, err)
	}
	token, checkedAt, err := googleLoginConsent(cmd, cfg, database, accountID, googleCfg, scopes, noOpen, appReturn, isNewRow)
	if err != nil {
		return err
	}
	// The address is asked before the token lock, from the grant in memory.
	calEnabled, gmEnabled, email := resolveGoogleConnectionResult(cmd.Context(), googleCfg, token, wantCalendar, wantGmail)
	login := googleLogin{cfg: googleCfg, token: token, recordClient: acct.CompanySlug != "", newRow: isNewRow}
	if login.recordClient {
		login.afterSave = func() error {
			if err := database.SetGoogleAccountClient(accountID, googleCfg.ClientID, acct.CompanySlug); err != nil {
				return fmt.Errorf("recording the account's client: %w", err)
			}
			return nil
		}
	}
	return recordGoogleConnection(cmd.Context(), out, cmd.ErrOrStderr(), flagConfig, cfg, database, accountID, checkedAt, login,
		googleConnectResult{wantCalendar: wantCalendar, wantGmail: wantGmail, calEnabled: calEnabled, gmEnabled: gmEnabled, email: email})
}

// addGoogleAccountForCompany is `google add --company <slug>`: the sign-in
// runs through the company's Google app (an unknown slug, or a company
// without one, fails before the browser opens), and the grant lands on the
// row of the same Google user when one exists — that row is re-tied to the
// company and records the company's client, so a person who had the account
// on the shared client keeps one row (#1887 Review Focus 5) — else on a new
// row tied to the company in the same insert. The same user is the same
// Gmail address (case-insensitive): a Calendar-only grant has no address and
// always gets a new row; a Gmail grant whose address cannot be read creates
// nothing.
func addGoogleAccountForCompany(cmd *cobra.Command, cfg *config.Config, database *db.DB, g *companybundle.Google, slug, label string, wantCalendar, wantGmail bool) error {
	grant, err := googleCompanyConsent(cmd, g, wantCalendar, wantGmail, "")
	if errors.Is(err, errGmailNeedsOwnProject) {
		return fmt.Errorf("company %s: %w", slug, err)
	}
	if err != nil {
		return err
	}
	accountID, err := googleGrantCalendarRow(cmd.Context(), cfg.WorkspaceDir(), database, grant, 0, cmd.ErrOrStderr())
	if err != nil {
		return err
	}
	_, err = recordGoogleCompanyGrant(cmd, cfg, database, grant, slug, label, accountID, false, grant.since)
	return err
}

// googleCompanyGrant is a finished consent through a company's Google app,
// not yet stored anywhere.
type googleCompanyGrant struct {
	cfg    calendar.GoogleOAuthConfig
	token  *calendar.OAuthToken
	result googleConnectResult
	// since is the grant's first purge check, taken before the consent
	// opened: the named row's check, or for a row found only by the grant
	// (its address, a Calendar-only row's login) the clock at the opening.
	// The row's checks and ok write hold every purge that started since
	// then against this grant (#2559).
	since string
}

// googleConsentOpened is the clock at a consent's opening (RFC 3339 UTC,
// second precision, as account_purges.started_at); a var so tests move it
// before a purge they run during the consent.
var googleConsentOpened = func() string { return time.Now().UTC().Format(time.RFC3339) }

// googleCompanyConsent runs the consent through g and reads the account's
// Gmail address; it stores nothing. since is the named row's purge check
// taken before it ("" for none: the clock right before the consent opens,
// as Slack's connectSince takes its sign-in's opening).
func googleCompanyConsent(cmd *cobra.Command, g *companybundle.Google, wantCalendar, wantGmail bool, since string) (googleCompanyGrant, error) {
	noOpen, _ := cmd.Flags().GetBool("no-open")
	appReturn, _ := cmd.Flags().GetBool("app-return")
	googleCfg := calendar.GoogleOAuthConfig{ClientID: g.ClientID, ClientSecret: g.ClientSecret}

	scopes, err := googleScopesFor(googleCfg.ClientID, wantCalendar, wantGmail)
	if err != nil {
		return googleCompanyGrant{}, err
	}
	if since == "" {
		since = googleConsentOpened()
	}
	token, err := runGoogleConsent(cmd, googleCfg, scopes, noOpen, appReturn)
	if err != nil {
		return googleCompanyGrant{}, err
	}
	calEnabled, gmEnabled, email := resolveGoogleConnectionResult(cmd.Context(), googleCfg, token, wantCalendar, wantGmail)
	if gmEnabled && email == "" {
		// Without the address the person's existing row cannot be found; a
		// second row for the same user is worse than asking again.
		return googleCompanyGrant{}, errors.New("google sign-in: could not read the Gmail address of the account — try again")
	}
	return googleCompanyGrant{cfg: googleCfg, token: token, since: since, result: googleConnectResult{
		wantCalendar: wantCalendar, wantGmail: wantGmail, calEnabled: calEnabled, gmEnabled: gmEnabled, email: email,
	}}, nil
}

// recordGoogleCompanyGrant lands grant on the row of the same Google user
// (accountID when not 0, see googleCompanyGrantRow; re-tied to slug) or on
// a new row tied to slug, and returns the row. since is the caller's
// earlier purge check of the row ("" for none): the row's check and ok write
// hold every purge that started since then against this login (#2521).
// A caller whose earlier pass found the row by the grant's address passes
// that row as accountID with byAddress, so it stays the row: removed since,
// the grant is refused (errGoogleAccountGone), never landed on a new row in
// its place. A row found by address (here or by the caller) must still hold
// that address under the lock. The checks here answer early; the last word
// on the row's identity is lockedGoogleLogin's, under the token lock right
// before the save (googleGrantRowIdentity, #2559).
func recordGoogleCompanyGrant(cmd *cobra.Command, cfg *config.Config, database *db.DB, grant googleCompanyGrant, slug, label string, accountID int64, byAddress bool, since string) (int64, error) {
	r := grant.result
	// A caller whose earlier lookup found no row passes no since: a row of
	// the address found now still holds every purge since the consent opened.
	id, checkedAt, err := googleCompanyGrantRow(database, grant, accountID, cmp.Or(since, grant.since))
	if err != nil {
		return 0, err
	}
	byAddress = byAddress || (accountID == 0 && id != 0)
	login := googleLogin{cfg: grant.cfg, token: grant.token, recordClient: true, newRow: id == 0, fitsEmail: true, byAddress: byAddress}
	if login.newRow {
		if id, err = database.CreateGoogleAccount(db.GoogleAccount{Label: label, ClientID: grant.cfg.ClientID, CompanySlug: slug}); err != nil {
			return 0, fmt.Errorf("creating account: %w", err)
		}
	} else {
		login.afterSave = func() error {
			if err := database.SetGoogleAccountClient(id, grant.cfg.ClientID, slug); err != nil {
				return fmt.Errorf("tying account %d to %s: %w", id, slug, err)
			}
			return nil
		}
		login.notice = fmt.Sprintf("Google account %d (%s) now signs in through %s's app.", id, r.email, slug)
	}
	if err := recordGoogleConnection(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(), flagConfig, cfg, database, id, checkedAt, login, r); err != nil {
		return 0, err
	}
	return id, nil
}

// errGrantTooNarrow is a grant that lacks a service the row it replaces
// syncs.
var errGrantTooNarrow = errors.New("the new sign-in lacks a service the account syncs")

// googleGrantCoversRow refuses a re-tie of account id whose new grant lacks
// a service the row already syncs (errGrantTooNarrow).
func googleGrantCoversRow(database *db.DB, id int64, calGranted, gmGranted bool) error {
	acct, err := loadGrantRow(database, id)
	if err != nil {
		return err
	}
	if (acct.CalendarEnabled && !calGranted) || (acct.GmailEnabled && !gmGranted) {
		return fmt.Errorf("%w: google account %d also syncs %s; run again with --calendar --gmail and approve both on the consent screen",
			errGrantTooNarrow, id, googleAccountServiceBadges(acct))
	}
	return nil
}

// errGrantOtherLogin is a grant signed in as another Google login than the
// account it was asked to move (--account) has on record.
var errGrantOtherLogin = errors.New("the sign-in is another Google login")

// errGrantAccountExists is a grant for --account whose address another
// account already holds: landing it would make two rows of one login.
var errGrantAccountExists = errors.New("another account already holds this Google login")

// googleCompanyGrantRow is the row a company's Google grant lands on:
// accountID when not 0 (`google add --client-id --account`, #2519 — its
// address on record, if any, must be the grant's, and no other row may hold
// that address), else the first account of the same Gmail address, or 0 for
// a new row. A grant that cannot replace that row's (it lacks a service the
// row syncs — errGrantTooNarrow — or the row's purge is running) is refused.
// checkedAt is the purge check's clock for the row's ok write ("" for a new
// row); since is this login's earlier check ("" for none), which the check
// then also holds a finished purge against and returns as checkedAt
// (refuseLoginDuringPurgeSince). It writes nothing.
func googleCompanyGrantRow(database *db.DB, grant googleCompanyGrant, accountID int64, since string) (id int64, checkedAt string, err error) {
	r := grant.result
	if accountID == 0 && r.email == "" {
		return 0, "", nil
	}
	accounts, err := database.ListGoogleAccounts()
	if err != nil {
		return 0, "", fmt.Errorf("listing accounts: %w", err)
	}
	id = accountID
	if id != 0 {
		if err := googleGrantFitsAccount(database, accounts, id, r.email); err != nil {
			return 0, "", err
		}
	} else {
		for _, a := range accounts {
			if strings.EqualFold(a.Email, r.email) {
				id = a.ID
				break
			}
		}
		if id == 0 {
			return 0, "", nil
		}
	}
	// The new grant replaces the row's: it must cover every service the row
	// syncs, or re-tying would silently switch one off.
	if err := googleGrantCoversRow(database, id, r.calEnabled, r.gmEnabled); err != nil {
		return 0, "", err
	}
	if checkedAt, err = refuseLoginDuringPurgeSince(database, "google", id, since); err != nil {
		return 0, "", err
	}
	return id, checkedAt, nil
}

// googleGrantRowIdentity is a Google login's row-identity decision, made in
// its token-lock hold right before the save (lockedGoogleLogin, #2559),
// after the row's existence and purge checks. With fitsEmail the row must
// still fit the grant's address: a row found by that address (byAddress)
// must still hold it — cleared or changed since by another login is
// errGrantOtherLogin —; a named or picked row follows googleGrantFitsAccount.
// The checks a grant makes before the lock only answer early; a login that
// changed the row in between is caught here.
func googleGrantRowIdentity(database *db.DB, id int64, email string, fitsEmail, byAddress bool) error {
	if !fitsEmail {
		return nil
	}
	if byAddress {
		acct, err := loadGrantRow(database, id)
		if err != nil {
			return err
		}
		if !strings.EqualFold(acct.Email, email) {
			return fmt.Errorf("%w: google account %d no longer holds %s (another sign-in changed it); try again",
				errGrantOtherLogin, id, email)
		}
		return nil
	}
	accounts, err := database.ListGoogleAccounts()
	if err != nil {
		return fmt.Errorf("listing accounts: %w", err)
	}
	return googleGrantFitsAccount(database, accounts, id, email)
}

// loadGrantRow loads account id, a row a grant was asked to land on and
// that existed when it was named or found: missing now, it was removed
// during the sign-in (errGoogleAccountGone, a refusal with a result line);
// any other error stays one.
func loadGrantRow(database *db.DB, id int64) (db.GoogleAccount, error) {
	acct, err := database.GetGoogleAccount(id)
	if errors.Is(err, sql.ErrNoRows) {
		return db.GoogleAccount{}, fmt.Errorf("google account %d: %w", id, errGoogleAccountGone)
	}
	if err != nil {
		return db.GoogleAccount{}, fmt.Errorf("loading account %d: %w", id, err)
	}
	return acct, nil
}

// googleAccountLogin is the Google login a refresh token signs in as: its
// primary calendar's id, which Google sets to the account's primary address.
// A var so tests answer it without Google.
var googleAccountLogin = func(ctx context.Context, googleCfg calendar.GoogleOAuthConfig, refreshToken string) (string, error) {
	client, err := calendar.NewClient(ctx, refreshToken, googleCfg)
	if err != nil {
		return "", err
	}
	return client.PrimaryCalendarID(ctx)
}

// googleLoginLookupTimeout bounds asking Google for one row's login.
const googleLoginLookupTimeout = 20 * time.Second

// googleGrantCalendarRow is the row a grant through a company's or an own
// Google app moves when no row was named (accountID 0, #2522): when no row
// has the grant's address on record, the first Calendar-only row (calendar
// on, no address — a sign-in without Gmail never reads one) whose own token
// signs in as that address (googleAccountLogin), else 0. The caller passes
// it on as the row to move, so googleCompanyGrantRow checks it as it does a
// named one. A named row, a grant without an address or without Calendar,
// or an address on record returns accountID unchanged. Purged and removed
// rows are not asked; neither is an own project the policy stops (never
// refreshed, POLICY-03). A row whose token cannot answer (none on disk,
// revoked, offline) or whose policy verdict cannot be read is skipped with a
// warning to warnOut: the grant then adds a row, as before. A cancelled ctx
// ends the lookup with its error. The row's purge checks hold every purge
// that started since the grant's consent opened (grant.since), so one that
// starts during this lookup refuses the grant (#2559). It writes nothing.
func googleGrantCalendarRow(ctx context.Context, workspaceDir string, database *db.DB, grant googleCompanyGrant, accountID int64, warnOut io.Writer) (int64, error) {
	email := grant.result.email
	// A grant without Calendar adds a row, as before: it could not replace a
	// Calendar row's grant (errGrantTooNarrow).
	if accountID != 0 || email == "" || !grant.result.calEnabled {
		return accountID, nil
	}
	accounts, err := database.ListGoogleAccounts()
	if err != nil {
		return 0, fmt.Errorf("listing accounts: %w", err)
	}
	for _, a := range accounts {
		if strings.EqualFold(a.Email, email) {
			return 0, nil // googleCompanyGrantRow finds it by address
		}
	}
	for _, a := range accounts {
		if a.Email != "" || !a.CalendarEnabled || a.Status == "purged" || a.Status == "removed" {
			continue
		}
		stopped, err := googleOwnProjectStopped(policy.Current(), workspaceDir, a)
		if err != nil {
			fmt.Fprintf(warnOut, "warning: could not tell whether google account %d may sign in: %v\n", a.ID, err)
			continue
		}
		if stopped {
			continue
		}
		login, err := googleRowLogin(ctx, workspaceDir, a)
		if err != nil {
			// A stopped command (SIGTERM, a cancelled sign-in) ends here,
			// before anything is written, instead of adding a row.
			if ctx.Err() != nil {
				return 0, fmt.Errorf("finding the account of %s: %w", email, ctx.Err())
			}
			fmt.Fprintf(warnOut, "warning: could not tell which Google login account %d is: %v\n", a.ID, err)
			continue
		}
		if strings.EqualFold(login, email) {
			return a.ID, nil
		}
	}
	return 0, nil
}

// googleRowLogin asks Google which login account a's stored token signs in
// as, through the account's own client.
func googleRowLogin(ctx context.Context, workspaceDir string, a db.GoogleAccount) (string, error) {
	token, err := calendar.NewAccountTokenStore(workspaceDir, a.ID).Load()
	if err != nil {
		return "", fmt.Errorf("loading its token: %w", err)
	}
	if token.RefreshToken == "" {
		return "", errors.New("its token has no refresh token")
	}
	googleCfg, _, err := resolveGoogleOAuthConfigForAccount(workspaceDir, a)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, googleLoginLookupTimeout)
	defer cancel()
	return googleAccountLogin(ctx, googleCfg, token.RefreshToken)
}

// googleGrantFitsAccount refuses landing a grant for address email on
// account id when the row is gone (errGoogleAccountGone), has another
// address on record (errGrantOtherLogin), or has none while another row
// already holds email (errGrantAccountExists). A row that holds email
// itself fits whatever other rows hold: an install can carry rows of one
// address (#2522), and the grant lands on the one it found or was named.
func googleGrantFitsAccount(database *db.DB, accounts []db.GoogleAccount, id int64, email string) error {
	acct, err := loadGrantRow(database, id)
	if err != nil {
		return err
	}
	if acct.Email != "" && strings.EqualFold(acct.Email, email) {
		return nil
	}
	if acct.Email != "" {
		return fmt.Errorf("%w: google account %d is %s, the sign-in was %s; sign in as %s",
			errGrantOtherLogin, id, acct.Email, cmp.Or(email, "an unknown address"), acct.Email)
	}
	for _, a := range accounts {
		if a.ID != id && email != "" && strings.EqualFold(a.Email, email) {
			return fmt.Errorf("%w: %s is google account %d; move that account instead", errGrantAccountExists, email, a.ID)
		}
	}
	return nil
}

// googleConnectResult is what one consent asked for and what it granted.
type googleConnectResult struct {
	wantCalendar, wantGmail bool
	calEnabled, gmEnabled   bool
	email                   string
}

// googleLogin is one Google sign-in's save: the token, the client it was
// issued to, and what goes with them.
type googleLogin struct {
	cfg   calendar.GoogleOAuthConfig
	token *calendar.OAuthToken
	// recordClient: the login writes the client its token was issued to
	// (saved client — a company's or an own project's
	// account). Without it the row's saved client, if any, is not this
	// login's: never written, never dropped (#2560).
	recordClient bool
	// afterSave (nil for none) is the row writes that go with the files
	// (the company tie), run under the token lock right after the save.
	afterSave func() error
	// notice (empty for none) is printed once the login landed.
	notice string
	// newRow: a row this command created, rolled back when the login does
	// not land (rollbackNewGoogleRow).
	newRow bool
	// fitsEmail: the grant must still fit the row by its address under the
	// lock (googleGrantRowIdentity) and still cover every service the row
	// syncs (googleGrantCoversRow) — a company's or an own project's grant,
	// which lands on the row its address names. A Re-login of a known row
	// (connectGoogleAccount) only needs the row to exist.
	fitsEmail bool
	// byAddress: the row was found by the grant's address (not named, nor
	// the Calendar-only row googleGrantCalendarRow picked): under the lock
	// it must still hold that address (errGrantOtherLogin otherwise).
	byAddress bool
}

// errGoogleAccountGone is a login whose row was removed (`google remove`)
// while its consent ran: it writes nothing.
var errGoogleAccountGone = errors.New("the account was removed during the sign-in; add it again")

// recordGoogleConnection stores a finished consent for accountID — token,
// client, granted services, email, auth state — in one token-lock hold
// (lockedGoogleLogin), reports it, and turns on the global sync switch for
// every service the consent granted (#740). A re-consent counts too:
// reconnecting a service is asking for it to sync, so a switch the owner
// turned off in Settings comes back on (owner decision 2026-10-14). The
// account is connected once the row is written, so a failed switch write is
// a warning, not a failed connect (the Calendar tab offers Turn On Calendar
// Sync). checkedAt is the login's first purge check ("" for a new row).
func recordGoogleConnection(ctx context.Context, out, errOut io.Writer, configPath string, cfg *config.Config, database *db.DB, accountID int64, checkedAt string, l googleLogin, r googleConnectResult) error {
	if err := lockedGoogleLogin(ctx, cfg.WorkspaceDir(), database, accountID, checkedAt, l, r, errOut); err != nil {
		return err
	}
	if l.notice != "" {
		fmt.Fprintln(out, l.notice)
	}
	printGoogleConnectionResult(out, r.wantCalendar, r.wantGmail, r.calEnabled, r.gmEnabled, accountID)
	if err := enableGoogleSyncSwitches(configPath, cfg, r.calEnabled, r.gmEnabled); err != nil {
		fmt.Fprintf(errOut, "warning: account connected, but turning its sync on failed: %v\n", err)
	}
	return nil
}

// lockedGoogleLogin is a Google login's one token-lock hold (lockGoogleToken,
// PURGE-02 #2559): the row must still exist (else errGoogleAccountGone —
// `google remove` deletes it under the same lock), the purge check since
// checkedAt, the row's identity and, for a company's or own project's grant,
// its service coverage (errGrantTooNarrow), the save (the token and, with recordClient, its client first —
// saveGoogleGrant — then afterSave), and the conditional ok that also
// writes the address and services (db.SetGoogleAccountLoginOK; a login
// always clears a Re-login mark, and a check relies on it to clear its own
// Replace mark). A purge's delete takes the same lock, so it never lands
// between the save and the ok; a stale login is refused before it saves, so
// a newer login's token stays. When the login does not land:
//   - refused by a purge, or its row gone: what it saved is deleted;
//   - a new row (any other failure): it is rolled back with what it saved,
//     while nothing else used it (rollbackNewGoogleRow);
//   - an existing row whose save or ok write failed for another reason
//     keeps what was saved, as before: its status is left as it was.
func lockedGoogleLogin(ctx context.Context, workspaceDir string, database *db.DB, accountID int64, checkedAt string, l googleLogin, r googleConnectResult, warnOut io.Writer) error {
	store := calendar.NewAccountTokenStore(workspaceDir, accountID)
	unlock, err := lockGoogleToken(ctx, store)
	if err != nil {
		if l.newRow {
			rollbackNewGoogleRow(database, workspaceDir, accountID, false, false, warnOut)
		}
		return fmt.Errorf("saving token: %w", err)
	}
	defer unlock()
	saved := false
	undo := func(err error) error {
		gone := errors.Is(err, errGoogleAccountGone)
		if !gone && !errors.Is(err, errLoginDuringPurge) {
			// An ok write on a row deleted since reads as a plain failure.
			if _, gerr := database.GetGoogleAccount(accountID); errors.Is(gerr, sql.ErrNoRows) {
				gone = true
			}
		}
		switch {
		case gone || errors.Is(err, errLoginDuringPurge):
			if saved {
				if dropErr := dropGoogleLogin(workspaceDir, accountID, l.recordClient); dropErr != nil {
					err = errors.Join(err, fmt.Errorf("removing the new sign-in of google account %d: %w", accountID, dropErr))
				}
			}
		case l.newRow:
			rollbackNewGoogleRow(database, workspaceDir, accountID, saved, true, warnOut)
		}
		return err
	}
	// Exists → purge check → fit → save: a removed row is "gone", not a
	// purge refusal (its ledger row outlives it).
	if _, err := loadGrantRow(database, accountID); err != nil {
		return undo(err)
	}
	if checkedAt, err = refuseLoginDuringPurgeSince(database, "google", accountID, checkedAt); err != nil {
		return undo(err)
	}
	if err := googleGrantRowIdentity(database, accountID, r.email, l.fitsEmail, l.byAddress); err != nil {
		return undo(err)
	}
	// A company's or an own project's grant replaces the row's: it must
	// still cover every service the row syncs — another login may have
	// turned one on since the check before the lock.
	if l.fitsEmail {
		if err := googleGrantCoversRow(database, accountID, r.calEnabled, r.gmEnabled); err != nil {
			return undo(err)
		}
	}
	if err := saveGoogleGrant(workspaceDir, accountID, l.cfg, l.recordClient, l.token); err != nil {
		return undo(err) // saveGoogleGrant wrote no token and put the previous client back
	}
	saved = true
	if l.afterSave != nil {
		if err := l.afterSave(); err != nil {
			return undo(err)
		}
	}
	if err := loginOKError("google", accountID, database.SetGoogleAccountLoginOK(accountID, checkedAt, r.email, r.calEnabled, r.gmEnabled)); err != nil {
		return undo(err)
	}
	return nil
}

// dropGoogleLogin deletes what a login saved: the token and, when it wrote
// one (recordClient), the saved client. The caller holds the lock.
func dropGoogleLogin(workspaceDir string, accountID int64, recordClient bool) error {
	err := calendar.NewAccountTokenStore(workspaceDir, accountID).Delete()
	if recordClient {
		err = errors.Join(err, calendar.NewCredentialStore(workspaceDir, accountID).Delete())
	}
	return err
}

// rollbackNewGoogleRow undoes a login on a row its command created, only
// while nothing else used the row: no token but this login's (ours: it
// saved one), and no ok ever written on it — checked in the delete's own
// statement (db.DeleteUnconfirmedGoogleAccount), so an ok that lands first
// keeps the row and one that comes after finds it gone. locked: the caller
// holds the token lock, so once the row is gone its files go too (the
// token, and the credentials the login wrote — rollbackGoogleAccount's
// pair) — also when the delete itself fails and a fresh read still shows
// the row unconfirmed (it then stays with no token, asking for a login);
// without it no file is
// touched — another login mid-hold on that id then finds its ok refused
// (row gone) and drops its own files.
func rollbackNewGoogleRow(database *db.DB, workspaceDir string, accountID int64, ours, locked bool, warnOut io.Writer) {
	store := calendar.NewAccountTokenStore(workspaceDir, accountID)
	if !ours {
		has, err := store.Exists()
		if err != nil {
			fmt.Fprintf(warnOut, "warning: keeping account %d: cannot tell whether it is signed in: %v\n", accountID, err)
		}
		if err != nil || has {
			return
		}
	}
	deleted, err := deleteUnconfirmedGoogleAccount(database, accountID)
	if err != nil {
		fmt.Fprintf(warnOut, "warning: failed to roll back orphaned account %d: %v\n", accountID, err)
		// A failed delete (busy before its predicate ran) proves nothing:
		// this login's files go only when a fresh read shows the row
		// unconfirmed — under the lock no login can confirm it after that,
		// and the row stays with no token, asking for a login.
		deleted = locked && googleRowUnconfirmed(database, accountID, warnOut)
	}
	if !deleted || !locked {
		return
	}
	if err := errors.Join(store.Delete(), calendar.NewCredentialStore(workspaceDir, accountID).Delete()); err != nil {
		fmt.Fprintf(warnOut, "warning: failed to remove the sign-in of account %d: %v\n", accountID, err)
	}
}

// deleteUnconfirmedGoogleAccount is db.DeleteUnconfirmedGoogleAccount; a
// var so tests make it fail.
var deleteUnconfirmedGoogleAccount = (*db.DB).DeleteUnconfirmedGoogleAccount

// googleRowUnconfirmed reports whether account id has no ok on record
// (access_ok_at empty); a failed read is false, with a warning, so the
// caller keeps the files.
func googleRowUnconfirmed(database *db.DB, id int64, warnOut io.Writer) bool {
	var okAt string
	if err := database.QueryRow(`SELECT access_ok_at FROM google_accounts WHERE id = ?`, id).Scan(&okAt); err != nil {
		fmt.Fprintf(warnOut, "warning: keeping the sign-in of account %d: reading it failed: %v\n", id, err)
		return false
	}
	if okAt != "" {
		fmt.Fprintf(warnOut, "warning: keeping the sign-in of account %d: it was confirmed\n", id)
		return false
	}
	return true
}

// enableGoogleSyncSwitches turns on the global `calendar.enabled` /
// `gmail.enabled` daemon-phase switches for the given services.
// `wireGoogleSyncers` wires a syncer only when both the switch and the
// account's flag are on. Both switches default to on (#757), so this matters
// for a config that carries an explicit `enabled: false` — without it a newly
// connected account would never sync. Called from the one connect path every
// surface shares (onboarding, Settings, the Calendar tab, the CLI). A switch
// already on is not rewritten.
func enableGoogleSyncSwitches(configPath string, cfg *config.Config, calGranted, gmGranted bool) error {
	if calGranted && !cfg.Calendar.Enabled {
		if err := setConfigKey(configPath, "calendar.enabled", true); err != nil {
			return err
		}
	}
	if gmGranted && !cfg.Gmail.Enabled {
		if err := setConfigKey(configPath, "gmail.enabled", true); err != nil {
			return err
		}
	}
	return nil
}

// rollbackGoogleAccount deletes accountID's row and saved client
// (best-effort) after a failed connect on a row this command just created —
// otherwise a login failure leaves an orphaned ghost account that can never
// sync since no working token was ever written for it.
func rollbackGoogleAccount(database *db.DB, workspaceDir string, accountID int64, warnOut io.Writer) {
	if err := calendar.NewCredentialStore(workspaceDir, accountID).Delete(); err != nil {
		fmt.Fprintf(warnOut, "warning: failed to remove the sign-in client of account %d: %v\n", accountID, err)
	}
	if err := database.UndoNewGoogleAccount(accountID); err != nil {
		fmt.Fprintf(warnOut, "warning: failed to roll back orphaned account %d: %v\n", accountID, err)
	}
}

// disconnectGoogleService disables one service flag on google_accounts row
// #1 — the `gmail logout`/`calendar logout` alias. The Google grant is
// revoked only once BOTH flags end up false: a single OAuth grant can cover
// both scopes, so revoking while the other service is still enabled would
// silently break it too. Once both are false the saved token is deleted as
// housekeeping, but the account row stays — `google remove` deletes the
// account itself.
//
// "Account #1" here means accounts[0] — the oldest surviving row
// (ListGoogleAccounts orders by id ASC), NOT literally the row whose id
// column equals 1. This is deliberate and matches resolveAccountOneForLogin
// (used by `google login`/`gmail login`/`calendar login` without --account):
// that function also resolves to whatever ensureLegacyGoogleAccount reports,
// which is likewise the first row by id. So if id=1 is ever removed via
// `google remove 1`, the next-oldest remaining account transparently becomes
// the new "account #1" for every one of these aliases — consistent, not a
// bug, even though no code enforces id==1 anywhere.
//
// It returns the id of the account it disconnected, or 0 when no Google
// account exists, so `calendar logout` can scope its purge to that account.
func disconnectGoogleService(cmd *cobra.Command, cfg *config.Config, database *db.DB, service string) (int64, error) {
	accounts, err := database.ListGoogleAccounts()
	if err != nil {
		return 0, fmt.Errorf("listing accounts: %w", err)
	}
	out := cmd.OutOrStdout()
	if len(accounts) == 0 {
		fmt.Fprintln(out, "No Google account connected.")
		return 0, nil
	}
	id := accounts[0].ID

	// The flags and the saved token change in one token-lock hold, so no
	// login's check → save → ok lands between them: a login before it is
	// logged out with its own token, one after it turns the service back on
	// with its token (#2559). Revoking is network: after the lock — so a
	// Re-login whose hold completes between this unlock and the revoke can
	// have its new grant killed by Google's revoke (accepted, PURGE-02: the
	// sync then marks the account revoked and it asks for another Re-login).
	store := calendar.NewAccountTokenStore(cfg.WorkspaceDir(), id)
	var toRevoke string
	allOff := false
	err = removeSignIn(cmd.Context(), store.Lock, func() error {
		acct, err := database.GetGoogleAccount(id)
		if err != nil {
			return fmt.Errorf("loading account %d: %w", id, err)
		}
		calendarEnabled, gmailEnabled := acct.CalendarEnabled, acct.GmailEnabled
		switch service {
		case "calendar":
			calendarEnabled = false
		case "gmail":
			gmailEnabled = false
		}
		if calendarEnabled || gmailEnabled {
			if err := database.UpdateGoogleAccountConnection(acct.ID, acct.Email, calendarEnabled, gmailEnabled); err != nil {
				return fmt.Errorf("updating account: %w", err)
			}
			// Clear a previously recorded plain error so the Desktop popup
			// dismisses. No authenticated call was made: the access facts
			// stay (a revocation, and a purge it scheduled, are not cleared
			// by a disconnect, #601).
			return database.ClearGoogleAccountError(acct.ID)
		}
		allOff = true
		// The sign-in goes before the flags, as in removeGoogleAccount: what
		// cannot be deleted leaves the service on. The old one-account files
		// too: they would sign the account in again at the next start.
		refreshToken, err := googleTokenToRevoke(store)
		if err != nil {
			return err
		}
		for _, s := range []fileStore{
			legacyFile(calendar.LegacyTokenFile(cfg.WorkspaceDir())),
			legacyFile(gmail.LegacyTokenFile(cfg.WorkspaceDir())),
			store,
		} {
			if err := s.Delete(); err != nil {
				return fmt.Errorf("deleting the sign-in: %w", err)
			}
		}
		toRevoke = refreshToken
		if err := database.UpdateGoogleAccountConnection(acct.ID, acct.Email, calendarEnabled, gmailEnabled); err != nil {
			return fmt.Errorf("updating account: %w", err)
		}
		return nil
	})
	if toRevoke != "" {
		if revokeErr := revokeGoogleGrant(cmd.Context(), toRevoke); revokeErr != nil {
			fmt.Fprintf(out, "Warning: could not revoke the grant at Google: %v\n", revokeErr)
		}
	}
	if err != nil {
		return 0, err
	}
	if !allOff {
		fmt.Fprintf(out, "%s disconnected.\n", googleServiceLabel(service))
		return id, nil
	}
	fmt.Fprintf(out, "%s disconnected. No Google services remain connected on account %d — run 'watchtower google remove %d' to remove it entirely.\n",
		googleServiceLabel(service), id, id)
	return id, nil
}

// googleSignInState is a Google account's sign-in in the status commands.
func googleSignInState(has bool, err error) string {
	switch {
	case err != nil:
		return "unknown"
	case has:
		return "connected"
	}
	return "token missing"
}

func googleServiceLabel(service string) string {
	if service == "calendar" {
		return "Google Calendar"
	}
	return "Gmail"
}

func googleAccountDisplayName(a db.GoogleAccount) string {
	if a.Email != "" {
		return a.Email
	}
	if a.Label != "" {
		return a.Label
	}
	return "(unnamed)"
}

func googleAccountServiceBadges(a db.GoogleAccount) string {
	var services []string
	if a.CalendarEnabled {
		services = append(services, "calendar")
	}
	if a.GmailEnabled {
		services = append(services, "gmail")
	}
	if len(services) == 0 {
		return "none"
	}
	return strings.Join(services, ",")
}

// readLineFromStdin reads one line (trimmed) from cmd's stdin — used for
// --client-secret-stdin, so a client secret never appears as a flag/argv,
// which would leak into `ps`.
func readLineFromStdin(cmd *cobra.Command) (string, error) {
	line, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	line = strings.TrimSpace(line)
	if line == "" {
		return "", fmt.Errorf("client secret must not be empty")
	}
	return line, nil
}
