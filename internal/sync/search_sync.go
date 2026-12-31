package sync

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/db"
	watchtowerslack "watchtower/internal/slack"

	"github.com/slack-go/slack"
)

// searchDateFormat is the date-only layout search.messages "after:"/"before:"
// filters and the search_last_date watermark both use.
const searchDateFormat = "2006-01-02"

// maxSearchCatchUpDays bounds how far a stalled search-sync will catch up,
// independent of initial_history_days (which governs only a true first
// run). Slack's search.messages index has a practical recall depth beyond
// which reaching further back this way isn't reliable, so a daemon that was
// down longer than this is better served logging the gap and starting from
// the cap than silently skipping the missed messages while stamping the
// watermark to today as if nothing were missed.
const maxSearchCatchUpDays = 30

// searchWindow computes the search.messages "after:" date to query from, the
// size of the gap (in days) since the account was last synced, and whether
// that gap had to be clamped to maxSearchCatchUpDays. It is pure — no Slack
// client, no DB — so the window/clamp math is unit-testable on its own.
//
// initial_history_days applies only on a true first run: an empty lastDate,
// or one that fails to parse (should never happen since Watchtower is the
// only writer, but a corrupt value must not fail the sync). Once a
// watermark exists, the window is always lastDate minus a 2-day overlap
// (Slack's search index has an indexing delay) — initial_history_days plays
// no further part, so a daemon that was down longer than it no longer
// silently skips the gap.
func searchWindow(now time.Time, lastDate string, initialDays int) (after string, gapDays int, clamped bool) {
	if lastDate != "" {
		if t, err := time.Parse(searchDateFormat, lastDate); err == nil {
			candidate := t.AddDate(0, 0, -2)
			// gapDays must be an exact calendar-day count, not a real-instant
			// subtraction: t (and so candidate) comes from time.Parse, which
			// anchors the date-only string at UTC midnight, while now is the
			// actual wall-clock instant in the local zone. Subtracting one
			// from the other mixes a UTC-midnight anchor with a local
			// time-of-day/offset residual, which time-truncates away as an
			// off-by-one whenever the local zone sits ahead of UTC (or, in
			// the other direction, behind it late in the day) — reproduced
			// by TestSearchWindow under a positive UTC offset. Re-anchor
			// "now" at its own calendar date's UTC midnight first so the
			// subtraction is between two midnights and always lands on a
			// whole number of days.
			today, err := time.Parse(searchDateFormat, now.Format(searchDateFormat))
			if err != nil {
				// now.Format always produces a value time.Parse accepts;
				// this can't fail, but fall back to the pre-fix math rather
				// than panic-adjacent silence if it somehow does.
				today = now
			}
			gapDays = int(today.Sub(candidate).Hours() / 24)
			if gapDays > maxSearchCatchUpDays {
				return now.AddDate(0, 0, -maxSearchCatchUpDays).Format(searchDateFormat), gapDays, true
			}
			return candidate.Format(searchDateFormat), gapDays, false
		}
	}

	days := initialDays
	if days <= 0 {
		days = 30
	}
	return now.AddDate(0, 0, -days).Format(searchDateFormat), days, false
}

// recordSearchGap logs the clamped-catch-up warning and best-effort records
// it on the account's error column. The DB write is diagnostic telemetry,
// not correctness-load-bearing: losing it must never abort the sync itself
// (the recordSlackWireError house shape, cmd/sync.go), so a write failure is
// logged and swallowed rather than returned.
func (o *Orchestrator) recordSearchGap(gapDays int, unclampedAfter, clampedAfter string) {
	msg := fmt.Sprintf("search sync: gap of %d days exceeds the %d-day catch-up cap; messages between %s and %s were not fetched",
		gapDays, maxSearchCatchUpDays, unclampedAfter, clampedAfter)
	o.logger.Printf("warning: %s", msg)
	o.searchGapNote = msg // survives Run's closing "ok" auth-state write
	if err := o.db.SetSlackAccountError(o.accountID, msg); err != nil {
		o.logger.Printf("search sync: failed to record gap on account %d: %v", o.accountID, err)
	}
}

// searchChannelType maps a search result CtxChannel to our type string.
func searchChannelType(ch slack.CtxChannel) string {
	if ch.IsMPIM {
		return "group_dm"
	}
	if ch.IsPrivate && strings.HasPrefix(ch.ID, "D") {
		return "dm"
	}
	if ch.IsPrivate {
		return "private"
	}
	return "public"
}

// syncViaSearch uses search.messages to find and save recent messages directly,
// without per-channel conversations.history calls. This dramatically reduces
// API calls for incremental sync (~8-10 calls vs ~50+).
func (o *Orchestrator) syncViaSearch(ctx context.Context) error {
	// Determine search start date.
	lastDate, err := o.db.GetSlackAccountSearchWatermark(o.accountID)
	if err != nil {
		return fmt.Errorf("getting search_last_date: %w", err)
	}
	_, lastErr := time.Parse(searchDateFormat, lastDate)
	if lastDate != "" && lastErr != nil {
		o.logger.Printf("search sync: invalid search_last_date %q, treating as first run", lastDate)
	}
	// A first sync (FirstSyncFrom) also needs an account with no stored
	// messages: one that always fell back to full sync has no watermark but
	// already holds its history (F5). Read before the search saves anything.
	firstSync := false
	if lastErr != nil {
		has, err := o.db.SlackAccountHasMessages(o.accountID)
		if err != nil {
			return fmt.Errorf("search sync: %w", err)
		}
		firstSync = !has
	}

	now := o.clock()
	searchAfter, gapDays, clamped := searchWindow(now, lastDate, o.config.Sync.InitialHistoryDays)
	if clamped {
		unclampedAfter := now.AddDate(0, 0, -gapDays).Format(searchDateFormat)
		o.recordSearchGap(gapDays, unclampedAfter, searchAfter)
	}

	// A window computed from now (a first sync, a clamped catch-up) moves
	// at midnight: while a resume is pending it keeps the window it started,
	// or the new query would drop the position and the first-sync state.
	if r := o.resume; r != nil && (lastErr != nil || clamped) {
		searchAfter = r.after
	}
	query := fmt.Sprintf("after:%s", searchAfter)
	if r := o.resume; r != nil && r.query == query && !r.startedAt.IsZero() {
		// The window goes on: what this run stores for the first time is
		// stamped as if the run that began it had (syncedAtLookback).
		o.windowStart = r.startedAt
	}
	o.progress.SetSearchAfter(searchAfter)
	o.logger.Printf("search sync: query=%q", query)

	mentionChannels, err := o.searchMentions(ctx, searchAfter)
	if err != nil {
		return err
	}
	if o.searchRateLimited { // the mention query's page 1: the blanket would meet the same limit
		o.searchIncomplete = true
		return nil
	}

	// A resumed window keeps no listing: only a window read whole in this
	// run can prove a stored message gone.
	startPage, stopPage, firstSync := o.searchStart(query, firstSync)
	var listing *searchListing
	if startPage == 1 {
		listing = newSearchListing(0)
	}
	completed, totalMessages, seenChannels, next, stopErr, err := o.searchAndSaveFrom(ctx, query, startPage, true, listing)
	o.recordSearchStop(query, searchAfter, startPage, stopPage, next, completed, firstSync, totalMessages)
	if err != nil {
		return err
	}
	if errors.Is(stopErr, watchtowerslack.ErrFetchDeadline) {
		// Stopped on the fetch deadline: the rest of the cycle would only
		// meet the same hold.
		o.outcome.DeadlineStopped = true
		o.searchRateLimited = true
		if o.searchGapNote == "" {
			o.searchGapNote = "search sync: rate-limited by Slack; retrying next cycle"
		}
	}
	for chID := range mentionChannels {
		seenChannels[chID] = true
	}

	// Advance the watermark to today only when every page was fetched. An early
	// break (partial pagination) must leave search_last_date unchanged; otherwise
	// the next incremental sync starts after the unfetched pages and their
	// messages are lost forever.
	if completed {
		today := time.Now().Format("2006-01-02")
		if err := o.db.SetSlackAccountSearchWatermark(o.accountID, today); err != nil {
			return fmt.Errorf("saving search_last_date: %w", err)
		}
		// A completed sync that started with no usable watermark and no
		// stored messages is the account's first: its window start is where
		// a history backfill picks up (FirstSyncFrom). after:D is exclusive,
		// so the first instant this sync covered is D + 1 day (R19); the
		// backfill's top chunk then digests and rolls up day D itself. D is
		// a local date (searchWindow formats a local now), so it is parsed
		// and advanced in the local zone (F7).
		if firstSync {
			if after, ferr := time.ParseInLocation(searchDateFormat, searchAfter, time.Local); ferr == nil {
				o.firstSyncFrom = after.AddDate(0, 0, 1)
			}
		}
	} else {
		o.searchIncomplete = true
		o.logger.Printf("search sync: pagination incomplete, leaving search_last_date unchanged to avoid data loss")
	}
	// Only a completed search can prove a stored message is gone.
	if completed && listing != nil {
		o.diffLiveWindow(listing, searchAfter)
	}

	// Populate discoveredChannelIDs (namespaced) so the full-sync fallback can skip inactive channels.
	o.discoveredChannelIDs = make(map[string]bool, len(seenChannels))
	for chID := range seenChannels {
		o.discoveredChannelIDs[watchtowerslack.Namespace(o.accountID, chID)] = true
	}

	o.logger.Printf("search sync complete: %d channels, %d messages (query=%q, gap_days=%d)",
		len(seenChannels), totalMessages, query, gapDays)
	return nil
}

// slackSearchRange turns [from, to) into search.messages "after:"/"before:"
// dates. Both operators are exclusive and day-granular, so each side is
// widened by a day to keep both edge days inside; the overlap is harmless
// (messages upsert).
func slackSearchRange(from, to time.Time) (after, before string) {
	first, last := BackfillSearchDays(from, to)
	return first.Format(searchDateFormat), last.Format(searchDateFormat)
}

// BackfillSearchDays is the UTC midnight of the "after:" day and of the
// "before:" day BackfillSearch sends for [from, to). The search may store
// messages of any UTC day from first to last, both included (the operators
// are day-granular, and Slack may read them in the user's own zone), so a
// caller that must know what the search can have stored takes this whole
// span (`slack backfill` freezes its coverage over it).
func BackfillSearchDays(from, to time.Time) (first, last time.Time) {
	first = from.UTC().Truncate(24*time.Hour).AddDate(0, 0, -1)
	last = to.UTC().Truncate(24*time.Hour).AddDate(0, 0, 1)
	return first, last
}

// ErrBackfillIncomplete is BackfillSearch's error when Slack's search did not
// return every page (a rate limit or partial pagination): transient, so the
// caller holds the chunk for a later cycle instead of counting a failure
// (R23).
var ErrBackfillIncomplete = errors.New("slack backfill search incomplete (rate limit or partial pages)")

// BackfillSearch saves every message Slack's search finds in [from, to)
// (widened to whole days; the fetch side of the chunk convention in
// internal/historybackfill/chunk.go) without touching the search watermark, the
// progress heartbeat or the account's auth/error state. An incomplete search
// returns an error wrapping ErrBackfillIncomplete, and so does an account
// whose token is for another team than its data (TeamMismatchError): nothing
// is searched until the owner signs in to the home team again.
func (o *Orchestrator) BackfillSearch(ctx context.Context, from, to time.Time) (int, error) {
	acct, err := o.db.GetSlackAccount(o.accountID)
	if err != nil {
		return 0, err
	}
	// A moved account (#915) waits for its Re-login. The daemon pauses its
	// row on the cycle's TeamMismatch; wrapped as incomplete, a chunk that
	// still gets here is held, never struck.
	if err := o.checkHomeTeam(acct, acct.TeamID, acct.TeamName); err != nil {
		return 0, fmt.Errorf("%w: %w", ErrBackfillIncomplete, err)
	}
	// A caller that never ran Run (`slack backfill`) still saves the owner's
	// own media as theirs and links on the right domain.
	o.account = acct
	o.slackClient.SetTeamDomain(acct.TeamDomain)
	o.resetMediaPlan()
	if err := o.loadSyncExcluded(); err != nil {
		return 0, err
	}
	o.backfilling = true
	defer func() { o.backfilling = false }()
	after, before := slackSearchRange(from, to)
	completed, saved, _, err := o.searchAndSave(ctx, fmt.Sprintf("after:%s before:%s", after, before), false, nil)
	if err != nil {
		return saved, err
	}
	if !completed {
		return saved, fmt.Errorf("%w: %s..%s", ErrBackfillIncomplete, after, before)
	}
	return saved, nil
}

// FirstSyncFrom reports whether the last Run was the account's completed
// first search sync and, if so, the first instant it covered: UTC midnight
// of the day after its exclusive "after:" date (R19).
func (o *Orchestrator) FirstSyncFrom() (time.Time, bool) {
	return o.firstSyncFrom, !o.firstSyncFrom.IsZero()
}

// searchAndSave runs search.messages for query page by page and saves every
// match (channels, users, messages) through the search save path; completed
// reports that every page was fetched. live=true is the forward sync: it
// feeds the progress heartbeat and records a page-1 rate limit on the
// Orchestrator (searchRateLimited/searchGapNote). live=false (a history
// backfill) touches neither, and a page-1 rate limit just returns
// completed=false with a nil error. Neither mode writes the search watermark.
// A non-nil listing collects every match's key, the matches received and
// page 1's reported total, for a deletion diff (nil collects nothing). A
// listing with maxPages set whose page 1 reports more pages is marked
// tooLarge and the search stops after saving page 1, with completed=false.
func (o *Orchestrator) searchAndSave(ctx context.Context, query string, live bool, listing *searchListing) (completed bool, totalMessages int, seenChannels map[string]bool, err error) {
	completed, totalMessages, seenChannels, _, _, err = o.searchAndSaveFrom(ctx, query, 1, live, listing)
	return completed, totalMessages, seenChannels, err
}

// searchAndSaveFrom is searchAndSave starting at startPage; next is the
// first page it did not fetch and save, and stopErr the non-fatal error that
// ended the pages early (nil otherwise). Its first request plays page 1's
// part in the rate-limit rule (nothing was fetched yet); only page 1's
// other failures return the error for the full-sync fallback — a resumed
// pass keeps what earlier runs fetched and stops.
func (o *Orchestrator) searchAndSaveFrom(ctx context.Context, query string, startPage int, live bool, listing *searchListing) (completed bool, totalMessages int, seenChannels map[string]bool, next int, stopErr error, err error) {
	seenChannels = make(map[string]bool)
	seenUsers := make(map[string]bool)
	page := startPage
	next = page

	for {
		select {
		case <-ctx.Done():
			return false, totalMessages, seenChannels, page, nil, ctx.Err()
		default:
		}
		if o.slackClient.DeadlinePassed() {
			// The run's fetch deadline: the rest waits for the next run,
			// as when a 429 hold would end past it.
			o.logger.Printf("search sync: fetch deadline reached before page %d, stopping early", page)
			stopErr = watchtowerslack.ErrFetchDeadline
			break
		}

		result, err := o.slackClient.SearchMessages(ctx, query, page)
		if err != nil {
			if isNonFatalError(err) {
				o.logger.Printf("search sync: non-fatal error on page %d, stopping early: %v", page, err)
				stopErr = err
				if page == startPage {
					if isRateLimitError(err) {
						if !live {
							break
						}
						// Slack is already throttling this token: nothing was
						// fetched, but unlike a scope/permission problem this
						// is transient. Don't return the error (which would
						// have runSearchSync fall back to the far more
						// expensive full sync — exactly wrong while
						// throttled): just end the cycle with the watermark
						// untouched and let the next cycle retry via search.
						// searchRateLimited also makes runSearchSync return
						// early, skipping the read-state/roster refreshes and
						// reactions sync (more calls against the same
						// throttled token) as well as the separate
						// "zero channels discovered" full-sync fallback.
						o.searchRateLimited = true
						o.searchGapNote = "search sync: rate-limited by Slack; retrying next cycle"
						break
					}
					// The very first page failed for any other non-fatal
					// reason (e.g. the token lacks the search:read scope, or
					// a dead account/channel), so nothing was fetched. Return
					// the error so runSearchSync falls back to full sync
					// instead of reporting a silent success with zero
					// messages and advancing the watermark — unchanged from
					// before the rate-limit carve-out above.
					if page == 1 {
						return false, totalMessages, seenChannels, page, nil, fmt.Errorf("search sync (page %d): %w", page, err)
					}
				}
				// A later page failed after partial progress: keep what we fetched
				// but leave the watermark untouched (completed stays false) so the
				// next run re-covers the unfetched pages instead of skipping them.
				break
			}
			return false, totalMessages, seenChannels, page, nil, fmt.Errorf("search sync (page %d): %w", page, err)
		}

		if listing != nil {
			if page == 1 {
				listing.total = result.Total
				listing.tooLarge = listing.maxPages > 0 && result.Pages > listing.maxPages
			}
			listing.matched += len(result.Messages)
			listing.addPage(result.Messages)
		}
		if len(result.Messages) == 0 {
			completed = true
			next = page + 1
			break
		}

		// Convert search messages to db.Message and collect channel/user info.
		// msg.Channel.ID/msg.User arrive raw from search.messages; seenChannels/
		// seenUsers dedupe on the raw id, but everything written to the DB
		// (EnsureChannel/EnsureUser/db.Message/discoveredChannelIDs) is namespaced.
		dbMsgs := make([]db.Message, 0, len(result.Messages))
		plan := o.mediaPlan() // read once per run, before the page's write transaction
		var writes []slackMediaWrite
		var lookups []slackFileLookup
		for _, msg := range result.Messages {
			namespacedChannelID := watchtowerslack.Namespace(o.accountID, msg.Channel.ID)
			namespacedUserID := watchtowerslack.Namespace(o.accountID, msg.User)

			// Stop syncing (SYNCEX-01): an excluded channel's match is
			// dropped unless it mentions the owner. The listing still
			// records it, so a deletion diff never takes it for gone.
			if o.syncExcluded[namespacedChannelID] && !o.mentionsOwner(msg.Text) {
				if listing != nil {
					listing.seen[db.SlackMessageKey{ChannelID: namespacedChannelID, TS: msg.Timestamp}] = struct{}{}
				}
				continue
			}

			// Ensure channel
			if msg.Channel.ID != "" && !seenChannels[msg.Channel.ID] {
				seenChannels[msg.Channel.ID] = true
				chType := searchChannelType(msg.Channel)
				name := msg.Channel.Name
				if name == "" {
					name = msg.Channel.ID
				}
				// For DMs, Slack search returns the user ID as the channel name.
				// Extract it so we can resolve to a display name later.
				var dmUserID string
				if chType == "dm" && strings.HasPrefix(name, "U") {
					dmUserID = watchtowerslack.Namespace(o.accountID, name)
				}
				if err := o.db.EnsureChannel(namespacedChannelID, name, chType, dmUserID); err != nil {
					return false, totalMessages, seenChannels, page, nil, fmt.Errorf("ensuring channel %s: %w", namespacedChannelID, err)
				}
			}

			// Ensure user
			if msg.User != "" && !seenUsers[msg.User] {
				seenUsers[msg.User] = true
				userName := msg.Username
				if userName == "" {
					userName = msg.User
				}
				if err := o.db.EnsureUser(namespacedUserID, userName); err != nil {
					return false, totalMessages, seenChannels, page, nil, fmt.Errorf("ensuring user %s: %w", namespacedUserID, err)
				}
			}

			// Convert SearchMessage to db.Message.
			// search.messages doesn't return thread_ts or reply_count,
			// but permalink contains thread_ts for threaded replies:
			//   ...p1234567890123456?thread_ts=1234567890.123456
			threadTS := extractThreadTSFromPermalink(msg.Permalink)
			if listing != nil {
				listing.seen[db.SlackMessageKey{ChannelID: namespacedChannelID, TS: msg.Timestamp}] = struct{}{}
			}

			dbMsgs = append(dbMsgs, db.Message{
				ChannelID:  namespacedChannelID,
				TS:         msg.Timestamp,
				UserID:     namespacedUserID,
				Text:       msg.Text,
				ThreadTS:   threadTS,
				ReplyCount: 0,
				IsEdited:   false,
				IsDeleted:  false,
				Subtype:    "",
				Permalink:  msg.Permalink,
				// SyncedAt: upsertSearchPage, under the write lock.
			})
			if plan != nil && plan.isNew(msg.Timestamp) {
				writes = append(writes, searchMediaWrite(msg, namespacedChannelID, namespacedUserID))
				if needsFileLookup(msg) {
					lookups = append(lookups, slackFileLookup{channelID: namespacedChannelID, ts: msg.Timestamp, threadTS: threadTS.String})
				}
			}
		}

		// Batch upsert messages
		if len(dbMsgs) > 0 {
			count, err := o.upsertSearchPage(ctx, dbMsgs, writes)
			if err != nil {
				return false, totalMessages, seenChannels, page, nil, err
			}
			o.lookUpFileShares(ctx, lookups)
			totalMessages += count
			if live {
				o.progress.AddMessages(count)
			}
		}

		next = page + 1
		if live {
			o.progress.SetDiscovery(page, result.Pages, len(seenChannels), len(seenUsers))
		}
		o.logger.Printf("search sync: page %d/%d, %d channels, %d users, %d messages",
			page, result.Pages, len(seenChannels), len(seenUsers), totalMessages)

		// A capped listing over its page cap stops after page 1 (saved above),
		// incomplete, so it is never diffed.
		if listing != nil && listing.tooLarge {
			break
		}
		if page >= result.Pages {
			completed = true
			break
		}
		page++
	}

	if live {
		o.progress.SetDiscovery(page, page, len(seenChannels), len(seenUsers))
	}
	o.logger.Printf("search: %d channels, %d users, %d messages from %d pages (query=%q, completed=%t)",
		len(seenChannels), len(seenUsers), totalMessages, page, query, completed)
	return completed, totalMessages, seenChannels, next, stopErr, nil
}

// extractThreadTSFromPermalink parses thread_ts from a Slack permalink URL.
// Permalink format: https://...slack.com/archives/C.../p1234?thread_ts=1234567890.123456
func extractThreadTSFromPermalink(permalink string) sql.NullString {
	const marker = "thread_ts="
	_, after, ok := strings.Cut(permalink, marker)
	if !ok {
		return sql.NullString{}
	}
	ts := after
	// Trim any trailing query params
	if ampIdx := strings.IndexByte(ts, '&'); ampIdx >= 0 {
		ts = ts[:ampIdx]
	}
	if ts == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: ts, Valid: true}
}

// parseSlackTS parses a Slack message timestamp ("1234567890.123456") into a time.Time.
func parseSlackTS(ts string) (time.Time, error) {
	parts := strings.SplitN(ts, ".", 2)
	if len(parts) == 0 || parts[0] == "" {
		return time.Time{}, fmt.Errorf("invalid slack timestamp: %q", ts)
	}
	sec, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid slack timestamp: %q", ts)
	}
	return time.Unix(sec, 0), nil
}

// searchMediaWrite is a search match's media: its images replace the stored
// ones only when the match listed files (a Slack tombstone replaces them
// with nothing); links are never recorded, and a link row an older binary
// left is dropped either way.
func searchMediaWrite(m watchtowerslack.SearchMatch, channelID, userID string) slackMediaWrite {
	replace := slackReplaceLinks
	if len(m.Files) > 0 || m.Subtype == "tombstone" {
		replace = slackReplaceAll
	}
	return slackMediaWrite{
		channelID: channelID, ts: m.Timestamp, user: userID,
		found: slackMediaFound(m.Subtype, m.Files), replace: replace,
	}
}

// upsertSearchPage wraps a batch upsert in its own function scope so that
// defer tx.Rollback() runs per-page rather than accumulating in the caller's
// loop. The page's media is recorded in the same transaction. It sets every
// message's SyncedAt once Begin holds the write lock (BEGIN IMMEDIATE), as
// upsertMessagePage does: the fresh start takes its moment under the same
// lock, so a page written after it is never stamped as stored before it,
// whichever process clears or syncs.
func (o *Orchestrator) upsertSearchPage(ctx context.Context, msgs []db.Message, media []slackMediaWrite) (int, error) {
	tx, err := o.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("beginning transaction: %w", err)
	}
	defer tx.Rollback()

	for i := range msgs {
		msgs[i].SyncedAt = o.stampSyncedAt(slackTSUnix(msgs[i].TS))
	}
	count, err := o.db.UpsertMessageBatch(tx, msgs)
	if err != nil {
		return 0, fmt.Errorf("upserting search messages: %w", err)
	}
	for _, w := range media {
		o.recordSlackMedia(ctx, tx, w)
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("committing search messages: %w", err)
	}

	// The search path — not the per-channel history path — is what an ordinary
	// incremental sync runs, so the hook belongs on both or the detector stays
	// dead outside --full/--channels runs.
	o.detectJiraKeys(msgs)
	return count, nil
}
