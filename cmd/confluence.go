package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/config"
	"watchtower/internal/confluence"
	"watchtower/internal/db"
	"watchtower/internal/doclinks"
	"watchtower/internal/extract"
	"watchtower/internal/extsync"
	"watchtower/internal/jira"
	"watchtower/internal/media"
)

// providerConfluence is the ext_sources.provider every confluence command
// reads and writes.
const providerConfluence = "confluence"

var confluenceCmd = &cobra.Command{
	Use:   "confluence",
	Short: "Confluence spaces synced into knowledge search",
	Long: "Pick the Confluence spaces of a connected Atlassian site to sync into knowledge search.\n" +
		"Confluence rides the Jira account's OAuth grant; connect it with 'watchtower jira login --with-confluence'.",
}

var confluenceSpacesCmd = &cobra.Command{Use: "spaces", Short: "List the site's spaces and which are selected", RunE: runConfluenceSpaces}
var confluenceSelectCmd = &cobra.Command{Use: "select KEY... | --recent", Short: "Select spaces to sync", Args: confluenceSelectArgs, RunE: runConfluenceSelect}
var confluenceUnselectCmd = &cobra.Command{Use: "unselect KEY...", Short: "Stop syncing spaces and drop their synced content", Args: cobra.MinimumNArgs(1), RunE: runConfluenceUnselect}
var confluenceStatusCmd = &cobra.Command{Use: "status", Short: "Show every selected space's sync state", RunE: runConfluenceStatus}
var confluenceSyncCmd = &cobra.Command{Use: "sync", Short: "Sync the account's selected spaces now", RunE: runConfluenceSync}
var confluenceAccessCmd = &cobra.Command{Use: "access", Short: "Show whether the account's grant can read and edit Confluence", RunE: runConfluenceAccess}

var (
	confluenceFlagAccount int64
	confluenceSpacesJSON  bool
	confluenceStatusJSON  bool
	confluenceSyncForce   bool
	confluenceAccessJSON  bool
	// confluenceSelectRecent: `select --recent` (#573).
	confluenceSelectRecent bool
)

func init() {
	rootCmd.AddCommand(confluenceCmd)
	confluenceCmd.AddCommand(confluenceSpacesCmd, confluenceSelectCmd, confluenceUnselectCmd, confluenceStatusCmd, confluenceSyncCmd, confluenceAccessCmd)
	confluenceAccessCmd.Flags().BoolVar(&confluenceAccessJSON, "json", false, `JSON output: {"read":bool,"write":bool}`)
	confluenceCmd.PersistentFlags().Int64Var(&confluenceFlagAccount, "account", 0,
		"Jira account id whose Atlassian site to use (default: the single enabled account)")
	confluenceSpacesCmd.Flags().BoolVar(&confluenceSpacesJSON, "json", false, "JSON output")
	confluenceStatusCmd.Flags().BoolVar(&confluenceStatusJSON, "json", false, "JSON output")
	confluenceSyncCmd.Flags().BoolVar(&confluenceSyncForce, "force", false, "sync even while the sync daemon is running")
	confluenceSelectCmd.Flags().BoolVar(&confluenceSelectRecent, "recent", false,
		"select the spaces you wrote in or viewed in the last 90 days instead of naming keys")
}

// newConfluenceFetcher builds the fetcher for one account's client. A
// package var so tests can inject a fake.
var newConfluenceFetcher = func(client *jira.Client, siteURL string) extsync.Fetcher {
	return confluence.NewFetcher(client.Confluence(), siteURL)
}

// confluenceHints are the re-consent hints for a Confluence source: the
// sign-in-expired text and the needs-consent text (R6). They are recorded on
// ext_sources by the engine (extsync.Options.Hints) and returned by the CLI.
// Keep "--with-confluence" in both: the Desktop's
// ConfluenceSpacesViewModel.needsConsent keys on that token (dual path).
func confluenceHints(account db.JiraAccount) (revoked, consent string) {
	if account.AuthKind == jira.AuthKindAPIToken {
		// An API-token account cannot sign in through OAuth: a new token
		// (with the Confluence scopes) is the fix.
		return fmt.Sprintf("The API token stopped working — run: watchtower jira login --account %d --api-token-stdin --with-confluence", account.ID),
			fmt.Sprintf("Confluence is not enabled for this API token — run: watchtower jira login --account %d --api-token-stdin --with-confluence", account.ID)
	}
	return fmt.Sprintf("Atlassian sign-in expired — run: watchtower jira login --account %d --with-confluence", account.ID),
		fmt.Sprintf("Confluence access not granted — run: watchtower jira login --account %d --with-confluence", account.ID)
}

// errConfluenceConsent is the needs-consent hint as an error.
func errConfluenceConsent(account db.JiraAccount) error {
	_, consent := confluenceHints(account)
	return errors.New(consent)
}

// confluenceScopesOK reports whether account id's stored grant carries the
// Confluence scopes. No saved token is simply not granted; any other
// read or parse failure is an error — a corrupt token must never read as
// "consent missing" (a re-consent would not be the fix).
func confluenceScopesOK(workspaceDir string, id int64) (bool, error) {
	access, err := readConfluenceAccess(workspaceDir, id)
	return access.Read, err
}

// confluenceAccess is the `confluence access --json` object: whether the
// account's stored grant carries the Confluence read scopes and the write
// scopes, independently. The Desktop's Confluence section shows "Allow
// editing" when read is true and write is false.
type confluenceAccess struct {
	Read  bool `json:"read"`
	Write bool `json:"write"`
}

// readConfluenceAccess loads account id's token once and reports both scope
// sets. No saved token is no access at all; any other read or parse
// failure is an error (the confluenceScopesOK rule).
func readConfluenceAccess(workspaceDir string, id int64) (confluenceAccess, error) {
	tok, err := jira.NewTokenStore(workspaceDir, id).Load()
	if errors.Is(err, fs.ErrNotExist) {
		return confluenceAccess{}, nil
	}
	if err != nil {
		return confluenceAccess{}, fmt.Errorf("reading jira account %d token: %w", id, err)
	}
	return confluenceAccess{Read: jira.HasConfluenceScopes(tok), Write: jira.HasConfluenceWriteScopes(tok)}, nil
}

// runConfluenceAccess reports the account's Confluence access from the
// stored token alone — no network call, no fetcher.
func runConfluenceAccess(cmd *cobra.Command, _ []string) error {
	cfg, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()
	account, err := resolveJiraAccount(database, confluenceFlagAccount)
	if err != nil {
		return err
	}
	access, err := readConfluenceAccess(cfg.WorkspaceDir(), account.ID)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	if confluenceAccessJSON {
		return json.NewEncoder(out).Encode(access)
	}
	_, err = fmt.Fprintf(out, "Confluence read:  %s\nConfluence write: %s\n", yesNo(access.Read), yesNo(access.Write))
	return err
}

// confluenceSession is the resolved account plus a fetcher over its grant.
type confluenceSession struct {
	cfg     *config.Config
	db      *db.DB
	account db.JiraAccount
	fetcher extsync.Fetcher
}

// openConfluenceSession resolves --account, checks the Confluence scopes
// (no network) and builds the fetcher. The caller closes s.db.
func openConfluenceSession() (*confluenceSession, error) {
	cfg, database, err := openJiraCmdDB()
	if err != nil {
		return nil, err
	}
	account, err := resolveJiraAccount(database, confluenceFlagAccount)
	if err != nil {
		database.Close()
		return nil, err
	}
	store := jira.NewTokenStore(cfg.WorkspaceDir(), account.ID)
	has, err := store.Exists()
	if err != nil {
		database.Close()
		return nil, err
	}
	if account.CloudID == "" || !has {
		database.Close()
		return nil, fmt.Errorf("jira account %d has no token or site — run: watchtower jira login --account %d --with-confluence", account.ID, account.ID)
	}
	granted, err := confluenceScopesOK(cfg.WorkspaceDir(), account.ID)
	if err != nil || !granted {
		database.Close()
		if err != nil {
			return nil, err
		}
		return nil, errConfluenceConsent(account)
	}
	client, err := newJiraClientForAccount(cfg, account)
	if err != nil {
		database.Close()
		return nil, err
	}
	return &confluenceSession{cfg: cfg, db: database, account: account, fetcher: newConfluenceFetcher(client, account.SiteURL)}, nil
}

// liveContainers lists the site's spaces, mapping a consent failure to the
// re-login hint.
func (s *confluenceSession) liveContainers(cmd *cobra.Command) ([]extsync.Container, error) {
	cs, err := s.fetcher.Containers(cmd.Context())
	switch {
	case errors.Is(err, extsync.ErrNeedsConsent):
		return nil, errConfluenceConsent(s.account)
	case errors.Is(err, extsync.ErrAuthRevoked):
		revoked, _ := confluenceHints(s.account)
		return nil, errors.New(revoked)
	case err != nil:
		return nil, fmt.Errorf("listing Confluence spaces: %w", err)
	}
	return cs, nil
}

// selectedKeys returns the account's selected sources by container key.
func (s *confluenceSession) selectedKeys() (map[string]db.ExtSource, error) {
	srcs, err := s.db.ListExtSourcesForJiraAccount(providerConfluence, s.account.ID)
	if err != nil {
		return nil, fmt.Errorf("listing selected spaces: %w", err)
	}
	out := make(map[string]db.ExtSource, len(srcs))
	for _, src := range srcs {
		out[src.ContainerKey] = src
	}
	return out, nil
}

// confluenceSpaceJSON is one `confluence spaces --json` row.
type confluenceSpaceJSON struct {
	Key      string `json:"key"`
	Name     string `json:"name"`
	ID       string `json:"id"`
	Selected bool   `json:"selected"`
}

func runConfluenceSpaces(cmd *cobra.Command, _ []string) error {
	s, err := openConfluenceSession()
	if err != nil {
		return err
	}
	defer s.db.Close()
	cs, err := s.liveContainers(cmd)
	if err != nil {
		return err
	}
	selected, err := s.selectedKeys()
	if err != nil {
		return err
	}
	rows := make([]confluenceSpaceJSON, 0, len(cs))
	for _, c := range cs {
		_, sel := selected[c.Key]
		rows = append(rows, confluenceSpaceJSON{Key: c.Key, Name: c.Name, ID: c.ExtID, Selected: sel})
	}
	out := cmd.OutOrStdout()
	if confluenceSpacesJSON {
		return json.NewEncoder(out).Encode(rows)
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "KEY\tNAME\tSELECTED")
	for _, r := range rows {
		mark := ""
		if r.Selected {
			mark = "yes"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", r.Key, r.Name, mark)
	}
	return w.Flush()
}

// confluenceSelectArgs: space keys, or --recent with none.
func confluenceSelectArgs(cmd *cobra.Command, args []string) error {
	if confluenceSelectRecent {
		return cobra.NoArgs(cmd, args)
	}
	return cobra.MinimumNArgs(1)(cmd, args)
}

func runConfluenceSelect(cmd *cobra.Command, args []string) error {
	s, err := openConfluenceSession()
	if err != nil {
		return err
	}
	defer s.db.Close()
	cs, err := s.liveContainers(cmd)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	var picked []extsync.Container
	if confluenceSelectRecent {
		picked, err = s.recentContainers(cmd, cs)
		if err == nil && len(picked) == 0 {
			fmt.Fprintln(out, "No space you wrote in or viewed lately; pick spaces with 'watchtower confluence select KEY'.")
			return nil
		}
	} else {
		picked, err = resolveSpaceKeys(cs, args)
	}
	if err != nil {
		return err
	}
	for _, c := range picked {
		if _, err := s.db.CreateExtSource(providerConfluence, s.account.ID, c.Key, c.ExtID, c.Name); err != nil {
			return fmt.Errorf("selecting %s: %w", c.Key, err)
		}
		fmt.Fprintf(out, "Selected %s (%s)\n", c.Key, c.Name)
	}
	fmt.Fprintln(out, "The sync daemon picks it up on its next cycle; 'watchtower confluence sync' runs it now.")
	return nil
}

// recentSpaceFinder is the *confluence.Fetcher method `select --recent`
// uses; an interface so tests can fake it.
type recentSpaceFinder interface {
	RecentSpaceKeys(ctx context.Context) ([]string, error)
}

// recentContainers is `select --recent`'s choice (#573): the live spaces
// holding content the owner wrote in or viewed lately, most recent first,
// at most recentSelectMax.
// A key the search names but the space listing lacks is skipped (the
// listing is the truth, as for named keys).
func (s *confluenceSession) recentContainers(cmd *cobra.Command, cs []extsync.Container) ([]extsync.Container, error) {
	finder, ok := s.fetcher.(recentSpaceFinder)
	if !ok {
		return nil, errors.New("this Confluence fetcher cannot list recent spaces")
	}
	keys, err := finder.RecentSpaceKeys(cmd.Context())
	switch {
	case errors.Is(err, extsync.ErrNeedsConsent):
		return nil, errConfluenceConsent(s.account)
	case errors.Is(err, extsync.ErrAuthRevoked):
		revoked, _ := confluenceHints(s.account)
		return nil, errors.New(revoked)
	case err != nil:
		return nil, err
	}
	byKey := make(map[string]extsync.Container, len(cs))
	for _, c := range cs {
		byKey[c.Key] = c
	}
	var picked []extsync.Container
	for _, k := range keys {
		if c, ok := byKey[k]; ok && len(picked) < recentSelectMax {
			picked = append(picked, c)
		}
	}
	return picked, nil
}

// recentSelectMax caps `select --recent` at the most recent spaces: an
// automatic choice stays small, and Settings adds more.
const recentSelectMax = 5

// resolveSpaceKeys maps every key to a live container; any unknown key fails
// the whole call before anything is written.
func resolveSpaceKeys(cs []extsync.Container, keys []string) ([]extsync.Container, error) {
	byKey := make(map[string]extsync.Container, len(cs))
	for _, c := range cs {
		byKey[c.Key] = c
	}
	var picked []extsync.Container
	var unknown []string
	for _, k := range keys {
		c, ok := byKey[k]
		if !ok {
			unknown = append(unknown, k)
			continue
		}
		picked = append(picked, c)
	}
	if len(unknown) > 0 {
		return nil, fmt.Errorf("unknown Confluence space key(s): %s (see 'watchtower confluence spaces')", strings.Join(unknown, ", "))
	}
	return picked, nil
}

func runConfluenceUnselect(cmd *cobra.Command, args []string) error {
	cfg, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()
	account, err := resolveJiraAccountForLocalDelete(database, confluenceFlagAccount)
	if err != nil {
		return err
	}
	s := &confluenceSession{cfg: cfg, db: database, account: account}
	selected, err := s.selectedKeys()
	if err != nil {
		return err
	}
	var unknown []string
	for _, k := range args {
		if _, ok := selected[k]; !ok {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("space(s) not selected: %s", strings.Join(unknown, ", "))
	}
	out := cmd.OutOrStdout()
	for _, k := range args {
		if err := database.DeleteExtSource(selected[k].ID); err != nil {
			return err
		}
		fmt.Fprintf(out, "Unselected %s; its synced content is removed and leaves search on the next index cycle.\n", k)
	}
	return nil
}

// resolveJiraAccountForLocalDelete resolves --account for a purely local
// delete (`confluence unselect`): unlike resolveJiraAccount, an explicit id
// may name a removed account — its token is gone, but its selected spaces
// and their synced documents are still in the DB and still searchable, and
// unselecting them needs no token. Without the flag it still picks the
// single enabled account, so a removed account must be named explicitly.
func resolveJiraAccountForLocalDelete(database *db.DB, accountID int64) (db.JiraAccount, error) {
	if accountID > 0 {
		return database.GetJiraAccount(accountID)
	}
	return resolveJiraAccount(database, 0)
}

// confluenceStatusRow is one `confluence status --json` row.
type confluenceStatusRow struct {
	SourceID     int64          `json:"source_id"`
	AccountID    int64          `json:"account_id"`
	Key          string         `json:"key"`
	Name         string         `json:"name"`
	Status       string         `json:"status"`
	Error        string         `json:"error"`
	BackfillDone bool           `json:"backfill_done"`
	LastSyncedAt string         `json:"last_synced_at"`
	Pages        int            `json:"pages"`
	Blogposts    int            `json:"blogposts"`
	Attachments  int            `json:"attachments"`
	Comments     int            `json:"comments"`
	ByExtract    map[string]int `json:"by_extract_status"`
}

func confluenceStatusRows(database *db.DB, accountID int64) ([]confluenceStatusRow, error) {
	srcs, err := database.ListExtSources(providerConfluence)
	if err != nil {
		return nil, fmt.Errorf("listing sources: %w", err)
	}
	rows := make([]confluenceStatusRow, 0, len(srcs))
	for _, src := range srcs {
		if accountID > 0 && src.JiraAccountID != accountID {
			continue
		}
		c, err := database.ExtSourceCounts(src.ID)
		if err != nil {
			return nil, fmt.Errorf("counting source %d: %w", src.ID, err)
		}
		by := c.ByExtractStatus
		if by == nil {
			by = map[string]int{}
		}
		rows = append(rows, confluenceStatusRow{
			SourceID: src.ID, AccountID: src.JiraAccountID, Key: src.ContainerKey, Name: src.ContainerName,
			Status: src.Status, Error: src.Error, BackfillDone: src.BackfillDone, LastSyncedAt: src.LastSyncedAt,
			Pages: c.Pages, Blogposts: c.Blogposts, Attachments: c.Attachments, Comments: c.Comments, ByExtract: by,
		})
	}
	return rows, nil
}

func runConfluenceStatus(cmd *cobra.Command, _ []string) error {
	database, err := openDBFromConfig()
	if err != nil {
		return err
	}
	defer database.Close()
	rows, err := confluenceStatusRows(database, confluenceFlagAccount)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	if confluenceStatusJSON {
		return json.NewEncoder(out).Encode(rows)
	}
	if len(rows) == 0 {
		fmt.Fprintln(out, "No Confluence spaces selected. See 'watchtower confluence spaces'.")
		return nil
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ACCOUNT\tKEY\tNAME\tSTATUS\tBACKFILL\tLAST SYNC\tPAGES\tBLOGS\tATTACH\tCOMMENTS")
	for _, r := range rows {
		fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\t%d\t%d\t%d\t%d\n", r.AccountID, r.Key, r.Name, r.Status,
			backfillLabel(r.BackfillDone), dashIfEmpty(r.LastSyncedAt), r.Pages, r.Blogposts, r.Attachments, r.Comments)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	printStatusDetails(cmd, rows)
	return nil
}

// printStatusDetails prints each source's error and attachment extraction
// breakdown under the table.
func printStatusDetails(cmd *cobra.Command, rows []confluenceStatusRow) {
	out := cmd.OutOrStdout()
	for _, r := range rows {
		if r.Error != "" {
			fmt.Fprintf(out, "%s: %s\n", r.Key, r.Error)
		}
		if len(r.ByExtract) == 0 {
			continue
		}
		keys := make([]string, 0, len(r.ByExtract))
		for k := range r.ByExtract {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = fmt.Sprintf("%s=%d", k, r.ByExtract[k])
		}
		fmt.Fprintf(out, "%s extraction: %s\n", r.Key, strings.Join(parts, " "))
	}
}

// backfillLabel keeps a budget-cut first sync from reading as finished.
func backfillLabel(done bool) string {
	if done {
		return "done"
	}
	return "in progress"
}

func dashIfEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// checkConfluenceSyncAllowed refuses a manual sync while the daemon runs:
// its external-sync phase would race this run's cursor and page-token writes.
func checkConfluenceSyncAllowed(pid int, force bool) error {
	if pid == 0 || force {
		return nil
	}
	return fmt.Errorf("the sync daemon is running (PID %d) and syncs Confluence in the background; "+
		"quit Watchtower (or run 'watchtower sync stop') before syncing by hand, or pass --force", pid)
}

func runConfluenceSync(cmd *cobra.Command, _ []string) error {
	pid, err := kbDaemonPID()
	if err != nil {
		return fmt.Errorf("checking for a running daemon: %w", err)
	}
	if err := checkConfluenceSyncAllowed(pid, confluenceSyncForce); err != nil {
		return err
	}
	s, err := openConfluenceSession()
	if err != nil {
		return err
	}
	defer s.db.Close()
	srcs, err := s.db.ListExtSourcesForJiraAccount(providerConfluence, s.account.ID)
	if err != nil {
		return fmt.Errorf("listing selected spaces: %w", err)
	}
	if len(srcs) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "No spaces selected for this account. See 'watchtower confluence select'.")
		return nil
	}
	logger := jiraCmdLogger(cmd)
	if lg, ok := s.fetcher.(interface{ SetLogger(*log.Logger) }); ok {
		lg.SetLogger(subLogger(logger, "[confluence] "))
	}
	engine := extsync.New(s.db, extSyncOptions(s.cfg, logger, 0))
	engine.SetFetcher(s.account.ID, s.fetcher)
	return syncConfluenceSources(cmd, engine, srcs)
}

// extSyncOptions is the engine configuration shared by the daemon phase and
// `confluence sync` (budget 0 = unbounded): the scopes check and the
// attachment extractor, whose temp files live under
// <workspace>/tmp/extract (EXT-03), whose PDFs are parsed by the hidden
// extract-pdf-text helper process, and whose scans and images are
// recognized by the watchtower-ocr helper shipped next to the CLI (none
// found = OCR unavailable, rows stored ocr_unavailable and recognized once
// the helper appears).
func extSyncOptions(cfg *config.Config, logger *log.Logger, budget time.Duration) extsync.Options {
	wd := cfg.WorkspaceDir()
	return extsync.Options{
		Budget: budget,
		Logger: logger,
		Extractor: &extract.Extractor{
			TempDir:   filepath.Join(wd, "tmp", "extract"),
			PDFHelper: pdfHelperArgv(),
			Logger:    logger,
			OCR:       extract.NewHelperOCR(extract.ResolveHelperPath(), extract.OCRTimeout, extract.WithLogger(logger)),
		},
		ScopesOK: func(id int64) (bool, error) { return confluenceScopesOK(wd, id) },
		Hints: func(id int64) (string, string) {
			// The engine knows the account id only; its saved token tells an
			// API-token account (whose fix is a new token, not an OAuth login).
			account := db.JiraAccount{ID: id}
			if _, err := jira.NewTokenStore(wd, id).LoadAPIToken(); err == nil {
				account.AuthKind = jira.AuthKindAPIToken
			}
			return confluenceHints(account)
		},
		// Jira keys in stored Confluence text → doc_links (spec §10). Wired
		// here so the engine stays free of link/Atlassian packages.
		Relink: confluenceRelink,
		// Inline attachment images and image attachments → media_items, in
		// the item's write transaction (the media pass describes them);
		// links are never recorded (KB-04).
		Media: media.ConfluenceRecorder(),
	}
}

// confluenceRelink records the Jira keys of a stored Confluence document.
func confluenceRelink(ctx context.Context, q extsync.Queryer, ref string, texts ...string) error {
	return doclinks.LinkConfluenceDoc(ctx, q, ref, texts...)
}

// registerConfluenceMedia gives the media pass what Confluence media need:
// the opener over the external sync's own per-account fetchers (one client
// and token refresh per account), the resolver of a page's inline images,
// and the hook that relinks a document once one of its images is
// described. A nil pass (not set before the external sync was wired)
// registers nothing and is logged, once per daemon start.
func registerConfluenceMedia(p *media.Pipeline, database *db.DB, fetchers map[int64]extsync.Fetcher, logger *log.Logger) {
	if p == nil {
		logger.Printf("confluence: no media pass to register with; Confluence images stay undescribed")
		return
	}
	if p.Openers == nil {
		p.Openers = map[string]media.Opener{}
	}
	if p.Resolvers == nil {
		p.Resolvers = map[string]media.Resolver{}
	}
	p.Openers["confluence"] = media.ConfluenceOpener{DB: database, Fetchers: fetchers}
	p.Resolvers["confluence"] = media.ConfluenceResolver{DB: database, Logger: p.Logger}
	p.AfterDescribed = append(p.AfterDescribed, media.ConfluenceRelinkHook(database, confluenceRelink))
}

// syncConfluenceSources runs every source in turn, like the daemon's
// Engine.Run: a failing space does not stop the ones after it. Successes
// are printed; the failures are returned joined (a non-zero exit, each one
// shown once, by the error), a consent/revoked error carrying the re-login
// hint. A cancelled context (Ctrl-C) stops the loop and is returned joined
// with the failures collected so far.
func syncConfluenceSources(cmd *cobra.Command, engine *extsync.Engine, srcs []db.ExtSource) error {
	ctx, out := cmd.Context(), cmd.OutOrStdout()
	var errs []error
	for _, src := range srcs {
		st, err := engine.RunSource(ctx, src)
		if ctx.Err() != nil {
			return errors.Join(append([]error{ctx.Err()}, errs...)...)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", src.ContainerKey, err))
			continue
		}
		fmt.Fprintf(out, "%s: %d fetched, %d unchanged, %d deleted, %d comments\n",
			src.ContainerKey, st.Fetched, st.Unchanged, st.Deleted, st.Comments)
	}
	if len(errs) > 0 {
		return fmt.Errorf("%d of %d space(s) failed: %w", len(errs), len(srcs), errors.Join(errs...))
	}
	return nil
}
