package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/db"
	"watchtower/internal/policy"
	"watchtower/internal/purge"
)

// accountsCmd groups commands over every source's accounts; the per-source
// `<source> accounts` subcommands stay where they are.
var accountsCmd = &cobra.Command{Use: "accounts", Short: "Commands over the accounts of every source"}

var accountsPurgesCmd = &cobra.Command{
	Use:   "purges",
	Short: "Scheduled and finished purges of revoked or stale accounts' data",
	Long: `Lists the purge ledger, newest first: when an account's access is revoked,
or no account of a source was reached for 30 days, and purge on revoked access
is on, the account's synced data is deleted after a 72-hour notice unless you
reconnect. There is no command to purge sooner.`,
	Args: cobra.NoArgs,
	RunE: runAccountsPurges,
}

var flagAccountsPurgesJSON bool

func init() {
	accountsPurgesCmd.Flags().BoolVar(&flagAccountsPurgesJSON, "json", false, "print JSON")
	accountsCmd.AddCommand(accountsPurgesCmd)
	rootCmd.AddCommand(accountsCmd)
}

// accountPurgeJSON is one pinned --json ledger row (the Desktop reads it).
type accountPurgeJSON struct {
	ID           int64  `json:"id"`
	Source       string `json:"source"`
	AccountID    int64  `json:"account_id"`
	AccountLabel string `json:"account_label"`
	Reason       string `json:"reason"`
	State        string `json:"state"`
	ScheduledAt  string `json:"scheduled_at"`
	DueAt        string `json:"due_at"`
	StartedAt    string `json:"started_at"`
	FinishedAt   string `json:"finished_at"`
	RowsDeleted  int64  `json:"rows_deleted"`
	Error        string `json:"error"`
}

// accountPurgesJSON is the pinned --json document: the effective switch and
// what set it, so the Desktop never re-implements the rule, and every ledger
// row.
type accountPurgesJSON struct {
	Enabled    bool               `json:"enabled"`
	EnabledBy  string             `json:"enabled_by"`
	GraceHours int                `json:"grace_hours"`
	LeaseDays  int                `json:"lease_days"`
	Purges     []accountPurgeJSON `json:"purges"`
}

var purgeOriginText = map[purge.Origin]string{
	purge.OriginPolicy:  "set by your organisation",
	purge.OriginSetting: "your setting",
	purge.OriginDefault: "default",
}

func runAccountsPurges(cmd *cobra.Command, _ []string) error {
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return err
	}
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()

	rows, err := database.ListAccountPurges(false)
	if err != nil {
		return err
	}
	accounts, err := database.ListPurgeAccounts()
	if err != nil {
		return err
	}
	labels := make(map[string]string, len(accounts))
	for _, a := range accounts {
		labels[fmt.Sprintf("%s:%d", a.Source, a.ID)] = a.Label
	}
	on, origin := purge.Enabled(cfg)
	doc := accountPurgesJSON{
		Enabled:    on,
		EnabledBy:  string(origin),
		GraceHours: int(purge.EffectiveGrace().Hours()),
		LeaseDays:  int(purge.Lease.Hours() / 24),
		Purges:     make([]accountPurgeJSON, 0, len(rows)),
	}
	for _, r := range rows {
		doc.Purges = append(doc.Purges, accountPurgeJSON{
			ID: r.ID, Source: r.Source, AccountID: r.AccountID,
			AccountLabel: labels[fmt.Sprintf("%s:%d", r.Source, r.AccountID)],
			Reason:       r.Reason, State: r.State, ScheduledAt: r.ScheduledAt, DueAt: r.DueAt,
			StartedAt: r.StartedAt, FinishedAt: r.FinishedAt, RowsDeleted: r.RowsDeleted, Error: r.Error,
		})
	}

	w := cmd.OutOrStdout()
	if flagAccountsPurgesJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(doc)
	}
	state := "off"
	if on {
		state = "on"
	}
	fmt.Fprintf(w, "Purge on revoked access: %s (%s)\n", state, purgeOriginText[origin])
	if len(doc.Purges) == 0 {
		fmt.Fprintln(w, "No purges.")
		return nil
	}
	for _, p := range doc.Purges {
		fmt.Fprintln(w, purgeLine(p))
	}
	return nil
}

// purgeLine renders one ledger row for the text output.
func purgeLine(p accountPurgeJSON) string {
	label := p.AccountLabel
	if label == "" {
		label = fmt.Sprintf("#%d", p.AccountID)
	}
	parts := []string{fmt.Sprintf("%s %s", p.Source, label), p.Reason, p.State}
	switch p.State {
	case "done", "cancelled", "failed":
		parts = append(parts, p.FinishedAt)
	default:
		parts = append(parts, "due "+p.DueAt)
	}
	if p.RowsDeleted > 0 {
		parts = append(parts, fmt.Sprintf("%d rows deleted", p.RowsDeleted))
	}
	line := strings.Join(parts, "  ")
	if p.Error != "" {
		line += "  — " + p.Error
	}
	return line
}

// errLoginDuringPurge refuses a login or re-auth of an account whose purge is
// running: the purge would delete the credentials it writes when it finishes.
var errLoginDuringPurge = errors.New("watchtower is deleting this account's data; " +
	"log in again once it finishes (see 'watchtower accounts purges')")

// guardSource refuses, before run starts, a command of a source the
// organization's policy (AllowedSources, #608) forbids: no network call,
// browser or write happens.
func guardSource(src string, run func(*cobra.Command, []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		if err := sourceRefusal(src); err != nil {
			return err
		}
		return run(cmd, args)
	}
}

// sourceRefusal is the organization's refusal of src (AllowedSources,
// #608); nil when it may be used. The commands (guardSource), the one-shot
// sync and the assistant's tool clients ask it.
func sourceRefusal(src string) error {
	if p := policy.Current(); !p.SourceAllowed(src) {
		return p.SourceError(src)
	}
	return nil
}

// sourceCommandGroups are the command groups of each policy source (google
// = Gmail + Calendar, imap includes Outlook, jira includes Confluence; auth
// is the Slack OAuth login, reaction-commands polls Slack reactions).
var sourceCommandGroups = map[string]string{
	"auth": "slack", "slack": "slack", "reaction-commands": "slack",
	"google": "google", "gmail": "google", "calendar": "google",
	"imap": "imap", "outlook": "imap",
	"caldav": "caldav",
	"jira":   "jira", "confluence": "jira",
	"linear": "linear",
}

// sourceGuardExempt are the source commands a forbidden source keeps: they
// make no call to the source and connect nothing — local reads, local
// settings, and taking an account away (logout, remove, disable, purge).
var sourceGuardExempt = map[string]bool{
	"auth check-cert": true, "auth trust-cert": true, "auth logout": true, "reaction-commands list": true,
	"slack accounts": true, "slack disable": true, "slack remove": true, "slack rename": true, "slack app status": true,
	"google accounts": true, "google remove": true, "google rename": true,
	"gmail logout": true, "gmail purge": true, "gmail status": true,
	"calendar logout": true, "calendar status": true, "calendar list": true, "calendar events": true, "calendar select": true,
	"imap list": true, "imap remove": true, "imap rename": true,
	"outlook logout": true, "outlook rename": true,
	"caldav list": true, "caldav remove": true, "caldav rename": true,
	"jira accounts": true, "jira disable": true, "jira remove": true, "jira rename": true, "jira logout": true,
	"jira status": true, "jira blockers": true, "jira workload": true, "jira project-map": true, "jira releases": true,
	"jira features enable": true, "jira features disable": true, "jira features reset": true,
	"jira boards override": true, "jira boards deselect": true, "jira users map": true,
	"confluence status": true, "confluence unselect": true,
	"linear accounts": true, "linear disable": true, "linear remove": true, "linear status": true,
	"linear teams deselect": true,
}

// sourceGuardedInside are source commands that check the policy themselves,
// per flow, instead of refusing to start: `slack connect serve` is the
// Watchtower app's long-lived listener child and answers a forbidden source
// with failed/policy at each link, start, confirm and account write.
// Each key needs a behaviour test (TestPolicyLogin_EverySourceCommandIsGuarded
// lists them).
var sourceGuardedInside = map[string]bool{"slack connect serve": true}

// sourceGuarded records the commands applySourceGuards wrapped, by source;
// sourceGuardedInside keys are never wrapped and never recorded here.
var sourceGuarded = map[*cobra.Command]string{}

var sourceGuardsOnce sync.Once

// applySourceGuards wraps every runnable command of sourceCommandGroups,
// except sourceGuardExempt, in guardSource — new subcommands are guarded by
// default. It runs once, after every init has added its subcommands: from
// cobra's initializers (any Execute) and from the cmd tests' TestMain.
func applySourceGuards() {
	sourceGuardsOnce.Do(func() {
		var walk func(c *cobra.Command, src string)
		walk = func(c *cobra.Command, src string) {
			if key := sourceCommandKey(c); c.RunE != nil && !sourceGuardExempt[key] && !sourceGuardedInside[key] {
				c.RunE = guardSource(src, c.RunE)
				sourceGuarded[c] = src
			}
			for _, sub := range c.Commands() {
				walk(sub, src)
			}
		}
		for _, c := range rootCmd.Commands() {
			if src, ok := sourceCommandGroups[c.Name()]; ok {
				walk(c, src)
			}
		}
	})
}

// sourceCommandKey is c's path below the root ("jira boards select").
func sourceCommandKey(c *cobra.Command) string {
	return strings.TrimPrefix(c.CommandPath(), rootCmd.Name()+" ")
}

func init() { cobra.OnInitialize(applySourceGuards) }

// A login and a purge of one account (PURGE-02, #2521): every login checks
// for a purge before its first write (refuseLoginDuringPurge, the user-facing
// refusal) and keeps that check's clock as its checkedAt. Every source has a
// token lock (Slack, Jira, Linear; Google since #2559): a login makes every
// network call — identity, /myself, the viewer, the Gmail address — before
// the lock and from the grant in memory, then in one lock hold (lockedLogin,
// lockedGoogleLogin; Slack in its own sign-in functions) checks again since
// checkedAt, saves the sign-in files, writes the conditional ok
// (recordLoginOK) and, refused, deletes what it saved — still under the
// lock, so they are its own. A stale login is refused before it saves, and
// a newer login's token is never touched.

// refuseLoginDuringPurge returns errLoginDuringPurge when the account's purge
// is running, else the database's clock at the check (checkedAt).
func refuseLoginDuringPurge(database *db.DB, source string, accountID int64) (checkedAt string, err error) {
	return refuseLoginDuringPurgeSince(database, source, accountID, "")
}

// refuseLoginDuringPurgeSince is refuseLoginDuringPurge for a login that
// checked once already, at since: it also refuses a purge that started at
// or after since, finished or not, and returns since as the login's
// checkedAt — its ok write compares against its earliest check.
func refuseLoginDuringPurgeSince(database *db.DB, source string, accountID int64, since string) (checkedAt string, err error) {
	refused, checkedAt, err := database.LoginPurgeCheck(source, accountID, since)
	if err != nil {
		return "", err
	}
	if refused {
		return "", fmt.Errorf("%s account %d: %w", source, accountID, errLoginDuringPurge)
	}
	if since != "" {
		checkedAt = since
	}
	return afterLoginPurgeCheck(source, accountID, checkedAt), nil
}

// afterLoginPurgeCheck runs after a login's purge check passed and returns
// the login's checkedAt; tests start (or run) a purge there, or move the
// check earlier (#2521).
var afterLoginPurgeCheck = func(_ string, _ int64, checkedAt string) string { return checkedAt }

// recordLoginOK writes a login's auth state ok (access_ok_at now) in one
// statement only while no purge of the account is running or started at or
// after checkedAt ("" for a new row: none running), through
// db.SetAccountLoginOK; loginOKError maps its result.
func recordLoginOK(database *db.DB, source string, accountID int64, checkedAt string) error {
	return loginOKError(source, accountID, database.SetAccountLoginOK(source, accountID, checkedAt))
}

// loginOKError maps a conditional ok write's error: a purge's refusal is
// errLoginDuringPurge — never a login that reports the data kept while a
// purge deletes it (#2521) —, any other failure is wrapped.
func loginOKError(source string, accountID int64, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, db.ErrLoginDuringPurge):
		return fmt.Errorf("%s account %d: %w", source, accountID, errLoginDuringPurge)
	default:
		return fmt.Errorf("recording auth state: %w", err)
	}
}

// lockedLogin is a Jira or Linear login's one token-lock hold: the purge
// check since checkedAt, save (the sign-in files and any row writes that
// belong with them), the conditional ok, and on a refusal drop (deleting
// what save wrote), all under lock; afterOK (nil for none) runs once the ok
// is written, still under the lock, for row writes that must pair with this
// login's files and never land on a refusal — its error is the login's.
// Network calls belong before it.
func lockedLogin(ctx context.Context, lock func(context.Context) (func(), error), database *db.DB, source string, accountID int64, checkedAt string, save, drop, afterOK func() error) error {
	okWrite := func(checkedAt string) error { return recordLoginOK(database, source, accountID, checkedAt) }
	return lockedLoginWith(ctx, lock, database, source, accountID, checkedAt, save, okWrite, drop, afterOK)
}

// lockedLoginWith is lockedLogin with the source's own conditional ok write
// (Google's db.SetGoogleAccountLoginOK also writes its address and services):
// okWrite gets the login's checkedAt and answers errLoginDuringPurge for a
// purge's refusal (loginOKError).
func lockedLoginWith(ctx context.Context, lock func(context.Context) (func(), error), database *db.DB, source string, accountID int64, checkedAt string, save func() error, okWrite func(checkedAt string) error, drop, afterOK func() error) error {
	lockCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	unlock, err := lock(lockCtx)
	if err != nil {
		return fmt.Errorf("saving token: %w", err)
	}
	defer unlock()
	if checkedAt, err = refuseLoginDuringPurgeSince(database, source, accountID, checkedAt); err != nil {
		return err
	}
	if err := save(); err != nil {
		return err
	}
	err = okWrite(checkedAt)
	if errors.Is(err, errLoginDuringPurge) {
		if dropErr := drop(); dropErr != nil {
			err = errors.Join(err, fmt.Errorf("removing the sign-in files of %s account %d: %w", source, accountID, dropErr))
		}
	}
	if err == nil && afterOK != nil {
		err = afterOK()
	}
	return err
}

// refuseSlackConnectDuringPurge is refuseLoginDuringPurgeSince for a Slack
// connect flow (the pane's PKCE connect and the company chain, #2508): its
// refusal names the workspace and the wait, since the connect re-binds the
// team's row whatever its status and waiting is the way out. The CLI login
// paths keep refuseLoginDuringPurge's pointer to `accounts purges` (PURGE-02).
func refuseSlackConnectDuringPurge(database *db.DB, accountID int64, since string) (checkedAt string, err error) {
	checkedAt, err = refuseLoginDuringPurgeSince(database, "slack", accountID, since)
	if !errors.Is(err, errLoginDuringPurge) {
		return checkedAt, err
	}
	return "", slackConnectPurgeError(database, accountID)
}

// slackConnectPurgeError is a Slack connect flow's purge refusal: it names
// the workspace and the wait.
func slackConnectPurgeError(database *db.DB, accountID int64) error {
	return &loginDuringPurgeError{msg: fmt.Sprintf("Slack data of %s is being deleted; try again in a minute",
		slackWorkspaceName(database, accountID))}
}

// loginDuringPurgeError is a purge refusal with its own text; it matches
// errLoginDuringPurge.
type loginDuringPurgeError struct{ msg string }

func (e *loginDuringPurgeError) Error() string { return e.msg }
func (e *loginDuringPurgeError) Unwrap() error { return errLoginDuringPurge }

// slackWorkspaceName is the name of Slack account id's workspace for a
// message: its home team's name, else its id, else "account <id>".
func slackWorkspaceName(database *db.DB, id int64) string {
	if a, err := database.GetSlackAccount(id); err == nil {
		if home, err := database.SlackAccountHomeTeam(a); err == nil && home.DisplayName() != "" {
			return home.DisplayName()
		}
	}
	return fmt.Sprintf("account %d", id)
}
