// Package guide provides the People Card pipeline — a unified REDUCE phase that
// synthesizes people_signals from channel digests into per-user cards combining
// analysis and coaching advice.
package guide

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"strings"
	"sync/atomic"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/logredact"
	"watchtower/internal/prompts"
	"watchtower/internal/providers"
	watchtowerslack "watchtower/internal/slack"
	"watchtower/internal/textutil"
)

const (
	DefaultWindowDays     = 7
	DefaultMinMessages    = 3
	DefaultBatchUsers     = 10
	DefaultFullBatchUsers = 5 // smaller batches for full-data users (more context per user)
)

// PeopleCardResult is the AI output for a unified people card. It has no red
// flags (#1769, A12): a red_flags key in an old model reply is ignored.
type PeopleCardResult struct {
	Summary            string   `json:"summary"`
	CommunicationStyle string   `json:"communication_style"`
	DecisionRole       string   `json:"decision_role"`
	Highlights         []string `json:"highlights"`
	Accomplishments    []string `json:"accomplishments"`
	CommunicationGuide string   `json:"communication_guide"`
	DecisionStyle      string   `json:"decision_style"`
	Tactics            []string `json:"tactics"`
}

// TeamSummaryResult is the AI output for team-level summary. It has no
// attention list (#1769, A12): the stored attention column stays '[]'.
type TeamSummaryResult struct {
	Summary string   `json:"summary"`
	Tips    []string `json:"tips"`
}

// BatchCardResult is the AI output for a single user within a batch response.
type BatchCardResult struct {
	UserID             string   `json:"user_id"`
	Summary            string   `json:"summary"`
	CommunicationStyle string   `json:"communication_style"`
	DecisionRole       string   `json:"decision_role"`
	Highlights         []string `json:"highlights"`
	Accomplishments    []string `json:"accomplishments"`
	CommunicationGuide string   `json:"communication_guide"`
	DecisionStyle      string   `json:"decision_style"`
	Tactics            []string `json:"tactics"`
}

// batchUserEntry holds the data needed to include a user in a batch AI call.
type batchUserEntry struct {
	stats      db.UserStats
	situations []db.ChannelSituations
	sitCount   int
}

// RunOutcome says how the most recent RunForWindow ended, so the daemon can
// tell a run that had nothing to work on from one that covered the window.
type RunOutcome int

const (
	OutcomeGenerated RunOutcome = iota // reached the AI stage (cards written or attempted)
	OutcomeCovered                     // every active user already has a card for the window
	OutcomeNoData                      // no active users with enough messages, or no situations yet
	OutcomeDeferred                    // provider wait; required cards remain unfinished
	OutcomeNoOwner                     // no Slack account has a known owner: no cards, never everyone (A13)
)

// ProgressFunc is called during generation to report progress.
type ProgressFunc func(completed, totalUsers int, status string)

// Pipeline generates and stores unified people cards.
type Pipeline struct {
	// DeferredSchedule enables the daemon-only pending input descriptor.
	DeferredSchedule bool
	db               *db.DB
	cfg              *config.Config
	generator        digest.Generator
	logger           *log.Logger
	promptStore      *prompts.Store

	OnProgress      ProgressFunc
	ForceRegenerate bool
	// FirstRun ends Run's window now instead of at the start of today, so a
	// fresh install's first digests (period_to = now) count the same day. The
	// daemon sets it until the first run that stamps last_people.txt.
	FirstRun bool

	// RunStartedAt is the original scheduled window claim, retained on quota retries.
	RunStartedAt time.Time

	// LastStep* fields are set before each OnProgress callback with the
	// current step's message count and time window. Read them in OnProgress.
	LastStepMessageCount    int
	LastStepPeriodFrom      time.Time
	LastStepPeriodTo        time.Time
	LastStepDurationSeconds float64
	LastStepInputTokens     int
	LastStepOutputTokens    int
	totalInputTokens        atomic.Int64
	totalOutputTokens       atomic.Int64
	totalAPITokens          atomic.Int64

	channelNames map[string]string
	userNames    map[string]string
	profile      *db.UserProfile

	lastOutcome RunOutcome
	localWait   error // LocalWait
	backfilling bool  // the run is RunBackfill's
	lastTry     bool  // see RunBackfill
	rest        *backfillRest
}

// New creates a new people card pipeline.
func New(database *db.DB, cfg *config.Config, gen digest.Generator, logger *log.Logger) *Pipeline {
	return &Pipeline{
		db:        database,
		cfg:       cfg,
		generator: gen,
		logger:    logger,
	}
}

// lightModel returns the resolved light-tier model name, used only as the
// bookkeeping label on people cards (people.batch is a light-tier source).
func (p *Pipeline) lightModel(ctx context.Context) string {
	cfg := config.RoutingSnapshot(ctx, p.cfg)
	light, _ := providers.ResolveModelsFor(cfg, cfg.AI.Provider)
	return light
}

// LastOutcome returns the outcome of the most recent Run/RunForWindow;
// OutcomeGenerated before any run.
func (p *Pipeline) LastOutcome() RunOutcome {
	return p.lastOutcome
}

// LocalWait is why the last Run left out people the batch call had no card
// for: their own call has to wait for the local model. Nil when it left out
// none, when no card was made because the batch call itself failed, or when the
// run ended with another error (Run's error then says that). For the owner's
// command: the cards that were made stay.
func (p *Pipeline) LocalWait() error { return p.localWait }

// SetPromptStore sets an optional prompt store for loading customized prompts.
func (p *Pipeline) SetPromptStore(store *prompts.Store) {
	p.promptStore = store
}

// AccumulatedUsage returns the total token usage accumulated across all Generate calls.
func (p *Pipeline) AccumulatedUsage() (int, int, float64, int) {
	return int(p.totalInputTokens.Load()), int(p.totalOutputTokens.Load()), 0, int(p.totalAPITokens.Load())
}

// Run executes the people card pipeline for the current 7-day window. Every
// caller now enforces the Digest.Enabled data dependency itself before
// reaching here — the daemon's phasePeopleCards compound-gates on it
// (people cards read people_signals produced by digests), and both CLI
// entry points (cmd/people.go, cmd/sync.go's runPostSyncPipelines) force or
// require it true beforehand — so this used to be a second, redundant
// line of defense; removed because it silently produced an empty
// pipeline_runs row on every throttled cycle when reached with the daemon's
// old People.Enabled-only gate (Digest off, People on).
func (p *Pipeline) Run(ctx context.Context) (int, error) {
	p.localWait = nil
	// Reset accumulated usage from previous run (pipeline is reused across daemon cycles).
	p.totalInputTokens.Store(0)
	p.totalOutputTokens.Store(0)
	p.totalAPITokens.Store(0)

	if p.keepsWaiting(ctx) {
		if people, err := p.todaysWaiting(); err != nil {
			return 0, err
		} else if len(people) > 0 {
			return p.runWaiting(ctx, people)
		}
	}

	p.lastOutcome = OutcomeGenerated
	if err := p.Preflight(ctx); err != nil {
		if digest.ProviderDeferred(err) {
			p.lastOutcome = OutcomeDeferred
		}
		return 0, err
	}
	return p.runScheduledWindow(ctx)
}

// currentWindow is Run's window: the DefaultWindowDays days ending at the
// start of today, or ending now on a FirstRun.
func (p *Pipeline) currentWindow() (from, to float64) {
	now := time.Now()
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	from = float64(dayStart.AddDate(0, 0, -DefaultWindowDays).Unix())
	if p.FirstRun {
		return from, float64(now.Unix())
	}
	return from, float64(dayStart.Unix())
}

// HasData reports whether Run would find anything to work on: active users
// with enough messages and, unless ForceRegenerate, situations from digests —
// the negation of RunForWindow's OutcomeNoData. The daemon checks it before
// opening a tracked run, so a workspace without data yet writes no empty
// pipeline_runs row every cycle.
func (p *Pipeline) HasData(contexts ...context.Context) (bool, error) {
	from, to, _, err := p.scheduledWindow(false, contexts...)
	if err != nil {
		return false, err
	}
	if !p.ForceRegenerate {
		sits, err := p.db.GetSituationsForWindow(from, to)
		if err != nil {
			return false, fmt.Errorf("checking situations: %w", err)
		}
		if len(sits) == 0 {
			return false, nil
		}
	}
	stats, _, err := p.cardStats(from, to)
	if err != nil {
		return false, err
	}
	return len(stats) > 0, nil
}

// PrunePreUpgradeCards runs the one-time pass deleting stored people cards
// of non-partners (db.PrunePreUpgradePeopleCards, A13) and logs what it
// removed. Every people entry point (the daemon, `people generate`, `sync`)
// calls it before generating; it is a no-op once done.
func PrunePreUpgradeCards(ctx context.Context, database *db.DB, logger *log.Logger) (done bool, err error) {
	n, done, err := database.PrunePreUpgradePeopleCards(ctx)
	if n > 0 {
		logger.Printf("people: removed %d card(s) of people not worked with directly", n)
	}
	if err != nil {
		return false, fmt.Errorf("pruning people cards of non-partners: %w", err)
	}
	return done, nil
}

// cardStats is who may get a card in [from, to): the users the owner works
// with directly (db.ComputeAllUserStats over SlackOwnersByAccount), minus the
// people the owner stopped cards for. owners is SlackOwnersByAccount; empty
// means no Slack account has a known owner, so nobody gets a card (spec
// 2026-11-17 §5.3, A13, A14).
func (p *Pipeline) cardStats(from, to float64) (stats []db.UserStats, owners map[int64]string, err error) {
	owners, err = p.db.SlackOwnersByAccount()
	if err != nil || len(owners) == 0 {
		return nil, owners, err
	}
	stats, err = p.db.ComputeAllUserStats(from, to, DefaultMinMessages, owners)
	if err != nil {
		return nil, owners, fmt.Errorf("computing user stats: %w", err)
	}
	excluded, err := p.db.PeopleExclusions()
	if err != nil {
		return nil, owners, err
	}
	if len(excluded) == 0 {
		return stats, owners, nil
	}
	return withoutCovered(stats, excluded), owners, nil
}

// OwnerKnown reports whether some Slack account has a known owner; without
// one the pipeline makes no cards (the daemon logs why).
func (p *Pipeline) OwnerKnown() (bool, error) {
	owners, err := p.db.SlackOwnersByAccount()
	return len(owners) > 0, err
}

// classifyUsers splits users into full-data (individual AI) and low-data
// (batched AI) by their situations and message count.
func classifyUsers(todo []db.UserStats, allSituations map[string][]db.ChannelSituations) ([]db.UserStats, []batchUserEntry) {
	var fullDataUsers []db.UserStats
	var batchEntries []batchUserEntry
	for _, stats := range todo {
		userSits := allSituations[stats.UserID]
		sitCount := 0
		for _, cs := range userSits {
			sitCount += len(cs.Situations)
		}
		if sitCount >= MinSituations || stats.MessageCount >= MinSituationMessages {
			fullDataUsers = append(fullDataUsers, stats)
		} else {
			batchEntries = append(batchEntries, batchUserEntry{stats: stats, situations: userSits, sitCount: sitCount})
		}
	}
	return fullDataUsers, batchEntries
}

// windowWork reads what a window's run needs: who still needs a card, the
// situations and the number of active users. A true fourth result ends the
// run here with its outcome set (no owner, no data, everyone covered).
func (p *Pipeline) windowWork(from, to float64) ([]db.UserStats, map[string][]db.ChannelSituations, int, bool, error) {
	var covered map[string]bool
	if !p.ForceRegenerate {
		t1 := time.Now()
		var err error
		covered, err = p.coveredUsers(from, to)
		if err != nil {
			return nil, nil, 0, false, err
		}
		if p.backfilling && p.rest != nil {
			maps.Copy(covered, p.rest.tried)
		}
		p.logger.Printf("people: GetPeopleCardsForWindow took %s (%d users already covered)", time.Since(t1).Round(time.Millisecond), len(covered))
	}

	p.progress(0, 0, "Computing user statistics...")

	t1 := time.Now()
	allStats, owners, err := p.cardStats(from, to)
	p.logger.Printf("people: ComputeAllUserStats took %s (%d users)", time.Since(t1).Round(time.Millisecond), len(allStats))
	if err != nil {
		return nil, nil, 0, false, err
	}
	if len(owners) == 0 {
		p.progress(0, 0, "No owner identity: connect Slack to make people cards")
		p.logger.Println("people: no owner identity (no Slack account with a known user); no cards")
		p.lastOutcome = OutcomeNoOwner
		return nil, nil, 0, true, nil
	}
	if len(allStats) == 0 {
		p.progress(0, 0, "No active users with enough messages")
		p.logger.Println("people: no active users with enough messages")
		p.lastOutcome = OutcomeNoData
		return nil, nil, 0, true, nil
	}
	// todo is who still needs a card.
	todo := allStats
	if len(covered) > 0 {
		todo = withoutCovered(allStats, covered)
		if len(todo) == 0 {
			p.logger.Printf("people: window already has AI cards for all %d users, skipping", len(covered))
			p.lastOutcome = OutcomeCovered
			return nil, nil, 0, true, nil
		}
		p.logger.Printf("people: %d user(s) still need a card for this window", len(todo))
	}

	// Load all situations for v2 pipeline
	t1 = time.Now()
	allSituations, err := p.db.GetSituationsForWindow(from, to)
	p.logger.Printf("people: GetSituationsForWindow took %s (%d users with situations)", time.Since(t1).Round(time.Millisecond), len(allSituations))
	if err != nil {
		// The daemon's run must fail here: read as "no situations" it would
		// be a no-data outcome — no attempt, a "done" row, retried forever.
		if !p.ForceRegenerate {
			return nil, nil, 0, false, fmt.Errorf("loading situations: %w", err)
		}
		p.logger.Printf("people: warning: failed to load situations (forced run continues): %v", err)
		allSituations = make(map[string][]db.ChannelSituations)
	}

	// In automatic mode (daemon), skip if no situations exist yet (e.g. first
	// run before digests generated). Without situations all cards would be
	// insufficient_data — wasteful. CLI with ForceRegenerate still runs.
	if !p.ForceRegenerate && len(allSituations) == 0 {
		p.progress(0, 0, "No situations from digests yet, skipping people cards")
		p.logger.Println("people: no situations available, skipping (run digests first)")
		p.lastOutcome = OutcomeNoData
		return nil, nil, 0, true, nil
	}

	return todo, allSituations, len(allStats), false, nil
}

// RunForWindow executes the people card pipeline for a specific time window.
func (p *Pipeline) RunForWindow(ctx context.Context, from, to float64) (int, error) {
	p.lastOutcome = OutcomeGenerated
	if err := p.Preflight(ctx); err != nil {
		if digest.ProviderDeferred(err) {
			p.lastOutcome = OutcomeDeferred
		}
		return 0, err
	}
	t0 := time.Now()
	p.loadCaches()
	p.logger.Printf("people: loadCaches took %s", time.Since(t0).Round(time.Millisecond))

	todo, allSituations, nStats, stop, err := p.windowWork(from, to)
	if err != nil {
		return 0, err
	}
	if stop {
		p.keepWaiting(ctx, nil, nil, from, to)
		return 0, nil
	}

	p.logger.Printf("people: %d users, %d users with situations", nStats, len(allSituations))

	totalUsers := len(todo)

	fullDataUsers, batchEntries := classifyUsers(todo, allSituations)

	p.logger.Printf("people: %d full-data users, %d low-data users (batch)", len(fullDataUsers), len(batchEntries))

	p.progress(0, totalUsers, fmt.Sprintf("Generating people cards for %d users (%d low-data batch, %d full-data batch)...", totalUsers, len(batchEntries), len(fullDataUsers)))
	p.logger.Printf("people: generating cards for %d users (low-data: %d in batches of %d, full-data: %d in batches of %d)",
		totalUsers, len(batchEntries), DefaultBatchUsers, len(fullDataUsers), DefaultFullBatchUsers)

	var completed atomic.Int32
	// aiCards counts cards the AI actually produced, aiFailures the users whose
	// card fell back (batch error, user missing from the reply, store error) —
	// so a run in which the AI produced nothing is not reported as a success.
	var aiCards, aiFailures int
	// skipped counts people who get no card in this run (excluded mid-run, or
	// see localWaits): not a failure, and not counted as completed.
	var skipped int
	skipFor := func(userID, reason string) {
		skipped++
		// A skip is no step: the previous card's metrics must not be
		// recorded for it by an OnProgress consumer.
		p.clearLastStep()
		p.progress(int(completed.Load())+skipped, totalUsers, fmt.Sprintf("@%s skipped (%s)", p.userName(userID), reason))
	}
	skip := func(userID string) { skipFor(userID, "excluded") }
	var materialErr error
	waits := localWaits{skip: skipFor}

	// Phase 1: Batch processing for low-data users (fast, cheap).
	if len(batchEntries) > 0 {
		batches := groupUsersIntoBatches(batchEntries, DefaultBatchUsers)
		for _, batch := range batches {
			if ctx.Err() != nil {
				break
			}
			stepStart := time.Now()
			results, usage, pv, err := p.generateBatchCards(ctx, batch, from, to)
			batchDuration := time.Since(stepStart).Seconds()

			if err != nil {
				if deferred := p.deferredCardError(err, materialErr, aiFailures, true); deferred != nil {
					return int(completed.Load()), deferred
				}
				// Fallback: create insufficient_data cards for the whole batch.
				p.logger.Printf("people: batch error, falling back to insufficient_data: %v", err)
				batchFailed := false
				for _, entry := range batch {
					ferr := p.createInsufficientCard(entry.stats, from, to)
					if errors.Is(ferr, errCardSkipped) {
						skip(entry.stats.UserID)
						continue
					}
					aiFailures++
					if !batchFailed {
						batchFailed = true
						materialErr = errors.Join(materialErr, err)
					}
					if ferr != nil {
						materialErr = errors.Join(materialErr, ferr)
						p.logger.Printf("people: fallback card error for %s: %v", entry.stats.UserID, ferr)
					}
					newVal := int(completed.Add(1))
					p.progress(newVal+skipped, totalUsers, fmt.Sprintf("@%s done (insufficient)", p.userName(entry.stats.UserID)))
				}
				continue
			}

			lookup := newBatchResultLookup(batch, results)

			// Distribute tokens evenly across batch users for progress reporting.
			inTokPer, outTokPer := batchUsagePerUser(usage, len(batch))

			for _, entry := range batch {
				result, ok := lookup(entry.stats.UserID)
				var serr error
				if ok {
					serr = p.storeBatchCard(ctx, entry.stats, result, from, to, pv, inTokPer, outTokPer)
				} else {
					// AI didn't return this user — fallback to insufficient_data.
					serr = p.createInsufficientCard(entry.stats, from, to)
				}
				if errors.Is(serr, errCardSkipped) {
					skip(entry.stats.UserID)
					continue
				}
				if !ok {
					aiFailures++
					materialErr = errors.Join(materialErr, errOmitted)
					if serr != nil {
						materialErr = errors.Join(materialErr, serr)
						p.logger.Printf("people: batch missing user %s, fallback error: %v", entry.stats.UserID, serr)
					}
				} else if serr != nil {
					aiFailures++
					materialErr = errors.Join(materialErr, serr)
					p.logger.Printf("people: store batch card error for %s: %v", entry.stats.UserID, serr)
				} else {
					aiCards++
				}

				// Synthetic per-user progress callback.
				p.LastStepMessageCount = entry.stats.MessageCount
				p.LastStepPeriodFrom = time.Unix(int64(from), 0)
				p.LastStepPeriodTo = time.Unix(int64(to), 0)
				p.LastStepDurationSeconds = batchDuration / float64(len(batch))
				p.LastStepInputTokens = inTokPer
				p.LastStepOutputTokens = outTokPer

				newVal := int(completed.Add(1))
				p.progress(newVal+skipped, totalUsers, fmt.Sprintf("@%s done (batch)", p.userName(entry.stats.UserID)))
			}
		}
	}

	// Phase 2: Batch processing for full-data users (previously individual AI calls).
	if len(fullDataUsers) > 0 {
		// Convert full-data users to batch entries.
		var fullBatchEntries []batchUserEntry
		for _, stats := range fullDataUsers {
			userSits := allSituations[stats.UserID]
			sitCount := 0
			for _, cs := range userSits {
				sitCount += len(cs.Situations)
			}
			fullBatchEntries = append(fullBatchEntries, batchUserEntry{
				stats:      stats,
				situations: userSits,
				sitCount:   sitCount,
			})
		}

		batches := groupUsersIntoBatches(fullBatchEntries, DefaultFullBatchUsers)
		p.logger.Printf("people: processing %d full-data users in %d batches", len(fullDataUsers), len(batches))

		for _, batch := range batches {
			if ctx.Err() != nil {
				break
			}
			stepStart := time.Now()
			results, usage, pv, err := p.generateBatchCards(ctx, batch, from, to)
			batchDuration := time.Since(stepStart).Seconds()

			if err != nil {
				if deferred := p.deferredCardError(err, materialErr, aiFailures, true); deferred != nil {
					return int(completed.Load()), deferred
				}
				if p.routedCallUnavailable(ctx, err) {
					return int(completed.Load()), errors.Join(err, materialErr)
				}
				// Fallback: try individual processing for this batch.
				p.logger.Printf("people: full-data batch error, falling back to individual: %v", err)
				for _, entry := range batch {
					if ferr := p.ownCard(ctx, &waits, entry, from, to); errors.Is(ferr, errCardSkipped) {
						skip(entry.stats.UserID)
						continue
					} else if waits.add(entry.stats.UserID, ferr, err) {
						continue
					} else if ferr != nil {
						if deferred := p.deferredCardError(ferr, materialErr, aiFailures, false); deferred != nil {
							return int(completed.Load()), deferred
						}
						aiFailures++
						materialErr = errors.Join(materialErr, ferr)
						p.logger.Printf("people: individual fallback error for %s: %v", entry.stats.UserID, ferr)
					} else {
						aiCards++
					}
					newVal := int(completed.Add(1))
					p.progress(newVal+skipped, totalUsers, fmt.Sprintf("@%s done (fallback)", p.userName(entry.stats.UserID)))
				}
				continue
			}

			lookup := newBatchResultLookup(batch, results)

			inTokPer, outTokPer := batchUsagePerUser(usage, len(batch))

			for _, entry := range batch {
				result, ok := lookup(entry.stats.UserID)
				var serr error
				if ok {
					serr = p.storeBatchCard(ctx, entry.stats, result, from, to, pv, inTokPer, outTokPer)
				} else {
					// AI didn't return this user — fallback to individual.
					serr = p.ownCard(ctx, &waits, entry, from, to)
				}
				if errors.Is(serr, errCardSkipped) {
					skip(entry.stats.UserID)
					continue
				}
				if !ok {
					if waits.add(entry.stats.UserID, serr, errOmitted) {
						continue
					}
					if ferr := serr; ferr != nil {
						if deferred := p.deferredCardError(ferr, materialErr, aiFailures, false); deferred != nil {
							return int(completed.Load()), deferred
						}
						aiFailures++
						materialErr = errors.Join(materialErr, ferr)
						p.logger.Printf("people: batch missing user %s, fallback error: %v", entry.stats.UserID, ferr)
					} else {
						aiCards++
					}
				} else if serr != nil {
					aiFailures++
					materialErr = errors.Join(materialErr, serr)
					p.logger.Printf("people: store batch card error for %s: %v", entry.stats.UserID, serr)
				} else {
					aiCards++
				}

				p.LastStepMessageCount = entry.stats.MessageCount
				p.LastStepPeriodFrom = time.Unix(int64(from), 0)
				p.LastStepPeriodTo = time.Unix(int64(to), 0)
				p.LastStepDurationSeconds = batchDuration / float64(len(batch))
				p.LastStepInputTokens = inTokPer
				p.LastStepOutputTokens = outTokPer

				newVal := int(completed.Add(1))
				p.progress(newVal+skipped, totalUsers, fmt.Sprintf("@%s done (batch)", p.userName(entry.stats.UserID)))
			}
		}
	}

	total := int(completed.Load())
	// A shutdown leaves the window unfinished: report it, so the daemon does
	// not stamp the window as done (the next run picks up the users still
	// without a card). Not an AI failure.
	if err := ctx.Err(); err != nil {
		return total, fmt.Errorf("people cards interrupted after %d of %d user(s): %w", total, totalUsers, err)
	}
	if err := p.settleLocalWaits(ctx, waits, aiCards, aiFailures, from, to); err != nil {
		return total, err
	}
	if err := noAICardError(aiCards, aiFailures, materialErr); err != nil {
		return total, err
	}
	if excluded := skipped - len(waits.people); excluded > 0 {
		p.logger.Printf("people: %d user(s) excluded during the run; no card", excluded)
	}
	if total == 0 && skipped > 0 {
		// Everyone left was excluded meanwhile: nothing was made, so the run
		// is not a success to stamp; the next run finds no one to do.
		p.progress(skipped, totalUsers, "No cards: everyone left was excluded")
		p.lastOutcome = OutcomeNoData
		return 0, nil
	}
	p.progress(total+skipped, totalUsers, fmt.Sprintf("Complete: %d people cards generated", total))
	p.logger.Printf("people: completed %d user cards (%d from AI, %d fell back)", total, aiCards, aiFailures)

	if total > 0 {
		p.progress(total+skipped, totalUsers, "Generating team summary...")
		if err := p.generateTeamSummary(ctx, from, to); err != nil {
			p.logger.Printf("people: team summary error: %v", err)
		}
	}

	if waits.wait != nil {
		return total, waits.wait // the cards that were made stay
	}
	return total, nil
}

// noAICardError fails a run in which the AI made no card and every person fell
// back.
func noAICardError(aiCards, aiFailures int, materialErr error) error {
	if aiCards > 0 || aiFailures == 0 {
		return nil
	}
	var item *localonly.ItemError
	if errors.As(materialErr, &item) { // the caller counts what the local model failed at
		return fmt.Errorf("no people card produced by AI: all %d user(s) fell back: %w", aiFailures, item)
	}
	return fmt.Errorf("no people card produced by AI: all %d user(s) fell back", aiFailures)
}

// errOmitted: the batch reply left a person out.
var errOmitted = errors.New("people batch omitted a required user")

// localWaits collects the people of one run whose own call has to wait for the
// local model: no card, not even a fallback one, and the run goes on.
type localWaits struct {
	skip       func(userID, reason string) // reports a person left without a card
	people     []string
	wait       *localonly.Waiting // the first one's
	batchErr   error              // why the first of them needed that call
	allOmitted bool               // no batch call failed for any of them
}

// ownCard makes the person's card with a call of their own. Once one such call
// has to wait, the next ones would too: they are not made.
func (p *Pipeline) ownCard(ctx context.Context, waits *localWaits, entry batchUserEntry, from, to float64) error {
	if waits.wait != nil {
		return waits.wait
	}
	return p.processUser(ctx, entry.stats, from, to, entry.situations)
}

// add takes the person in when err, from their own call, is a wait for the
// local model, and reports whether it was. cause is why the batch gave them no
// card.
func (w *localWaits) add(userID string, err, cause error) bool {
	var wait *localonly.Waiting
	if !errors.As(err, &wait) {
		return false
	}
	omitted := errors.Is(cause, errOmitted)
	if w.wait == nil {
		w.wait, w.batchErr, w.allOmitted = wait, cause, true
	}
	w.allOmitted = w.allOmitted && omitted
	w.people = append(w.people, userID)
	w.skip(userID, wait.Reason.Text())
	return true
}

// settleLocalWaits records who waits after a run that reached its end, and
// fails the run when it made no card. When only they are left to do, the next
// run is for them alone (waiting.go).
func (p *Pipeline) settleLocalWaits(ctx context.Context, waits localWaits, aiCards, aiFailures int, from, to float64) error {
	if len(waits.people) == 0 {
		p.keepWaiting(ctx, nil, nil, from, to)
		return nil
	}
	if aiCards > 0 || waits.allOmitted {
		p.localWait = waits.wait
	}
	p.logger.Printf("people: %d user(s) wait for the local model; no card", len(waits.people))
	if aiCards > 0 || waits.allOmitted && aiFailures == 0 {
		p.keepWaiting(ctx, waits.people, waits.wait, from, to)
	}
	if aiCards == 0 {
		// Without a card the run is a failed attempt at the batch, not a
		// wait: it would send the batch to the cloud again every cycle.
		return fmt.Errorf("no people card was made: %w", waits.batchErr)
	}
	return nil
}

// deferredCardError keeps one policy for required batch/individual work: stop
// before quality fallback or completion progress, retaining earlier material
// failures so the daemon cannot exempt a mixed failure from its attempt budget.
// Batch errors keep the batch-level diagnostic prefix used by RunForWindow.
func (p *Pipeline) deferredCardError(err, materialErr error, failed int, batch bool) error {
	if !digest.ProviderDeferred(err) {
		return nil
	}
	p.lastOutcome = OutcomeDeferred
	if failed <= 0 {
		return err
	}
	combined := errors.Join(err, materialErr, fmt.Errorf("%d cards failed", failed))
	if batch {
		return fmt.Errorf("people material failures: %w", combined)
	}
	return combined
}

// Only routed full-data batch calls skip individual quality fallback for an
// unavailable provider. Off/pinned generators retain their legacy fallback.
func (p *Pipeline) routedCallUnavailable(ctx context.Context, err error) bool {
	return digest.RoutingEnabled(p.generator, ctx) && errors.Is(err, digest.ErrAICall)
}

// batchUsagePerUser is shared by both data populations and keeps empty/nil
// usage reporting at zero without changing the number of completed users.
func batchUsagePerUser(usage *digest.Usage, users int) (int, int) {
	if usage == nil || users <= 0 {
		return 0, 0
	}
	return usage.InputTokens() / users, usage.OutputTokens() / users
}

// coveredUsers returns the users that already have an AI-produced card for the
// window. An insufficient_data card is only ever written as a fallback (the
// AI call failed or skipped the user), so it does not count as coverage and
// its user is processed again.
func (p *Pipeline) coveredUsers(from, to float64) (map[string]bool, error) {
	existing, err := p.db.GetPeopleCardsForWindow(from, to)
	if err != nil {
		return nil, fmt.Errorf("checking existing people cards: %w", err)
	}
	covered := make(map[string]bool, len(existing))
	for _, c := range existing {
		if c.Status != "insufficient_data" {
			covered[c.UserID] = true
		}
	}
	return covered, nil
}

// withoutCovered drops the users named in covered: those that already have an
// AI card for the window, or the people the owner stopped cards for.
func withoutCovered(stats []db.UserStats, covered map[string]bool) []db.UserStats {
	out := stats[:0:0]
	for _, s := range stats {
		if !covered[s.UserID] {
			out = append(out, s)
		}
	}
	return out
}

// MinSituations is the minimum number of situations required for a full AI-powered card.
// Below this threshold (AND below MinSituationMessages), a card gets insufficient_data status.
const MinSituations = 3

// MinSituationMessages is the alternative threshold: if the user has this many messages,
// generate a full card even without enough situations.
const MinSituationMessages = 10

func (p *Pipeline) processUser(ctx context.Context, stats db.UserStats, from, to float64,
	userSituations []db.ChannelSituations) error {
	// Count total situations for this user
	totalSituations := 0
	for _, cs := range userSituations {
		totalSituations += len(cs.Situations)
	}

	// Check if we have enough data for a full card
	hasEnoughData := totalSituations >= MinSituations || stats.MessageCount >= MinSituationMessages

	if !hasEnoughData {
		return p.createInsufficientCard(stats, from, to)
	}

	situationsBlock := p.formatSituations(userSituations)
	statsBlock := p.formatStats(stats)
	relCtx := p.relationshipContext(stats.UserID)
	prevCardBlock := p.formatPreviousCard(stats.UserID)
	rawMsgsBlock := p.formatRawMessages(stats.UserID, to)

	fromStr := time.Unix(int64(from), 0).Local().Format("2006-01-02")
	toStr := time.Unix(int64(to), 0).Local().Format("2006-01-02")

	tmpl, pv := p.getPrompt(prompts.PeopleReduce)
	prompt := fmt.Sprintf(tmpl,
		p.userName(stats.UserID), fromStr, toStr,
		p.formatProfileContext(),
		relCtx,
		p.languageInstruction(),
		situationsBlock,
		statsBlock,
		prevCardBlock,
		rawMsgsBlock,
	)

	// Append Jira delivery context if available.
	if jiraCtx, jerr := gatherJiraDelivery(p.db, p.cfg, stats.UserID, fromStr, toStr); jerr != nil {
		p.logger.Printf("people: jira delivery warning for %s: %v", stats.UserID, jerr)
	} else if jiraCtx != "" {
		prompt += "\n\n" + jiraCtx + jiraDeliveryInstruction
	}

	peopleSys, peopleUser := digest.SplitPromptAtData(prompt)
	raw, usage, _, err := p.generator.Generate(digest.WithSource(ctx, "people.reduce"), peopleSys, peopleUser, "")
	if err != nil {
		return fmt.Errorf("AI generation failed: %w", err)
	}

	if usage != nil {
		p.totalInputTokens.Add(int64(usage.InputTokens()))
		p.totalOutputTokens.Add(int64(usage.OutputTokens()))

		p.totalAPITokens.Add(int64(usage.TotalAPITokens()))
		p.LastStepInputTokens += usage.InputTokens()
		p.LastStepOutputTokens += usage.OutputTokens()
	}

	result, err := parsePeopleCardResult(raw)
	if err != nil {
		return fmt.Errorf("parsing result: %w", err)
	}

	highlights, _ := json.Marshal(result.Highlights)
	accomplishments, _ := json.Marshal(result.Accomplishments)
	tactics, _ := json.Marshal(result.Tactics)

	card := db.PeopleCard{
		UserID:              stats.UserID,
		PeriodFrom:          from,
		PeriodTo:            to,
		MessageCount:        stats.MessageCount,
		ChannelsActive:      stats.ChannelsActive,
		ThreadsInitiated:    stats.ThreadsInitiated,
		ThreadsReplied:      stats.ThreadsReplied,
		Summary:             result.Summary,
		CommunicationStyle:  result.CommunicationStyle,
		DecisionRole:        result.DecisionRole,
		Highlights:          string(highlights),
		Accomplishments:     string(accomplishments),
		CommunicationGuide:  result.CommunicationGuide,
		DecisionStyle:       result.DecisionStyle,
		Tactics:             string(tactics),
		RelationshipContext: relCtx,
		Status:              "active",
		Model:               "auto",
		PromptVersion:       pv,
	}
	if usage != nil {
		card.Model = usage.Model
		card.InputTokens = usage.InputTokens()
		card.OutputTokens = usage.OutputTokens()
		card.CostUSD = 0
	}

	return p.storeCard(card)
}

// errCardSkipped marks a card not written because the owner stopped cards
// for the person while this run was generating it: neither a card made nor
// a failure.
var errCardSkipped = errors.New("person excluded during the run; no card")

// storeCard writes a card. The write refuses an excluded person atomically
// (db.ErrPersonExcluded), which storeCard reports as errCardSkipped.
func (p *Pipeline) storeCard(card db.PeopleCard) error {
	withoutSurveillanceFields(&card)
	_, err := p.db.UpsertPeopleCard(card)
	if errors.Is(err, db.ErrPersonExcluded) {
		p.logger.Printf("people: %s was excluded during the run; no card", card.UserID)
		return fmt.Errorf("%s: %w", card.UserID, errCardSkipped)
	}
	return err
}

// withoutSurveillanceFields sets the card's dropped fields to their column
// defaults (#1769, A12): a card holds no active hours, volume change,
// average message length or red flags, whatever the caller filled in.
func withoutSurveillanceFields(card *db.PeopleCard) {
	card.AvgMessageLength = 0
	card.ActiveHoursJSON = "{}"
	card.VolumeChangePct = 0
	card.RedFlags = "[]"
}

// createInsufficientCard stores an insufficient_data card with stats only (no AI call).
func (p *Pipeline) createInsufficientCard(stats db.UserStats, from, to float64) error {
	card := db.PeopleCard{
		UserID:           stats.UserID,
		PeriodFrom:       from,
		PeriodTo:         to,
		MessageCount:     stats.MessageCount,
		ChannelsActive:   stats.ChannelsActive,
		ThreadsInitiated: stats.ThreadsInitiated,
		ThreadsReplied:   stats.ThreadsReplied,
		Summary:          "Insufficient data for analysis this period.",
		Highlights:       "[]",
		Accomplishments:  "[]",
		Tactics:          "[]",
		Status:           "insufficient_data",
		Model:            "auto",
	}
	return p.storeCard(card)
}

// storeBatchCard converts a BatchCardResult to a db.PeopleCard and stores it.
func (p *Pipeline) storeBatchCard(ctx context.Context, stats db.UserStats, result *BatchCardResult, from, to float64, pv, inTok, outTok int) error {
	highlights, _ := json.Marshal(result.Highlights)
	accomplishments, _ := json.Marshal(result.Accomplishments)
	tactics, _ := json.Marshal(result.Tactics)

	card := db.PeopleCard{
		UserID:             stats.UserID,
		PeriodFrom:         from,
		PeriodTo:           to,
		MessageCount:       stats.MessageCount,
		ChannelsActive:     stats.ChannelsActive,
		ThreadsInitiated:   stats.ThreadsInitiated,
		ThreadsReplied:     stats.ThreadsReplied,
		Summary:            result.Summary,
		CommunicationStyle: result.CommunicationStyle,
		DecisionRole:       result.DecisionRole,
		Highlights:         string(highlights),
		Accomplishments:    string(accomplishments),
		CommunicationGuide: result.CommunicationGuide,
		DecisionStyle:      result.DecisionStyle,
		Tactics:            string(tactics),
		Status:             "active",
		Model:              p.lightModel(ctx),
		PromptVersion:      pv,
		InputTokens:        inTok,
		OutputTokens:       outTok,
		CostUSD:            0,
	}
	return p.storeCard(card)
}

// generateBatchCards runs a single AI call for multiple low-data users.
func (p *Pipeline) generateBatchCards(ctx context.Context, entries []batchUserEntry, from, to float64) ([]BatchCardResult, *digest.Usage, int, error) {
	fromStr := time.Unix(int64(from), 0).Local().Format("2006-01-02")
	toStr := time.Unix(int64(to), 0).Local().Format("2006-01-02")

	// Build users block.
	var usersBlock strings.Builder
	for _, entry := range entries {
		userName := p.userName(entry.stats.UserID)
		fmt.Fprintf(&usersBlock, "--- @%s (user_id: %s) ---\n", userName, entry.stats.UserID)
		usersBlock.WriteString(p.formatStats(entry.stats))
		if len(entry.situations) > 0 {
			usersBlock.WriteString("Situations:\n")
			usersBlock.WriteString(p.formatSituations(entry.situations))
		} else {
			usersBlock.WriteString("Situations: (none)\n")
		}
		// Append Jira delivery context per user.
		if jiraCtx, jerr := gatherJiraDelivery(p.db, p.cfg, entry.stats.UserID, fromStr, toStr); jerr != nil {
			p.logger.Printf("people: jira delivery warning for %s: %v", entry.stats.UserID, jerr)
		} else if jiraCtx != "" {
			usersBlock.WriteString(jiraCtx)
		}
		usersBlock.WriteString("\n")
	}

	tmpl, pv := p.getPrompt(prompts.PeopleBatch)
	prompt := fmt.Sprintf(tmpl,
		fromStr, toStr,
		p.formatProfileContext(),
		p.languageInstruction(),
		p.languageInstruction(),
		usersBlock.String(),
	)

	// If any user had Jira delivery data, add the instruction.
	if strings.Contains(usersBlock.String(), "=== JIRA DELIVERY ===") {
		prompt += "\n" + jiraDeliveryInstruction
	}

	sys, user := digest.SplitPromptAtData(prompt)
	raw, usage, _, err := p.generator.Generate(digest.WithSource(ctx, "people.batch"), sys, user, "")
	if err != nil {
		return nil, nil, pv, fmt.Errorf("batch AI generation failed: %w", err)
	}

	if usage != nil {
		p.totalInputTokens.Add(int64(usage.InputTokens()))
		p.totalOutputTokens.Add(int64(usage.OutputTokens()))

		p.totalAPITokens.Add(int64(usage.TotalAPITokens()))
	}

	results, err := parseBatchCardResult(raw)
	if err != nil {
		return nil, usage, pv, fmt.Errorf("parsing batch result: %w", err)
	}
	return results, usage, pv, nil
}

// newBatchResultLookup returns a lookup from a batch user's stored
// (namespaced) id to the AI result for that user. The prompt shows
// namespaced ids but the prompt's JSON example a bare one, so the model may
// echo either: an exact match wins, then a result carrying the user's raw
// id — unless two users in the batch share that raw id (two accounts), where
// the raw form is ambiguous and never guessed at (the digest pipeline's
// batchEntryLookup rule). A user with no match falls back like before.
func newBatchResultLookup(batch []batchUserEntry, results []BatchCardResult) func(string) (*BatchCardResult, bool) {
	exact := make(map[string]*BatchCardResult, len(results))
	for i := range results {
		exact[results[i].UserID] = &results[i]
	}
	rawOwners := make(map[string]int, len(batch))
	for _, entry := range batch {
		_, rawID, _ := watchtowerslack.SplitAccountID(entry.stats.UserID)
		rawOwners[rawID]++
	}
	return func(userID string) (*BatchCardResult, bool) {
		if r, ok := exact[userID]; ok {
			return r, true
		}
		_, rawID, _ := watchtowerslack.SplitAccountID(userID)
		if rawID == userID || rawOwners[rawID] != 1 {
			return nil, false
		}
		r, ok := exact[rawID]
		return r, ok
	}
}

// groupUsersIntoBatches splits users into batches of at most maxUsers each.
func groupUsersIntoBatches(entries []batchUserEntry, maxUsers int) [][]batchUserEntry {
	if len(entries) == 0 {
		return nil
	}
	if maxUsers <= 0 {
		return [][]batchUserEntry{entries}
	}
	var batches [][]batchUserEntry
	for i := 0; i < len(entries); i += maxUsers {
		end := min(i+maxUsers, len(entries))
		batches = append(batches, entries[i:end])
	}
	return batches
}

// parseBatchCardResult parses a JSON array of BatchCardResult from AI output.
func parseBatchCardResult(raw string) ([]BatchCardResult, error) {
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

	// Find JSON array boundaries.
	if start := strings.Index(cleaned, "["); start >= 0 {
		if end := strings.LastIndex(cleaned, "]"); end > start {
			cleaned = cleaned[start : end+1]
		}
	}

	var results []BatchCardResult
	if err := json.Unmarshal([]byte(cleaned), &results); err != nil {
		return nil, fmt.Errorf("parsing batch card JSON: %w (%s)", err, logredact.Body([]byte(raw)))
	}

	// Filter out entries with missing required fields.
	var filtered []BatchCardResult
	for _, r := range results {
		if r.UserID != "" && r.Summary != "" {
			filtered = append(filtered, r)
		}
	}
	return filtered, nil
}

func (p *Pipeline) generateTeamSummary(ctx context.Context, from, to float64) error {
	cards, err := p.db.GetPeopleCardsForWindow(from, to)
	if err != nil {
		return fmt.Errorf("fetching cards for summary: %w", err)
	}
	if len(cards) == 0 {
		return nil
	}

	var sb strings.Builder
	for _, c := range cards {
		userName := p.userName(c.UserID)
		fmt.Fprintf(&sb, "=== @%s ===\n", userName)
		fmt.Fprintf(&sb, "Style: %s | Decision role: %s\n", c.CommunicationStyle, c.DecisionRole)
		fmt.Fprintf(&sb, "Summary: %s\n", sanitize(c.Summary))
		if c.Highlights != "" && c.Highlights != "[]" {
			fmt.Fprintf(&sb, "Highlights: %s\n", sanitize(c.Highlights))
		}
		fmt.Fprintln(&sb)
	}

	fromStr := time.Unix(int64(from), 0).Local().Format("2006-01-02")
	toStr := time.Unix(int64(to), 0).Local().Format("2006-01-02")
	tmpl, pv := p.getPrompt(prompts.PeopleTeam)
	prompt := fmt.Sprintf(tmpl, fromStr, toStr, p.formatProfileContext(), p.languageInstruction(), sb.String())

	teamSys, teamUser := digest.SplitPromptAtData(prompt)
	raw, usage, _, err := p.generator.Generate(digest.WithSource(ctx, "people.team"), teamSys, teamUser, "")
	if err != nil {
		return fmt.Errorf("AI generation failed: %w", err)
	}

	if usage != nil {
		p.totalInputTokens.Add(int64(usage.InputTokens()))
		p.totalOutputTokens.Add(int64(usage.OutputTokens()))

		p.totalAPITokens.Add(int64(usage.TotalAPITokens()))
		p.LastStepInputTokens += usage.InputTokens()
		p.LastStepOutputTokens += usage.OutputTokens()
	}

	result, err := parseTeamSummaryResult(raw)
	if err != nil {
		return fmt.Errorf("parsing team summary: %w", err)
	}

	tips, _ := json.Marshal(result.Tips)
	s := db.PeopleCardSummary{
		PeriodFrom:    from,
		PeriodTo:      to,
		Summary:       result.Summary,
		Attention:     "[]",
		Tips:          string(tips),
		Model:         "auto",
		PromptVersion: pv,
	}
	if usage != nil {
		s.Model = usage.Model
		s.InputTokens = usage.InputTokens()
		s.OutputTokens = usage.OutputTokens()
		s.CostUSD = 0
	}

	return p.db.UpsertPeopleCardSummary(s)
}

func (p *Pipeline) formatSituations(channelSituations []db.ChannelSituations) string {
	if len(channelSituations) == 0 {
		return "(No notable situations involving this user in the current period.)"
	}
	var sb strings.Builder
	for _, cs := range channelSituations {
		fmt.Fprintf(&sb, "#%s:\n", cs.ChannelName)
		for _, sit := range cs.Situations {
			fmt.Fprintf(&sb, "  - [%s] %s\n", sit.Type, sanitize(sit.Topic))
			if sit.Dynamic != "" {
				fmt.Fprintf(&sb, "    Dynamic: %s\n", sanitize(sit.Dynamic))
			}
			if sit.Outcome != "" {
				fmt.Fprintf(&sb, "    Outcome: %s\n", sanitize(sit.Outcome))
			}
			if len(sit.Participants) > 0 {
				var parts []string
				for _, p := range sit.Participants {
					parts = append(parts, fmt.Sprintf("%s (%s)", p.UserID, p.Role))
				}
				fmt.Fprintf(&sb, "    Participants: %s\n", strings.Join(parts, ", "))
			}
			if len(sit.Observations) > 0 {
				fmt.Fprintf(&sb, "    Observations: %s\n", strings.Join(sit.Observations, "; "))
			}
		}
	}
	return sb.String()
}

func (p *Pipeline) formatStats(stats db.UserStats) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Messages: %d\n", stats.MessageCount)
	fmt.Fprintf(&sb, "Channels active: %d\n", stats.ChannelsActive)
	if stats.ThreadsInitiated > 0 || stats.ThreadsReplied > 0 {
		fmt.Fprintf(&sb, "Threads started: %d, replied: %d\n", stats.ThreadsInitiated, stats.ThreadsReplied)
	}
	return sb.String()
}

func (p *Pipeline) formatPreviousCard(userID string) string {
	card, err := p.db.GetLatestPeopleCard(userID)
	if err != nil || card == nil {
		return "(No previous card available.)"
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Summary: %s\n", sanitize(card.Summary))
	if card.CommunicationStyle != "" {
		fmt.Fprintf(&sb, "Style: %s | Decision role: %s\n", card.CommunicationStyle, card.DecisionRole)
	}
	if card.CommunicationGuide != "" {
		fmt.Fprintf(&sb, "Communication guide: %s\n", sanitize(card.CommunicationGuide))
	}
	if card.Highlights != "" && card.Highlights != "[]" {
		fmt.Fprintf(&sb, "Highlights: %s\n", sanitize(card.Highlights))
	}
	return sb.String()
}

func (p *Pipeline) formatRawMessages(userID string, to float64) string {
	oneDayAgo := to - 86400
	msgs, err := p.db.GetMessages(db.MessageOpts{
		UserID:   userID,
		FromUnix: oneDayAgo,
		ToUnix:   to,
		Limit:    50,
	})
	if err != nil || len(msgs) == 0 {
		return "(No recent messages available.)"
	}

	// Load reactions grouped by channel.
	reactionMap := p.loadReactionsMultiChannel(msgs)

	var sb strings.Builder
	for _, m := range msgs {
		text := textutil.Truncate(sanitize(m.Text), 200, "...")
		reactStr := db.FormatReactions(reactionMap[m.TS])
		fmt.Fprintf(&sb, "[%s] %s%s\n", m.TS, text, reactStr)
	}
	return sb.String()
}

// loadReactionsMultiChannel loads reactions for messages spanning multiple channels.
func (p *Pipeline) loadReactionsMultiChannel(msgs []db.Message) map[string][]db.ReactionSummary {
	byChannel := make(map[string][]string)
	for _, m := range msgs {
		byChannel[m.ChannelID] = append(byChannel[m.ChannelID], m.TS)
	}
	result := make(map[string][]db.ReactionSummary)
	for chID, tss := range byChannel {
		rm, err := p.db.GetReactionsForMessages(chID, tss)
		if err != nil {
			continue
		}
		maps.Copy(result, rm)
	}
	return result
}

// relationshipContext determines the relationship between the current user and
// the analyzed user based on the user profile (reports, peers, manager).
func (p *Pipeline) relationshipContext(targetUserID string) string {
	if p.profile == nil {
		return ""
	}

	targetName := p.userName(targetUserID)

	if p.profile.Reports != "" && p.profile.Reports != "[]" {
		if strings.Contains(p.profile.Reports, targetUserID) || strings.Contains(p.profile.Reports, targetName) {
			return "RELATIONSHIP: This person is YOUR DIRECT REPORT. Tailor advice for a manager->report dynamic: be more directive, suggest setting expectations, checking in, accountability."
		}
	}
	if p.profile.Manager != "" {
		if strings.Contains(p.profile.Manager, targetUserID) || strings.Contains(p.profile.Manager, targetName) {
			return "RELATIONSHIP: This person is YOUR MANAGER. Tailor advice for a report->manager dynamic: be tactical, suggest batching requests, sending summaries, managing up."
		}
	}
	if p.profile.Peers != "" && p.profile.Peers != "[]" {
		if strings.Contains(p.profile.Peers, targetUserID) || strings.Contains(p.profile.Peers, targetName) {
			return "RELATIONSHIP: This person is YOUR PEER. Tailor advice for peer collaboration: shared goals, mutual alignment, cross-team coordination."
		}
	}

	return ""
}

// getPrompt resolves a prompt via prompts.Resolve (store row, else the
// registered default) with the owner role's instruction prepended.
func (p *Pipeline) getPrompt(id string) (string, int) {
	role := ""
	if p.profile != nil {
		role = p.profile.Role
	}
	tmpl, version, err := prompts.Resolve(p.promptStore, id, role)
	if err != nil {
		p.logger.Printf("people: %v — using the built-in default", err)
	}
	// A stored (customized) template with another placeholder count — e.g.
	// one written for v1, before #1769 dropped the team-norms section —
	// would shift every later section and render %!s(MISSING): use the
	// default instead, which also carries the A17 rules, keeping the owner's
	// approved additions. Additions never hold a % (ValidateAddition), so
	// the count is the base template's.
	if got, want := prompts.CountVerbs(tmpl), prompts.CountVerbs(prompts.Defaults[id]); got != want {
		p.logger.Printf("people: stored %s template: %s Reset the prompt in Settings to pick up the new sections.", id, prompts.PlaceholderNote(got, want))
		tmpl, version = prompts.ResolveDefault(p.promptStore, id), 0
	}
	return prompts.WithRoleInstruction(role, tmpl), version
}

func (p *Pipeline) loadCaches() {
	p.channelNames = make(map[string]string)
	p.userNames = make(map[string]string)

	// An unknown owner has no profile: GetOwnerProfile returns nil for it.
	if owner, err := p.db.ResolveOwner(); err != nil {
		p.logger.Printf("warning: resolving owner for profile cache: %v", err)
	} else if profile, err := p.db.GetOwnerProfile(owner); err == nil {
		p.profile = profile
	}

	users, err := p.db.GetUsers(db.UserFilter{})
	if err != nil {
		p.logger.Printf("warning: failed to load user names: %v", err)
	} else {
		for _, u := range users {
			name := u.DisplayName
			if name == "" {
				name = u.Name
			}
			p.userNames[u.ID] = name
		}
	}

	channels, err := p.db.GetChannels(db.ChannelFilter{})
	if err != nil {
		p.logger.Printf("warning: failed to load channel names: %v", err)
	} else {
		for _, ch := range channels {
			p.channelNames[ch.ID] = ch.Name
		}
	}
}

// formatProfileContext renders whenever the profile carries an identity line
// or a people list; CustomPromptContext, when a legacy profile has one, stands
// in for the role and team lines.
func (p *Pipeline) formatProfileContext() string {
	if p.profile == nil {
		return ""
	}
	// Rendered in raw-id form (SplitAccountID via RawIDsJSON): the model matches
	// these ids against message text, which carries raw Slack ids regardless of
	// how the id blob itself is namespaced; the scalar manager id likewise
	// (RawID).
	var people strings.Builder
	if p.profile.Reports != "" && p.profile.Reports != "[]" {
		people.WriteString(fmt.Sprintf("\nVIEWER'S REPORTS: %s — coaching for managing these people\n", sanitize(watchtowerslack.RawIDsJSON(p.profile.Reports))))
	}
	if p.profile.Peers != "" && p.profile.Peers != "[]" {
		people.WriteString(fmt.Sprintf("\nVIEWER'S PEERS: %s — coaching for peer collaboration\n", sanitize(watchtowerslack.RawIDsJSON(p.profile.Peers))))
	}
	if p.profile.Manager != "" {
		people.WriteString(fmt.Sprintf("\nVIEWER'S MANAGER: %s — coaching for managing up\n", sanitize(watchtowerslack.RawID(p.profile.Manager))))
	}
	identity := p.profile.Identity(sanitize)
	if identity == "" && people.Len() == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("=== VIEWER PROFILE CONTEXT ===\n")
	if identity != "" {
		sb.WriteString(identity + "\n\n")
	}
	sb.WriteString("COACHING PERSONALIZATION:\n")
	sb.WriteString("- Tailor communication advice to the viewer's role and responsibilities\n")
	sb.WriteString(people.String())
	return sb.String()
}

func (p *Pipeline) languageInstruction() string {
	return prompts.Directive(p.cfg.Digest.Language)
}

func (p *Pipeline) channelName(id string) string {
	if p.channelNames != nil {
		if name, ok := p.channelNames[id]; ok {
			return sanitize(name)
		}
	}
	return id
}

func (p *Pipeline) userName(id string) string {
	if p.userNames != nil {
		if name, ok := p.userNames[id]; ok {
			return sanitize(name)
		}
	}
	return id
}

// clearLastStep zeroes the LastStep* metrics, so a progress event that is no
// AI step (a skipped person) records none.
func (p *Pipeline) clearLastStep() {
	p.LastStepMessageCount = 0
	p.LastStepPeriodFrom = time.Time{}
	p.LastStepPeriodTo = time.Time{}
	p.LastStepDurationSeconds = 0
	p.LastStepInputTokens = 0
	p.LastStepOutputTokens = 0
}

func (p *Pipeline) progress(completed, total int, status string) {
	if p.OnProgress != nil {
		p.OnProgress(completed, total, status)
	}
}

func sanitize(text string) string {
	text = strings.ReplaceAll(text, "\n", " ")
	text = strings.ReplaceAll(text, "\r", " ")
	text = strings.ReplaceAll(text, "```", "` ` `")
	text = strings.ReplaceAll(text, "===", "= = =")
	text = strings.ReplaceAll(text, "---", "- - -")
	return text
}

func parsePeopleCardResult(raw string) (*PeopleCardResult, error) {
	cleaned := extractJSON(raw)
	var result PeopleCardResult
	if err := json.Unmarshal([]byte(cleaned), &result); err != nil {
		return nil, fmt.Errorf("parsing people card JSON: %w (%s)", err, logredact.Body([]byte(raw)))
	}
	return &result, nil
}

func parseTeamSummaryResult(raw string) (*TeamSummaryResult, error) {
	cleaned := extractJSON(raw)
	var result TeamSummaryResult
	if err := json.Unmarshal([]byte(cleaned), &result); err != nil {
		return nil, fmt.Errorf("parsing team summary JSON: %w (%s)", err, logredact.Body([]byte(raw)))
	}
	return &result, nil
}

func extractJSON(raw string) string {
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
