// Package tracks provides per-channel extraction of action-item tracks with cross-channel merging.
package tracks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/jirakey"
	"watchtower/internal/localonly"
	"watchtower/internal/logredact"
	"watchtower/internal/prompts"
	watchtowerslack "watchtower/internal/slack"
)

// DefaultWindowHours is the default lookback period for track extraction.
const DefaultWindowHours = 24

// validCategories is the set of allowed track categories.
var validCategories = map[string]bool{
	"code_review": true, "decision_needed": true, "info_request": true,
	"task": true, "approval": true, "follow_up": true,
	"bug_fix": true, "discussion": true,
}

// ProgressFunc is called during pipeline execution to report progress.
// done = channels processed, total = total channels, status = description.
type ProgressFunc func(done, total int, status string)

// aiResult is the parsed JSON response from the AI.
type aiResult struct {
	Items []aiItem `json:"items"`
}

type aiRequester struct {
	Name   string `json:"name"`
	UserID string `json:"user_id"`
}

type aiItem struct {
	ExistingID      *int            `json:"existing_id"` // non-nil → update existing item
	StatusHint      string          `json:"status_hint"` // "done", "active", or empty
	Text            string          `json:"text"`
	Context         string          `json:"context"`
	SourceMsgTS     string          `json:"source_message_ts"`
	Priority        string          `json:"priority"`
	DueDate         string          `json:"due_date"` // ISO YYYY-MM-DD or empty
	Requester       *aiRequester    `json:"requester"`
	Category        string          `json:"category"`
	Blocking        string          `json:"blocking"`
	Tags            json.RawMessage `json:"tags"`
	DecisionSummary string          `json:"decision_summary"`
	DecisionOptions json.RawMessage `json:"decision_options"`
	Participants    json.RawMessage `json:"participants"`
	SourceRefs      json.RawMessage `json:"source_refs"`
	SubItems        json.RawMessage `json:"sub_items"`
	Ownership       string          `json:"ownership"`     // "mine", "delegated", "watching"
	BallOn          string          `json:"ball_on"`       // user_id of next actor
	OwnerUserID     string          `json:"owner_user_id"` // owner of the track
}

// Pipeline extracts and stores tracks for the current user.
type Pipeline struct {
	db          *db.DB
	cfg         *config.Config
	generator   digest.Generator
	logger      *log.Logger
	promptStore *prompts.Store
	now         func() time.Time // clock for the retry set's UTC day; tests inject it

	OnProgress ProgressFunc

	// LastStep* fields are set before each OnProgress callback.
	LastStepMessageCount    int
	LastStepPeriodFrom      time.Time
	LastStepPeriodTo        time.Time
	LastStepDurationSeconds float64
	LastStepInputTokens     int
	LastStepOutputTokens    int
	// LastFrom/LastTo are set after Run() completes, for callers to pass to CompletePipelineRun.
	LastFrom float64
	LastTo   float64

	// Accumulated token usage across all Generate calls (thread-safe).
	totalInputTokens  atomic.Int64
	totalOutputTokens atomic.Int64
	totalAPITokens    atomic.Int64

	// caches (populated once per Run)
	cacheMu            sync.RWMutex
	channelNames       map[string]string
	userNames          map[string]string
	profile            *db.UserProfile
	crossChannelCache  string          // pre-formatted cross-channel section
	ticketProjects     map[string]bool // synced Jira project keys: the only ticket keys a fingerprint counts
	allActiveTracksRef []db.Track      // cached active tracks for the run

	// promptOverride and lastPromptNote belong to one RunWith (see RunOptions).
	promptOverride string
	lastPromptNote string

	running sync.Mutex // held by a run whose calls stay local
	cut     cutRuns    // see local_limit.go; only under running

	// jiraKeyDetector, if set, detects Jira keys in extracted tracks.
	jiraKeyDetector interface {
		ProcessTrack(trackID int, text string, sourceRefs string, channelIDs string) (int, error)
	}
}

// New creates a new tracks pipeline.
func New(database *db.DB, cfg *config.Config, gen digest.Generator, logger *log.Logger) *Pipeline {
	return &Pipeline{
		db:        database,
		cfg:       cfg,
		generator: gen,
		logger:    logger,
		now:       time.Now,
	}
}

// learnedPrefs loads this pipeline's learned rules (derived from catch-up
// review feedback) and formats them for the prompt. Best-effort: empty on error.
func (p *Pipeline) learnedPrefs() string {
	rules, err := p.db.ListLearnedRulesByPipeline("tracks", 20)
	if err != nil {
		p.logger.Printf("tracks: failed to load learned rules: %v", err)
		return ""
	}
	return digest.LearnedPreferencesBlock(rules)
}

// SetJiraKeyDetector sets an optional Jira key detector for linking extracted tracks to Jira issues.
func (p *Pipeline) SetJiraKeyDetector(detector interface {
	ProcessTrack(trackID int, text string, sourceRefs string, channelIDs string) (int, error)
}) {
	p.jiraKeyDetector = detector
}

// SetPromptStore sets an optional prompt store for loading customized prompts.
func (p *Pipeline) SetPromptStore(store *prompts.Store) {
	p.promptStore = store
}

// AccumulatedUsage returns the total token usage accumulated across all Generate calls.
func (p *Pipeline) AccumulatedUsage() (int, int, float64, int) {
	return int(p.totalInputTokens.Load()), int(p.totalOutputTokens.Load()),
		0, int(p.totalAPITokens.Load())
}

// DayWindow returns a 24h window ending at now.
func DayWindow(now time.Time) (from, to float64) {
	to2 := float64(now.Unix())
	from2 := float64(now.Add(-DefaultWindowHours * time.Hour).Unix())
	return from2, to2
}

// lastTracksTime returns the end of the last successful tracks pipeline run,
// or falls back to DayWindow if none found or too old (>24h).
func (p *Pipeline) lastTracksTime() float64 {
	periodTo, err := p.db.GetLatestPipelineRunPeriodTo("tracks")
	if err != nil || periodTo == 0 {
		return 0
	}

	// Cap at 24h ago to avoid processing huge windows after long outages.
	maxLookback := float64(time.Now().Add(-DefaultWindowHours * time.Hour).Unix())
	if periodTo < maxLookback {
		return maxLookback
	}

	return periodTo
}

// lastTracksStartedAt returns the started_at ISO timestamp of the last successful
// tracks pipeline run. Used to fetch only digests created after that point.
func (p *Pipeline) lastTracksStartedAt() string {
	startedAt, err := p.db.GetLatestPipelineRunStartedAt("tracks")
	if err != nil || startedAt == "" {
		return ""
	}

	// Cap at 24h ago to avoid processing huge windows after long outages.
	maxLookback := time.Now().Add(-DefaultWindowHours * time.Hour).UTC().Format(time.RFC3339)
	if startedAt < maxLookback {
		return maxLookback
	}

	return startedAt
}

// Run executes the tracks extraction pipeline.
// Returns (stored count, error).
//
// Unlike guide.Pipeline.Run's equivalent check (deleted — every caller now
// enforces this itself), this one stays: cmd/tracks.go's standalone
// `watchtower tracks generate` calls Run directly with no outer
// Digest.Enabled gate and no override forcing it true (contrast
// cmd/people.go/cmd/digest.go, which force cfg.Digest.Enabled = true before
// constructing their pipe), so it genuinely relies on this no-op for a
// digest-disabled config. The daemon path (phaseTracks) now
// compound-gates on Tracks.Enabled && Digest.Enabled before ever reaching
// here, making this check redundant-but-harmless from the daemon, and load-
// bearing only for that one CLI command.
func (p *Pipeline) Run(ctx context.Context) (int, int, error) {
	return p.RunWith(ctx, RunOptions{})
}

// RunOptions tunes one tracks run.
type RunOptions struct {
	// Prompt, when non-empty, replaces the store-resolved
	// tracks.extract_batch template (the role instruction is still
	// prepended). The placeholder check applies to it.
	Prompt string
}

// LastPromptNote is "" or the sentence saying the last run fell back to the
// built-in template because the override had the wrong placeholder count.
func (p *Pipeline) LastPromptNote() string { return p.lastPromptNote }

// HasMaterial reports whether a run would have digests to look at: any digest
// created after the last tracks run started, any owed retry digest, or — with
// no prior run or no tracks for the owner yet — any digest at all. It makes
// no AI call and writes nothing.
func (p *Pipeline) HasMaterial() (bool, error) {
	retry, err := p.db.GetTrackRetryDigests()
	if err != nil {
		return false, fmt.Errorf("loading retry digests: %w", err)
	}
	if len(retry) > 0 {
		return true, nil
	}
	since := ""
	owner, err := p.db.ResolveOwner()
	if err != nil {
		return false, fmt.Errorf("resolving owner: %w", err)
	}
	if owner.Known() {
		hasTracks, err := p.db.HasTracksForUser(owner.ID)
		if err != nil {
			return false, fmt.Errorf("checking existing tracks: %w", err)
		}
		if hasTracks {
			since = p.lastTracksStartedAt()
		}
	}
	if since == "" {
		since = "0000-01-01T00:00:00Z"
	}
	digests, err := p.db.GetDigestsCreatedAfter("channel", since)
	if err != nil {
		return false, fmt.Errorf("loading new digests: %w", err)
	}
	return len(digests) > 0, nil
}

// RunWith is Run with run options. A run whose calls stay local does not start
// beside another such run: a cancelled one may still be at work. Where they go
// is decided once, here (digest.PlanFor).
func (p *Pipeline) RunWith(ctx context.Context, opts RunOptions) (int, int, error) {
	ctx, local := digest.PlanFor(ctx, p.generator, prompts.TracksExtractBatch)
	var cut *cutRuns
	if local {
		if !p.running.TryLock() {
			return 0, 0, ErrStillRunning
		}
		defer p.running.Unlock()
		cut = &p.cut
	}
	p.promptOverride = opts.Prompt
	p.lastPromptNote = ""
	defer func() { p.promptOverride = "" }()
	// Reset accumulated usage from previous run (pipeline is reused across daemon cycles).
	p.totalInputTokens.Store(0)
	p.totalOutputTokens.Store(0)
	p.totalAPITokens.Store(0)

	if !p.cfg.Digest.Enabled {
		return 0, 0, nil
	}

	owner, err := p.db.ResolveOwner()
	if err != nil {
		return 0, 0, fmt.Errorf("resolving owner: %w", err)
	}
	if !owner.Known() {
		p.logger.Println("tracks: no owner identity, skipping")
		return 0, 0, nil
	}
	currentUserID := owner.ID

	now := time.Now()

	// Use full initial history window on first run, incremental on subsequent runs.
	var from, to float64
	var digestsSinceISO string // if set, use created_at filter instead of overlap
	to = float64(now.Unix())
	switch hasTracks, err := p.db.HasTracksForUser(currentUserID); {
	case err != nil:
		p.logger.Printf("tracks: warning: could not check existing tracks: %v", err)
		from, _ = DayWindow(now)
	case !hasTracks:
		days := p.cfg.Sync.InitialHistoryDays
		if days <= 0 {
			days = config.DefaultInitialHistDays
		}
		from = float64(now.AddDate(0, 0, -days).Unix())
		p.logger.Printf("tracks: first run — single window of %d days", days)
	default:
		if lastTo := p.lastTracksTime(); lastTo > 0 {
			from = lastTo
		} else {
			from, _ = DayWindow(now)
		}
		// Incremental: only process digests created since last tracks run started.
		// This avoids re-processing the same digests every cycle (~35x token reduction).
		if sinceISO := p.lastTracksStartedAt(); sinceISO != "" {
			digestsSinceISO = sinceISO
			p.logger.Printf("tracks: incremental — digests created after %s", sinceISO)
		} else {
			p.logger.Printf("tracks: incremental from period_to=%s (no started_at, using overlap)",
				time.Unix(int64(from), 0).Format("2006-01-02 15:04"))
		}
	}

	p.LastFrom = from
	p.LastTo = to

	p.logger.Printf("tracks: window: from=%s to=%s, user=%s",
		time.Unix(int64(from), 0).Format("2006-01-02 15:04"),
		time.Unix(int64(to), 0).Format("2006-01-02 15:04"),
		currentUserID)

	stored, err := p.runWindow(ctx, local, cut, owner, from, to, digestsSinceISO)
	return stored, 0, err
}

// ErrStillRunning refuses a run of the local model beside one that was
// cancelled and has not ended yet. It says nothing about the pipeline's state:
// LastFrom, AccumulatedUsage and the like are the other run's.
var ErrStillRunning = errors.New("an earlier tracks run is still ending")

// maxBatchRetryAttempts bounds how many runs a digest whose extraction batch
// failed is re-offered to (see track_retry_digests): a transient failure gets
// retried, a batch that fails deterministically is not re-sent forever.
const maxBatchRetryAttempts = 3

// RunForWindow executes track extraction for a specific time window and owner.
// digestsSinceISO, if non-empty, restricts to digests created after that ISO timestamp
// (incremental mode). If empty, falls back to overlap-based query (first run / CLI).
//
// A partially failed run stays a success (the watermark advances past the
// digests that were processed), so the digests of its failed batches go into
// the durable retry set and every later run re-offers them next to the new
// digests, until their batch succeeds or has failed maxBatchRetryAttempts times.
func (p *Pipeline) RunForWindow(ctx context.Context, owner db.Owner, from, to float64, digestsSinceISO ...string) (int, error) {
	sinceISO := ""
	if len(digestsSinceISO) > 0 {
		sinceISO = digestsSinceISO[0]
	}
	ctx, local := digest.PlanFor(ctx, p.generator, prompts.TracksExtractBatch)
	return p.runWindow(ctx, local, nil, owner, from, to, sinceISO)
}

// runWindow is RunForWindow under the run's plan (ctx and local), with what
// earlier runs cut off left, nil for a run that neither uses nor keeps it (the
// cloud).
func (p *Pipeline) runWindow(ctx context.Context, local bool, cut *cutRuns, owner db.Owner, from, to float64, sinceISO string) (int, error) {
	p.loadCaches()

	digests, err := p.fetchDigestsForWindow(sinceISO, from, to)
	if err != nil {
		return 0, err
	}
	fresh, retry, retryIDs := p.splitRetryDigests(digests)
	if local {
		fresh, retry = cut.withoutRead(p.withoutSkipped(fresh)), p.withoutSkipped(retry)
	}

	stored, res, err := p.extractFromDigests(ctx, cut, owner, fresh, retry, from, to)
	if err == nil || res.aborted != nil || res.failed > 0 {
		if serr := p.settleRetryDigests(retryIDs, res); serr != nil {
			p.logger.Printf("tracks: warning: could not record failed batches for retry: %v", serr)
			if err == nil && res.failed > 0 {
				// A partial success advances the watermark past its failed
				// batches' digests on the promise that the retry set owes
				// them; with that write lost they would be skipped for good.
				// Fail the run so the watermark stays put instead.
				err = fmt.Errorf("recording %d failed batch(es) for retry: %w", res.failed, serr)
			}
		}
	}
	cut.remember(res, err, p.staysLocal(context.WithoutCancel(ctx)))
	return stored, err
}

// splitRetryDigests separates the window's fresh digests from the retry set's
// owed digests (a digest in both counts as owed), and reports the owed ids. The
// two groups are batched apart, so an owed digest that keeps failing never takes
// fresh material down with it. A failed read of the retry set is logged and
// the run proceeds on the window alone.
func (p *Pipeline) splitRetryDigests(digests []db.Digest) (fresh, retry []db.Digest, ids map[int]bool) {
	retry, err := p.db.GetTrackRetryDigests()
	if err != nil {
		p.logger.Printf("tracks: warning: could not load retry digests: %v", err)
		return digests, nil, nil
	}
	if len(retry) == 0 {
		return digests, nil, nil
	}
	ids = make(map[int]bool, len(retry))
	for _, d := range retry {
		ids[d.ID] = true
	}
	for _, d := range digests {
		if !ids[d.ID] {
			fresh = append(fresh, d)
		}
	}
	p.logger.Printf("tracks: re-offering %d digest(s) from earlier failed batches", len(retry))
	return fresh, retry, ids
}

// settleRetryDigests records a run's batch outcome in the retry set: digests of
// failed batches gain an attempt, and a retry-set digest leaves the set once
// this run processed it (its batch succeeded, or it was filtered out before
// batching). An interrupted run only clears what its succeeded batches covered
// — the batches that never ran are owed another go.
//
// Failed batches are charged in full when at least one batch succeeded, i.e.
// the provider demonstrably worked (owed digests run in their own batches, so
// a fresh batch's success charges a failing owed digest in full). A run in
// which every batch failed may be an outage (and freezes the watermark
// anyway): it adds nothing new to the set and charges an owed digest at most
// once per UTC day, so each UTC day an outage touches costs an owed digest one
// attempt, while a digest that fails even on its own still gives up.
//
// A digest the local model failed at has its attempts counted elsewhere
// (chargeLocalFailure, settleLocalFailures): it only stays in the set while it has some left.
func (p *Pipeline) settleRetryDigests(retryIDs map[int]bool, res trackBatchResult) error {
	if err := p.db.OweTrackRetryDigests(res.owed); err != nil {
		return err
	}
	var charged, chargedDaily []int
	if res.succeeded > 0 {
		charged = res.failedDigests
	} else {
		for _, id := range res.failedDigests {
			if retryIDs[id] {
				chargedDaily = append(chargedDaily, id)
			}
		}
	}
	failed := make(map[int]bool, len(res.failedDigests)+len(res.owed))
	for _, id := range slices.Concat(res.failedDigests, res.owed) {
		failed[id] = true
	}
	var done []int
	if res.aborted != nil {
		// A digest split by its topics may have succeeded only in part.
		for _, d := range res.unreached {
			failed[d.ID] = true
		}
		for _, d := range res.succeededDigests {
			if retryIDs[d.ID] && !failed[d.ID] {
				done = append(done, d.ID)
			}
		}
	} else {
		for id := range retryIDs {
			if !failed[id] {
				done = append(done, id)
			}
		}
	}
	day := p.now().UTC().Format("2006-01-02")
	gaveUp, err := p.db.SettleTrackRetryDigests(done, charged, chargedDaily, day, maxBatchRetryAttempts)
	if err != nil {
		return err
	}
	if gaveUp > 0 {
		p.logger.Printf("tracks: giving up on %d digest(s) after %d failed batch attempts", gaveUp, maxBatchRetryAttempts)
	}
	return nil
}

// extractFromDigests runs relevance filtering and the AI batches over the
// loaded digests and reports the batch outcome alongside the run error.
func (p *Pipeline) extractFromDigests(ctx context.Context, cut *cutRuns, owner db.Owner, fresh, retry []db.Digest, from, to float64) (int, trackBatchResult, error) {
	var res trackBatchResult
	userID := owner.ID
	profile, allActive := p.loadWindowContext(owner)
	userName := p.userName(userID)

	if len(fresh) == 0 && len(retry) == 0 {
		p.progress(0, 0, "No new digests to process")
		p.logger.Printf("tracks: no digests found")
		return 0, res, nil
	}

	// Fresh and owed digests are planned into separate batches: an owed digest
	// that fails deterministically must not fail the fresh batch of its channel.
	signals := buildRelevanceSignals(profile, allActive)
	freshEntries, err := p.relevantEntries(fresh, userID, signals)
	if err != nil {
		return 0, res, err
	}
	retryEntries, err := p.relevantEntries(retry, userID, signals)
	if err != nil {
		return 0, res, err
	}
	allEntries := make([]digestEntry, 0, len(freshEntries)+len(retryEntries))
	allEntries = append(append(allEntries, freshEntries...), retryEntries...)
	if len(allEntries) == 0 {
		p.progress(0, 0, "No relevant topics after filtering")
		return 0, res, nil
	}

	totalTopicCount := 0
	for _, e := range allEntries {
		totalTopicCount += e.topicCount
	}
	batches := append(p.planTrackBatchesFor(ctx, freshEntries), p.planTrackBatchesFor(ctx, retryEntries)...)

	p.logger.Printf("tracks: found %d topics across %d channels → %d batch(es), budget %d tokens",
		totalTopicCount, len(allEntries), len(batches), routingContextBudget(ctx, p.cfg))
	p.progress(0, len(batches), fmt.Sprintf("Scanning %d channels (%d topics) for @%s in %d batch(es)...",
		len(allEntries), totalTopicCount, userName, len(batches)))

	res = p.runTrackBatches(ctx, cut.askOneFirst(batches), userID, userName, from, to)
	p.settleLocalFailures(&res)

	p.LastStepDurationSeconds = 0 // reset to avoid duplicate step recording on final progress
	p.progress(len(batches), len(batches), fmt.Sprintf("Found %d tracks for @%s across %d channels", res.stored, userName, len(allEntries)))
	p.logger.Printf("tracks: %d tracks for %s from %d channels", res.stored, userID, len(allEntries))

	// A window that produced nothing must not be stamped as a completed run:
	// both tracks watermarks read pipeline_runs rows with status='done', so a
	// silent nil here would skip every digest of the failed window forever.
	switch {
	case res.aborted != nil:
		// Neither a shutdown nor a wait for the model is a batch failure, but the window is unfinished either way.
		return res.stored, res, fmt.Errorf("track extraction interrupted after %d of %d batch(es): %w",
			res.succeeded+res.failed, len(batches), res.aborted)
	case res.succeeded == 0 && len(res.failedDigests)+len(res.owed) > 0: // none left: the local model gave up on all of it
		return res.stored, res, fmt.Errorf("all %d track batch(es) failed, last error: %w", res.failed, res.lastErr)
	}
	return res.stored, res, nil // partial success only: at least one batch stored tracks; the failed batches' digests go to the retry set
}

// relevantEntries groups digests per channel, drops the entries the relevance
// filter rejects, and orders the rest largest-first for batching.
func (p *Pipeline) relevantEntries(digests []db.Digest, userID string, signals relevanceSignals) ([]digestEntry, error) {
	if len(digests) == 0 {
		return nil, nil
	}
	entries, err := p.buildDigestEntries(digests)
	if err != nil || len(entries) == 0 {
		return nil, err
	}
	entries = p.filterEntriesByRelevance(entries, userID, signals)
	sortEntriesForBatching(entries)
	return entries, nil
}

// sortEntriesForBatching orders entries largest-first, breaking ties by
// channel id, so which channels share a batch is reproducible from run to run.
func sortEntriesForBatching(entries []digestEntry) {
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].topicCount != entries[j].topicCount {
			return entries[i].topicCount > entries[j].topicCount
		}
		return entries[i].channelID < entries[j].channelID
	})
}

// loadWindowContext caches the owner's profile + active-tracks reference and
// resets the cross-channel cache so it rebuilds lazily for this run. The
// profile goes through GetOwnerProfile, so a profile still parked under an
// earlier owner key is found (OWNER-01).
func (p *Pipeline) loadWindowContext(owner db.Owner) (*db.UserProfile, []db.Track) {
	profile, err := p.db.GetOwnerProfile(owner)
	if err != nil {
		p.logger.Printf("tracks: failed to load user profile: %v (ownership defaults to 'mine')", err)
	}

	allActive, err := p.db.GetAllActiveTracks()
	if err != nil {
		p.logger.Printf("tracks: warning: failed to pre-load active tracks: %v", err)
	}

	projectKeys, err := p.db.GetKnownProjectKeys()
	if err != nil {
		p.logger.Printf("tracks: warning: failed to load Jira project keys (fingerprints carry no tickets this run): %v", err)
	}
	ticketProjects := make(map[string]bool, len(projectKeys))
	for _, k := range projectKeys {
		ticketProjects[k] = true
	}

	p.cacheMu.Lock()
	p.profile = profile
	p.allActiveTracksRef = allActive
	p.crossChannelCache = ""
	p.ticketProjects = ticketProjects
	p.cacheMu.Unlock()
	return profile, allActive
}

// fetchDigestsForWindow returns digests created after sinceISO when provided,
// otherwise digests overlapping [from, to] (first-run / fallback path).
func (p *Pipeline) fetchDigestsForWindow(sinceISO string, from, to float64) ([]db.Digest, error) {
	if sinceISO != "" {
		digests, err := p.db.GetDigestsCreatedAfter("channel", sinceISO)
		if err != nil {
			return nil, fmt.Errorf("loading new digests: %w", err)
		}
		p.logger.Printf("tracks: found %d new digests (created after %s)", len(digests), sinceISO)
		return digests, nil
	}
	digests, err := p.db.GetDigestsOverlapping("channel", from, to)
	if err != nil {
		return nil, fmt.Errorf("loading digests: %w", err)
	}
	return digests, nil
}

// buildDigestEntries filters muted channels, loads topics for the kept digests,
// and groups them per channel as digestEntry items.
func (p *Pipeline) buildDigestEntries(digests []db.Digest) ([]digestEntry, error) {
	mutedIDs, err := p.db.GetMutedChannelIDs()
	if err != nil {
		p.logger.Printf("tracks: warning: failed to load muted channels: %v", err)
	}
	muted := make(map[string]bool, len(mutedIDs))
	for _, id := range mutedIDs {
		muted[id] = true
	}

	var digestIDs []int
	digestsByChannel := make(map[string][]db.Digest)
	for _, d := range digests {
		if muted[d.ChannelID] {
			continue
		}
		digestIDs = append(digestIDs, d.ID)
		digestsByChannel[d.ChannelID] = append(digestsByChannel[d.ChannelID], d)
	}
	if len(digestIDs) == 0 {
		p.progress(0, 0, "No digests after filtering muted channels")
		return nil, nil
	}

	allTopics, err := p.db.GetDigestTopicsByDigestIDs(digestIDs)
	if err != nil {
		return nil, fmt.Errorf("loading digest topics: %w", err)
	}
	topicsByDigest := make(map[int][]db.DigestTopic)
	for _, t := range allTopics {
		topicsByDigest[t.DigestID] = append(topicsByDigest[t.DigestID], t)
	}

	var entries []digestEntry
	for chID, chDigests := range digestsByChannel {
		var chTopics []db.DigestTopic
		for _, d := range chDigests {
			chTopics = append(chTopics, topicsByDigest[d.ID]...)
		}
		if len(chTopics) == 0 {
			continue
		}
		entries = append(entries, digestEntry{
			channelID:   chID,
			channelName: p.channelName(chID),
			digests:     chDigests,
			topics:      chTopics,
			topicCount:  len(chTopics),
		})
	}
	if len(entries) == 0 {
		p.progress(0, 0, "No topics in digests")
	}
	return entries, nil
}

// trackTopicKey is a (digest, topic) tuple used to dedup topics across runs.
type trackTopicKey struct {
	DigestID int
	TopicID  int
}

// relevanceSignals are pre-computed sets used by Level-1 channel scoring and
// Level-2 topic dedup. Built once per run from the user profile + active tracks.
type relevanceSignals struct {
	existingTrackChannels map[string]bool
	starredChannels       map[string]bool
	relatedUsers          map[string]bool
	processedTopics       map[trackTopicKey]bool
}

func buildRelevanceSignals(profile *db.UserProfile, allActive []db.Track) relevanceSignals {
	s := relevanceSignals{
		existingTrackChannels: make(map[string]bool),
		starredChannels:       make(map[string]bool),
		relatedUsers:          make(map[string]bool),
		processedTopics:       make(map[trackTopicKey]bool),
	}

	for _, t := range allActive {
		var chIDs []string
		if json.Unmarshal([]byte(t.ChannelIDs), &chIDs) == nil {
			for _, ch := range chIDs {
				s.existingTrackChannels[ch] = true
			}
		}
	}

	if profile != nil && profile.StarredChannels != "" && profile.StarredChannels != "[]" {
		var starred []string
		if json.Unmarshal([]byte(profile.StarredChannels), &starred) == nil {
			for _, ch := range starred {
				s.starredChannels[ch] = true
			}
		}
	}

	if profile != nil {
		for _, field := range []string{profile.Reports, profile.Peers} {
			if field == "" || field == "[]" {
				continue
			}
			var ids []string
			if json.Unmarshal([]byte(field), &ids) == nil {
				for _, id := range ids {
					s.relatedUsers[id] = true
					// relatedUsers is matched (in scoreChannel) against
					// db.DigestTopic.Situations/.KeyMessages, which is AI-authored
					// text that carries raw Slack ids regardless of the profile
					// blob's own namespacing, so the raw form must also be a match
					// candidate — SplitAccountID is a no-op-ish re-insert for an id
					// that was never namespaced to begin with.
					//
					// Accepted trade-off: matching the raw form means a raw id from
					// a different connected Slack account could in principle
					// collide here too. That is bounded (a +1 heuristic inside
					// scoreChannel's 9-point additive score) and is the same
					// bare-id ambiguity that existed everywhere before namespacing.
					_, rawID, _ := watchtowerslack.SplitAccountID(id)
					s.relatedUsers[rawID] = true
				}
			}
		}
	}

	// Topics already linked to a track are skipped — unless the track is flagged
	// has_updates, in which case we want to consider it for richer updates.
	for _, t := range allActive {
		if t.HasUpdates || t.SourceRefs == "" || t.SourceRefs == "[]" {
			continue
		}
		var refs []struct {
			DigestID int `json:"digest_id"`
			TopicID  int `json:"topic_id"`
		}
		if json.Unmarshal([]byte(t.SourceRefs), &refs) != nil {
			continue
		}
		for _, ref := range refs {
			if ref.DigestID > 0 && ref.TopicID > 0 {
				s.processedTopics[trackTopicKey{ref.DigestID, ref.TopicID}] = true
			}
		}
	}

	return s
}

// filterEntriesByRelevance dedups already-processed topics (Level 2) and drops
// channels that score zero (Level 1).
func (p *Pipeline) filterEntriesByRelevance(entries []digestEntry, userID string, s relevanceSignals) []digestEntry {
	var filtered []digestEntry
	skippedByScore := 0
	dedupedTopics := 0
	for _, entry := range entries {
		var remaining []db.DigestTopic
		for _, t := range entry.topics {
			if s.processedTopics[trackTopicKey{t.DigestID, t.ID}] {
				dedupedTopics++
				continue
			}
			remaining = append(remaining, t)
		}
		if len(remaining) == 0 {
			continue
		}
		entry.topics = remaining
		entry.topicCount = len(remaining)

		score := scoreChannel(entry.channelID, entry.topics, userID, s.existingTrackChannels, s.starredChannels, s.relatedUsers)
		if score == 0 {
			skippedByScore++
			continue
		}
		filtered = append(filtered, entry)
	}

	if skippedByScore > 0 {
		p.logger.Printf("tracks: skipped %d channels (score=0, no relevance signals)", skippedByScore)
	}
	if dedupedTopics > 0 {
		p.logger.Printf("tracks: deduped %d topics already linked to existing tracks", dedupedTopics)
	}
	return filtered
}

// contextBudget returns the configured AI context budget with the documented default.
func routingContextBudget(ctx context.Context, cfg *config.Config) int {
	budget := config.RoutingSnapshot(ctx, cfg).AI.ContextBudget
	if budget <= 0 {
		budget = config.DefaultAIContextBudget
	}
	return budget
}

// planTrackBatches groups channels into batches sized by the AI context budget.
// Each digest topic includes summary, decisions, action_items, situations,
// key_messages — measured at ~700 tokens/topic in production.
func (p *Pipeline) planTrackBatchesFor(ctx context.Context, entries []digestEntry) [][]digestEntry {
	const tokensPerTopic = 700
	const promptOverhead = 20000
	maxTopicsPerBatch := max((routingContextBudget(ctx, p.cfg)-promptOverhead)/tokensPerTopic, 20)
	return groupDigestBatches(entries, 15, maxTopicsPerBatch)
}

// trackBatchResult accumulates the outcome of a batch loop so RunForWindow can
// tell a fully failed window from a partial success (the digest pipeline's
// batchAggregator shape, single-goroutine so no atomics are needed).
type trackBatchResult struct {
	stored    int
	succeeded int
	failed    int
	lastErr   error
	aborted   error // non-nil when the loop stopped early: ctx was cancelled, or the model call has to wait
	// The digests of the batches that stored/failed, for the retry set.
	succeededDigests []db.Digest
	failedDigests    []int
	unreached        []db.Digest // of the batches left when the loop stopped early
	localFailed      []db.Digest // of the batches the local model failed at
	timedOut         bool        // a call timed out on the local model
	unsplit          []db.Digest // of those it failed at that no call was left to halve
	owed             []int       // of localFailed and unsplit, those to try again (chargeLocalFailure, settleLocalFailures)
}

// runTrackBatches runs each AI batch sequentially (per-batch errors logged but
// don't abort the run) and reports how many batches stored tracks, how many
// failed, and the last failure — so an all-failed window can be surfaced as an
// error instead of being stamped as a clean run with zero tracks. A batch the
// local model failed at is replaced by its parts (partsAfter) while the run has
// calls left for them (maxHalvingCalls), and until maxTimeouts.
func (p *Pipeline) runTrackBatches(ctx context.Context, batches [][]digestEntry, userID, userName string, from, to float64) trackBatchResult {
	var res trackBatchResult
	spare := maxHalvingCalls
	timeouts := 0 // in a row
	i := 0
	for ; i < len(batches); i++ {
		batch := batches[i]
		if err := ctx.Err(); err != nil {
			res.aborted = err
			break
		}
		batchTopics := 0
		for _, e := range batch {
			batchTopics += e.topicCount
		}

		p.LastStepMessageCount = batchTopics
		p.LastStepPeriodFrom = time.Unix(int64(from), 0)
		p.LastStepPeriodTo = time.Unix(int64(to), 0)
		p.LastStepDurationSeconds = 0
		p.LastStepInputTokens = 0
		p.LastStepOutputTokens = 0
		p.progress(i, len(batches), fmt.Sprintf("Batch %d/%d (%d channels, %d topics)", i+1, len(batches), len(batch), batchTopics))

		stepStart := time.Now()
		n, err := p.generateBatchTracks(ctx, batch, userID, userName, from, to)
		if err != nil {
			p.logger.Printf("tracks: error in batch %d/%d: %v", i+1, len(batches), err)
			// A batch cut off mid-call by a cancelled run is a shutdown, not a
			// provider failure: attribute it as such, or the last batch of a
			// window would report "all N batch(es) failed" on a clean Ctrl-C.
			// What the local model failed at before the end still counts.
			if ctxErr := ctx.Err(); ctxErr != nil && !localonly.IsItemError(err) {
				res.aborted = ctxErr
				break
			}
			// The model is away, so the next batches would wait too. Stopping as
			// interrupted charges this batch nothing and keeps the watermark.
			if digest.ProviderDeferred(err) {
				res.aborted = err
				break
			}
			if localKind(err) == localonly.TimedOut {
				timeouts++
				res.timedOut = true
			} else if !localonly.NotSent(err) {
				timeouts = 0
			}
			parts := partsAfter(err, batch)
			if len(parts) > 0 && localonly.NotSent(err) {
				spare++ // it cost no call
			}
			if timeouts >= maxTimeouts {
				// A run charges at least one digest, or it would never end.
				if one, rest := oneDigest(batch); one != nil && len(res.localFailed) == 0 && spare > 0 {
					spare--
					res.failed++
					res.lastErr = err
					res.unsplit = append(res.unsplit, rest...)
					batches = slices.Concat(batches[:i], [][]digestEntry{one}, batches[i+1:])
					i--
					continue
				}
				p.logger.Printf("tracks: the local model timed out %d times in a row, %d batch(es) follow in the next run", timeouts, len(batches)-i-1)
				for _, left := range batches[i+1:] {
					res.unsplit = append(res.unsplit, batchDigests(left)...)
				}
				batches = batches[:i+1]
			} else if len(parts) > 0 && len(parts) <= spare {
				spare -= len(parts)
				batches = slices.Concat(batches[:i], parts, batches[i+1:])
				i-- // the first part takes this place
				continue
			}
			res.failed++
			res.lastErr = err
			if len(parts) > 0 {
				p.logger.Printf("tracks: no calls left in this run to halve a batch of %d channel(s), it follows in the next one", len(batch))
				res.unsplit = append(res.unsplit, batchDigests(batch)...)
			} else if localonly.IsItemError(err) {
				p.chargeLocalFailure(ctx, &res, batchDigests(batch))
			} else {
				for _, d := range batchDigests(batch) {
					res.failedDigests = append(res.failedDigests, d.ID)
				}
			}
		} else {
			timeouts = 0
			res.stored += n
			res.succeeded++
			res.succeededDigests = append(res.succeededDigests, batchDigests(batch)...)
		}
		p.LastStepDurationSeconds = time.Since(stepStart).Seconds()
		p.progress(i+1, len(batches), fmt.Sprintf("Batch %d/%d done (%d tracks)", i+1, len(batches), n))
	}
	for _, batch := range batches[i:] {
		res.unreached = append(res.unreached, batchDigests(batch)...)
	}
	return res
}

// batchDigests returns every digest a batch covered.
func batchDigests(batch []digestEntry) []db.Digest {
	var digests []db.Digest
	for _, e := range batch {
		digests = append(digests, e.digests...)
	}
	return digests
}

// digestEntry represents a channel's digest data for batch processing.
type digestEntry struct {
	channelID   string
	channelName string
	digests     []db.Digest
	topics      []db.DigestTopic
	topicCount  int // for batching
}

// storeTrackItems validates and persists AI-extracted track items into the database.
// Returns the number of tracks successfully stored/updated and the first
// failed write, if any (the remaining items are still stored).
func (p *Pipeline) storeTrackItems(items []aiItem, userID, channelID string,
	usage *digest.Usage, promptVersion int, from, to float64) (int, error) {
	// Divide token cost across items.
	var inputTokens, outputTokens int
	model := "auto"
	if usage != nil && len(items) > 0 {
		model = usage.Model
		inputTokens = usage.InputTokens() / len(items)
		outputTokens = usage.OutputTokens() / len(items)
	}

	// Fallback related digest IDs for items without usable source_refs.
	fallbackDigestIDs := "[]"
	if digestIDs, err := p.db.FindRelatedDigestIDs(channelID, from, to); err == nil && len(digestIDs) > 0 {
		if b, err := json.Marshal(digestIDs); err == nil {
			fallbackDigestIDs = string(b)
		}
	}

	stored := 0
	var writeErr error
	for _, item := range items {
		priority := item.Priority
		if priority != "high" && priority != "medium" && priority != "low" {
			priority = "medium"
		}

		ownership := item.Ownership
		if ownership != "mine" && ownership != "delegated" && ownership != "watching" {
			ownership = "mine"
		}

		// Post-AI quality filter: drop low-value tracks.
		if shouldDropTrack(ownership, priority, item.Category, item.Blocking) {
			p.logger.Printf("tracks: channel %s — dropped low-value track (ownership=%s, priority=%s, category=%s)",
				channelID, ownership, priority, item.Category)
			continue
		}

		var dueDate float64
		if item.DueDate != "" {
			if t, err := time.Parse("2006-01-02", item.DueDate); err == nil {
				dueDate = float64(t.Unix())
			}
		}

		participants := jsonOrEmpty(item.Participants)
		sourceRefs := filterValidSourceRefs(jsonOrEmpty(item.SourceRefs))
		tags := jsonOrEmpty(item.Tags)
		decisionOptions := jsonOrEmpty(item.DecisionOptions)
		subItems := jsonOrEmpty(item.SubItems)

		category := item.Category
		if !validCategories[category] {
			category = "task"
		}

		var requesterName, requesterUserID string
		if item.Requester != nil {
			requesterName = item.Requester.Name
			requesterUserID = item.Requester.UserID
		}

		p.cacheMu.RLock()
		ticketProjects := p.ticketProjects
		p.cacheMu.RUnlock()
		fp := extractFingerprint(item.Text, item.Context, ticketProjects)
		fpJSON := fingerprintJSON(fp)

		channelIDsJSON := jsonStringArray([]string{channelID})

		// Derive related digest IDs per-item from source_refs timestamps.
		itemDigestIDs := p.resolveItemDigestIDs(channelID, sourceRefs, fallbackDigestIDs)

		track := db.Track{
			AssigneeUserID:   userID,
			Text:             item.Text,
			Context:          item.Context,
			Category:         category,
			Ownership:        ownership,
			BallOn:           item.BallOn,
			OwnerUserID:      item.OwnerUserID,
			RequesterName:    requesterName,
			RequesterUserID:  requesterUserID,
			Blocking:         item.Blocking,
			DecisionSummary:  item.DecisionSummary,
			DecisionOptions:  decisionOptions,
			SubItems:         subItems,
			Participants:     participants,
			SourceRefs:       sourceRefs,
			Tags:             tags,
			ChannelIDs:       channelIDsJSON,
			RelatedDigestIDs: itemDigestIDs,
			Priority:         priority,
			DueDate:          dueDate,
			Fingerprint:      fpJSON,
			Model:            model,
			InputTokens:      inputTokens,
			OutputTokens:     outputTokens,
			CostUSD:          0,
			PromptVersion:    promptVersion,
		}

		if err := p.persistTrack(userID, item, track, fp); err != nil {
			// Keep storing the other items, but report the loss: a batch
			// with a failed write is a failed batch, so its digests stay
			// owed (retry set) instead of being settled as processed.
			p.logger.Printf("tracks: channel %s — %v", channelID, err)
			if writeErr == nil {
				writeErr = fmt.Errorf("channel %s: %w", channelID, err)
			}
			continue
		}
		stored++
	}

	if stored > 0 {
		p.logger.Printf("tracks: channel %s → %d tracks", channelID, stored)
	}
	return stored, writeErr
}

// persistTrack routes one validated item to its write: an update of the
// existing track the model named, a fold into a matching custom track, a
// merge into a fingerprint- or text-similar track, or a new row. A failed
// write is returned rather than logged, so the caller never counts a lost
// track as stored.
func (p *Pipeline) persistTrack(userID string, item aiItem, track db.Track, fp []string) error {
	// If AI identified this as an update to an existing track, update it.
	if id := p.ownedExistingID(userID, item.ExistingID); id > 0 {
		if _, err := p.db.UpdateTrackFromExtraction(id, track); err != nil {
			return fmt.Errorf("updating track #%d: %w", id, err)
		}
		return nil
	}

	// Custom tracks take priority: fold matching auto content into them
	// without overwriting their user-authored narrative/instruction.
	if custID := p.matchCustomTrack(userID, fp, item.Text, item.Context); custID > 0 {
		if err := p.db.FoldSourceRefsIntoTrack(custID, track.SourceRefs, track.ChannelIDs, track.RelatedDigestIDs); err != nil {
			return fmt.Errorf("folding into custom track #%d: %w", custID, err)
		}
		p.logger.Printf("tracks: folded auto content into custom track=%d", custID)
		return nil
	}

	// Dedup: fingerprint match, then text similarity, against existing
	// tracks — update the match instead of creating a duplicate.
	if id, how := p.findMergeTarget(userID, item, fp); id > 0 {
		if _, err := p.db.UpdateTrackFromExtraction(id, track); err != nil {
			return fmt.Errorf("updating track #%d (matched via %s): %w", id, how, err)
		}
		p.logger.Printf("tracks: merged into existing track=%d via %s", id, how)
		return nil
	}

	trackID, err := p.db.UpsertTrack(track)
	if err != nil {
		return fmt.Errorf("storing track: %w", err)
	}
	p.detectTrackJiraKeys(trackID, track)
	return nil
}

// ownedExistingID returns the model-named existing track id when that track
// belongs to userID, else 0 (a missing or foreign id is ignored, never
// overwritten).
func (p *Pipeline) ownedExistingID(userID string, existingID *int) int {
	if existingID == nil || *existingID <= 0 {
		return 0
	}
	if owner, err := p.db.GetTrackAssignee(*existingID); err != nil || owner != userID {
		p.logger.Printf("tracks: ignoring existing_id %d (owner mismatch or not found)", *existingID)
		return 0
	}
	return *existingID
}

// findMergeTarget finds an existing track an item duplicates: by fingerprint
// first, then by text similarity. It returns the track id and how it matched.
func (p *Pipeline) findMergeTarget(userID string, item aiItem, fp []string) (int, string) {
	if len(fp) > 0 {
		if matches, err := p.db.FindTracksByFingerprint(userID, fp); err == nil && len(matches) > 0 {
			return matches[0].ID, fmt.Sprintf("fingerprint %v", fp)
		}
	}
	if similarID, score := p.findSimilarTrack(userID, item.Text, item.Context); similarID > 0 {
		return similarID, fmt.Sprintf("text similarity (%.2f)", score)
	}
	return 0, ""
}

// detectTrackJiraKeys links the Jira keys a newly stored track mentions.
// Best-effort, like the sync's Jira-key hook: the links are derived hints over
// a track that is already stored, so a detection failure is logged and never
// fails the batch (which would re-run the AI extraction over an enrichment).
func (p *Pipeline) detectTrackJiraKeys(trackID int64, track db.Track) {
	if p.jiraKeyDetector == nil {
		return
	}
	n, err := p.jiraKeyDetector.ProcessTrack(int(trackID), track.Text, track.SourceRefs, track.ChannelIDs)
	if err != nil {
		p.logger.Printf("tracks: jira key detection error for track %d: %v", trackID, err)
	} else if n > 0 {
		p.logger.Printf("tracks: detected %d Jira key(s) in track %d", n, trackID)
	}
}

// --- batch tracks extraction ---

// batchChannelResult is the per-channel result from a batch tracks LLM call.
type batchChannelResult struct {
	ChannelID string   `json:"channel_id"`
	Items     []aiItem `json:"items"`
}

// groupDigestBatches groups digest entries into batches not exceeding maxChannels and maxTopics.
func groupDigestBatches(entries []digestEntry, maxChannels, maxTopics int) [][]digestEntry {
	if len(entries) == 0 {
		return nil
	}
	if maxChannels <= 0 {
		return [][]digestEntry{entries}
	}

	var batches [][]digestEntry
	var current []digestEntry
	currentTopics := 0

	for _, e := range entries {
		if len(current) > 0 && (len(current) >= maxChannels || (maxTopics > 0 && currentTopics+e.topicCount > maxTopics)) {
			batches = append(batches, current)
			current = nil
			currentTopics = 0
		}
		current = append(current, e)
		currentTopics += e.topicCount
	}
	if len(current) > 0 {
		batches = append(batches, current)
	}
	return batches
}

// parseBatchTracksResult parses the JSON array returned by a batch tracks LLM call.
func parseBatchTracksResult(raw string) ([]batchChannelResult, error) {
	cleaned := raw
	if _, after, ok := strings.Cut(raw, "```json"); ok {
		cleaned = after
		if end := strings.Index(cleaned, "```"); end >= 0 {
			cleaned = cleaned[:end]
		}
	} else if _, after, ok := strings.Cut(raw, "```"); ok {
		cleaned = after
		if end := strings.Index(cleaned, "```"); end >= 0 {
			cleaned = cleaned[:end]
		}
	}

	cleaned = strings.TrimSpace(cleaned)

	// Find JSON array boundaries
	if start := strings.Index(cleaned, "["); start >= 0 {
		if end := strings.LastIndex(cleaned, "]"); end > start {
			cleaned = cleaned[start : end+1]
		}
	}

	var results []batchChannelResult
	if err := json.Unmarshal([]byte(cleaned), &results); err != nil {
		return nil, fmt.Errorf("parsing batch tracks JSON: %w (%s)", err, logredact.Body([]byte(raw)))
	}

	// Filter out entries with missing channel ID.
	var filtered []batchChannelResult
	for _, r := range results {
		if r.ChannelID != "" && len(r.Items) > 0 {
			filtered = append(filtered, r)
		}
	}
	return filtered, nil
}

// generateBatchTracks processes multiple channels' digest data in a single LLM call.
func (p *Pipeline) generateBatchTracks(ctx context.Context, entries []digestEntry,
	userID, userName string, from, to float64) (int, error) {
	fromStr := time.Unix(int64(from), 0).Local().Format("2006-01-02")
	toStr := time.Unix(int64(to), 0).Local().Format("2006-01-02")

	// Build channel blocks from digest topics.
	var channelBlocks strings.Builder

	for _, e := range entries {
		fmt.Fprintf(&channelBlocks, "--- #%s (%s) ---\n", e.channelName, e.channelID)
		for _, d := range e.digests {
			if d.Summary != "" {
				fmt.Fprintf(&channelBlocks, "Digest summary: %s\n", sanitize(d.Summary))
			}
		}
		for _, t := range e.topics {
			fmt.Fprintf(&channelBlocks, "\nTopic: %s\n%s\n", sanitize(t.Title), sanitize(t.Summary))
			if t.Decisions != "" && t.Decisions != "[]" {
				fmt.Fprintf(&channelBlocks, "Decisions: %s\n", t.Decisions)
			}
			if t.ActionItems != "" && t.ActionItems != "[]" {
				fmt.Fprintf(&channelBlocks, "Action items: %s\n", t.ActionItems)
			}
			if t.Situations != "" && t.Situations != "[]" {
				fmt.Fprintf(&channelBlocks, "Situations: %s\n", t.Situations)
			}
			if t.KeyMessages != "" && t.KeyMessages != "[]" {
				// Collect fallback timestamps from situation message_refs.
				var fallbackTS []string
				if t.Situations != "" && t.Situations != "[]" {
					var situations []db.Situation
					if err := json.Unmarshal([]byte(t.Situations), &situations); err == nil {
						for _, s := range situations {
							for _, ref := range s.MessageRefs {
								if reSlackTSExact.MatchString(ref) {
									fallbackTS = append(fallbackTS, ref)
								}
							}
						}
					}
				}
				enriched := p.enrichKeyMessages(e.channelID, t.KeyMessages, fallbackTS)
				fmt.Fprintf(&channelBlocks, "Key messages: %s\n", enriched)
			}
		}

		// Append channel running summary for additional context.
		if runningSummary := p.loadChannelRunningSummary(e.channelID); runningSummary != "" {
			channelBlocks.WriteString(runningSummary)
		}
		channelBlocks.WriteString("\n")
	}

	// Show ALL existing tracks (including from batch channels) to prevent duplicates.
	crossChannelSection := p.formatExistingTracks()
	profileSection := p.formatProfileContext()
	roleRules := p.formatRoleRules()

	tmpl, promptVersion := p.getPrompt(prompts.TracksExtractBatch)
	prompt := fmt.Sprintf(tmpl,
		userName, userID, fromStr, toStr,
		profileSection,
		p.languageInstruction(),
		roleRules,
		"", // existing tracks per-channel removed — cross-channel section covers all
		crossChannelSection,
		"", // the default's second blank slot after the existing tracks; channel digests belong under their header
		channelBlocks.String(),
	)

	if prefs := p.learnedPrefs(); prefs != "" {
		prompt = prefs + "\n\n" + prompt
	}

	p.logger.Printf("tracks: batch prompt sizes: template=%d profile=%d roles=%d cross=%d channels=%d total=%d chars",
		len(tmpl), len(profileSection), len(roleRules),
		len(crossChannelSection), channelBlocks.Len(), len(prompt))

	systemPrompt, userMessage := digest.SplitPromptAtData(prompt)
	raw, usage, _, err := p.generator.Generate(digest.WithSource(ctx, "tracks.extract_batch"), systemPrompt, userMessage, "")
	localonly.NoteCall(ctx, p.db, p.logger.Printf, "tracks.extract_batch", err)
	if err != nil {
		return 0, fmt.Errorf("batch AI generation failed: %w", err)
	}

	if usage != nil {
		p.totalInputTokens.Add(int64(usage.InputTokens()))
		p.totalOutputTokens.Add(int64(usage.OutputTokens()))
		p.totalAPITokens.Add(int64(usage.TotalAPITokens()))
	}

	results, err := parseBatchTracksResult(raw)
	if err != nil {
		return 0, fmt.Errorf("parsing batch result: %w", err)
	}

	resolve := newBatchChannelResolver(entries)
	totalStored, rejected := 0, 0
	var writeErr error // the first failed track write, across channels
	for _, cr := range results {
		channelID, ok := resolve(cr.ChannelID)
		if !ok {
			// An id the batch never offered (invented, or a raw id two
			// accounts in this batch share) must not be written as a
			// track's channel — drop the result, keep the rest.
			rejected++
			continue
		}
		stored, err := p.storeTrackItems(cr.Items, userID, channelID, usage, promptVersion, from, to)
		totalStored += stored
		if err != nil && writeErr == nil {
			writeErr = err
		}
	}
	if rejected > 0 {
		p.logger.Printf("tracks: batch dropped %d result(s) with a channel_id not in the batch", rejected)
	}
	if writeErr != nil {
		// A lost write fails the batch: runTrackBatches then keeps its
		// digests owed (retry set) and, if no batch succeeded, the window is
		// not stamped done — the partial failure is not a clean run.
		return totalStored, fmt.Errorf("storing batch tracks: %w", writeErr)
	}
	return totalStored, nil
}

// newBatchChannelResolver maps a model-emitted channel_id back to the
// namespaced id of the batch entry it refers to. The prompt shows each
// channel's namespaced id ("1:C…") but its JSON example a bare one, so the
// model may echo either form: an exact match wins, then a raw id that
// exactly one entry carries. A raw id shared by two entries (two accounts in
// one batch) and an id matching no entry both resolve to ok=false — the
// digest pipeline's batchEntryLookup rule.
func newBatchChannelResolver(entries []digestEntry) func(string) (string, bool) {
	exact := make(map[string]bool, len(entries))
	byRaw := make(map[string]string, len(entries))
	ambiguous := make(map[string]bool)
	for _, e := range entries {
		exact[e.channelID] = true
		_, rawID, _ := watchtowerslack.SplitAccountID(e.channelID)
		if rawID == "" {
			continue
		}
		if prev, seen := byRaw[rawID]; seen && prev != e.channelID {
			ambiguous[rawID] = true
			continue
		}
		byRaw[rawID] = e.channelID
	}
	return func(id string) (string, bool) {
		if exact[id] {
			return id, true
		}
		if ambiguous[id] {
			return "", false
		}
		ns, ok := byRaw[id]
		return ns, ok
	}
}

// maxTracksForRollup is the maximum number of tracks included in rollup prompts.
const maxTracksForRollup = 30

// FormatActiveTracksForPrompt formats active tracks for injection into rollup prompts.
// Tracks are sorted by priority (high→medium→low) then updated_at DESC, capped at maxTracksForRollup.
// Uses compact format: #ID [priority] text (~20 tokens/track vs ~70 in verbose format).
func (p *Pipeline) FormatActiveTracksForPrompt() (string, error) {
	tracks, err := p.db.GetAllActiveTracks()
	if err != nil {
		return "", fmt.Errorf("loading tracks: %w", err)
	}
	if len(tracks) == 0 {
		return "", nil
	}

	// Sort by priority (high first), then by updated_at DESC.
	sort.Slice(tracks, func(i, j int) bool {
		pi, pj := priorityOrder(tracks[i].Priority), priorityOrder(tracks[j].Priority)
		if pi != pj {
			return pi < pj
		}
		return tracks[i].UpdatedAt > tracks[j].UpdatedAt
	})

	totalCount := len(tracks)
	if len(tracks) > maxTracksForRollup {
		tracks = tracks[:maxTracksForRollup]
	}

	var sb strings.Builder
	if totalCount > maxTracksForRollup {
		fmt.Fprintf(&sb, "Showing %d of %d active tracks.\n", maxTracksForRollup, totalCount)
	}
	for _, t := range tracks {
		fmt.Fprintf(&sb, "#%d [%s] %s\n", t.ID, t.Priority, sanitize(t.Text))
	}
	return sb.String(), nil
}

// --- helpers: prompt sections ---

// maxExistingTracks is the maximum number of existing tracks included in prompts.
const maxExistingTracks = 30

// priorityOrder returns sort order for track priority (lower = higher priority).
func priorityOrder(p string) int {
	switch p {
	case "high":
		return 0
	case "medium":
		return 1
	default:
		return 2
	}
}

// formatExistingTracks formats ALL active tracks for deduplication and merge.
// Uses cached allActiveTracksRef if available, otherwise loads from DB.
// Includes tracks from batch channels — this is critical to avoid duplicates.
func (p *Pipeline) formatExistingTracks() string {
	p.cacheMu.RLock()
	allTracks := p.allActiveTracksRef
	p.cacheMu.RUnlock()

	// Fallback to DB if cache not populated (e.g. called outside RunForWindow).
	if allTracks == nil {
		var err error
		allTracks, err = p.db.GetAllActiveTracks()
		if err != nil {
			p.logger.Printf("tracks: warning: failed to load existing tracks: %v", err)
			return ""
		}
	}

	if len(allTracks) == 0 {
		return ""
	}

	// Sort by priority (high first), then by ID desc (newest first).
	sort.Slice(allTracks, func(i, j int) bool {
		pi, pj := priorityOrder(allTracks[i].Priority), priorityOrder(allTracks[j].Priority)
		if pi != pj {
			return pi < pj
		}
		return allTracks[i].ID > allTracks[j].ID
	})

	totalCount := len(allTracks)
	shown := allTracks
	if len(shown) > maxExistingTracks {
		shown = shown[:maxExistingTracks]
	}

	var sb strings.Builder
	sb.WriteString("=== EXISTING TRACKS ===\n")
	sb.WriteString("IMPORTANT: Before creating ANY new track, check this list carefully.\n")
	sb.WriteString("If a topic relates to an existing track, set existing_id to UPDATE it instead of creating a duplicate.\n")
	if totalCount > maxExistingTracks {
		fmt.Fprintf(&sb, "Showing top %d of %d.\n", maxExistingTracks, totalCount)
	}
	for _, track := range shown {
		tagsStr := ""
		if track.Tags != "" && track.Tags != "[]" {
			tagsStr = " tags:" + track.Tags
		}
		contextSnippet := ""
		if track.Context != "" {
			contextSnippet = " — " + truncate(sanitize(track.Context), 120)
		}
		fmt.Fprintf(&sb, "#%d [%s] %q%s%s\n", track.ID, track.Ownership, sanitize(track.Text), contextSnippet, tagsStr)
	}
	return sb.String()
}

// reSlackTSExact matches an exact valid Slack message timestamp (e.g. "1774788718.201299").
var reSlackTSExact = regexp.MustCompile(`^\d{10}\.\d{6}$`)

// enrichKeyMessages replaces bare timestamps in key_messages with enriched
// message data (ts, channel_id, user_id, text snippet) from the database.
// This gives the AI accurate data for source_refs instead of requiring it to
// guess author/text, and includes channel_id for correct deep links.
// If key_messages contains no valid timestamps, fallbackTS is used instead.
func (p *Pipeline) enrichKeyMessages(channelID, keyMessagesJSON string, fallbackTS []string) string {
	var raw []string
	if err := json.Unmarshal([]byte(keyMessagesJSON), &raw); err != nil {
		return keyMessagesJSON // return as-is if not parseable
	}

	// Filter to valid Slack timestamps only.
	timestamps := raw[:0]
	for _, ts := range raw {
		if reSlackTSExact.MatchString(ts) {
			timestamps = append(timestamps, ts)
		}
	}

	// Fallback to situation message_refs if no valid timestamps.
	if len(timestamps) == 0 {
		timestamps = fallbackTS
	}
	if len(timestamps) == 0 {
		return "[]"
	}

	messages, err := p.db.GetMessagesByTS(channelID, timestamps)
	if err != nil || len(messages) == 0 {
		return "[]" // no valid messages found
	}

	// Build enriched array.
	type enrichedMsg struct {
		TS        string `json:"ts"`
		ChannelID string `json:"channel_id"`
		ThreadTS  string `json:"thread_ts,omitempty"`
		UserID    string `json:"user_id"`
		Author    string `json:"author"`
		Text      string `json:"text"`
	}

	enriched := make([]enrichedMsg, 0, len(messages))
	for _, msg := range messages {
		text := truncate(msg.Text, 200)
		author := msg.UserID
		p.cacheMu.RLock()
		if name, ok := p.userNames[msg.UserID]; ok {
			author = "@" + name
		}
		p.cacheMu.RUnlock()
		threadTS := ""
		if msg.ThreadTS.Valid {
			threadTS = msg.ThreadTS.String
		}
		enriched = append(enriched, enrichedMsg{
			TS:        msg.TS,
			ChannelID: msg.ChannelID,
			ThreadTS:  threadTS,
			UserID:    msg.UserID,
			Author:    author,
			Text:      text,
		})
	}

	data, err := json.Marshal(enriched)
	if err != nil {
		return keyMessagesJSON
	}
	return string(data)
}

// resolveItemDigestIDs finds digest IDs that contain the track's source_refs messages.
// Falls back to the channel-level digest IDs if source_refs don't yield results.
func (p *Pipeline) resolveItemDigestIDs(channelID, sourceRefs, fallback string) string {
	if sourceRefs == "" || sourceRefs == "[]" {
		return fallback
	}

	var refs []struct {
		TS        string `json:"ts"`
		ChannelID string `json:"channel_id"`
	}
	if err := json.Unmarshal([]byte(sourceRefs), &refs); err != nil || len(refs) == 0 {
		return fallback
	}

	// Extract timestamps for this channel's messages.
	var timestamps []float64
	for _, ref := range refs {
		ch := ref.ChannelID
		if ch == "" {
			ch = channelID
		}
		if ch != channelID {
			continue // cross-channel ref, skip for this channel's digest lookup
		}
		if reSlackTSExact.MatchString(ref.TS) {
			if f, err := strconv.ParseFloat(ref.TS, 64); err == nil {
				timestamps = append(timestamps, f)
			}
		}
	}

	if len(timestamps) == 0 {
		return fallback
	}

	digestIDs, err := p.db.FindDigestIDsByMessageTimestamps(channelID, timestamps)
	if err != nil || len(digestIDs) == 0 {
		return fallback
	}

	b, err := json.Marshal(digestIDs)
	if err != nil {
		return fallback
	}
	return string(b)
}

// loadChannelRunningSummary loads a channel's running summary as a prompt section.
func (p *Pipeline) loadChannelRunningSummary(channelID string) string {
	result, err := p.db.GetLatestRunningSummaryWithAge(channelID, "channel")
	if err != nil || result == nil || result.Summary == "" {
		return ""
	}
	if result.AgeDays > 30 {
		return ""
	}

	var sb strings.Builder
	sb.WriteString("\n=== CHANNEL CONTEXT ===\n")
	if result.AgeDays > 7 {
		fmt.Fprintf(&sb, "(outdated, from %.0f days ago)\n", result.AgeDays)
	}
	sb.WriteString(result.Summary)
	sb.WriteString("\nUse this context to better understand ongoing topics and avoid creating duplicate tracks for known discussions.\n")
	return sb.String()
}

// formatProfileContext builds the profile context section for the AI prompt.
// The block renders whenever the profile carries an identity line or a people
// list; CustomPromptContext, when a legacy profile has one, stands in for the
// role and team lines.
func (p *Pipeline) formatProfileContext() string {
	p.cacheMu.RLock()
	profile := p.profile
	p.cacheMu.RUnlock()

	if profile == nil {
		return ""
	}

	// Rendered in raw-id form (SplitAccountID via RawIDsJSON): the model matches
	// these ids against message text, which carries raw Slack ids regardless of
	// how the id blob itself is namespaced; the scalar manager id likewise
	// (RawID).
	var people strings.Builder
	if profile.Reports != "" && profile.Reports != "[]" {
		fmt.Fprintf(&people, "\nMY REPORTS (user_ids): %s\n", sanitize(watchtowerslack.RawIDsJSON(profile.Reports)))
		people.WriteString("Tasks assigned to or owned by these people → ownership: \"delegated\", owner_user_id: their user_id\n")
	}
	if profile.Peers != "" && profile.Peers != "[]" {
		fmt.Fprintf(&people, "\nMY PEERS (user_ids): %s\n", sanitize(watchtowerslack.RawIDsJSON(profile.Peers)))
	}
	if profile.Manager != "" {
		fmt.Fprintf(&people, "\nMY MANAGER (user_id): %s\n", sanitize(watchtowerslack.RawID(profile.Manager)))
	}
	if profile.StarredChannels != "" && profile.StarredChannels != "[]" {
		fmt.Fprintf(&people, "\nSTARRED CHANNELS: %s — create more tracks from these channels, lower threshold for relevance\n", sanitize(watchtowerslack.RawIDsJSON(profile.StarredChannels)))
	}
	if profile.StarredPeople != "" && profile.StarredPeople != "[]" {
		fmt.Fprintf(&people, "\nSTARRED PEOPLE: %s — messages from these people get higher priority\n", sanitize(watchtowerslack.RawIDsJSON(profile.StarredPeople)))
	}

	identity := profile.Identity(sanitize)
	if identity == "" && people.Len() == 0 {
		return ""
	}

	var sb strings.Builder
	sb.WriteString("=== USER PROFILE CONTEXT ===\n")
	if identity != "" {
		sb.WriteString(identity + "\n\n")
	}
	sb.WriteString("OWNERSHIP RULES (based on user profile):\n")
	sb.WriteString("- If the track is a task/question/request directed at ME → ownership: \"mine\"\n")
	sb.WriteString("- If the track involves one of MY REPORTS as the responsible person → ownership: \"delegated\", owner_user_id: report's user_id\n")
	sb.WriteString("- If the track is a decision/discussion that affects my area but I'm not the actor → ownership: \"watching\"\n")
	sb.WriteString("- If unsure → ownership: \"mine\" (better to surface than miss)\n")
	sb.WriteString("\nBALL RULES:\n")
	sb.WriteString("- ball_on = user_id of the person who needs to act NEXT\n")
	sb.WriteString("- If I asked a question and am waiting for reply → ball_on: other person's user_id\n")
	sb.WriteString("- If someone asked me something → ball_on: my user_id\n")
	sb.WriteString(people.String())

	return sb.String()
}

// formatRoleRules generates role-specific extraction rules.
func (p *Pipeline) formatRoleRules() string {
	p.cacheMu.RLock()
	profile := p.profile
	p.cacheMu.RUnlock()

	if profile == nil {
		return ""
	}

	role := strings.ToLower(profile.Role)
	// No declared role: declared reports alone make the owner a manager.
	reportsOnly := role == "" && profile.Reports != "" && profile.Reports != "[]"
	if role == "" && !reportsOnly {
		return ""
	}

	isManager := reportsOnly || role == "top_management" || role == "direction_owner" || role == "middle_management" ||
		strings.Contains(role, "manager") || strings.Contains(role, "director") ||
		strings.Contains(role, "vp") || strings.Contains(role, "head") ||
		strings.Contains(role, "cto") || strings.Contains(role, "ceo")

	isLead := strings.Contains(role, "lead") || strings.Contains(role, "tl") ||
		strings.Contains(role, "principal") || strings.Contains(role, "staff")

	if !isManager && !isLead {
		return ""
	}

	var sb strings.Builder
	sb.WriteString("\n=== ROLE-SPECIFIC RULES ===\n")

	if isManager {
		sb.WriteString("ALSO extract tracks for:\n")
		sb.WriteString("- DECISIONS in your area requiring user's input/approval. Category: \"decision_needed\"\n")
		sb.WriteString("- DELEGATED TASKS: tasks of reports that are BLOCKED, AT RISK, or OVERDUE. Category: \"task\"/\"follow_up\", ownership: \"delegated\"\n")
		sb.WriteString("- BLOCKERS & ESCALATIONS: things blocking team requiring manager intervention. Category: \"follow_up\", priority: \"high\"\n")
		sb.WriteString("- CROSS-TEAM COORDINATION: requests from other teams needing response. Category: \"follow_up\"/\"approval\"\n")
		sb.WriteString("\nMaintain quality: \"watching\" only for high-priority items. Do NOT create tracks for routine updates or discussions that resolve without the user.\n")
	} else if isLead {
		sb.WriteString("ALSO extract tracks for:\n")
		sb.WriteString("- TECHNICAL DECISIONS requiring user's input/review. Category: \"decision_needed\"\n")
		sb.WriteString("- CROSS-TEAM DEPENDENCIES needing coordination. Category: \"follow_up\"\n")
		sb.WriteString("\nOnly create watching tracks for high-priority cross-team decisions.\n")
	}

	return sb.String()
}

// --- helpers: prompt template ---

// getPrompt resolves a prompt via prompts.Resolve (store row, else the
// registered default) with the owner role's instruction prepended.
func (p *Pipeline) getPrompt(id string) (string, int) {
	role := ""
	if p.profile != nil {
		role = p.profile.Role
	}
	var tmpl string
	var version int
	if p.promptOverride != "" {
		tmpl = p.promptOverride
	} else {
		var err error
		tmpl, version, err = prompts.Resolve(p.promptStore, id, role)
		if err != nil {
			p.logger.Printf("tracks: %v — using the built-in default", err)
		}
	}
	// A template whose %s count differs from the shipped default's (an old
	// customised row, or a bad override) would shift every section and append
	// %!(EXTRA ...): the default is used instead.
	if got, want := prompts.CountVerbs(tmpl), prompts.CountVerbs(prompts.Defaults[id]); got != want {
		if p.promptOverride != "" {
			p.logger.Printf("tracks: the edited prompt has %d %%s placeholders, the default has %d — using the default", got, want)
		} else {
			p.logger.Printf("tracks: stored %s template has %d placeholders, the default has %d — using the default (reset the prompt in Settings to pick up the new sections)", id, got, want)
		}
		p.lastPromptNote = prompts.PlaceholderNote(got, want)
		tmpl, version = prompts.DefaultForRole(id, role), 0
	}
	return prompts.WithRoleInstruction(role, tmpl), version
}

// --- helpers: caches ---

func (p *Pipeline) loadCaches() {
	channelNames := make(map[string]string)
	userNames := make(map[string]string)

	users, err := p.db.GetUsers(db.UserFilter{})
	if err != nil {
		p.logger.Printf("warning: failed to load user names: %v", err)
	} else {
		for _, u := range users {
			name := u.DisplayName
			if name == "" {
				name = u.Name
			}
			userNames[u.ID] = name
		}
	}

	channels, err := p.db.GetChannels(db.ChannelFilter{})
	if err != nil {
		p.logger.Printf("warning: failed to load channel names: %v", err)
	} else {
		for _, ch := range channels {
			name := ch.Name
			if name == "" && ch.DMUserID.Valid && ch.DMUserID.String != "" {
				if uname, ok := userNames[ch.DMUserID.String]; ok {
					name = "DM: " + uname
				}
			}
			if name == "" {
				name = ch.ID
			}
			channelNames[ch.ID] = name
		}
	}

	p.cacheMu.Lock()
	p.channelNames = channelNames
	p.userNames = userNames
	p.cacheMu.Unlock()
}

// scoreChannel computes a relevance score for a channel.
// score == 0 means no signal that this channel is relevant to the user — skip it.
//
// Scoring (all additive):
//
//	+3: channel has existing tracks (must process for updates)
//	+2: user @mentioned in key_messages or situations
//	+2: channel is starred by user
//	+1: reports/peers in topic participants/situations
//	+1: channel contains action_items (likely actionable)
func scoreChannel(channelID string, topics []db.DigestTopic, userID string,
	existingTrackChannels, starredChannels, relatedUsers map[string]bool) int {
	score := 0

	if existingTrackChannels[channelID] {
		score += 3
	}
	if starredChannels[channelID] {
		score += 2
	}

	// userID (the owner's id, db.ResolveOwner) is namespaced ("1:U123"), but topic text is
	// model-authored and today contains no mention markup at all — so this keeps
	// the mention check correct rather than making the dormant signal fire.
	mentionTag := watchtowerslack.MentionTag(userID)
	for _, t := range topics {
		// Check @mention in key_messages and situations.
		if strings.Contains(t.KeyMessages, mentionTag) || strings.Contains(t.Situations, mentionTag) {
			score += 2
			break
		}
	}

	if len(relatedUsers) > 0 {
		for _, t := range topics {
			found := false
			for uid := range relatedUsers {
				if strings.Contains(t.Situations, uid) || strings.Contains(t.KeyMessages, uid) {
					score += 1
					found = true
					break
				}
			}
			if found {
				break
			}
		}
	}

	for _, t := range topics {
		if t.ActionItems != "" && t.ActionItems != "[]" {
			score += 1
			break
		}
	}

	return score
}

func (p *Pipeline) channelName(id string) string {
	p.cacheMu.RLock()
	name, ok := p.channelNames[id]
	p.cacheMu.RUnlock()
	if ok {
		return sanitize(name)
	}
	return id
}

func (p *Pipeline) userName(id string) string {
	p.cacheMu.RLock()
	name, ok := p.userNames[id]
	p.cacheMu.RUnlock()
	if ok {
		return sanitize(name)
	}
	return id
}

func (p *Pipeline) progress(done, total int, status string) {
	if p.OnProgress != nil {
		p.OnProgress(done, total, status)
	}
}

func (p *Pipeline) languageInstruction() string {
	return prompts.Directive(p.cfg.Digest.Language)
}

// --- helpers: fingerprint & dedup ---

// textSimilarityThreshold is the minimum Jaccard similarity for text-based dedup.
// Calibrated on production data: duplicates score 0.22-0.46, unrelated 0.00-0.04.
const textSimilarityThreshold = 0.30

// reWordTokenizer splits text into word tokens for similarity comparison.
var reWordTokenizer = regexp.MustCompile(`[\p{L}\d]{3,}`)

// tokenizeText extracts pseudo-stemmed word tokens from text for similarity comparison.
// Words are lowercased and truncated to 5 runes to handle Russian morphology
// (e.g., "инциденту", "инцидента", "инцидент" all become "инцид").
func tokenizeText(texts ...string) map[string]struct{} {
	tokens := make(map[string]struct{})
	for _, text := range texts {
		for _, word := range reWordTokenizer.FindAllString(strings.ToLower(text), -1) {
			runes := []rune(word)
			if len(runes) > 5 {
				word = string(runes[:5])
			}
			tokens[word] = struct{}{}
		}
	}
	return tokens
}

// jaccardSimilarity computes Jaccard similarity between two token sets.
func jaccardSimilarity(a, b map[string]struct{}) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	intersection := 0
	for k := range a {
		if _, ok := b[k]; ok {
			intersection++
		}
	}
	union := len(a) + len(b) - intersection
	if union == 0 {
		return 0
	}
	return float64(intersection) / float64(union)
}

// customSimilarityThreshold is intentionally below textSimilarityThreshold so
// custom tracks (which the operator explicitly created) claim borderline
// matches before the auto splitter can spawn a near-duplicate.
const customSimilarityThreshold = 0.22

// matchCustomTrack returns the id of a custom track this item should fold into,
// or 0. Fingerprint match wins; else best Jaccard over custom tracks >= 0.22.
func (p *Pipeline) matchCustomTrack(userID string, fp []string, text, context string) int {
	if len(fp) > 0 {
		if matches, err := p.db.FindTracksByFingerprint(userID, fp); err == nil {
			for _, m := range matches {
				if m.Origin == "custom" {
					return m.ID
				}
			}
		}
	}
	p.cacheMu.RLock()
	all := p.allActiveTracksRef
	p.cacheMu.RUnlock()
	newTokens := tokenizeText(text, context)
	if len(newTokens) == 0 {
		return 0
	}
	bestID, bestScore := 0, 0.0
	for _, t := range all {
		if t.Origin != "custom" || t.AssigneeUserID != userID {
			continue
		}
		score := jaccardSimilarity(newTokens, tokenizeText(t.Text, t.Context))
		if score > bestScore {
			bestScore, bestID = score, t.ID
		}
	}
	if bestScore >= customSimilarityThreshold {
		return bestID
	}
	return 0
}

// findSimilarTrack finds the most similar existing active track by text content.
// Returns the track ID and similarity score, or (0, 0) if none above threshold.
func (p *Pipeline) findSimilarTrack(userID, text, context string) (int, float64) {
	p.cacheMu.RLock()
	allTracks := p.allActiveTracksRef
	p.cacheMu.RUnlock()

	if len(allTracks) == 0 {
		return 0, 0
	}

	newTokens := tokenizeText(text, context)
	if len(newTokens) == 0 {
		return 0, 0
	}

	bestID := 0
	bestScore := 0.0
	for _, t := range allTracks {
		if t.AssigneeUserID != userID {
			continue
		}
		existTokens := tokenizeText(t.Text, t.Context)
		score := jaccardSimilarity(newTokens, existTokens)
		if score > bestScore {
			bestScore = score
			bestID = t.ID
		}
	}

	if bestScore >= textSimilarityThreshold {
		return bestID, bestScore
	}
	return 0, 0
}

var (
	reUserID  = regexp.MustCompile(`\bU[A-Z0-9]{8,}\b`)
	reIP      = regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`)
	reCVE     = regexp.MustCompile(`(?i)\bCVE-\d{4}-\d+\b`)
	reMR      = regexp.MustCompile(`!(\d{4,})\b`)
	reSlackTS = regexp.MustCompile(`\b\d{10}\.\d{6}\b`)
)

// ticketKeys returns the Jira issue keys in text (the shared jirakey
// pattern, case-insensitive) whose project is one in projects — the synced
// Jira project keys. A fingerprint merges tracks, so a key-shaped token that
// is not a ticket ("UTF-8", "GPT-5", "Q3-2026") must never count; with no
// Jira synced there are no ticket keys at all.
func ticketKeys(text string, projects map[string]bool) []string {
	if len(projects) == 0 {
		return nil
	}
	var keys []string
	for _, m := range jirakey.KeyRegexp.FindAllString(strings.ToUpper(text), -1) {
		if projects[m[:strings.LastIndexByte(m, '-')]] {
			keys = append(keys, m)
		}
	}
	return keys
}

func extractFingerprint(text, ctx string, ticketProjects map[string]bool) []string {
	combined := text + " " + ctx
	seen := make(map[string]struct{})
	var result []string

	add := func(s string) {
		upper := strings.ToUpper(s)
		if _, ok := seen[upper]; !ok {
			seen[upper] = struct{}{}
			result = append(result, upper)
		}
	}

	for _, m := range ticketKeys(combined, ticketProjects) {
		add(m)
	}
	for _, m := range reCVE.FindAllString(combined, -1) {
		add(m)
	}
	for _, m := range reMR.FindAllString(combined, -1) {
		add("MR" + m[1:])
	}
	for _, m := range reUserID.FindAllString(combined, -1) {
		add(m)
	}
	for _, m := range reIP.FindAllString(combined, -1) {
		if !reSlackTS.MatchString(m) {
			add(m)
		}
	}

	sort.Strings(result)
	return result
}

func fingerprintJSON(fp []string) string {
	if len(fp) == 0 {
		return "[]"
	}
	data, err := json.Marshal(fp)
	if err != nil {
		return "[]"
	}
	return string(data)
}

func shouldDropTrack(ownership, priority, category, blocking string) bool {
	if ownership == "watching" && priority == "low" {
		return true
	}
	if ownership == "watching" && priority == "medium" {
		if (category == "follow_up" || category == "discussion") && blocking == "" {
			return true
		}
	}
	return false
}

// --- helpers: JSON & text ---

func jsonOrEmpty(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return "[]"
	}
	if !json.Valid(raw) {
		return "[]"
	}
	return string(raw)
}

// filterValidSourceRefs removes source_refs entries with empty or invalid ts.
func filterValidSourceRefs(raw string) string {
	if raw == "[]" || raw == "" {
		return "[]"
	}
	var refs []struct {
		TS        string `json:"ts"`
		ChannelID string `json:"channel_id,omitempty"`
		ThreadTS  string `json:"thread_ts,omitempty"`
		Author    string `json:"author,omitempty"`
		Text      string `json:"text,omitempty"`
	}
	if err := json.Unmarshal([]byte(raw), &refs); err != nil {
		return "[]"
	}
	filtered := refs[:0]
	for _, r := range refs {
		if reSlackTSExact.MatchString(r.TS) {
			filtered = append(filtered, r)
		}
	}
	if len(filtered) == 0 {
		return "[]"
	}
	data, _ := json.Marshal(filtered)
	return string(data)
}

func jsonStringArray(arr []string) string {
	if len(arr) == 0 {
		return "[]"
	}
	data, _ := json.Marshal(arr)
	return string(data)
}

func truncate(s string, maxLen int) string {
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen]) + "..."
}

func sanitize(text string) string {
	text = strings.ReplaceAll(text, "\n", " ")
	text = strings.ReplaceAll(text, "\r", " ")
	text = strings.ReplaceAll(text, "```", "` ` `")
	text = strings.ReplaceAll(text, "===", "= = =")
	text = strings.ReplaceAll(text, "---", "- - -")
	return text
}

func cleanJSON(raw string) string {
	cleaned := raw
	if _, after, ok := strings.Cut(raw, "```json"); ok {
		cleaned = after
		if end := strings.Index(cleaned, "```"); end >= 0 {
			cleaned = cleaned[:end]
		}
	} else if _, after, ok := strings.Cut(raw, "```"); ok {
		cleaned = after
		if end := strings.Index(cleaned, "```"); end >= 0 {
			cleaned = cleaned[:end]
		}
	}

	cleaned = strings.TrimSpace(cleaned)
	if start := strings.Index(cleaned, "{"); start >= 0 {
		if end := strings.LastIndex(cleaned, "}"); end > start {
			cleaned = cleaned[start : end+1]
		}
	}
	return cleaned
}

func parseResult(raw string) (*aiResult, error) {
	cleaned := cleanJSON(raw)
	var result aiResult
	if err := json.Unmarshal([]byte(cleaned), &result); err != nil {
		return nil, fmt.Errorf("parsing tracks JSON: %w (%s)", err, logredact.Body([]byte(raw)))
	}
	return &result, nil
}

func validatePriority(p string) string {
	switch p {
	case "high", "medium", "low":
		return p
	default:
		return "medium"
	}
}
