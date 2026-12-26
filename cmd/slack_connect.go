package cmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/auth"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/oauthpage"
	"watchtower/internal/policy"
	watchtowerslack "watchtower/internal/slack"
	"watchtower/internal/slackauth"
	"watchtower/internal/slackconnect"
	"watchtower/internal/slackmode"
)

var slackConnectCmd = &cobra.Command{
	Use:   "connect (--team T --client C | --code CODE) [--account N]",
	Short: "Connect a Slack workspace through its company's Watchtower app",
	Long: "Connects a Slack workspace through the company's own Watchtower app with PKCE\n" +
		"(no client secret): binds the loopback listener on 127.0.0.1:18551, opens Slack's\n" +
		"sign-in in the browser and stores the account when Slack redirects back.\n\n" +
		"The team and client come from the connect link on the app's About page, or from\n" +
		"its code <team id>:<client id>. A workspace that already has an account is\n" +
		"re-bound to the app on that same account (its history stays); --account picks\n" +
		"the account. While the Watchtower app is open it holds the port: connect from\n" +
		"Connections → Slack instead.",
	Args: cobra.NoArgs,
	RunE: runSlackConnect,
}

var slackConnectServeCmd = &cobra.Command{
	Use:   "serve",
	Short: "Hold the Slack connect listener for the Watchtower app (JSON lines on stdin/stdout)",
	Long: "The Watchtower app's child: holds 127.0.0.1:18551, reports one JSON object per\n" +
		"line on stdout (listening, port_busy, link, browser, connected, failed, busy,\n" +
		"company_link, company_vendor, company_done) and reads commands as JSON lines on\n" +
		"stdin (start, confirm, cancel, company_dismiss, company_connect, company_skip,\n" +
		"company_stop). It exits when stdin closes; a running company chain stops then.",
	Args: cobra.NoArgs,
	RunE: runSlackConnectServe,
}

func init() {
	slackConnectCmd.Flags().String("team", "", "the workspace's team id (from the connect link)")
	slackConnectCmd.Flags().String("client", "", "the company app's client id (from the connect link)")
	slackConnectCmd.Flags().String("code", "", "the connect code <team id>:<client id>")
	slackConnectCmd.Flags().Int64("account", 0, "existing account id to connect (default: the workspace's account, or a new one)")
	slackConnectCmd.Flags().Bool("no-open", false, "print the sign-in URL instead of opening a browser")
	slackConnectCmd.Flags().Bool("app-return", false, "bring the Watchtower app back to the front when done")
	slackConnectCmd.Flags().Bool("json", false, "print the result as one JSON line (the serve event)")

	slackConnectCmd.AddCommand(slackConnectServeCmd)
	slackCmd.AddCommand(slackConnectCmd)
}

// slackConnectPortBusyExitCode is the one-shot connect's exit when another
// process (the Watchtower app's child) holds the port. It shares 2 with the
// one-shot's usage errors: both mean "nothing was started, read stderr".
const slackConnectPortBusyExitCode = 2

// slackConnectServePortBusyExitCode is serve's exit after port_busy. Serve
// has its own code: the Desktop reads the port_busy line, and the exit
// status only tells a busy port (3) from a crash (1) or a clean stdin EOF
// (0) in logs and the serve tests; nothing parses the one-shot's 2 there.
const slackConnectServePortBusyExitCode = 3

// slackConnectDeps are the connect flow's outside edges; tests swap them.
type slackConnectDeps struct {
	port        int
	listen      func(port int) (net.Listener, error)
	exchange    slackconnect.Exchanger
	openBrowser func(rawURL string)
	clock       slackconnect.Clock
	// chainLogins are the company chain's non-Slack sign-ins; nil is the
	// production children (execVendorLogins).
	chainLogins map[string]vendorLogin
	// connState, when set, is the listener's http.Server ConnState hook (a
	// test learns when a request is active, so a shutdown must wait for it).
	connState func(net.Conn, http.ConnState)
}

// newSlackConnectDeps returns the production edges: port 18551, Slack's
// oauth.v2.access and the default browser.
var newSlackConnectDeps = func() slackConnectDeps {
	return slackConnectDeps{
		port:        slackconnect.Port,
		listen:      slackconnect.Listen,
		exchange:    slackconnect.DefaultExchanger(),
		openBrowser: auth.OpenBrowser,
		clock:       slackconnect.SystemClock{},
	}
}

// Failure reasons of the connect flow beyond slackconnect's outcomes (the
// `reason` of a `failed` event).
const (
	slackConnectReasonOtherUser    = "other_user"
	slackConnectReasonPolicy       = "policy"
	slackConnectReasonPurgeRunning = "purge_running"
)

var (
	// errSlackOtherUser is A18: a re-bind signed in as another Slack user
	// than the account's; the account's history belongs to its user.
	errSlackOtherUser = errors.New("signed in as someone else; nothing was changed")
	// errSlackTeamMismatch marks a sign-in into another team than the one
	// the connection (or the account's data) is for.
	errSlackTeamMismatch = errors.New("signed in to another Slack workspace")
)

// slackTeamMismatchError carries a team refusal's own text while matching
// errSlackTeamMismatch.
type slackTeamMismatchError struct{ msg string }

func (e *slackTeamMismatchError) Error() string { return e.msg }
func (e *slackTeamMismatchError) Unwrap() error { return errSlackTeamMismatch }

// slackConnectReason maps an account-write error to a `failed` reason.
func slackConnectReason(err error) string {
	switch {
	case errors.Is(err, policy.ErrNotAllowed):
		return slackConnectReasonPolicy
	case errors.Is(err, errLoginDuringPurge):
		return slackConnectReasonPurgeRunning
	case errors.Is(err, errSlackOtherUser):
		return slackConnectReasonOtherUser
	case errors.Is(err, errSlackTeamMismatch):
		return string(slackconnect.OutcomeTeamMismatch)
	default:
		return string(slackconnect.OutcomeOther)
	}
}

// writeConnectedAccount stores a connect flow's grant: the one write path
// of every PKCE connect (ask #1425, A6). The row is slackConnectRow's:
// t.AccountID when set, else the team's visible row, else (#2508) the
// team's hidden row of the grant's Slack user, else a new one, created only
// after the grant passed every check.
// On an existing row the home-team check and the same-user check (A18) run
// before any write, and an explicit target is refused while another
// visible account holds the team. A re-bound hidden row comes back ok and
// enabled; its data was kept (SLACK-01) and stays. Under the account's
// token lock the purge is checked once more (a purge that started meanwhile
// wins, PURGE-02), then the saved token is saved first (atomic: a failure
// leaves the old file and the old token keeps syncing), then the row's
// connection, app, refresh expiry and auth state; a crash between the two
// is repaired by the next token read, which takes the file's client and app
// id (the file is the truth). The old token is dropped, not revoked (A21).
// The account id, its data and its sync position are never touched, and
// nothing is soft-removed (SLACK-01). reboundFrom is the client id the row
// had when this connect moved it to another app, else "". Warnings go to
// warn. A t.CompanySlug ties the row to that company: a new row in its
// insert, an existing one right after its grant is written (a crash between
// the two leaves the row on the company's client, untied, and the next
// chain run ties it).
func writeConnectedAccount(ctx context.Context, cfg *config.Config, database *db.DB, t slackconnect.Target, g slackconnect.Grant, since string, warn io.Writer) (accountID int64, reboundFrom string, err error) {
	if err := sourceRefusal("slack"); err != nil {
		return 0, "", err
	}
	if g.TeamID != t.TeamID {
		return 0, "", &slackTeamMismatchError{msg: fmt.Sprintf(
			"Slack signed you in to workspace %s, not %s; nothing was connected", g.TeamID, t.TeamID)}
	}
	id, err := slackConnectRow(database, t)
	if err != nil {
		return 0, "", err
	}
	// since is the connect's first purge check (connectSince): a purge that
	// started since — even one that ran to its end while the consent was
	// open — refuses the write (PURGE-02, #2521). "": none before this.
	if id != 0 {
		// Early, before the network; checked again under the lock.
		if since, err = refuseSlackConnectDuringPurge(database, id, since); err != nil {
			return 0, "", err
		}
	}
	identity, err := resolveSlackIdentity(ctx, g.AccessToken)
	if err != nil {
		return 0, "", fmt.Errorf("resolving slack identity: %w", err)
	}
	if identity.TeamID != t.TeamID {
		return 0, "", &slackTeamMismatchError{msg: fmt.Sprintf(
			"the Slack token is for workspace %s, not %s; nothing was connected", identity.TeamID, t.TeamID)}
	}
	if id == 0 {
		// The user is known now: a hidden row of that user comes back.
		if id, err = teamRowForConnect(database, t.TeamID, 0, identity.UserID); err != nil {
			return 0, "", err
		}
		if id == 0 {
			return writeNewSlackAccount(ctx, cfg, database, identity, g, t.CompanySlug, warn)
		}
		// Early for the hidden row too; checked again under the lock.
		if since, err = refuseSlackConnectDuringPurge(database, id, since); err != nil {
			return 0, "", err
		}
	}
	reboundFrom, err = writeSlackGrant(ctx, cfg, database, id, identity, g, t.CompanySlug, since, warn)
	if err != nil {
		return 0, "", err
	}
	afterSlackConnect(database, t.TeamID, warn)
	return id, reboundFrom, nil
}

// errSlackTeamHasLiveRow refuses an explicit target while another visible
// account already holds the team: the connect would leave two live rows.
var errSlackTeamHasLiveRow = errors.New("another Slack account is already connected to this workspace")

// slackRowHidden reports a row the Connections list hides (#2509): removed
// (slack remove) or purged (its data deleted). Such a row never blocks a
// connect and is never named by a refusal; a connect of its team by the
// Slack user it was re-binds it (teamRowForConnect).
func slackRowHidden(status string) bool {
	return status == "removed" || status == "purged"
}

// slackConnectRow picks the account a connect writes before its grant is
// known — one rule for the Slack pane's connect link or code, Re-login and the
// company chain (#2508): t.AccountID (refused only while another visible
// account holds t's team; a hidden one is left as it is), else the team's
// newest visible row (re-bound), else 0. With 0, writeConnectedAccount
// looks again once the grant's user is known: a hidden row of that user is
// re-bound, otherwise writeNewSlackAccount creates a new row.
func slackConnectRow(database *db.DB, t slackconnect.Target) (int64, error) {
	if t.AccountID != 0 {
		if _, err := database.GetSlackAccount(t.AccountID); err != nil {
			return 0, fmt.Errorf("account %d not found: %w", t.AccountID, err)
		}
	}
	row, err := teamRowForConnect(database, t.TeamID, t.AccountID, "")
	if err != nil {
		return 0, err
	}
	switch {
	case t.AccountID != 0 && row != 0:
		return 0, fmt.Errorf("account %d is on this workspace already; use Reconnect on it: %w", row, errSlackTeamHasLiveRow)
	case t.AccountID != 0:
		return t.AccountID, nil
	default:
		return row, nil
	}
}

// teamRowForConnect returns the account other than except whose home team
// is team: the newest visible one, else, when user (a grant's Slack user
// id) is given, the newest hidden one that user was signed in as, else 0.
// A hidden row of another user is never picked: re-binding it would fail
// the same-user check (A18) on a row the list does not show, and no later
// connect could get past it. refuseDuplicateSlackTeam keeps the visible
// rows single.
func teamRowForConnect(database *db.DB, team string, except int64, user string) (int64, error) {
	accounts, err := database.ListSlackAccounts()
	if err != nil {
		return 0, err
	}
	var visibleID, hiddenID int64
	for _, a := range accounts { // oldest first: a later match is newer
		if a.ID == except {
			continue
		}
		home, err := database.SlackAccountHomeTeam(a)
		if err != nil {
			return 0, err
		}
		switch {
		case home.ID != team:
		case !slackRowHidden(a.Status):
			visibleID = a.ID
		case user != "" && a.CurrentUserID == watchtowerslack.Namespace(a.ID, user):
			hiddenID = a.ID
		}
	}
	if visibleID != 0 {
		return visibleID, nil
	}
	return hiddenID, nil
}

// writeNewSlackAccount creates the row (tied to company slug, "" = none) for
// a checked grant and writes it; a failure rolls the row back (and drops its
// token).
func writeNewSlackAccount(ctx context.Context, cfg *config.Config, database *db.DB, identity slackIdentity, g slackconnect.Grant, slug string, warn io.Writer) (int64, string, error) {
	if err := refuseDuplicateSlackTeam(database, 0, identity); err != nil {
		return 0, "", err
	}
	id, err := database.CreateSlackAccount(db.SlackAccount{CompanySlug: slug})
	if err != nil {
		return 0, "", fmt.Errorf("creating account: %w", err)
	}
	store := watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id)
	err = withSlackTokenLock(ctx, store, func() error {
		tok := slackGrantToken(g, identity, time.Now())
		if err := store.Save(tok); err != nil {
			return fmt.Errorf("saving token: %w", err)
		}
		if err := writeSlackGrantRow(database, id, identity, watchtowerslack.Namespace(id, identity.UserID), tok, ""); err != nil {
			// The token was saved for this row only: a rolled-back row keeps no token.
			if delErr := store.Delete(); delErr != nil {
				err = errors.Join(err, fmt.Errorf("removing the token of rolled-back slack account %d: %w", id, delErr))
			}
			return err
		}
		return nil
	})
	if err != nil {
		rollbackSlackAccount(database, id, warn)
		return 0, "", err
	}
	afterSlackConnect(database, identity.TeamID, warn)
	return id, "", nil
}

// connectSince is a Slack connect's first purge check, as writeConnectedAccount
// takes it: the earlier of the caller's preflight check (refuseLoginDuringPurge's
// checkedAt, "" for none) and the moment the flow's sign-in opened
// (slackconnect.Result.Opened, zero for none), RFC 3339 UTC seconds (#2521).
func connectSince(preflight string, opened time.Time) string {
	if opened.IsZero() {
		return preflight
	}
	o := opened.UTC().Format(time.RFC3339)
	if preflight != "" && preflight < o {
		return preflight
	}
	return o
}

// writeSlackGrant checks the grant's identity against existing account id
// and, when it may be stored, writes the saved token and then the row under
// the account's token lock; a slug other than "" then ties the row to that
// company. since is the caller's first purge check of the row: the check
// under the lock and the ok hold every purge since then against this login.
func writeSlackGrant(ctx context.Context, cfg *config.Config, database *db.DB, id int64, identity slackIdentity, g slackconnect.Grant, slug, since string, warn io.Writer) (string, error) {
	moved, err := checkSlackLoginTeam(database, id, identity, false)
	if err != nil {
		return "", err
	}
	acct, err := database.GetSlackAccount(id)
	if err != nil {
		return "", err
	}
	user := watchtowerslack.Namespace(id, identity.UserID)
	if acct.CurrentUserID != "" && acct.CurrentUserID != user {
		return "", errSlackOtherUser
	}

	store := watchtowerslack.NewTokenStore(cfg.WorkspaceDir(), id)
	var reboundFrom string
	err = withSlackTokenLock(ctx, store, func() error {
		// Right before the first write: a purge that started since this
		// login's first check would delete what this writes (PURGE-02).
		checkedAt, err := refuseSlackConnectDuringPurge(database, id, since)
		if err != nil {
			return err
		}
		if moved {
			if err := rewindMovedSlackAccountOrWarn(database, id, warn); err != nil {
				return err
			}
		}
		reboundFrom = acct.ClientID
		if old, _ := store.Load(); reboundFrom == "" && old != nil {
			reboundFrom = old.ClientID
		}
		if reboundFrom == g.ClientID {
			reboundFrom = ""
		}
		tok := slackGrantToken(g, identity, time.Now())
		if err := store.Save(tok); err != nil {
			return fmt.Errorf("saving token: %w", err)
		}
		if err := writeSlackGrantRow(database, id, identity, user, tok, checkedAt); err != nil {
			if errors.Is(err, errLoginDuringPurge) {
				// The purge's token delete may have run before this took the
				// lock: the refused login drops what it saved (#2521).
				if delErr := store.Delete(); delErr != nil {
					err = errors.Join(err, fmt.Errorf("removing the token of slack account %d: %w", id, delErr))
				}
			}
			return err
		}
		if slackRowHidden(acct.Status) {
			// A removed row stays disabled through the ok above (a purged
			// one is re-enabled by it): the connect brings it back.
			if err := database.SetSlackAccountEnabled(id, true); err != nil {
				return err
			}
		}
		if slug == "" {
			return nil
		}
		return database.SetAccountCompany("slack", id, slug)
	})
	if err != nil {
		return "", err
	}
	return reboundFrom, nil
}

// slackGrantToken is the saved token a grant writes. Its expiries follow
// slackauth.IssuedExpiries, as a refresh's do: a rotating token's unstated
// lifetimes are 12 h (access) and 30 days (refresh).
func slackGrantToken(g slackconnect.Grant, identity slackIdentity, now time.Time) *watchtowerslack.Token {
	tok := &watchtowerslack.Token{
		AccessToken:  g.AccessToken,
		TeamID:       identity.TeamID,
		TeamName:     identity.TeamName,
		UserID:       identity.UserID,
		Scope:        g.Scope,
		RefreshToken: g.RefreshToken,
		ClientID:     g.ClientID,
		AppID:        g.AppID,
	}
	tok.ExpiresAt, tok.RefreshExpiresAt = slackauth.IssuedExpiries(g.RefreshToken, g.ExpiresIn, g.RefreshExpiresIn, now)
	return tok
}

// writeSlackGrantRow is the row half of a connect, after the saved token:
// the connection, the app (an unknown App ID keeps the row's for the same
// client), the refresh expiry and auth state ok.
func writeSlackGrantRow(database *db.DB, id int64, identity slackIdentity, user string, tok *watchtowerslack.Token, checkedAt string) error {
	if err := database.UpdateSlackAccountConnection(id, identity.TeamID, identity.TeamName, identity.TeamDomain, user); err != nil {
		return fmt.Errorf("recording connection: %w", err)
	}
	if tok.AppID != "" {
		if err := database.SetSlackAccountApp(id, tok.ClientID, tok.AppID); err != nil {
			return err
		}
	} else if err := recordSlackClientID(database, id, tok.ClientID); err != nil {
		return err
	}
	if err := database.SetSlackRefreshExpiry(id, tok.RefreshExpiresAt); err != nil {
		return err
	}
	// Conditional on no purge running or started since checkedAt, the
	// caller's check under the token lock ("" for a new row) (#2521).
	if err := recordLoginOK(database, "slack", id, checkedAt); err != nil {
		if errors.Is(err, errLoginDuringPurge) {
			return slackConnectPurgeError(database, id)
		}
		return err
	}
	return nil
}

// afterSlackConnect clears the team's setup approval request (the install
// happened) and runs the client id backfill (A17); both best-effort, their
// failures go to warn.
func afterSlackConnect(database *db.DB, team string, warn io.Writer) {
	if _, err := database.GetSlackAppSetup(team); err == nil {
		if err := database.SetSlackAppSetupInstallRequested(team, time.Time{}); err != nil {
			fmt.Fprintf(warn, "warning: %v\n", err)
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		fmt.Fprintf(warn, "warning: %v\n", err)
	}
	if _, err := slackmode.BackfillClientIDs(database); err != nil {
		fmt.Fprintf(warn, "warning: %v\n", err)
	}
}

// slackConnectOptions are the one-shot connect's flags.
type slackConnectOptions struct {
	noOpen, appReturn, asJSON bool
}

func runSlackConnect(cmd *cobra.Command, _ []string) error {
	t, err := slackConnectTargetFromFlags(cmd)
	if err != nil {
		return err
	}
	cfg, database, err := openSlackCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()
	if t.AccountID != 0 {
		if _, err := database.GetSlackAccount(t.AccountID); err != nil {
			return fmt.Errorf("account %d not found: %w", t.AccountID, err)
		}
		// The flow carries its preflight purge check's clock to the
		// account write (connectSince).
		if t.PurgeCheckedAt, err = refuseLoginDuringPurge(database, "slack", t.AccountID); err != nil {
			return err
		}
	}
	var opts slackConnectOptions
	opts.noOpen, _ = cmd.Flags().GetBool("no-open")
	opts.appReturn, _ = cmd.Flags().GetBool("app-return")
	opts.asJSON, _ = cmd.Flags().GetBool("json")
	return runSlackConnectOnce(cmd, cfg, database, t, opts)
}

// slackConnectTargetFromFlags reads --team/--client or --code and --account.
func slackConnectTargetFromFlags(cmd *cobra.Command) (slackconnect.Target, error) {
	team, _ := cmd.Flags().GetString("team")
	client, _ := cmd.Flags().GetString("client")
	code, _ := cmd.Flags().GetString("code")
	account, _ := cmd.Flags().GetInt64("account")
	var input string
	switch {
	case code != "" && (team != "" || client != ""):
		return slackconnect.Target{}, usageError("use either --code or --team with --client")
	case code != "":
		input = code
	case team != "" && client != "":
		input = team + ":" + client
	default:
		return slackconnect.Target{}, usageError("connect needs --team and --client, or --code")
	}
	t, err := slackconnect.ParseConnectInput(input)
	if err != nil {
		return slackconnect.Target{}, usageError("%v", err)
	}
	t.AccountID = account
	return t, nil
}

// runSlackConnectOnce is the one-shot connect: it binds the listener, opens
// the sign-in (no confirm: the owner ran the command), waits for Slack's
// redirect with no deadline (Ctrl-C ends it), writes the account and prints
// the result. t.PurgeCheckedAt is the caller's purge check ("" for none),
// held with the sign-in's opening as the write's first check.
func runSlackConnectOnce(cmd *cobra.Command, cfg *config.Config, database *db.DB, t slackconnect.Target, opts slackConnectOptions) error {
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()
	accountID, res, rebound, err := connectSlackOnce(ctx, cfg, database, newSlackConnectDeps(), t, opts.noOpen, errOut)
	var busy *exitCodeError
	if errors.As(err, &busy) && busy.code == slackConnectPortBusyExitCode {
		return err // before any browser: no result to report
	}
	oauthpage.ReturnAfterLogin(opts.appReturn, err, errOut)
	if opts.asJSON {
		if encErr := writeSlackConnectResultJSON(out, accountID, res, rebound, err); encErr != nil {
			return encErr
		}
	}
	if err != nil {
		return err
	}
	if !opts.asJSON {
		name := res.Grant.TeamName
		if name == "" {
			name = res.Grant.TeamID
		}
		fmt.Fprintf(out, "Connected Slack workspace %q (team: %s) as account %d\n", name, res.Grant.TeamID, accountID)
		if rebound != "" {
			fmt.Fprintf(out, "The account moved from Slack app %s; its history stays.\n", rebound)
		}
	}
	return nil
}

// connectSlackOnce binds the listener on deps.port (busy: an exitCodeError
// with slackConnectPortBusyExitCode, before any browser), opens t's sign-in,
// waits for its redirect until ctx ends and writes the account. It serves
// the one-shot connect and the one-shot company chain's Slack step.
func connectSlackOnce(ctx context.Context, cfg *config.Config, database *db.DB, deps slackConnectDeps,
	t slackconnect.Target, noOpen bool, errOut io.Writer) (int64, slackconnect.Result, string, error) {
	ln, err := deps.listen(deps.port)
	if errors.Is(err, slackconnect.ErrPortBusy) {
		return 0, slackconnect.Result{}, "", &exitCodeError{code: slackConnectPortBusyExitCode, err: fmt.Errorf(
			"port %d is busy (is Watchtower open? connect from Connections → Slack)", slackconnect.Port)}
	}
	if err != nil {
		return 0, slackconnect.Result{}, "", fmt.Errorf("binding the Slack connect listener: %w", err)
	}
	reg := slackconnect.NewRegistry(deps.clock, deps.exchange)
	// The flow takes the registry's one slot before the listener answers a
	// request, so a link opened right after the bind cannot take it first.
	id, err := reg.Begin(t, false)
	if err != nil {
		_ = ln.Close()
		return 0, slackconnect.Result{}, "", err
	}
	authorizeURL, err := reg.BrowserURL(id)
	if err != nil {
		_ = ln.Close()
		return 0, slackconnect.Result{}, "", err
	}
	events := make(chan slackconnect.Event)
	shutdown := serveSlackConnectListener(ln, reg, events, make(chan struct{}), nil, nil)
	defer shutdown(false)
	if noOpen {
		fmt.Fprintf(errOut, "Open this URL to connect Slack:\n%s\n", authorizeURL)
	} else {
		fmt.Fprintln(errOut, "Opening Slack in your browser…")
		deps.openBrowser(authorizeURL)
	}
	return waitSlackConnectOnce(ctx, cfg, database, reg, id, events, errOut)
}

// waitSlackConnectOnce waits for flow id's callback and writes its grant.
func waitSlackConnectOnce(ctx context.Context, cfg *config.Config, database *db.DB, reg *slackconnect.Registry,
	id slackconnect.FlowID, events <-chan slackconnect.Event, warn io.Writer) (int64, slackconnect.Result, string, error) {
	for {
		select {
		case <-ctx.Done():
			reg.Cancel(id)
			return 0, slackconnect.Result{Flow: id, Outcome: slackconnect.OutcomeCancelled}, "", ctx.Err()
		case ev := <-events:
			if ev.Kind != slackconnect.EventCallback || ev.Flow != id {
				continue // a link opened meanwhile: the one flow is busy
			}
			res := ev.Result
			if res.Outcome != slackconnect.OutcomeConnected {
				return 0, res, "", &slackConnectFailure{reason: string(res.Outcome), msg: res.Message}
			}
			accountID, rebound, err := writeConnectedAccount(ctx, cfg, database, ev.Target, res.Grant, connectSince(ev.Target.PurgeCheckedAt, res.Opened), warn)
			ev.Reply <- err
			if err != nil {
				return 0, res, "", err
			}
			return accountID, res, rebound, nil
		}
	}
}

// slackConnectFailure is a flow that ended without a grant.
type slackConnectFailure struct{ reason, msg string }

func (e *slackConnectFailure) Error() string { return e.msg }

// writeSlackConnectResultJSON prints the one-shot result as serve's
// connected or failed event.
func writeSlackConnectResultJSON(out io.Writer, accountID int64, res slackconnect.Result, rebound string, err error) error {
	if err == nil {
		return writeSlackConnectEvent(out, slackConnectedEvent{
			Event: "connected", Flow: string(res.Flow), AccountID: accountID,
			TeamID: res.Grant.TeamID, TeamName: res.Grant.TeamName, ReboundFrom: rebound,
		})
	}
	reason := slackConnectReason(err)
	var f *slackConnectFailure
	if errors.As(err, &f) {
		reason = f.reason
	}
	return writeSlackConnectEvent(out, slackFailedEvent{Event: "failed", Flow: string(res.Flow), Reason: reason, Message: err.Error()})
}

// slackConnectDrain bounds how long a shutdown waits for the listener's
// requests in flight to write their pages.
const slackConnectDrain = 2 * time.Second

// serveSlackConnectListener serves the connect listener on ln until the
// returned shutdown runs; it waits at most slackConnectDrain for requests in
// flight to finish their pages, then closes the server and waits for it.
// stopFirst (serve at stdin EOF: nobody reads events any more) closes stop
// before the drain, so a handler blocked handing an event over gives up and
// answers its page. Without it (the one-shot connect, whose owner already
// answered its callback) the drain runs first, so the answered callback
// writes its result page rather than "check the app"; stop is closed after.
// company, when set (serve), takes the company link's paths.
func serveSlackConnectListener(ln net.Listener, reg *slackconnect.Registry, events chan<- slackconnect.Event,
	stop chan struct{}, company http.Handler, connState func(net.Conn, http.ConnState)) (shutdown func(stopFirst bool)) {
	handler := slackconnect.Handler(reg, events, ln.Addr().String(), stop)
	if company != nil {
		handler = withCompanyPaths(handler, company)
	}
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ConnState:         connState,
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = srv.Serve(ln)
	}()
	return func(stopFirst bool) {
		if stopFirst {
			close(stop)
		}
		ctx, cancel := context.WithTimeout(context.Background(), slackConnectDrain)
		_ = srv.Shutdown(ctx)
		cancel()
		if !stopFirst {
			close(stop)
		}
		_ = srv.Close()
		<-served
	}
}

// slackLoginConnect is `slack login --account N` for an account that signs
// in again through the connect flow (relogin "connect"): the one-shot PKCE
// flow on the account's own client id, into the team its stored data belongs
// to (db.SlackAccountHomeTeam) — a legacy account #1 a pre-#915 Re-login
// moved to another team signs back into its home team, the only one the
// write accepts (review m4).
func slackLoginConnect(cmd *cobra.Command, cfg *config.Config, database *db.DB, acct db.SlackAccount) error {
	if acct.ClientID == "" {
		return fmt.Errorf("slack account %d has no Slack app on record; connect it with the link or code from "+
			"your company's Watchtower app (`watchtower slack connect --code ...`)", acct.ID)
	}
	team, err := slackAccountConnectTeam(database, acct)
	if err != nil {
		return err
	}
	t, err := slackconnect.ParseConnectInput(team + ":" + acct.ClientID)
	if err != nil {
		return fmt.Errorf("slack account %d: its team or client id is not usable for a connect: %w", acct.ID, err)
	}
	t.AccountID = acct.ID
	// The flow carries its preflight purge check's clock to the account
	// write (connectSince).
	if t.PurgeCheckedAt, err = refuseLoginDuringPurge(database, "slack", acct.ID); err != nil {
		return err
	}
	var opts slackConnectOptions
	opts.noOpen, _ = cmd.Flags().GetBool("no-open")
	opts.appReturn, _ = cmd.Flags().GetBool("app-return")
	return runSlackConnectOnce(cmd, cfg, database, t, opts)
}

// slackAccountConnectTeam is the team a connect re-login of acct signs
// into: the home team of its stored data, else the row's team.
func slackAccountConnectTeam(database *db.DB, acct db.SlackAccount) (string, error) {
	home, err := database.SlackAccountHomeTeam(acct)
	if err != nil {
		return "", err
	}
	if home.ID != "" {
		return home.ID, nil
	}
	return acct.TeamID, nil
}

// slackBuiltinClientID is the client id of the build's own Slack app, "" when
// it has none (auth.BuiltinApp).
func slackBuiltinClientID() string {
	if builtin, ok := auth.BuiltinApp(); ok {
		return builtin.ClientID
	}
	return ""
}
