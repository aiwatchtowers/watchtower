// Package customtracks scans user-authored custom tracks (tracks with
// origin='custom') over recent cross-source activity and produces an event
// timeline (track_events) of relevant updates. Each event may carry a
// confirmable proposed action. It is the observer engine promoted into
// first-class tracks: describe → compose a watch instruction → scan → timeline.
package customtracks

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/prompts"
)

// defaultLookback bounds the first run of a never-scanned custom track.
const defaultLookback = 7 * 24 * time.Hour

// defaultActivityLimit caps rows per source on a normal forward run.
const defaultActivityLimit = 40

// dedupSummaryLimit bounds how many existing summaries a backfill loads to dedup
// against (a backfill re-scans windows the track already covered).
const dedupSummaryLimit = 400

// History-backfill tuning (two-stage retrieval). A deep window holds far more
// activity than fits one extract call, so stage 1 filters cheap title-only
// candidates and stage 2 extracts from their full content.
const (
	maxBackfillTitles = 3000 // safety cap on titles considered (logged if hit)
	shortlistChunk    = 1000 // titles per cheap stage-1 AI call (titles are tiny)
	maxCandidates     = 60   // selected items fed to the stage-2 extract call
)

// runOpts tunes a single scan. The zero value is a normal forward run (since =
// the track's watermark, single extract call, no dedup). A history backfill sets
// sinceOverride to a deeper watermark and switches to the two-stage
// shortlist→extract path with dedup.
type runOpts struct {
	sinceOverride string      // non-empty => scan from here instead of the watermark
	extra         []ExtraItem // recipe-gathered material (ScanBound); forward runs only
}

func (o runOpts) isBackfill() bool { return o.sinceOverride != "" }

// Pipeline scans custom tracks and persists their events.
type Pipeline struct {
	db     *db.DB
	gen    digest.Generator
	lang   string // workspace response language (digest.language); "" falls back to the prompts default
	logger *log.Logger

	mu    sync.Mutex // guards usage
	usage pipelineUsage
}

// pipelineUsage is what the pipeline's model calls spent since New.
type pipelineUsage struct {
	in, out, calls int
	cost           float64
}

// AccumulatedUsage returns the input tokens, output tokens, cost and number
// of model calls of every call this pipeline made since New (scan,
// shortlist and compose alike). It only grows: a caller that wants one
// scan's usage reads it before and after (the track.scan primitive does).
// Safe for concurrent use.
func (p *Pipeline) AccumulatedUsage() (int, int, float64, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.usage.in, p.usage.out, p.usage.cost, p.usage.calls
}

// addUsage adds one model call's usage to the pipeline's; a call that
// failed still counts, with whatever usage it reported.
func (p *Pipeline) addUsage(u *digest.Usage) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.usage.calls++
	if u != nil {
		p.usage.in += u.InputTokens()
		p.usage.out += u.OutputTokens()
		p.usage.cost += u.CostUSD()
	}
}

// New constructs a Pipeline. lang is the workspace response language
// (cfg.Digest.Language) injected into operator-facing prompts via
// prompts.Directive; an empty value falls back to prompts.DefaultLanguage.
func New(database *db.DB, gen digest.Generator, lang string, logger *log.Logger) *Pipeline {
	if logger == nil {
		logger = log.Default()
	}
	return &Pipeline{db: database, gen: gen, lang: lang, logger: logger}
}

// maxDailyScanAttempts caps how many FAILED daemon scans one custom track gets
// per UTC day (the next-step/day-plan/briefing budget shape). A failing scan
// keeps its watermark, so without a cap the same growing window went back to
// the strong model on every daemon cycle. A successful scan, or a new UTC day,
// restores the budget; the user-initiated Refresh/Scan actions are unbudgeted.
const maxDailyScanAttempts = 3

// Run scans every enabled custom track over activity since its watermark.
// Returns the number of events created. Per-track failures are logged, counted
// against that track's daily budget and skipped; a track that has spent its
// budget is not scanned again until the next UTC day. Run returns an error when
// every track it attempted failed, so a total failure is not recorded as a
// clean run. A shutdown mid-scan returns ctx.Err() and is never counted; a
// scan that has to wait for the local model ends the run uncounted too.
func (p *Pipeline) Run(ctx context.Context) (int, error) {
	now := time.Now().UTC()
	due, err := p.db.GetCustomTracksDueForScan(now.Format("2006-01-02"), maxDailyScanAttempts)
	if err != nil {
		return 0, err
	}
	total, failed := 0, 0
	for i := range due {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		events, err := p.runOne(ctx, due[i], runOpts{})
		if err != nil {
			if ctx.Err() != nil {
				return total, ctx.Err()
			}
			if localonly.AsWait(err) != nil {
				// No failure of the track, and the next ones would wait too.
				p.logger.Printf("customtracks: track %d waits, %d track(s) left for the next run: %v", due[i].ID, len(due)-i, err)
				return total, err
			}
			failed++
			p.RecordFailure(due[i].ID, now, err)
			continue
		}
		total += len(events)
	}
	if failed > 0 && failed == len(due) {
		return total, fmt.Errorf("all %d custom track scan(s) failed", failed)
	}
	return total, nil
}

// HasDueTracks reports whether any enabled custom track may be scanned now,
// i.e. has not spent today's failure budget. The daemon checks it before
// opening a tracked run, so a day on which every track is exhausted (or none
// exists) writes no empty "done" pipeline_runs row every cycle.
func (p *Pipeline) HasDueTracks() (bool, error) {
	due, err := p.db.GetCustomTracksDueForScan(time.Now().UTC().Format("2006-01-02"), maxDailyScanAttempts)
	if err != nil {
		return false, err
	}
	return len(due) > 0, nil
}

// RecordFailure logs a failed scan and charges it to the track's daily
// budget, noting once when that failure spends the budget.
func (p *Pipeline) RecordFailure(trackID int, now time.Time, scanErr error) {
	p.logger.Printf("customtracks: track %d: %v", trackID, scanErr)
	attempts, err := p.db.RecordCustomTrackScanFailure(trackID, now)
	if err != nil {
		p.logger.Printf("customtracks: track %d: %v", trackID, err)
		return
	}
	if attempts == maxDailyScanAttempts {
		p.logger.Printf("customtracks: track %d: giving up for %s after %d failed scans, will retry tomorrow",
			trackID, now.Format("2006-01-02"), attempts)
	}
}

// RunForTrack force-runs one custom track over activity since its watermark and
// returns the new events (non-nil so callers JSON-encode it as []).
func (p *Pipeline) RunForTrack(ctx context.Context, trackID int) ([]db.TrackEvent, error) {
	return p.runForTrack(ctx, trackID, runOpts{})
}

// RunForTrackSince force-runs one custom track over the explicit history window
// [since, now], deduping against events the track already produced. It backs the
// Desktop "Scan history" action. `since` is an ISO8601 watermark; use a very old
// date (e.g. the epoch) for "all history".
func (p *Pipeline) RunForTrackSince(ctx context.Context, trackID int, since string) ([]db.TrackEvent, error) {
	if strings.TrimSpace(since) == "" {
		return nil, fmt.Errorf("RunForTrackSince: empty since")
	}
	return p.runForTrack(ctx, trackID, runOpts{sinceOverride: since})
}

// runForTrack backs the user-initiated Refresh/Scan actions. It loads the track,
// requires it to be a custom track, and runs a single scan. The returned slice
// is non-nil on success so callers JSON-encode it as [].
func (p *Pipeline) runForTrack(ctx context.Context, trackID int, opts runOpts) ([]db.TrackEvent, error) {
	t, err := p.db.GetTrackByID(trackID)
	if err != nil {
		return nil, fmt.Errorf("loading track %d: %w", trackID, err)
	}
	if t.Origin != "custom" {
		return nil, fmt.Errorf("track %d is not a custom track", trackID)
	}
	events, err := p.runOne(ctx, *t, opts)
	if err != nil {
		return nil, err
	}
	if events == nil {
		events = []db.TrackEvent{}
	}
	return events, nil
}

// runOne scans a single custom track and persists its events, advancing the
// watermark.
func (p *Pipeline) runOne(ctx context.Context, t db.Track, opts runOpts) ([]db.TrackEvent, error) {
	since := opts.sinceOverride
	if since == "" {
		since = t.LastRunAt
	}
	if since == "" {
		since = time.Now().Add(-defaultLookback).UTC().Format("2006-01-02T15:04:05Z")
	}

	// The window ends at the last fully elapsed second, which becomes the next
	// watermark: activity timestamps have second granularity and the next
	// window opens with a strict "> since", so a row written after the read
	// but within the read's own second would otherwise fall at the watermark
	// and never be read. Rows of the current second wait for the next run.
	// A row stamped earlier but committed after the read (a writer
	// transaction held open longer than a second) can still be missed.
	until := time.Now().UTC().Add(-time.Second).Format("2006-01-02T15:04:05Z")

	// Forward runs feed recent activity directly; a backfill window holds too much
	// to feed whole, so it goes through the cheap shortlist → extract retrieval.
	var act db.ScanActivity
	var extra []ExtraItem
	var err error
	if opts.isBackfill() {
		act, err = p.gatherBackfillActivity(ctx, t, since)
	} else {
		act, err = p.db.GetScanActivity(since, until, defaultActivityLimit)
		if err == nil {
			extra, err = p.extraInWindow(t.ID, opts.extra, since, until)
		}
	}
	if err != nil {
		return nil, err
	}

	// No new activity since the watermark: advance it and exit without an AI call.
	if len(act.Digests) == 0 && len(act.Tracks) == 0 && len(act.Inbox) == 0 && len(extra) == 0 {
		return nil, p.db.SetTrackLastRun(t.ID, until)
	}

	// When a source hit the per-source cap the window was only partially read:
	// advance the watermark to the last row actually loaded, not to now, so the
	// overflow is picked up by the next run instead of being skipped forever.
	// Recipe material in (CappedAt, until] is fed again by that next run; the
	// summary dedup below keeps it from re-creating the same events.
	next := until
	if !opts.isBackfill() && act.CappedAt != "" {
		next = act.CappedAt
		p.logger.Printf("customtracks: track %d: activity cap (%d/source) hit; watermark advances to %s, overflow resumes next run",
			t.ID, defaultActivityLimit, next)
	}

	user := buildScanPrompt(t, act, extra)
	ctx2 := digest.WithSource(ctx, "customtrack.run")
	sys := p.promptFor(prompts.TrackRun) + "\n\n" + prompts.Directive(p.lang)
	raw, u, _, err := p.gen.Generate(ctx2, sys, user, "")
	localonly.NoteCall(ctx, p.db, p.logger.Printf, "customtrack.run", err)
	p.addUsage(u)
	if err != nil {
		return nil, fmt.Errorf("custom-track AI call: %w", err)
	}
	parsed, err := parseScanOutput(raw)
	if err != nil {
		return nil, fmt.Errorf("parsing custom-track output: %w", err)
	}

	// Dedup against existing summaries: a backfill re-scans windows the track
	// already covered, and after a cap-hit forward run the next window partially
	// overlaps sources that were already consumed to now — both would otherwise
	// re-create the same events.
	existing, err := p.db.GetTrackEventSummaries(t.ID, dedupSummaryLimit)
	if err != nil {
		return nil, fmt.Errorf("loading existing summaries: %w", err)
	}
	seen := make(map[string]bool, len(existing))
	for _, s := range existing {
		seen[strings.TrimSpace(s)] = true
	}

	var created []db.TrackEvent
	insertFailed := false
	deduped := 0
	for _, ev := range parsed {
		summary := strings.TrimSpace(ev.Summary)
		if summary == "" {
			continue
		}
		if seen[summary] {
			deduped++
			continue
		}
		seen[summary] = true
		action := rawJSONOrEmpty(ev.ProposedAction)
		status := "none"
		if action != "" {
			status = "pending"
		}
		rec := db.TrackEvent{
			TrackID: t.ID,
			Summary: ev.Summary, Detail: ev.Detail,
			SourceType: ev.SourceType, SourceID: ev.SourceID,
			SourceRefs:     encodeRefs(ev.SourceRefs),
			Decision:       rawJSONOrEmpty(ev.Decision),
			ProposedAction: action,
			ActionStatus:   status,
		}
		id, err := p.db.InsertTrackEvent(rec)
		if err != nil {
			p.logger.Printf("customtracks: insert event for track %d: %v", t.ID, err)
			insertFailed = true
			continue
		}
		rec.ID = id
		created = append(created, rec)
	}
	if deduped > 0 {
		p.logger.Printf("customtracks: track %d: %d event(s) deduped against existing summaries", t.ID, deduped)
	}

	if insertFailed {
		// Leave the watermark un-advanced so the next run re-queries this window
		// rather than silently dropping events that failed to persist.
		return created, fmt.Errorf("one or more track events failed to insert for track %d", t.ID)
	}
	if err := p.db.SetTrackLastRun(t.ID, next); err != nil {
		return created, err
	}
	return created, nil
}

// gatherBackfillActivity runs the two-stage retrieval for a history backfill:
// stage 1 shortlists cheap title-only candidates across the whole window (in
// chunks, on the light model), stage 2 loads the full content of the selected
// items for the extract call. Returns empty activity when nothing is selected.
func (p *Pipeline) gatherBackfillActivity(ctx context.Context, t db.Track, since string) (db.ScanActivity, error) {
	titles, err := p.db.GetScanActivityTitles(since, maxBackfillTitles)
	if err != nil {
		return db.ScanActivity{}, err
	}
	if len(titles) == 0 {
		return db.ScanActivity{}, nil
	}
	if len(titles) >= maxBackfillTitles {
		p.logger.Printf("customtracks: track %d: backfill considered %d titles (cap); older items skipped", t.ID, maxBackfillTitles)
	}

	// The shortlist prompt returns an ids-only JSON object, so it carries no
	// language directive — there is no operator-facing text to localise.
	sys := p.promptFor(prompts.TrackShortlist)
	selected := map[titleRef]bool{}
	for start := 0; start < len(titles) && len(selected) < maxCandidates; start += shortlistChunk {
		if ctx.Err() != nil {
			return db.ScanActivity{}, ctx.Err()
		}
		end := min(start+shortlistChunk, len(titles))
		user := buildShortlistPrompt(t, titles[start:end], maxCandidates)
		ctx2 := digest.WithSource(ctx, "customtrack.shortlist")
		raw, u, _, err := p.gen.Generate(ctx2, sys, user, "")
		p.addUsage(u)
		if err != nil {
			return db.ScanActivity{}, fmt.Errorf("custom-track shortlist AI call: %w", err)
		}
		refs, err := parseShortlistOutput(raw)
		if err != nil {
			return db.ScanActivity{}, fmt.Errorf("parsing shortlist output: %w", err)
		}
		for _, r := range refs {
			selected[titleRef{Kind: r.Kind, ID: r.ID}] = true
			if len(selected) >= maxCandidates {
				break
			}
		}
	}
	if len(selected) == 0 {
		return db.ScanActivity{}, nil
	}

	var digestIDs, trackIDs, inboxIDs []int
	for r := range selected {
		switch r.Kind {
		case "digest":
			digestIDs = append(digestIDs, r.ID)
		case "track":
			trackIDs = append(trackIDs, r.ID)
		case "inbox":
			inboxIDs = append(inboxIDs, r.ID)
		}
	}
	return p.db.GetScanActivityByIDs(digestIDs, trackIDs, inboxIDs)
}

// promptFor loads the registered template for id from the DB, falling back to
// the built-in default when the id is not seeded (db.GetPrompt returns
// (nil, nil)) or is blank. A real DB error is logged before falling back so a
// broken prompts table does not silently bypass user customization.
func (p *Pipeline) promptFor(id string) string {
	row, err := p.db.GetPrompt(id)
	if err != nil {
		p.logger.Printf("customtracks: loading prompt %s: %v (falling back to built-in default)", id, err)
	} else if row != nil && row.Template != "" {
		return row.Template
	}
	return prompts.DefaultFor(id)
}

// Compose drafts a custom-track title + watch instruction from the operator's
// free-text request. When linkedTargetID > 0 the linked target is loaded for
// context; 0 means a standalone custom track. It does not persist anything — the
// caller decides whether to create the track.
func (p *Pipeline) Compose(ctx context.Context, linkedTargetID int, input string) (ComposeResult, error) {
	var target *db.Target
	if linkedTargetID > 0 {
		t, err := p.db.GetTargetByID(linkedTargetID)
		if err != nil {
			return ComposeResult{}, fmt.Errorf("loading target %d: %w", linkedTargetID, err)
		}
		target = t
	}
	user := buildComposePrompt(target, input)
	ctx2 := digest.WithSource(ctx, "customtrack.compose")
	sys := p.promptFor(prompts.TrackCompose) + "\n\n" + prompts.Directive(p.lang)
	raw, u, _, err := p.gen.Generate(ctx2, sys, user, "")
	p.addUsage(u)
	if err != nil {
		return ComposeResult{}, fmt.Errorf("custom-track compose AI call: %w", err)
	}
	return parseComposeOutput(raw)
}
