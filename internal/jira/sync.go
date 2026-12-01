package jira

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/logredact"
)

// validProjectKeyRe validates Jira project keys to prevent JQL injection.
var validProjectKeyRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]+$`)

// SyncProgress reports the current state of a Jira sync operation.
type SyncProgress struct {
	Done  int    // issues synced so far
	Total int    // total issues to sync (from API)
	Phase string // "issues", "sprints", "releases", "done"
}

// Syncer performs incremental and full syncs of one Jira account's issues
// into the local database. Every row it writes carries its accountID.
type Syncer struct {
	client    *Client
	db        *db.DB
	mapper    *UserMapper
	logger    *log.Logger
	boardIDs  []int
	accountID int64
	// passClock reads the pass-start watermark's time; nil is time.Now. A
	// test seam: the watermark test moves it forward during a pass.
	passClock        func() time.Time
	boardAnalyzer    *BoardAnalyzer     // optional, for config change detection
	autoRefresh      bool               // when true, auto re-analyze boards with changed config
	commentSyncLimit int                // max changed issues fetched for comments per project sync pass (0 = disabled)
	changelogLimit   int                // max issues whose status/assignee history is fetched per pass (0 = disabled)
	OnProgress       func(SyncProgress) // optional progress callback
	firstSyncFrom    time.Time          // set by Sync when it was the account's first; see FirstSyncFrom
	reached          bool               // set by Sync when a project's issue search succeeded; see ReachedSource
	// storedFieldNames is jira_custom_fields' id → name, the names convertIssue
	// falls back to when a page carries none for a field. loadFieldNames
	// refreshes it before each issue search, off the reader goroutine.
	storedFieldNames map[string]string

	deletionsDueAt map[string]time.Time            // project key → earliest next CheckDeletedIssues; in memory per daemon run
	deletionsKept  map[string]map[string]time.Time // project key → missing keys Jira still returned → when last confirmed
}

// NewSyncer creates a Syncer for one Jira account.
func NewSyncer(client *Client, database *db.DB, mapper *UserMapper, boardIDs []int, accountID int64) *Syncer {
	return &Syncer{
		client:    client,
		db:        database,
		mapper:    mapper,
		logger:    log.New(os.Stderr, "[jira-sync] ", log.LstdFlags),
		boardIDs:  boardIDs,
		accountID: accountID,

		deletionsDueAt: map[string]time.Time{},
		deletionsKept:  map[string]map[string]time.Time{},
	}
}

// passNow is the moment a project pass starts, in UTC.
func (s *Syncer) passNow() time.Time {
	if s.passClock != nil {
		return s.passClock().UTC()
	}
	return time.Now().UTC()
}

// AccountID returns the Jira account this syncer writes for.
func (s *Syncer) AccountID() int64 {
	return s.accountID
}

// SetLogger replaces the syncer's logger.
func (s *Syncer) SetLogger(l *log.Logger) {
	s.logger = l
}

// SetBoardAnalyzer sets an optional board analyzer for config change detection during sync.
func (s *Syncer) SetBoardAnalyzer(analyzer *BoardAnalyzer) {
	s.boardAnalyzer = analyzer
}

// BoardAnalyzerUsage returns accumulated LLM usage from the board analyzer, if any.
func (s *Syncer) BoardAnalyzerUsage() (inputTokens, outputTokens, totalAPITokens int) {
	if s.boardAnalyzer == nil {
		return 0, 0, 0
	}
	return s.boardAnalyzer.AccumulatedUsage()
}

// SetAutoRefresh enables automatic re-analysis of boards with changed config after sync.
func (s *Syncer) SetAutoRefresh(auto bool) {
	s.autoRefresh = auto
}

// SetCommentSyncLimit bounds how many of a project's changed issues get a
// comment fetch per sync pass (0 disables comment sync entirely — the
// default until Ideas registry wiring turns it on).
func (s *Syncer) SetCommentSyncLimit(n int) {
	s.commentSyncLimit = n
}

// Sync performs an incremental sync: fetches issues updated since last sync
// minus 2 minutes overlap. It also records whether this was the account's
// first sync (FirstSyncFrom).
func (s *Syncer) Sync(ctx context.Context) (int, error) {
	s.firstSyncFrom = time.Time{}
	s.reached = false
	started := time.Now().UTC()
	had, err := s.hasSyncWatermark()
	if err != nil {
		s.logger.Printf("sync: reading watermarks: %v", err)
		had = true // unknown is not a first sync: never start a backfill on a guess
	}
	n, err := s.sync(ctx)
	if !had { // whatever sync returned (R13, R32): a watermark stamped before a late error counts
		if has, herr := s.hasSyncWatermark(); herr == nil && has {
			s.firstSyncFrom = started
		}
	}
	return n, err
}

// FirstSyncFrom reports whether the last Sync was the account's first — no
// project of the account had a watermark before it and, whatever it returned, at
// least one project has one after it — and, if so, when that Sync started.
// The history backfill's upper bound (docs/features/history-backfill.md):
// the forward ideas Jira floor is initialized after this instant.
func (s *Syncer) FirstSyncFrom() (time.Time, bool) {
	return s.firstSyncFrom, !s.firstSyncFrom.IsZero()
}

// ReachedSource reports whether the last Sync made at least one successful
// authenticated request (a project's issue search came back), whatever Sync
// returned after it: a later failure (another board, the history fetch) does
// not undo that proof. A pass with no boards selected, or whose every
// project's search failed, never reached the source. The daemon stamps
// access_ok_at when this is true and the error is not ErrAuthRevoked (#601).
func (s *Syncer) ReachedSource() bool { return s.reached }

// hasSyncWatermark reports whether any project of this account has a
// last_synced_at watermark.
func (s *Syncer) hasSyncWatermark() (bool, error) {
	states, err := s.db.GetJiraSyncStates()
	if err != nil {
		return false, err
	}
	for _, st := range states {
		if st.AccountID == s.accountID && st.LastSyncedAt != "" {
			return true, nil
		}
	}
	return false, nil
}

func (s *Syncer) sync(ctx context.Context) (int, error) {
	total := 0

	boards, err := s.db.GetJiraSelectedBoards(s.accountID)
	if err != nil {
		return 0, fmt.Errorf("getting selected boards: %w", err)
	}

	if len(boards) == 0 {
		s.logger.Println("no boards selected, skipping sync")
		return 0, nil
	}

	for _, board := range boards {
		projectKey := board.ProjectKey
		if projectKey == "" {
			continue
		}

		if !validProjectKeyRe.MatchString(projectKey) {
			s.logger.Printf("skipping board %d: invalid project key %q", board.ID, projectKey)
			continue
		}

		n, err := s.syncProject(ctx, board.ID, projectKey)
		total += n
		if err != nil {
			return total, err
		}
	}

	// Sync sprints for selected boards. A revoked grant is not a sprint problem:
	// it is the account's problem, and only the caller can record it — so it
	// travels up instead of being logged like an ordinary sprint failure. Same
	// for releases below. (A board whose project key is empty or invalid is
	// skipped by the loop above, so these two calls are the only place a
	// revoked grant surfaces for such an account.)
	if err := s.SyncSprints(ctx); err != nil {
		if accountLost(err) {
			s.logger.Printf("account lost (grant revoked or client rejected) during sprint sync, aborting sync: %v", err)
			return total, err
		}
		s.logger.Printf("sprint sync error: %v", err)
	}

	// Sync releases (fix versions) for selected boards.
	if err := s.syncReleases(ctx, boards); err != nil {
		if accountLost(err) {
			s.logger.Printf("account lost (grant revoked or client rejected) during releases sync, aborting sync: %v", err)
			return total, err
		}
		s.logger.Printf("releases sync error: %v", err)
	}

	// Status/assignee history of the synced and linked issues (changelog.go),
	// after the issues so it sees this pass's updated_at values.
	if err := s.syncHistory(ctx); err != nil {
		s.logger.Printf("history sync aborted: %v", err)
		return total, err
	}

	// The one-time field refetch (refetch.go) runs after the normal pass, so
	// it never delays it; only a lost account fails the sync.
	if err := s.refetchFields(ctx); err != nil {
		if accountLost(err) {
			s.logger.Printf("account lost (grant revoked or client rejected) during field refetch, aborting sync: %s", refetchLogText(err))
			return total, err
		}
		s.logger.Printf("field refetch stopped for this pass (resumes from its cursor): %s", refetchLogText(err))
	}

	// Check if board configs changed since last analysis and optionally auto-refresh.
	if s.boardAnalyzer != nil {
		results, err := s.boardAnalyzer.CheckAndRefreshProfiles(ctx, s.autoRefresh)
		if err != nil {
			s.logger.Printf("board config refresh check error: %v", err)
		} else {
			for _, r := range results {
				if r.Error != nil {
					s.logger.Printf("board %d (%s): refresh failed: %v", r.BoardID, r.BoardName, r.Error)
				} else if r.Refreshed {
					s.logger.Printf("board %d (%s): auto-refreshed profile", r.BoardID, r.BoardName)
				}
			}
		}
	}

	return total, nil
}

// ResolveUsers maps newly-seen Jira users onto Slack users and re-derives the
// denormalized Slack id columns on jira_issues.
//
// Sync itself only ever creates a SHELL jira_user_map row (Jira account id,
// email, display name) and then reads the mapping back read-only, so without
// this step every Jira user first seen by a daemon-driven install keeps an
// empty slack_user_id forever — and with it an empty assignee_slack_id on
// every one of their issues, which every reader comparing against an external
// identity reads as "this person has no work". Until 2026-09-13 the step ran
// only from `jira users resolve` and the tail of a manual `jira sync`, which
// is to say: not at all on an install driven by the daemon.
//
// A pass that rewrote nothing says nothing, so only a non-zero repair is
// logged: on a healthy install the counts fall to zero and stay there, and a
// line that keeps reappearing means something is still re-introducing stale
// ids. The syncer's logger is the daemon's (wireJiraSyncers replaces it), so
// this lands in watchtower.log with the rest of the pass.
func (s *Syncer) ResolveUsers(ctx context.Context, manualMap map[string]string) error {
	if s.mapper == nil {
		return nil
	}
	if err := s.mapper.ResolveAll(ctx, manualMap); err != nil {
		return err
	}
	assignees, reporters, err := s.db.BackfillJiraSlackIDs()
	if err != nil {
		return err
	}
	if assignees > 0 || reporters > 0 {
		s.logger.Printf("re-derived slack ids on %d assignee and %d reporter rows", assignees, reporters)
	}
	return nil
}

// buildIncrementalJQL builds the JQL for an incremental project sync.
//
// The window is expressed as a relative "-Nm" (minutes ago) clause rather than
// an absolute datetime literal. Jira interprets an absolute JQL datetime in the
// caller's *profile* timezone, so a UTC watermark formatted as "2006-01-02 15:04"
// silently skips issues for any profile west of UTC (their local wall clock is
// behind UTC, so the effective window starts hours late). A relative "-Nm" clause
// is evaluated against Jira's own clock identically in every timezone.
func buildIncrementalJQL(projectKey, lastSyncedAt string, now time.Time) string {
	if lastSyncedAt == "" {
		return fmt.Sprintf("project = %s ORDER BY updated ASC", projectKey)
	}
	t, err := time.Parse(time.RFC3339, lastSyncedAt)
	if err != nil {
		return fmt.Sprintf("project = %s ORDER BY updated ASC", projectKey)
	}
	// Minutes since the watermark, plus a 2-minute overlap for indexing lag.
	minutes := max(int(now.Sub(t).Minutes())+2, 0)
	return fmt.Sprintf("project = %s AND updated >= -%dm ORDER BY updated ASC", projectKey, minutes)
}

// SyncBoard syncs a single board by ID.
// Only syncs non-terminal (active) issues for fast initial load.
//
// It deliberately does NOT record a sync watermark. The daemon's first regular
// Sync() for this project therefore finds no state and does a full project scan,
// backfilling the historical terminal/closed issues that this fast path skipped.
// Writing a watermark here would pin every later Sync() to an incremental window
// that never reaches those closed issues, so they would never be loaded.
func (s *Syncer) SyncBoard(ctx context.Context, boardID int) (int, error) {
	board, err := s.db.GetJiraBoardProfile(s.accountID, boardID)
	if err != nil {
		return 0, fmt.Errorf("getting board %d: %w", boardID, err)
	}
	if board == nil { // nil, nil = the board is not stored for this account
		return 0, fmt.Errorf("board %d not found for this account", boardID)
	}
	if board.ProjectKey == "" {
		return 0, fmt.Errorf("board %d has no project key", boardID)
	}
	if !validProjectKeyRe.MatchString(board.ProjectKey) {
		return 0, fmt.Errorf("board %d: invalid project key %q", boardID, board.ProjectKey)
	}

	// Build JQL: exclude done issues for fast initial load.
	// statusCategory != Done covers all terminal statuses regardless of name.
	jql := fmt.Sprintf("project = %s AND statusCategory != Done ORDER BY updated ASC", board.ProjectKey)
	// Comments are not backfilled on this fast path — see the doc comment
	// above on why no watermark is recorded either.
	n, _, err := s.syncWithJQL(ctx, jql, boardID)
	if err != nil {
		return n, fmt.Errorf("syncing active issues for %s: %w", board.ProjectKey, err)
	}

	// Intentionally no UpdateJiraSyncState here — see the doc comment above:
	// leaving the watermark unset lets the daemon's first Sync() backfill closed issues.
	_ = s.db.UpdateJiraBoardIssueCount(s.accountID, boardID)

	if s.OnProgress != nil {
		s.OnProgress(SyncProgress{Done: n, Total: n, Phase: "done"})
	}

	return n, nil
}

// parseTerminalStatuses extracts terminal status names from a board's LLM profile JSON,
// applying user overrides from user_overrides_json (terminal_stages map).
func parseTerminalStatuses(llmProfileJSON, userOverridesJSON string) []string {
	if llmProfileJSON == "" {
		return nil
	}
	var profile struct {
		WorkflowStages []struct {
			Name             string   `json:"name"`
			IsTerminal       bool     `json:"is_terminal"`
			OriginalStatuses []string `json:"original_statuses"`
		} `json:"workflow_stages"`
	}
	if err := json.Unmarshal([]byte(llmProfileJSON), &profile); err != nil {
		return nil
	}

	// Load user overrides for terminal stages.
	var overrides UserOverrides
	if userOverridesJSON != "" {
		_ = json.Unmarshal([]byte(userOverridesJSON), &overrides)
	}

	var statuses []string
	for _, stage := range profile.WorkflowStages {
		for _, status := range stage.OriginalStatuses {
			isTerminal := stage.IsTerminal
			if override, ok := overrides.TerminalStages[status]; ok {
				isTerminal = override
			}
			if isTerminal {
				statuses = append(statuses, status)
			}
		}
	}
	return statuses
}

// buildStatusNotIn builds a JQL "NOT IN" value list: "\"Done\",\"Closed\"".
func buildStatusNotIn(statuses []string) string {
	quoted := make([]string, len(statuses))
	for i, s := range statuses {
		quoted[i] = fmt.Sprintf("%q", s)
	}
	return strings.Join(quoted, ",")
}

// recordProjectError logs a per-project failure and records it on the
// project's jira_sync_state row (rendered by `jira status`, cleared by the
// next successful pass), leaving its watermark alone. what names the pass
// in the log line.
func (s *Syncer) recordProjectError(what, projectKey string, err error) {
	s.logger.Printf("%s error for project %s: %v", what, projectKey, err)
	if rerr := s.db.RecordJiraSyncError(s.accountID, projectKey, logredact.Full(err), time.Now().UTC().Format(time.RFC3339)); rerr != nil {
		s.logger.Printf("recording %s error for project %s: %v", what, projectKey, rerr)
	}
}

// syncProject runs one project's incremental pass: issues, then the changed
// issues' comments, then the watermark. It returns the number of issues
// written; its error is non-nil only for a revoked grant (the caller aborts
// the account) — any other failure is recorded on the project's own row and
// leaves its watermark where it was.
func (s *Syncer) syncProject(ctx context.Context, boardID int, projectKey string) (int, error) {
	syncState, err := s.db.GetJiraSyncState(s.accountID, projectKey)
	if err != nil {
		// An unreadable watermark is not "never synced": treating it as one
		// would silently re-scan the whole project and reset its running
		// issue count. Skip the project this pass instead.
		s.recordProjectError("sync state", projectKey, err)
		return 0, nil
	}
	lastSyncedAt := ""
	if syncState != nil {
		lastSyncedAt = syncState.LastSyncedAt
		if lastSyncedAt == "" {
			// A known project without a watermark: its first pass after a
			// failing scan, or a backfill a migration asked for (00090).
			s.logger.Printf("sync: project %s has no watermark, running a full scan", projectKey)
		}
	}
	// The watermark is the moment this pass STARTED, not when it finished:
	// the issue reader, the changelog and the comment pass can take longer
	// than the JQL's 2-minute overlap, and an issue updated after the reader's
	// last page but before a finish-time stamp would never be asked for again.
	passStart := s.passNow()
	jql := buildIncrementalJQL(projectKey, lastSyncedAt, passStart)

	n, changedKeys, err := s.syncWithJQL(ctx, jql, boardID)
	if err == nil {
		s.reached = true
	}
	if err != nil {
		if accountLost(err) {
			// The account's grant is gone — every remaining project would
			// fail the same way. Abort so the caller records it on the
			// account row rather than swallowing it per project (the
			// gmail/calendar precedent).
			s.logger.Printf("account lost (grant revoked or client rejected), aborting sync: %v", err)
			return 0, err
		}
		// Sync keeps going across projects and returns nil, so the daemon
		// log is the ONLY place this failure would otherwise land. Record
		// it on the project's own row, which `jira status` renders and the
		// next successful pass clears.
		s.recordProjectError("sync", projectKey, err)
		return 0, nil
	}

	// Comments run BEFORE the watermark is stamped: they are fetched only for
	// the issues this pass changed, so a watermark stamped past a failed
	// comment write would never ask for those issues (and their comments)
	// again until someone edits them.
	if err := s.syncComments(ctx, changedKeys); err != nil {
		if accountLost(err) {
			s.logger.Printf("account lost (grant revoked or client rejected) during comment sync, aborting sync: %v", err)
			return n, err
		}
		// A lost comment write is a project failure, like a lost issue
		// batch: keep the watermark so the next pass re-fetches them.
		s.recordProjectError("comment sync", projectKey, err)
		return n, nil
	}

	now := passStart.Format(time.RFC3339)
	issuesSynced := n
	if syncState != nil {
		issuesSynced += syncState.IssuesSynced
	}
	// A failed watermark write errs the safe way (the next pass re-fetches
	// from the old watermark), but it must not be silent: it also leaves the
	// project's last_error in place.
	if err := s.db.UpdateJiraSyncState(s.accountID, projectKey, now, issuesSynced); err != nil {
		s.logger.Printf("sync: stamping watermark for project %s (next pass re-fetches): %v", projectKey, err)
	}
	if err := s.db.UpdateJiraBoardIssueCount(s.accountID, boardID); err != nil {
		s.logger.Printf("sync: updating issue count for board %d: %v", boardID, err)
	}
	return n, nil
}

// InitialLoad performs a full backlog sync without the updated filter.
func (s *Syncer) InitialLoad(ctx context.Context) (int, error) {
	total := 0

	boards, err := s.db.GetJiraSelectedBoards(s.accountID)
	if err != nil {
		return 0, fmt.Errorf("getting selected boards: %w", err)
	}

	for _, board := range boards {
		projectKey := board.ProjectKey
		if projectKey == "" {
			continue
		}

		if !validProjectKeyRe.MatchString(projectKey) {
			s.logger.Printf("skipping board %d: invalid project key %q", board.ID, projectKey)
			continue
		}

		passStart := time.Now().UTC() // the watermark, as in syncProject
		jql := fmt.Sprintf("project = %s ORDER BY updated ASC", projectKey)
		// Comments are not backfilled during the initial load — only the
		// daemon's regular incremental Sync fetches comments, keeping the
		// backlog import from blowing the per-issue API budget.
		n, _, err := s.syncWithJQL(ctx, jql, board.ID)
		if err != nil {
			s.recordProjectError("initial load", projectKey, err)
			continue
		}
		total += n

		_ = s.db.UpdateJiraSyncState(s.accountID, projectKey, passStart.Format(time.RFC3339), n)
	}

	if err := s.SyncSprints(ctx); err != nil {
		s.logger.Printf("sprint sync error: %v", err)
	}

	return total, nil
}

// fetchedPage holds a raw API page for the writer to process.
type fetchedPage struct {
	issues []Issue
	isLast bool
	names  map[string]string // the page's field id → name (expand=names)
}

// syncWithJQL fetches issues matching the JQL and upserts them into the database.
// Uses a pipeline: reader goroutine fetches pages from Jira API and buffers them,
// writer loop converts and writes batches to DB. DB access stays on the writer side
// to avoid deadlock with MaxOpenConns=1.
//
// It also returns the keys of every issue it upserted, in the JQL's
// `ORDER BY updated ASC` order (oldest first) — the caller's comment sync
// takes the tail of this slice to fetch the newest issues first.
//
// A failed batch write does not stop the pass: the batches after it are
// still written (a deterministic poison batch must not freeze every later
// issue of the project), and the first write error is returned at the end,
// after the keys of the batches that did land, so the caller treats the
// project as failed and does not advance its watermark past the lost issues.
func (s *Syncer) syncWithJQL(ctx context.Context, jql string, boardID int) (int, []string, error) {
	maxResults := 100
	pageCh := make(chan fetchedPage, 2) // buffer 2 pages ahead
	fetchErr := make(chan error, 1)

	// The board's field map gives roles (story points, planned end) and
	// jira_custom_fields gives the names a page without a names map falls
	// back to. Both are read once per pass, so a map written since the last
	// pass (board analysis, `jira boards map`) takes effect, and before the
	// reader starts: DB access stays off the reader goroutine. A failed read
	// fails the board rather than syncing it without them, which would
	// overwrite stored story points or rename stored custom field keys.
	fieldMap, err := s.db.GetJiraBoardFieldMap(s.accountID, boardID)
	if err != nil {
		return 0, nil, fmt.Errorf("loading field map for board %d: %w", boardID, err)
	}
	if err := s.loadFieldNames(); err != nil {
		return 0, nil, err
	}
	// *navigable may leave out a non-navigable field the board maps to a
	// role, so the mapped ids are requested by name as well.
	mappedFields := make([]string, 0, len(fieldMap))
	for _, fm := range fieldMap {
		mappedFields = append(mappedFields, fm.FieldID)
	}

	// Reader: fetch pages from Jira API using cursor-based pagination (no DB access).
	go func() {
		defer close(pageCh)
		nextToken := ""
		for {
			result, err := s.client.searchIssues(ctx, jql, maxResults, nextToken, mappedFields...)
			if err != nil {
				fetchErr <- fmt.Errorf("searching issues: %w", err)
				return
			}

			if len(result.Issues) > 0 {
				pageCh <- fetchedPage{issues: result.Issues, isLast: result.IsLast, names: result.Names}
			}

			if result.IsLast || len(result.Issues) == 0 || result.NextPageToken == "" {
				return
			}
			nextToken = result.NextPageToken
		}
	}()

	// Writer: convert and write batches to DB.
	written := 0
	var changedKeys []string
	var writeErr error // the first failed batch write
	for page := range pageCh {
		dbIssues, dbLinks := s.prepareIssueBatch(ctx, page.issues, boardID, fieldMap, page.names)

		if err := s.db.UpsertJiraIssueBatch(dbIssues, dbLinks); err != nil {
			// A lost batch is a project failure: returning it (below) keeps
			// the caller from stamping the project watermark past issues that
			// never reached jira_issues (the next incremental JQL would never
			// ask for them again). Keep writing the remaining batches.
			s.logger.Printf("upserting issue batch (%d issues): %v", len(dbIssues), err)
			if writeErr == nil {
				writeErr = fmt.Errorf("upserting issue batch: %w", err)
			}
			continue
		}
		for i := range dbIssues {
			changedKeys = append(changedKeys, dbIssues[i].Key)
		}
		written += len(dbIssues)
		_ = s.db.UpdateJiraBoardIssueCount(s.accountID, boardID)

		if s.OnProgress != nil {
			s.OnProgress(SyncProgress{Done: written, Total: 0, Phase: "issues"})
		}
	}

	// Reader error, if any. Joined with a write error rather than dropped,
	// so a revoked grant (ErrAuthRevoked) still aborts the account.
	var readErr error
	select {
	case readErr = <-fetchErr:
	default:
	}
	return written, changedKeys, errors.Join(writeErr, readErr)
}

// syncComments fetches and stores comments for at most commentSyncLimit of
// the given changed issue keys — the newest ones, since changedKeys arrives
// oldest-first per syncWithJQL's `ORDER BY updated ASC`. A limit of 0 (the
// default) disables comment sync entirely. A per-issue fetch error is logged
// and skipped, except a revoked grant: every remaining key in this project
// would fail identically, so it is returned for the caller to abort on (the
// issue/sprint/release precedent). All DB writes happen after each issue's
// page loop, one UpsertJiraComments call per issue. A failed write does not
// stop the loop (the other issues' comments still land), but the first one
// is returned at the end so the caller keeps the project's watermark.
func (s *Syncer) syncComments(ctx context.Context, changedKeys []string) error {
	if s.commentSyncLimit <= 0 || len(changedKeys) == 0 {
		return nil
	}

	keys := changedKeys
	if len(keys) > s.commentSyncLimit {
		dropped := len(keys) - s.commentSyncLimit
		keys = keys[len(keys)-s.commentSyncLimit:]
		s.logger.Printf("comment sync: capped to %d of %d changed issues, dropped %d oldest", s.commentSyncLimit, len(changedKeys), dropped)
	}

	var storeErr error // the first failed comment write
	for _, key := range keys {
		comments, complete, total, err := s.client.getIssueComments(ctx, key)
		if err != nil {
			if accountLost(err) {
				return err
			}
			s.logger.Printf("comment sync: fetching comments for %s: %v", key, err)
			continue
		}

		dbComments := make([]db.JiraComment, 0, len(comments))
		for _, c := range comments {
			dbComments = append(dbComments, db.JiraComment{
				AccountID:       s.accountID,
				IssueKey:        key,
				ID:              c.ID,
				Author:          c.Author.DisplayName,
				AuthorAccountID: c.Author.AccountID,
				BodyText:        extractDescriptionText(c.Body),
				CreatedAt:       s.normalizeTime(key, "comment created", c.Created),
				UpdatedAt:       s.normalizeTime(key, "comment updated", c.Updated),
			})
		}
		var storeFailure error
		if complete {
			// A complete listing is the issue's whole set: comments deleted
			// at the source (an empty listing included) leave the store.
			var removed int
			removed, storeFailure = s.db.ReplaceJiraIssueComments(s.accountID, key, dbComments)
			if storeFailure == nil && removed > 0 {
				s.logger.Printf("comment sync: %s: removed %d comments deleted at the source", key, removed)
			}
		} else {
			totalText := "unknown"
			if total >= 0 {
				totalText = fmt.Sprint(total)
			}
			s.logger.Printf("comment sync: %s listing incomplete (%d of %s), keeping stored comments", key, len(comments), totalText)
			storeFailure = s.db.UpsertJiraComments(dbComments)
		}
		if err := storeFailure; err != nil {
			s.logger.Printf("comment sync: storing comments for %s: %v", key, err)
			if storeErr == nil {
				storeErr = fmt.Errorf("storing comments for %s: %w", key, err)
			}
		}
	}
	return storeErr
}

// issueFieldNames is the page's names map with the issue's own (a response
// that returns expand=names per issue) laid over it; a blank per-issue name
// never replaces a page name, so a field's key stays stable.
func issueFieldNames(page, issue map[string]string) map[string]string {
	if len(issue) == 0 {
		return page
	}
	if len(page) == 0 {
		return issue
	}
	merged := maps.Clone(page)
	for id, name := range issue {
		if strings.TrimSpace(name) != "" {
			merged[id] = name
		}
	}
	return merged
}

// loadFieldNames reads the account's stored custom field names into
// storedFieldNames (convertIssue's fallback when a page has no names map).
func (s *Syncer) loadFieldNames() error {
	names, err := StoredFieldNames(s.db, s.accountID)
	if err != nil {
		return err
	}
	s.storedFieldNames = names
	return nil
}

// StoredFieldNames is the account's jira_custom_fields id → name map, the
// fallback names CustomFieldsJSON uses when a response carries none.
func StoredFieldNames(database *db.DB, accountID int64) (map[string]string, error) {
	fields, err := database.GetJiraCustomFields(accountID)
	if err != nil {
		return nil, fmt.Errorf("loading custom field names: %w", err)
	}
	names := make(map[string]string, len(fields))
	for _, f := range fields {
		names[f.ID] = f.Name
	}
	return names, nil
}

// prepareIssueBatch converts API issues to DB records without writing to the database.
// names maps custom field ids to their names (see convertIssue).
func (s *Syncer) prepareIssueBatch(ctx context.Context, issues []Issue, boardID int, fieldMap []db.JiraBoardFieldMap, names map[string]string) ([]db.JiraIssue, []db.JiraIssueLink) {
	dbIssues := make([]db.JiraIssue, 0, len(issues))
	var dbLinks []db.JiraIssueLink

	for _, issue := range issues {
		dbIssue, links := s.convertIssue(ctx, issue, boardID, fieldMap, names)
		dbIssues = append(dbIssues, dbIssue)
		dbLinks = append(dbLinks, links...)
	}
	return dbIssues, dbLinks
}

// convertIssue converts a Jira API issue to DB records without writing to the
// database. Every non-empty value in issue.CustomFields lands in
// custom_fields_json under its name from issue.Names or names (the page's
// expand=names map), else storedFieldNames, else its id (buildCustomFields); fieldMap,
// the board's custom field mapping, adds the roles on top: story_points fills
// its column, planned_end an empty due date.
func (s *Syncer) convertIssue(ctx context.Context, issue Issue, boardID int, fieldMap []db.JiraBoardFieldMap, names map[string]string) (db.JiraIssue, []db.JiraIssueLink) {
	f := issue.Fields
	now := time.Now().UTC().Format(time.RFC3339)

	// Resolve assignee.
	assigneeAccountID, assigneeEmail, assigneeDisplayName, assigneeSlackID := "", "", "", ""
	if f.Assignee != nil {
		assigneeAccountID = f.Assignee.AccountID
		assigneeEmail = f.Assignee.EmailAddress
		assigneeDisplayName = f.Assignee.DisplayName
		s.ensureUserMap(f.Assignee)
		if m, _ := s.mapper.ResolveOne(ctx, f.Assignee.AccountID); m != nil {
			assigneeSlackID = m.SlackUserID
		}
	}

	// Resolve reporter.
	reporterAccountID, reporterEmail, reporterDisplayName, reporterSlackID := "", "", "", ""
	if f.Reporter != nil {
		reporterAccountID = f.Reporter.AccountID
		reporterEmail = f.Reporter.EmailAddress
		reporterDisplayName = f.Reporter.DisplayName
		s.ensureUserMap(f.Reporter)
		if m, _ := s.mapper.ResolveOne(ctx, f.Reporter.AccountID); m != nil {
			reporterSlackID = m.SlackUserID
		}
	}

	priority := ""
	if f.Priority != nil {
		priority = f.Priority.Name
	}

	dueDate := ""
	if f.DueDate != nil {
		dueDate = *f.DueDate
	}

	sprintID := 0
	sprintName := ""
	if f.Sprint != nil {
		sprintID = f.Sprint.ID
		sprintName = f.Sprint.Name
	}

	epicKey := ""
	if f.Epic != nil {
		epicKey = f.Epic.Key
	}
	if f.Parent != nil && epicKey == "" {
		epicKey = f.Parent.Key
	}

	labelsJSON, _ := json.Marshal(f.Labels)
	if f.Labels == nil {
		labelsJSON = []byte("[]")
	}

	componentNames := make([]string, 0, len(f.Components))
	for _, c := range f.Components {
		componentNames = append(componentNames, c.Name)
	}
	componentsJSON, _ := json.Marshal(componentNames)

	fixVersionNames := make([]string, 0, len(f.FixVersions))
	for _, fv := range f.FixVersions {
		fixVersionNames = append(fixVersionNames, fv.Name)
	}
	fixVersionsJSON, _ := json.Marshal(fixVersionNames)

	// Compute project key from issue key.
	projectKey := ""
	if idx := strings.LastIndex(issue.Key, "-"); idx > 0 {
		projectKey = issue.Key[:idx]
	}

	// Extract description text (ADF or plain).
	descText := extractDescriptionText(f.Description)

	resolvedAt := ""
	if f.Resolved != nil {
		resolvedAt = s.normalizeTime(issue.Key, "resolutiondate", *f.Resolved)
	}

	rawJSON, _ := json.Marshal(issue)

	// Roles from the board's field map.
	var storyPoints *float64
	for _, fm := range fieldMap {
		rawVal, ok := issue.CustomFields[fm.FieldID]
		if !ok || string(rawVal) == "null" {
			continue
		}

		switch fm.Role {
		case "story_points":
			var sp float64
			if err := json.Unmarshal(rawVal, &sp); err == nil {
				storyPoints = &sp
			}
		case "planned_end":
			// Use as due date if standard dueDate is empty. due_date holds
			// YYYY-MM-DD, so a datetime field keeps only its date part and a
			// value that is not a date is ignored.
			if dueDate == "" {
				var val any
				if err := json.Unmarshal(rawVal, &val); err == nil {
					if dateStr := extractDisplayValue(val); len(dateStr) >= 10 {
						if _, perr := time.Parse("2006-01-02", dateStr[:10]); perr == nil {
							dueDate = dateStr[:10]
						}
					}
				}
			}
		}
	}

	customFieldsJSON := s.customFieldsJSON(issue, names)

	statusCatChanged := ""
	if f.StatusCategoryChanged != nil {
		statusCatChanged = s.normalizeTime(issue.Key, "statuscategorychangedate", *f.StatusCategoryChanged)
	}

	dbIssue := db.JiraIssue{
		AccountID:               s.accountID,
		Key:                     issue.Key,
		ID:                      issue.ID,
		ProjectKey:              projectKey,
		BoardID:                 boardID,
		Summary:                 f.Summary,
		DescriptionText:         descText,
		IssueType:               f.IssueType.Name,
		IssueTypeCategory:       normalizeIssueTypeCategory(f.IssueType.HierarchyLevel),
		IsBug:                   isBug(f.IssueType.Name),
		Status:                  f.Status.Name,
		StatusCategory:          NormalizeStatusCategory(f.Status.StatusCategory.Key),
		StatusCategoryChangedAt: statusCatChanged,
		AssigneeAccountID:       assigneeAccountID,
		AssigneeEmail:           assigneeEmail,
		AssigneeDisplayName:     assigneeDisplayName,
		AssigneeSlackID:         assigneeSlackID,
		ReporterAccountID:       reporterAccountID,
		ReporterEmail:           reporterEmail,
		ReporterDisplayName:     reporterDisplayName,
		ReporterSlackID:         reporterSlackID,
		Priority:                priority,
		StoryPoints:             storyPoints,
		DueDate:                 dueDate,
		SprintID:                sprintID,
		SprintName:              sprintName,
		EpicKey:                 epicKey,
		Labels:                  string(labelsJSON),
		Components:              string(componentsJSON),
		FixVersions:             string(fixVersionsJSON),
		CreatedAt:               s.normalizeTime(issue.Key, "created", f.Created),
		UpdatedAt:               s.normalizeTime(issue.Key, "updated", f.Updated),
		ResolvedAt:              resolvedAt,
		RawJSON:                 string(rawJSON),
		CustomFieldsJSON:        customFieldsJSON,
		SyncedAt:                now,
	}

	// Collect issue links.
	var links []db.JiraIssueLink
	for _, link := range f.IssueLinks {
		sourceKey := issue.Key
		targetKey := ""
		linkType := link.Type.Name
		if link.OutwardIssue != nil {
			targetKey = link.OutwardIssue.Key
		} else if link.InwardIssue != nil {
			targetKey = link.InwardIssue.Key
		}
		if targetKey != "" {
			links = append(links, db.JiraIssueLink{
				AccountID: s.accountID,
				ID:        link.ID,
				SourceKey: sourceKey,
				TargetKey: targetKey,
				LinkType:  linkType,
				SyncedAt:  now,
			})
		}
	}

	return dbIssue, links
}

// customFieldsJSON is issue's custom_fields_json (CustomFieldsJSON with the
// syncer's stored names). convertIssue and the field refetch share it.
func (s *Syncer) customFieldsJSON(issue Issue, names map[string]string) string {
	return CustomFieldsJSON(issue, names, s.storedFieldNames)
}

// CustomFieldsJSON is issue's custom_fields_json: every custom field by name
// (page names, the issue's own, stored, else the id), a user picker's people
// under db.CustomFieldPeopleKey keyed like the field; "" when none. The sync,
// the field refetch and the write tools' mirror of a new row all use it, so
// every writer stores the same keys.
func CustomFieldsJSON(issue Issue, names, stored map[string]string) string {
	customFieldsMap, pickerPeople := buildCustomFields(issue.CustomFields, issueFieldNames(names, issue.Names), stored)
	if len(pickerPeople) > 0 {
		customFieldsMap[db.CustomFieldPeopleKey] = pickerPeople
	}
	if len(customFieldsMap) == 0 {
		return ""
	}
	b, err := json.Marshal(customFieldsMap)
	if err != nil {
		return ""
	}
	return string(b)
}

// ensureUserMap creates a user map entry if it doesn't exist, and refreshes
// the stored name and email of one whose profile Atlassian now answers
// differently (a profile change, which Personal Data Reporting reports as
// "updated", #1887 §6). The Slack mapping is kept; an email Atlassian no
// longer shows is not blanked.
func (s *Syncer) ensureUserMap(u *User) {
	if u == nil || u.AccountID == "" {
		return
	}
	existing, _ := s.db.GetJiraUserMapByAccountID(u.AccountID)
	if existing != nil {
		fresh := *existing
		if u.DisplayName != "" {
			fresh.DisplayName = u.DisplayName
		}
		if u.EmailAddress != "" {
			fresh.Email = u.EmailAddress
		}
		if fresh != *existing {
			if err := s.db.UpsertJiraUserMap(fresh); err != nil {
				s.logger.Printf("refreshing user map for %s: %v", u.AccountID, err)
			}
		}
		return
	}
	_ = s.db.UpsertJiraUserMap(db.JiraUserMap{
		JiraAccountID: u.AccountID,
		Email:         u.EmailAddress,
		DisplayName:   u.DisplayName,
	})
}

// maxSprintPages bounds how many pages SyncSprints reads per board and state
// (50 sprints each, so 2000 sprints — decades of two-week sprints). It only
// guards against a server that never reports isLast.
const maxSprintPages = 40

// closedSprintRefresh is how stale a board's closed-sprint rows may get
// before the sprint sync re-reads the closed listing without another reason.
const closedSprintRefresh = 24 * time.Hour

// SyncSprints syncs active and closed sprints for all selected boards.
// The active listing is read every pass. The closed listing is read only
// when needClosedSprints says so: the Agile endpoint returns closed sprints
// oldest first with no reverse order, so every read pages through the
// board's whole history. When it is read, every page is: on a long-lived
// board the sprint that just ended is on the last page, and stopping at page
// one would leave its row 'active' forever.
// A per-board fetch failure is logged and skipped (sprints already fetched
// for that board and state are still stored), except a revoked grant: every
// remaining board would fail the same way, so it is returned for the caller
// to record on the account row.
func (s *Syncer) SyncSprints(ctx context.Context) error {
	boards, err := s.db.GetJiraSelectedBoards(s.accountID)
	if err != nil {
		return err
	}

	for _, board := range boards {
		active, err := s.syncBoardSprints(ctx, board.ID, "active")
		if err != nil {
			return err
		}
		if !s.needClosedSprints(board.ID, active) {
			continue
		}
		if _, err := s.syncBoardSprints(ctx, board.ID, "closed"); err != nil {
			return err
		}
	}

	return nil
}

// syncBoardSprints fetches and stores one board's sprints in state and
// returns what it read. Only a revoked grant is returned; any other failure
// is logged, keeping the sprints read before it.
func (s *Syncer) syncBoardSprints(ctx context.Context, boardID int, state string) ([]Sprint, error) {
	sprints, err := s.fetchBoardSprints(ctx, boardID, state)
	syncedAt := time.Now().UTC().Format(time.RFC3339)
	if err != nil {
		// A broken read stores what it got without a sync time: the closed
		// rows' newest synced_at is how needClosedSprints tells when the
		// closed listing was last read in full.
		syncedAt = ""
	}
	s.storeSprints(boardID, sprints, syncedAt)
	if err != nil {
		if accountLost(err) {
			return nil, err
		}
		s.logger.Printf("failed to fetch %s sprints for board %d: %v", state, boardID, err)
	}
	return sprints, nil
}

// needClosedSprints reports whether this pass must read the board's closed
// sprints: a sprint stored as active is no longer in the active listing (it
// just closed), or the closed listing was last read in full over
// closedSprintRefresh ago or never — which also covers a sprint that started and closed while
// the daemon was off. A failed lookup reads them, the safe side.
func (s *Syncer) needClosedSprints(boardID int, active []Sprint) bool {
	stored, err := s.db.GetJiraActiveSprints(s.accountID, boardID)
	if err != nil {
		s.logger.Printf("board %d: reading stored active sprints: %v", boardID, err)
		return true
	}
	listed := make(map[int]bool, len(active))
	for _, sp := range active {
		listed[sp.ID] = true
	}
	for _, sp := range stored {
		if !listed[sp.ID] {
			return true
		}
	}
	latest, err := s.db.LatestJiraClosedSprintSync(s.accountID, boardID)
	if err != nil {
		s.logger.Printf("board %d: %v", boardID, err)
		return true
	}
	last, err := time.Parse(time.RFC3339, latest)
	return err != nil || time.Since(last) > closedSprintRefresh
}

// fetchBoardSprints pages through /rest/agile/1.0/board/{id}/sprint for one
// state until isLast (or an empty page), up to maxSprintPages. On an error it
// returns the sprints read so far alongside the error.
func (s *Syncer) fetchBoardSprints(ctx context.Context, boardID int, state string) ([]Sprint, error) {
	path := fmt.Sprintf("/rest/agile/1.0/board/%d/sprint", boardID)
	var all []Sprint
	startAt := 0
	for range maxSprintPages {
		params := url.Values{
			"state":      {state},
			"startAt":    {strconv.Itoa(startAt)},
			"maxResults": {"50"},
		}
		var resp SprintList
		if err := s.client.getWithQuery(ctx, path, params, &resp); err != nil {
			return all, fmt.Errorf("fetching %s sprints (startAt=%d): %w", state, startAt, err)
		}
		all = append(all, resp.Values...)
		if resp.IsLast || len(resp.Values) == 0 {
			return all, nil
		}
		startAt += len(resp.Values)
	}
	s.logger.Printf("board %d: stopped reading %s sprints after %d pages without isLast", boardID, state, maxSprintPages)
	return all, nil
}

// storeSprints upserts fetched sprints with syncedAt; a failed row is logged
// and skipped.
func (s *Syncer) storeSprints(boardID int, sprints []Sprint, syncedAt string) {
	for _, sprint := range sprints {
		dbSprint := db.JiraSprint{
			AccountID:    s.accountID,
			ID:           sprint.ID,
			BoardID:      boardID,
			Name:         sprint.Name,
			State:        sprint.State,
			Goal:         sprint.Goal,
			StartDate:    sprint.StartDate,
			EndDate:      sprint.EndDate,
			CompleteDate: sprint.CompleteDate,
			SyncedAt:     syncedAt,
		}
		if err := s.db.UpsertJiraSprint(dbSprint); err != nil {
			s.logger.Printf("failed to upsert sprint %d: %v", sprint.ID, err)
		}
	}
}

// syncReleases fetches fix versions for each unique project key and upserts them.
// Errors are logged and do not block the main sync, except a revoked grant:
// every remaining project would fail the same way, so it is returned for the
// caller to record on the account row.
func (s *Syncer) syncReleases(ctx context.Context, boards []db.JiraBoard) error {
	// Collect unique project keys.
	seen := make(map[string]bool)
	var projectKeys []string
	for _, board := range boards {
		if board.ProjectKey == "" || seen[board.ProjectKey] {
			continue
		}
		if !validProjectKeyRe.MatchString(board.ProjectKey) {
			continue
		}
		seen[board.ProjectKey] = true
		projectKeys = append(projectKeys, board.ProjectKey)
	}

	now := time.Now().UTC().Format(time.RFC3339)
	for _, projectKey := range projectKeys {
		versions, err := s.client.GetProjectVersions(ctx, projectKey)
		if err != nil {
			if accountLost(err) {
				return err
			}
			s.logger.Printf("failed to fetch versions for project %s: %v", projectKey, err)
			continue
		}

		for _, v := range versions {
			if v.ID == "" {
				s.logger.Printf("skipping version %q with empty ID", v.Name)
				continue
			}
			id, err := strconv.Atoi(v.ID)
			if err != nil {
				s.logger.Printf("skipping version %q: invalid ID %q", v.Name, v.ID)
				continue
			}
			release := db.JiraRelease{
				AccountID:   s.accountID,
				ID:          id,
				ProjectKey:  projectKey,
				Name:        v.Name,
				Description: v.Description,
				ReleaseDate: v.ReleaseDate,
				Released:    v.Released,
				Archived:    v.Archived,
				SyncedAt:    now,
			}
			if err := s.db.UpsertJiraRelease(release); err != nil {
				s.logger.Printf("failed to upsert release %q for project %s: %v", v.Name, projectKey, err)
			}
		}

		s.logger.Printf("synced %d releases for project %s", len(versions), projectKey)
	}

	// Individual version errors are logged but non-blocking by design; only a
	// revoked grant (returned above) reaches the caller.
	return nil
}

// NormalizeTimestamp rewrites a Jira timestamp ("2006-01-02T15:04:05.000-0700",
// any or no fraction) in the stored UTC form (db.FormatJiraTime): SQLite's
// julianday() rejects a "+hhmm" offset, and every reader compares the Jira
// timestamp columns against bounds as strings — a value in the Jira profile's
// own offset (which moves with DST) would sort by wall time, not by instant.
// A value in neither shape is kept verbatim rather than dropped, and ok is
// false so the caller can say so.
func NormalizeTimestamp(s string) (normalized string, ok bool) {
	for _, layout := range []string{"2006-01-02T15:04:05.999999999-0700", time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return db.FormatJiraTime(t), true
		}
	}
	return s, false
}

// normalizeTime is NormalizeTimestamp for one field of issue key, logging a
// value it has to store verbatim. An absent value stays "".
func (s *Syncer) normalizeTime(key, field, v string) string {
	if v == "" {
		return ""
	}
	out, ok := NormalizeTimestamp(v)
	if !ok {
		s.logger.Printf("sync: %s: unparseable %s %q, stored verbatim", key, field, v)
	}
	return out
}

// customFieldUsers returns the people a decoded custom field value names
// — a user object ("accountId") or an array of them — each with its display
// name (extractDisplayValue, "" when Atlassian hides it). Nil for any other
// value.
func customFieldUsers(val any) []db.CustomFieldPerson {
	items, ok := val.([]any)
	if !ok {
		items = []any{val}
	}
	var out []db.CustomFieldPerson
	for _, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if id, _ := obj["accountId"].(string); id != "" {
			out = append(out, db.CustomFieldPerson{ID: id, Name: extractDisplayValue(obj)})
		}
	}
	return out
}

// customFieldPeopleNames joins the non-empty names of people by ", ".
func customFieldPeopleNames(people []db.CustomFieldPerson) string {
	var names []string
	for _, p := range people {
		if p.Name != "" {
			names = append(names, p.Name)
		}
	}
	return strings.Join(names, ", ")
}

// extractDisplayValue gets a human-readable value from a Jira field value.
// Jira fields can be strings, numbers, objects with "name" or "displayName", or arrays thereof.
func extractDisplayValue(val any) string {
	switch v := val.(type) {
	case string:
		return v
	case float64:
		if v == float64(int(v)) {
			return strconv.Itoa(int(v))
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		if v {
			return "true"
		}
		return "false"
	case map[string]any:
		// Jira objects often have "name", "displayName", or "value"
		if name, ok := v["name"].(string); ok && name != "" {
			return name
		}
		if name, ok := v["displayName"].(string); ok && name != "" {
			return name
		}
		if val, ok := v["value"].(string); ok && val != "" {
			return val
		}
		return ""
	case []any:
		var parts []string
		for _, item := range v {
			if s := extractDisplayValue(item); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, ", ")
	default:
		return ""
	}
}

// NormalizeStatusCategory maps a Jira status category key ("new",
// "indeterminate", "done") to the normalized value the sync writes
// (jira_issues.status_category: "todo"/"in_progress"/"done") — exported so
// any other writer of that column (the four issue-write tools' mirror
// refresh) stores the same values the syncer does, instead of the raw key.
func NormalizeStatusCategory(jiraKey string) string {
	switch strings.ToLower(jiraKey) {
	case "new":
		return "todo"
	case "indeterminate":
		return "in_progress"
	case "done":
		return "done"
	default:
		return strings.ToLower(jiraKey)
	}
}

// normalizeIssueTypeCategory maps Jira hierarchy levels to categories.
func normalizeIssueTypeCategory(hierarchyLevel int) string {
	switch hierarchyLevel {
	case 1:
		return "epic"
	case -1:
		return "subtask"
	default:
		return "standard"
	}
}

// isBug returns true if the issue type name contains "bug" (case-insensitive).
func isBug(issueTypeName string) bool {
	return strings.Contains(strings.ToLower(issueTypeName), "bug")
}

// extractDescriptionText extracts plain text from ADF or returns plain string.
func extractDescriptionText(desc any) string {
	if desc == nil {
		return ""
	}
	switch v := desc.(type) {
	case string:
		return v
	case map[string]any:
		// Atlassian Document Format — extract text nodes recursively.
		return extractADFText(v)
	default:
		return fmt.Sprintf("%v", v)
	}
}

func extractADFText(node map[string]any) string {
	var parts []string

	if text, ok := node["text"].(string); ok {
		parts = append(parts, text)
	}

	if content, ok := node["content"].([]any); ok {
		for _, child := range content {
			if childMap, ok := child.(map[string]any); ok {
				parts = append(parts, extractADFText(childMap))
			}
		}
	}

	return strings.Join(parts, " ")
}
