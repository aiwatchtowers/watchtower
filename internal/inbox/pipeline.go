// Package inbox detects messages awaiting the owner's response and resolves
// them by rule. It makes no AI calls: the inbox is a mechanical feeder for
// Catch-Up, the daily briefing and meeting prep.
package inbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/freshstart"
	"watchtower/internal/prompts"
	watchtowerslack "watchtower/internal/slack"
)

var (
	slackLinkRe     = regexp.MustCompile(`<(https?://[^|>]+)\|([^>]+)>`)
	slackURLRe      = regexp.MustCompile(`<(https?://[^>]+)>`)
	slackUserRe     = regexp.MustCompile(`<@([A-Z0-9]+)(?:\|([^>]+))?>`)
	slackChannelRe  = regexp.MustCompile(`<#[A-Z0-9]+\|([^>]+)>`)
	slackGroupRe    = regexp.MustCompile(`<!subteam\^[A-Z0-9]+(?:\|([^>]+))?>`)
	slackSpecialRe  = regexp.MustCompile(`<!([a-z_]+)(?:\|([^>]+))?>`)
	slackEmojiRe    = regexp.MustCompile(`:[a-z0-9_+-]+:`)
	slackMarkdownRe = regexp.MustCompile("(?s)```[^`]*```")

	// closingSignals is a set of short acknowledgment/closing phrases that don't need a reply.
	closingSignals = map[string]bool{
		// EN
		"thanks": true, "thank you": true, "thx": true, "ty": true,
		"got it": true, "ok": true, "okay": true, "cool": true,
		"great": true, "perfect": true, "awesome": true,
		"np": true, "no problem": true, "will do": true,
		"sounds good": true, "noted": true, "ack": true,
		// RU
		"спасибо": true, "спс": true, "ок": true,
		"понял": true, "понятно": true, "принял": true,
		"ясно": true, "хорошо": true, "отлично": true,
		"ладно": true, "круто": true, "пон": true,
		// Emoji-only
		"👍": true, "🙏": true, "🙌": true, "👌": true, "✅": true,
	}

	trailingPunctRe = regexp.MustCompile(`[.!?,;:…]+$`)
)

// isClosingSignal returns true if the message text is a short closing/acknowledgment phrase.
func isClosingSignal(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" || len(s) > 80 {
		return false
	}
	// Strip trailing punctuation.
	s = trailingPunctRe.ReplaceAllString(s, "")
	s = strings.TrimSpace(s)
	s = strings.ToLower(s)
	return closingSignals[s]
}

// truncateRunes truncates s to at most max runes, appending "..." — a
// rune-safe alternative to byte-slicing (s[:n]), which can split a multibyte
// UTF-8 rune in half and write an invalid string. A no-op when s already fits.
func truncateRunes(s string, maxLen int) string {
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen]) + "..."
}

// toWaitingJSON converts a list of user IDs to a JSON array string.
func toWaitingJSON(userIDs []string) string {
	if len(userIDs) == 0 {
		return ""
	}
	data, _ := json.Marshal(userIDs)
	return string(data)
}

// enrichSnippet strips Slack markup and resolves user mentions to real names.
func enrichSnippet(text string, database *db.DB) string {
	s := text
	s = slackMarkdownRe.ReplaceAllString(s, "")
	s = slackLinkRe.ReplaceAllString(s, "$2")
	s = slackURLRe.ReplaceAllString(s, "$1")
	// Resolve <@U123|Name> and <@U123> user mentions
	s = slackUserRe.ReplaceAllStringFunc(s, func(match string) string {
		groups := slackUserRe.FindStringSubmatch(match)
		// groups[1] = raw user ID as it appears in message text (never
		// namespaced — Slack writes it exactly as sent), groups[2] = display
		// name (may be empty)
		if groups[2] != "" {
			return "@" + groups[2]
		}
		if database != nil {
			if name, err := database.UserNameByRawID(groups[1]); err == nil && name != "" {
				return "@" + name
			}
		}
		// Unresolved (or no DB): keep the raw id rather than dropping the
		// mention — a reader of the snippet still needs to know someone was
		// addressed even when the name is unknown.
		return "@" + groups[1]
	})
	// Resolve <#C123|channel-name> channel refs
	s = slackChannelRe.ReplaceAllString(s, "#$1")
	// Resolve <!subteam^S123|@team-name> group mentions
	s = slackGroupRe.ReplaceAllStringFunc(s, func(match string) string {
		groups := slackGroupRe.FindStringSubmatch(match)
		if groups[1] != "" {
			return groups[1]
		}
		return ""
	})
	// Resolve <!here|here>, <!channel|channel>, <!everyone|everyone>
	s = slackSpecialRe.ReplaceAllStringFunc(s, func(match string) string {
		groups := slackSpecialRe.FindStringSubmatch(match)
		if groups[2] != "" {
			return "@" + groups[2]
		}
		return "@" + groups[1]
	})
	s = slackEmojiRe.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	s = strings.Join(strings.Fields(s), " ")
	return strings.TrimSpace(s)
}

// DefaultLookbackDays is the default lookback for first-time inbox detection.
const DefaultLookbackDays = 7

// ProgressFunc is called during pipeline execution to report progress.
type ProgressFunc func(done, total int, status string)

// Pipeline detects inbox items from Slack and the external sources, and
// auto-resolves them by rule. It makes no AI calls; the generator is carried
// only for the style-profile sampler (style_sample.go).
type Pipeline struct {
	db         *db.DB
	cfg        *config.Config
	generator  digest.Generator
	logger     *log.Logger
	OnProgress ProgressFunc

	// promptStore, set by SetPromptStore, carries the owner's tuned
	// inbox.style_sample prompt; nil uses the registered default.
	promptStore *prompts.Store

	// owner is the install's owner identity, set by SetOwner; Run resolves it
	// from the DB (db.ResolveOwner) when it is not set.
	owner db.Owner

	// syncStart and syncErr are the cycle's source-sync result, set by
	// SetSyncResult and consumed by the next Run (INBOX-09).
	syncStart time.Time
	syncErr   error
	// holdWatermark, set by HoldWatermark, makes the next Run leave the
	// watermark where it is.
	holdWatermark bool

	// Step metrics (set before each OnProgress call).
	LastStepDurationSeconds float64
}

// New creates a new inbox pipeline.
func New(database *db.DB, cfg *config.Config, gen digest.Generator, logger *log.Logger) *Pipeline {
	return &Pipeline{
		db:        database,
		cfg:       cfg,
		generator: gen,
		logger:    logger,
	}
}

// SetPromptStore sets the prompt store the style-profile sampler loads its
// tuned inbox.style_sample prompt from.
func (p *Pipeline) SetPromptStore(store *prompts.Store) {
	p.promptStore = store
}

// getPrompt resolves a prompt via prompts.Resolve: the store row, else the
// registered default.
func (p *Pipeline) getPrompt(id string) string {
	tmpl, _, err := prompts.Resolve(p.promptStore, id, "")
	if err != nil {
		p.logger.Printf("inbox: %v — using the built-in default", err)
	}
	return tmpl
}

// SetOwner sets the owner identity the per-source detectors (Jira, Calendar)
// and their auto-resolve rules match against. Slack detection does not use
// it: each Slack account is matched against its own current_user_id.
func (p *Pipeline) SetOwner(o db.Owner) {
	p.owner = o
}

// SetSyncResult hands the next Run this cycle's source sync: when it started
// and the sync failure that must freeze the watermark (nil when the sync was
// clean or failed only on a revoked token). The watermark then advances to
// start − 30 min instead of now − 30 min, so messages that arrive while the
// cycle's later phases run are never behind it (INBOX-09). Run consumes the
// result; without one (a run that did not sync first) it bounds at now.
func (p *Pipeline) SetSyncResult(start time.Time, err error) {
	p.syncStart, p.syncErr = start, err
}

// HoldWatermark makes the next Run detect without moving the watermark: the
// caller cannot vouch for how complete the synced data is (a manual run).
// Not an error — detection itself is unaffected. Run consumes it.
func (p *Pipeline) HoldWatermark() {
	p.holdWatermark = true
}

// AccumulatedUsage reports the pipeline's token usage. Run makes no AI calls,
// so it is always zero; the method is kept because the daemon and the CLI
// report usage uniformly across pipelines.
func (p *Pipeline) AccumulatedUsage() (int, int, float64, int) {
	return 0, 0, 0, 0
}

// resolveOwner returns the owner set by SetOwner, else the one the DB
// resolves (Slack #1 → Google #1 → Jira #1, db.ResolveOwner).
func (p *Pipeline) resolveOwner() (db.Owner, error) {
	if p.owner.Known() {
		return p.owner, nil
	}
	return p.db.ResolveOwner()
}

// resolveWatermarkWindow returns the last processed timestamp (falling back
// to now-lookbackDays for a fresh install) and the equivalent time.Time.
// logPrefix prefixes the log lines it emits.
func (p *Pipeline) resolveWatermarkWindow(logPrefix string) (float64, time.Time) {
	lastTS, err := p.db.GetInboxLastProcessedTS()
	if err != nil {
		p.logger.Printf("%s: error getting last processed ts, using default: %v", logPrefix, err)
		lastTS = 0
	}
	lookbackDays := DefaultLookbackDays
	if p.cfg != nil && p.cfg.Inbox.InitialLookbackDays > 0 {
		lookbackDays = p.cfg.Inbox.InitialLookbackDays
	}
	if lastTS == 0 {
		lastTS = float64(time.Now().AddDate(0, 0, -lookbackDays).Unix())
	}
	return lastTS, time.Unix(int64(lastTS), 0)
}

// dedupThreadItems merges duplicate pending thread inbox items (cleanup from
// before thread-grouping). logPrefix prefixes the log lines it emits.
func (p *Pipeline) dedupThreadItems(logPrefix string) {
	if deduped, err := p.db.DeduplicateThreadInboxItems(); err != nil {
		p.logger.Printf("%s: dedup error: %v", logPrefix, err)
	} else if deduped > 0 {
		p.logger.Printf("%s: merged %d duplicate thread items", logPrefix, deduped)
	}
}

// runArchiveAndUnsnooze auto-archives expired ambient / stale actionable
// items and unsnoozes anything whose snooze has expired. Returns the total
// number of inbox items archived.
func (p *Pipeline) runArchiveAndUnsnooze() int {
	var archived int
	if n, err := p.db.ArchiveExpiredAmbient(7 * 24 * time.Hour); err != nil {
		p.logger.Printf("inbox: archive ambient error: %v", err)
	} else {
		archived += n
	}
	if n, err := p.db.ArchiveStaleActionable(14 * 24 * time.Hour); err != nil {
		p.logger.Printf("inbox: archive stale error: %v", err)
	} else {
		archived += n
	}
	if _, err := p.db.UnsnoozeExpiredInboxItems(); err != nil {
		p.logger.Printf("inbox: unsnooze error: %v", err)
	}
	return archived
}

// decideWatermark computes the new watermark timestamp per INBOX-09 (see
// docs/inventory/inbox-pulse.md): a detector or sync error freezes the
// watermark so the failed window is re-scanned next cycle; a clean pass
// advances it to dataAsOf − 30 min, where dataAsOf is when this cycle's sync
// started (zero: no sync ran, so now). ok is false when the watermark must
// stay frozen.
func decideWatermark(err error, dataAsOf time.Time) (ts float64, ok bool) {
	if err != nil {
		return 0, false
	}
	if dataAsOf.IsZero() {
		dataAsOf = time.Now()
	}
	// The detectors filter on a message's post time, and the synced data is
	// only complete up to the sync's start — a message posted later lands on
	// the next cycle with a ts behind any later bound. The 30-minute buffer
	// covers Slack search indexing lag on top of that.
	return float64(dataAsOf.Add(-30 * time.Minute).Unix()), true
}

// Run executes the inbox pipeline: dedup, detect new items, auto-resolve,
// auto-archive, unsnooze, then advance the watermark. It makes no AI calls —
// the inbox is a mechanical feeder for Catch-Up, the briefing and meeting
// prep (docs/superpowers/specs/2026-09-14-inbox-demolition-design.md).
// Returns (created count, resolved count, error). A detector error, or the
// sync error handed over by SetSyncResult, is logged, freezes the watermark
// (INBOX-09) and is returned to the caller.
func (p *Pipeline) Run(ctx context.Context) (int, int, error) {
	// Consumed up front, so a skipped run never leaves a stale result for
	// the next one.
	syncStart, syncErr, hold := p.syncStart, p.syncErr, p.holdWatermark
	p.syncStart, p.syncErr, p.holdWatermark = time.Time{}, nil, false

	if p.cfg != nil && !p.cfg.Inbox.Enabled {
		return 0, 0, nil
	}

	owner, err := p.resolveOwner()
	if err != nil {
		return 0, 0, fmt.Errorf("resolving owner: %w", err)
	}
	if !owner.Known() {
		p.logger.Println("inbox: no owner identity, skipping")
		return 0, 0, nil
	}

	lastTS, sinceTime := p.resolveWatermarkWindow("inbox")

	// Phase 0: Deduplicate existing thread inbox items (cleanup from before thread-grouping).
	p.dedupThreadItems("inbox")

	// Phase 1: Detection — Slack + external sources (individually non-fatal, but a
	// failure freezes the watermark below so no window is skipped).
	p.progress(1, "detecting")
	stepStart := time.Now()
	// The owner's Jira and Linear identities and own comments are read once
	// per cycle and shared by each tracker's detector and auto-resolve.
	own := trackerOwn{jira: newOwnJiraComments(p.db, owner), linear: newOwnLinearComments(p.db, owner)}
	createdSlack, createdJira, createdLinear, createdCalendar, createdGmail, createdImap, createdWatchtower, detectErr := p.detectAll(ctx, owner, own, lastTS, sinceTime)
	created := createdSlack + createdJira + createdLinear + createdCalendar + createdGmail + createdImap + createdWatchtower
	p.LastStepDurationSeconds = time.Since(stepStart).Seconds()

	// Phase 2: Auto-resolve — rule-based resolution for all source types (INBOX-02).
	p.progress(2, "auto-resolving")
	stepStart = time.Now()
	resolved := p.autoResolveByRules(ctx, owner, own)
	p.LastStepDurationSeconds = time.Since(stepStart).Seconds()

	// Phase 3: Auto-archive expired/stale items and unsnooze expired snoozes.
	p.progress(3, "archiving")
	archived := p.runArchiveAndUnsnooze()

	// Watermark decision — see docs/inventory/inbox-pulse.md INBOX-09. Items
	// were still detected from the data that did sync; a sync error only
	// keeps the window open for what it failed to bring in.
	if syncErr != nil {
		detectErr = errors.Join(detectErr, fmt.Errorf("slack sync: %w", syncErr))
	}
	if ts, ok := decideWatermark(detectErr, syncStart); ok && hold {
		p.logger.Println("inbox: manual run, leaving the watermark to the daemon's next clean sync")
	} else if ok {
		p.advanceWatermark(ts, lastTS)
	} else {
		p.logger.Printf("inbox: detector or sync error, leaving watermark unchanged to avoid losing the skipped window: %v", detectErr)
	}

	p.progress(totalSteps, "done")

	p.logger.Printf("inbox: +%d new (S%d J%d L%d C%d G%d M%d T%d), %d auto-resolved, %d auto-archived",
		created, createdSlack, createdJira, createdLinear, createdCalendar, createdGmail, createdImap, createdWatchtower,
		resolved, archived)

	return created, resolved, detectErr
}

// advanceWatermark sets the inbox watermark to ts, clamped so it never moves
// backwards past lastTS.
func (p *Pipeline) advanceWatermark(ts, lastTS float64) {
	if ts < lastTS {
		ts = lastTS
	}
	if err := p.db.SetInboxLastProcessedTS(ts); err != nil {
		p.logger.Printf("inbox: error updating last processed ts: %v", err)
	}
}

// detectAll runs the per-source detectors and returns counts.
// The returned error is non-nil if any detector failed; callers use it to gate
// the watermark advance so a failed pass does not skip its message window. A
// failing detector's count still counts the items it did create.
func (p *Pipeline) detectAll(ctx context.Context, owner db.Owner, own trackerOwn, lastTS float64, sinceTime time.Time) (slack, jira, linear, cal, gmail, imapCount, wt int, err error) {
	var errs []error
	record := func(source string, e error) {
		if e != nil {
			p.logger.Printf("inbox: %s detect error: %v", source, e)
			errs = append(errs, fmt.Errorf("%s: %w", source, e))
		}
	}
	var e error
	slack, e = p.detectSlackAccounts(ctx, lastTS)
	record("slack", e)
	jira, e = detectJira(ctx, p.db, owner, own.jira, sinceTime)
	record("jira", e)
	linear, e = detectLinear(ctx, p.db, owner, own.linear, sinceTime)
	record("linear", e)
	cal, e = DetectCalendar(ctx, p.db, owner.Email, sinceTime)
	record("calendar", e)
	gmail, e = DetectGmailAccounts(ctx, p.db, sinceTime)
	record("gmail", e)
	imapCount, e = DetectImapAccounts(ctx, p.db, sinceTime)
	record("imap", e)
	wt, e = DetectWatchtowerInternal(ctx, p.db, sinceTime)
	record("watchtower", e)
	return slack, jira, linear, cal, gmail, imapCount, wt, errors.Join(errs...)
}

// detectSlackAccounts runs detectSlackTriggers once per enabled, connected
// Slack account (see docs/inventory/inbox-pulse.md INBOX-09's multi-account
// extension), summing created counts and joining every account's error so
// one account's failure never stops a sibling account's detection within the
// same cycle — mirroring detectAll's per-source isolation below, applied one
// level down. A per-account error is never swallowed into a reported partial
// success: it is always joined into the returned error so the caller's
// watermark gate sees it.
//
// An enabled account whose current_user_id is empty is skipped, not treated
// as an error: connectSlackAccount (cmd/slack.go) writes current_user_id
// before it saves the token, and wireSlackSyncers refuses to build a syncer
// without a token, so this account has no synced messages to lose by
// skipping it — with one narrow exception: ensureLegacySlackAccount
// (cmd/slack_legacy.go) saves the token unconditionally before checking
// whether identity resolution succeeded, so a legacy-migration install whose
// auth.test call fails can leave a saved token with current_user_id still
// empty. That state self-heals within one sync cycle (Orchestrator.run
// retries syncCurrentUser whenever current_user_id is empty,
// internal/sync/orchestrator.go), so the residual exposure is at most the
// messages synced during that single cycle, not an unbounded window.
func (p *Pipeline) detectSlackAccounts(ctx context.Context, lastTS float64) (int, error) {
	accounts, err := p.db.ListEnabledSlackAccounts()
	if err != nil {
		return 0, fmt.Errorf("listing enabled slack accounts: %w", err)
	}

	var created int
	var errs []error
	for _, acct := range accounts {
		if acct.CurrentUserID == "" {
			p.logger.Printf("inbox: slack account %d: current_user_id not yet resolved, skipping", acct.ID)
			continue
		}
		n, e := p.detectSlackTriggers(ctx, acct.ID, acct.CurrentUserID, lastTS)
		created += n
		if e != nil {
			errs = append(errs, fmt.Errorf("account %d: %w", acct.ID, e))
		}
	}
	return created, errors.Join(errs...)
}

// detectSlackTriggers detects @mentions, DMs, thread replies and reactions
// from Slack messages for one connected account. A message known to be stored
// before the Inbox was cleared is left out (freshstart); a reaction carries no
// storing time and is not checked. Returns the count of newly created inbox
// items.
func (p *Pipeline) detectSlackTriggers(ctx context.Context, accountID int64, currentUserID string, lastTS float64) (int, error) {
	mentions, err := p.db.FindPendingMentions(accountID, currentUserID, lastTS)
	if err != nil {
		return 0, fmt.Errorf("finding mentions: %w", err)
	}

	dms, err := p.db.FindPendingDMs(accountID, currentUserID, lastTS)
	if err != nil {
		return 0, fmt.Errorf("finding DMs: %w", err)
	}

	// Mentions/DMs fail the account outright; thread-reply and reaction
	// failures are collected so the candidates already found still become
	// items, and the joined error freezes the watermark (INBOX-09).
	var errs []error
	threadReplies, err := p.db.FindThreadRepliesToUser(accountID, currentUserID, lastTS)
	if err != nil {
		errs = append(errs, fmt.Errorf("finding thread replies: %w", err))
	}

	reactions, err := p.db.FindReactionRequests(accountID, currentUserID, lastTS)
	if err != nil {
		errs = append(errs, fmt.Errorf("finding reaction requests: %w", err))
	}

	fresh, err := freshstart.Load(ctx, p.db)
	if err != nil {
		return 0, errors.Join(append(errs, err)...)
	}
	candidates := append(mentions, dms...)
	candidates = append(candidates, threadReplies...)
	candidates = slices.DeleteFunc(candidates, func(c db.InboxCandidate) bool { return fresh.MessageSeen(c.SyncedAt, c.TSUnix) })
	candidates = append(candidates, reactions...)

	created, err := p.createItemsFromCandidates(candidates, currentUserID)
	if err != nil {
		errs = append(errs, err)
	}

	p.logger.Printf("inbox: slack account %d detected %d mentions, %d DMs, %d thread replies, %d reactions → %d created",
		accountID, len(mentions), len(dms), len(threadReplies), len(reactions), created)
	return created, errors.Join(errs...)
}

// createItemsFromCandidates groups candidates by (channel, thread) — keeping
// the latest message per group and collecting all unique senders — then
// creates one inbox item per group, folding into an existing pending item
// instead when one already covers the same thread or channel.
//
// A thread group (ThreadTS != "") is one conversation: its item carries the
// thread's latest message, and a fold overwrites the item's text with it. A
// channel group (ThreadTS = "": plain channel messages and DMs) is many
// unrelated messages, so nothing is overwritten away (board #586): every
// message of the group lands in the item's mentions list ("3 mentions in
// #x", each with its own link), a fold appends to the pending channel item
// whatever its age, and the item's top-level text follows the newest one.
//
// This is detectSlackTriggers' own creation path for its per-cycle window.
// BackfillMentions deliberately does NOT call this — see backfill.go's
// backfillAccountMentions — it runs its own create-only loop over a
// multi-week window. Known pre-existing limitation of thread groups only: the
// closing-signal check runs against a thread group's latest message, so an
// acknowledgment reply suppresses the whole thread group, including a
// substantive message it followed (see TestPipeline_ClosingSignalSkipped). A
// channel group checks every message on its own, so a "thanks" never hides an
// unrelated mention in the same channel.
//
// currentUserID is used only for the closing-signal reply check
// (CheckUserRepliedBefore).
//
// A failed read or write does not stop the remaining groups; every failure is
// joined into the returned error (a UNIQUE conflict is an already-surfaced
// message, not a failure) so the caller's watermark gate sees it (INBOX-09).
func (p *Pipeline) createItemsFromCandidates(candidates []db.InboxCandidate, currentUserID string) (int, error) {
	created := 0
	var errs []error
	for key, grp := range groupCandidates(candidates) {
		n, err := p.surfaceGroup(key, grp, currentUserID)
		created += n
		if err != nil {
			errs = append(errs, err)
		}
	}
	return created, errors.Join(errs...)
}

// candidateKey groups candidates: a thread (threadTS != "") or a channel's
// messages outside threads (threadTS == "").
type candidateKey struct{ channelID, threadTS string }

type candidateGroup struct {
	all     []db.InboxCandidate
	senders map[string]bool
}

// groupCandidates groups candidates by (channel, thread). One message can
// come from two detectors (a DM that also @mentions the owner); the first
// one — the mention, in detectSlackTriggers' order — wins.
func groupCandidates(candidates []db.InboxCandidate) map[candidateKey]*candidateGroup {
	type msgKey struct{ channelID, ts string }
	seen := make(map[msgKey]bool, len(candidates))
	groups := make(map[candidateKey]*candidateGroup)
	for _, c := range candidates {
		if seen[msgKey{c.ChannelID, c.MessageTS}] {
			continue
		}
		seen[msgKey{c.ChannelID, c.MessageTS}] = true
		key := candidateKey{c.ChannelID, c.ThreadTS}
		grp, ok := groups[key]
		if !ok {
			grp = &candidateGroup{senders: map[string]bool{}}
			groups[key] = grp
		}
		grp.all = append(grp.all, c)
		grp.senders[c.SenderUserID] = true
	}
	return groups
}

// candidates returns the messages a group surfaces, oldest first: a thread
// group only its latest, a channel group every one.
func (g *candidateGroup) candidates(thread bool) []db.InboxCandidate {
	if thread {
		latest := g.all[0]
		for _, c := range g.all[1:] {
			if c.TSUnix > latest.TSUnix {
				latest = c
			}
		}
		return []db.InboxCandidate{latest}
	}
	kept := append([]db.InboxCandidate(nil), g.all...)
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].TSUnix < kept[j].TSUnix })
	return kept
}

// messages is the sender and trigger of every message of the group, oldest
// first, for the owner's Inbox rules. The ones that are not surfaced (a
// thread's earlier messages, a closing signal) are here too.
func (g *candidateGroup) messages() []db.InboxMention {
	all := append([]db.InboxCandidate(nil), g.all...)
	sort.SliceStable(all, func(i, j int) bool { return all[i].TSUnix < all[j].TSUnix })
	out := make([]db.InboxMention, 0, len(all))
	for _, c := range all {
		out = append(out, db.InboxMention{TS: c.MessageTS, SenderID: c.SenderUserID, Trigger: c.TriggerType})
	}
	return out
}

// surfaceable drops the messages with nothing to show and the closing
// signals ("thanks", "ok", …) the owner already answered, each on its own.
// It returns one mention per message left, the newest of them and its
// snippet; ok is false when nothing is left.
func (p *Pipeline) surfaceable(kept []db.InboxCandidate, currentUserID string) (mentions []db.InboxMention, newest db.InboxCandidate, snippet string, ok bool) {
	for _, k := range kept {
		s := enrichSnippet(k.Text, p.db)
		if s == "" {
			continue
		}
		if isClosingSignal(k.Text) {
			repliedBefore, _ := p.db.CheckUserRepliedBefore(currentUserID, k.ChannelID, k.MessageTS, k.ThreadTS)
			if repliedBefore {
				continue
			}
		}
		newest, snippet = k, truncateRunes(s, 500)
		mentions = append(mentions, db.InboxMention{
			TS: k.MessageTS, SenderID: k.SenderUserID, Trigger: k.TriggerType, Text: s, Permalink: k.Permalink,
		})
	}
	return mentions, newest, snippet, len(mentions) > 0
}

// surfaceGroup creates the group's item, or folds it into the pending item
// already covering the thread or channel. It returns 1 when it created one.
func (p *Pipeline) surfaceGroup(key candidateKey, grp *candidateGroup, currentUserID string) (int, error) {
	thread := key.threadTS != ""
	mentions, c, snippet, ok := p.surfaceable(grp.candidates(thread), currentUserID)
	if !ok {
		return 0, nil
	}
	senderList := make([]string, 0, len(grp.senders))
	for uid := range grp.senders {
		senderList = append(senderList, uid)
	}
	latest := db.InboxItem{
		ChannelID:      c.ChannelID,
		MessageTS:      c.MessageTS,
		ThreadTS:       c.ThreadTS,
		SenderUserID:   c.SenderUserID,
		TriggerType:    c.TriggerType,
		Snippet:        snippet,
		Context:        p.loadContext(c.ChannelID, c.MessageTS, c.ThreadTS),
		RawText:        c.Text,
		Permalink:      c.Permalink,
		WaitingUserIDs: toWaitingJSON(senderList),
	}
	// What the owner's Inbox rules need about the messages the item will not
	// list: a thread item lists none, so every message of the group; a
	// channel item those that do not fit its list.
	group := grp.messages()
	if thread {
		latest.UnlistedMessages = db.PackUnlistedMessages(group)
	} else {
		var fell []db.InboxMention
		latest.Mentions, latest.MentionsEarlier, fell = db.PackInboxMentions(mentions)
		latest.UnlistedMessages = db.PackUnlistedMessages(fell)
	}

	existingID, err := p.db.FindPendingInboxByThread(c.ChannelID, c.ThreadTS)
	if err != nil {
		return 0, err
	}
	if existingID > 0 {
		return 0, p.foldInto(existingID, thread, latest, mentions, group, senderList)
	}
	if _, err := p.db.CreateInboxItem(latest); err != nil {
		if isUniqueConflict(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("creating item for %s/%s: %w", c.ChannelID, c.MessageTS, err)
	}
	return 1, nil
}

// foldInto folds a group into the pending item already covering it: a thread
// item takes the thread's latest message, a channel item appends the new
// messages (and is left untouched when none is new). group is every message
// of the group: a thread item shows only the latest, and the owner's Inbox
// rules still count the others.
func (p *Pipeline) foldInto(id int, thread bool, latest db.InboxItem, mentions, group []db.InboxMention, senders []string) error {
	grew := true
	var err error
	if thread {
		err = p.db.UpdateInboxItemSnippet(id, latest.MessageTS, latest.SenderUserID, latest.Snippet, latest.Context, latest.RawText, latest.Permalink, group)
	} else {
		grew, err = p.db.AppendInboxMentions(id, latest, mentions)
	}
	if err != nil {
		return fmt.Errorf("folding into item %d: %w", id, err)
	}
	if !grew {
		return nil // nothing new: the item is left exactly as it was
	}
	if err := p.db.MergeWaitingUserIDs(id, senders); err != nil {
		return fmt.Errorf("merging waiting users for item %d: %w", id, err)
	}
	return nil
}

// isUniqueConflict reports whether an inbox_items insert failed on
// UNIQUE(channel_id, message_ts) — the message is already surfaced, which is
// a skip, not a failure.
func isUniqueConflict(err error) bool {
	return strings.Contains(err.Error(), "UNIQUE")
}

// loadContext loads thread or channel context for an inbox item.
func (p *Pipeline) loadContext(channelID, messageTS, threadTS string) string {
	var msgs []struct {
		UserID string
		Text   string
	}
	var err error

	if threadTS != "" {
		msgs, err = p.db.GetThreadContext(channelID, threadTS, 10)
	} else {
		msgs, err = p.db.GetChannelContextBefore(channelID, messageTS, 5)
	}
	if err != nil || len(msgs) == 0 {
		return ""
	}

	var sb strings.Builder
	for _, m := range msgs {
		name, _ := p.db.UserNameByID(m.UserID)
		if name == "" {
			name = m.UserID
		}
		line := enrichSnippet(m.Text, p.db)
		if line == "" {
			continue
		}
		line = truncateRunes(line, 200)
		sb.WriteString(fmt.Sprintf("[%s] %s\n", name, line))
	}
	result := strings.TrimSpace(sb.String())
	return truncateRunes(result, 2000)
}

// totalSteps is the number of progress steps one Run reports.
const totalSteps = 4

// progress is a helper that calls OnProgress if set.
func (p *Pipeline) progress(done int, status string) {
	if p.OnProgress != nil {
		p.OnProgress(done, totalSteps, status)
	}
}

// trackerOwn is one cycle's view of the owner's own comments on each tracker.
type trackerOwn struct {
	jira, linear *ownJiraComments
}

// autoResolveByRules runs all rule-based auto-resolve checks across Slack,
// Jira, Linear and Calendar sources. Returns the total number of items resolved.
func (p *Pipeline) autoResolveByRules(ctx context.Context, owner db.Owner, own trackerOwn) int {
	resolved := 0
	resolved += p.autoResolveSlack()
	resolved += p.autoResolveJira(ctx, own.jira)
	resolved += p.autoResolveLinear(own.linear)
	resolved += p.autoResolveCalendar(ctx, owner.Email)
	return resolved
}

// autoResolveSlack resolves pending Slack inbox items where the item's OWN
// connected account's owner has already replied. Each item's account is
// derived from its own channel_id prefix (the same namespacing detection
// already relies on) and checked against that account's own current_user_id
// — never a single pinned identity — so a reply by account 2's owner
// resolves an account-2 item even though the install's single owner (used
// for Jira/Calendar, db.ResolveOwner) is at most account #1's user.
// ListSlackAccounts (not just enabled accounts) is used for the lookup: a
// later-disabled or removed account's existing pending items should still
// resolve correctly against the identity that created them (slack disable/
// remove are both non-destructive to already-synced data).
func (p *Pipeline) autoResolveSlack() int {
	items, err := p.db.GetInboxItems(db.InboxFilter{Status: "pending"})
	if err != nil {
		p.logger.Printf("inbox: autoResolveSlack: loading items: %v", err)
		return 0
	}

	accounts, err := p.db.ListSlackAccounts()
	if err != nil {
		p.logger.Printf("inbox: autoResolveSlack: listing accounts: %v", err)
		return 0
	}
	ownerIDByAccount := make(map[int64]string, len(accounts))
	for _, acct := range accounts {
		if acct.CurrentUserID != "" {
			ownerIDByAccount[acct.ID] = acct.CurrentUserID
		}
	}

	resolved := 0
	for _, item := range items {
		// Only Slack-sourced items: trigger types that come from Slack messages.
		switch item.TriggerType {
		case "mention", "dm", "thread_reply", "reaction_request":
		default:
			continue
		}
		accountID, _, ok := watchtowerslack.SplitAccountID(item.ChannelID)
		if !ok {
			p.logger.Printf("inbox: autoResolveSlack: item %d channel_id %q has no account prefix, skipping", item.ID, item.ChannelID)
			continue
		}
		ownerID, ok := ownerIDByAccount[accountID]
		if !ok {
			p.logger.Printf("inbox: autoResolveSlack: item %d: no resolved identity for account %d, skipping", item.ID, accountID)
			continue
		}
		replied, err := p.db.CheckUserReplied(ownerID, item.ChannelID, item.MessageTS, item.ThreadTS)
		if err != nil {
			p.logger.Printf("inbox: error checking reply for item %d: %v", item.ID, err)
			continue
		}
		if replied {
			if err := p.db.ResolveInboxItem(item.ID, "User replied"); err != nil {
				p.logger.Printf("inbox: error resolving item %d: %v", item.ID, err)
				continue
			}
			resolved++
		}
	}
	return resolved
}

// autoResolveJira resolves pending jira_comment_mention and jira_assigned items
// when the owner has authored a comment on the issue after the item was created.
// If the jira_comments table does not exist, or the owner has no known
// Atlassian account id (ownerAtlassianIDs), this method is a no-op. Only a
// comment's creation counts here — an edit of an older comment is not an
// answer to an item that arrived after it.
func (p *Pipeline) autoResolveJira(_ context.Context, jiraOwn *ownJiraComments) int {
	return p.autoResolveIssueComments("autoResolveJira", jiraOwn, "jira_comment_mention", "jira_assigned")
}

// autoResolveLinear is autoResolveJira for linear_comment_mention and
// linear_assigned items, against the owner's own Linear comments (INBOX-02).
func (p *Pipeline) autoResolveLinear(linearOwn *ownJiraComments) int {
	return p.autoResolveIssueComments("autoResolveLinear", linearOwn, triggerLinearCommentMention, triggerLinearAssigned)
}

// autoResolveIssueComments resolves the pending items of the two trigger
// types whose issue (channel_id) carries an own comment created at or after
// the item; label names the caller in its log lines.
func (p *Pipeline) autoResolveIssueComments(label string, own *ownJiraComments, mentionTrigger, assignedTrigger string) int {
	if len(own.ids) == 0 {
		return 0
	}

	// Drain cursor before any secondary queries (SQLite single-connection deadlock).
	rows, err := p.db.Query(`SELECT id, channel_id, created_at FROM inbox_items
		WHERE trigger_type IN (?, ?) AND status='pending'`, mentionTrigger, assignedTrigger)
	if err != nil {
		p.logger.Printf("inbox: %s: query: %v", label, err)
		return 0
	}
	defer rows.Close()
	type candidate struct {
		id        int64
		issueKey  string
		createdAt string
	}
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.issueKey, &c.createdAt); err != nil {
			p.logger.Printf("inbox: %s: scan: %v", label, err)
			return 0
		}
		candidates = append(candidates, c)
	}

	// The two timestamps being compared come from different writers:
	// jira_comments.created_at (db.FormatJiraTime's UTC form since migration
	// 00092, Jira's "+hhmm" wire shape before it) and inbox_items.created_at
	// (RFC3339, whole seconds). Both
	// sides are parsed in Go (db.ParseJiraTime accepts either format) rather
	// than string-compared.
	keys := make([]string, len(candidates))
	for i, c := range candidates {
		keys[i] = c.issueKey
	}
	latestByIssue, err := own.latestFor(keys)
	if err != nil {
		p.logger.Printf("inbox: %s: %v", label, err)
	}

	resolved := 0
	for _, c := range candidates {
		itemTS, ok := db.ParseJiraTime(c.createdAt)
		if !ok {
			continue
		}
		if mine, found := latestByIssue[c.issueKey]; !found || mine.created < itemTS {
			continue
		}
		if _, err := p.db.Exec(`UPDATE inbox_items SET status='resolved', resolved_reason='User commented on issue', updated_at=? WHERE id=?`,
			time.Now().UTC().Format(time.RFC3339), c.id); err != nil {
			p.logger.Printf("inbox: %s: update item %d: %v", label, c.id, err)
			continue
		}
		resolved++
	}
	return resolved
}

// autoResolveCalendar resolves pending calendar items the owner has dealt
// with (INBOX-02):
//   - calendar_invite: the owner's RSVP is no longer 'needsAction'.
//   - calendar_time_change (owner decision 2026-09-29): the owner's RSVP was
//     given AFTER the reschedule — the sync saw it change (rsvp_changed) at or
//     after the item's reschedule stamp (its message_ts, time_changed_at) and
//     it is now an answer. An RSVP left as it was before the move does not
//     count, whether the provider kept it or reset it to needsAction; an
//     answer and a move first seen in the same pass count as an answer (the
//     sync cannot order them). With no fresh answer the item stays pending
//     until the event has ended — an all-day event at UTC midnight of its
//     exclusive end date, as in the invite guard. A vanished event row leaves
//     the item pending until ArchiveStaleActionable archives it.
func (p *Pipeline) autoResolveCalendar(_ context.Context, ownerEmail string) int {
	if ownerEmail == "" {
		return 0
	}

	// Drain cursor before any secondary queries (SQLite single-connection deadlock).
	rows, err := p.db.Query(`SELECT id, channel_id, trigger_type, message_ts FROM inbox_items
		WHERE trigger_type IN ('calendar_invite','calendar_time_change') AND status='pending'`)
	if err != nil {
		p.logger.Printf("inbox: autoResolveCalendar: query: %v", err)
		return 0
	}
	defer rows.Close()
	var candidates []calendarResolveCandidate
	for rows.Next() {
		var c calendarResolveCandidate
		if err := rows.Scan(&c.id, &c.eventID, &c.trigger, &c.itemTS); err != nil {
			p.logger.Printf("inbox: autoResolveCalendar: scan: %v", err)
			return 0
		}
		candidates = append(candidates, c)
	}

	resolved := 0
	now := time.Now()
	for _, c := range candidates {
		var att, rsvpChanged, endTime string
		// A missing event row reads as empty: nothing answers, nothing ended.
		row := p.db.QueryRow(`SELECT attendees, rsvp_changed, end_time FROM calendar_events WHERE id=?`, c.eventID)
		row.Scan(&att, &rsvpChanged, &endTime) //nolint:errcheck // a missing event row reads as empty
		reason := calendarResolveReason(c, ownerRSVP(att, ownerEmail), db.CalendarRSVPChangedAt(rsvpChanged, ownerEmail), endTime, now)
		if reason == "" {
			continue
		}
		if _, err := p.db.Exec(`UPDATE inbox_items SET status='resolved', resolved_reason=?, updated_at=? WHERE id=?`,
			reason, time.Now().UTC().Format(time.RFC3339), c.id); err != nil {
			p.logger.Printf("inbox: autoResolveCalendar: update item %d: %v", c.id, err)
			continue
		}
		resolved++
	}
	return resolved
}

// calendarResolveCandidate is one pending calendar inbox item.
type calendarResolveCandidate struct {
	id               int64
	eventID, trigger string
	itemTS           string // message_ts: the reschedule stamp for a time change
}

// ownerRSVP returns the owner's response_status in an attendees JSON list,
// "" when the owner is not on it (or the list does not parse).
func ownerRSVP(attendees, ownerEmail string) string {
	var list []calAttendee
	_ = json.Unmarshal([]byte(attendees), &list)
	for _, a := range list {
		if strings.EqualFold(a.Email, ownerEmail) {
			return a.RSVPStatus
		}
	}
	return ""
}

// calendarResolveReason decides whether a pending calendar item is resolved
// and why ("" = keep it pending). rsvpChangedAt is when the sync last saw the
// owner's RSVP change on the event ("" = never).
func calendarResolveReason(c calendarResolveCandidate, rsvp, rsvpChangedAt, endTime string, now time.Time) string {
	answered := rsvp != "" && rsvp != "needsAction"
	if c.trigger != "calendar_time_change" {
		if answered {
			return "User responded to invite"
		}
		return ""
	}
	if answered && rsvpChangedAt != "" && rsvpChangedAt >= c.itemTS {
		return "User responded after the reschedule"
	}
	if end, err := time.Parse(time.RFC3339, endTime); err == nil && end.Before(now) {
		return "Event has ended"
	}
	return ""
}
