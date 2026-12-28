// Package ideas mines ideas and decisions from Slack digests, meeting
// transcripts, Gmail, and Jira into a durable registry (internal/db/ideas.go).
//
// The pipeline runs in two stages. Stage 1 (this file, plus email_digest.go
// and jira_digest.go) prepares stream pre-digests for the two sources with no
// existing digest pipeline of their own: one Generate call per connected
// Gmail/Jira account, over the window newer than that account's own floor,
// writing a stream_digests row per successful pass (internal/db/ideas.go's
// StreamDigest). Stage 2 (Task 8's consolidator) folds stage-1 material
// (Slack digest topics, stream_digests rows, meeting recaps) into the
// registry, preferring to attach to an existing idea/decision over minting a
// duplicate. The two stages run on separate entry points and schedules:
// RunStreamDigests (stage 1, never gated on ideas.enabled) and Run (stage 2,
// gated on ideas.enabled).
package ideas

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/prompts"
)

// Pipeline runs the ideas registry's mining passes (Pipeline struct shape
// copied from internal/inbox/pipeline.go).
type Pipeline struct {
	db          *db.DB
	cfg         *config.Config
	generator   digest.Generator
	logger      *log.Logger
	promptStore *prompts.Store

	// Accumulated usage across all AI calls.
	totalInputTokens  int
	totalOutputTokens int
	totalAPITokens    int

	// Accumulated provenance drops across this pipeline's passes, the same
	// per-instance accumulation shape as the usage totals above:
	// slackRefsDropped counts digest-topic candidates whose message_ts
	// resolved to no live message (renderTopicUnit), refsRejected counts
	// mention refs the model cited that this run never rendered
	// (applyConsolidateOps) — both IDEA-02 drops. They were log-only before,
	// which left an owner unable to tell "no Slack ideas came out of this run"
	// apart from "every Slack idea this run had was discarded as
	// unverifiable".
	slackRefsDropped int
	refsRejected     int
	// countedTopics are the digest topics whose drops the current consolidate
	// run has counted: a local run can render a topic for several inputs.
	countedTopics map[int64]bool

	// abandonedProjectLogged memoes the "no longer holding the ideas floor"
	// line per (account, stalled sync stamp, UTC day), so a permanently broken
	// board logs it once a day instead of every pass.
	abandonedProjectLogged map[string]bool

	// lastPromptNote is "" or the sentence saying the last consolidate fell
	// back to the built-in template (see LastPromptNote).
	lastPromptNote string

	// mailBatch is, per mailbox, the most threads the next local pass puts in a
	// call, set when a halved one was cut short (mailBatches).
	mailBatch map[mailbox]int
	// unitBatch is the same for consolidate: the most units the first local call
	// of the next run takes, 0 for any. A backfill, with its own floors, neither
	// sets nor uses it.
	unitBatch int
}

// New creates a new ideas pipeline.
func New(database *db.DB, cfg *config.Config, gen digest.Generator, logger *log.Logger) *Pipeline {
	return &Pipeline{
		db:        database,
		cfg:       cfg,
		generator: gen,
		logger:    logger,
	}
}

// SetPromptStore sets an optional prompt store for loading customized prompts.
func (p *Pipeline) SetPromptStore(store *prompts.Store) {
	p.promptStore = store
}

// AccumulatedUsage returns the total token usage accumulated across all
// Generate calls (input tokens, output tokens, cost in USD — always 0, the
// inbox pipeline precedent — and total API tokens).
func (p *Pipeline) AccumulatedUsage() (int, int, float64, int) {
	return p.totalInputTokens, p.totalOutputTokens, 0, p.totalAPITokens
}

// AccumulatedDrops returns the provenance drops accumulated across this
// pipeline's passes (IDEA-02): unverifiable Slack refs dropped at
// material-assembly time, and model-invented mention refs rejected at apply
// time. Reported by `ideas mine` on both its paths so a silent registry is
// distinguishable from a discarded one — the AccumulatedUsage precedent.
func (p *Pipeline) AccumulatedDrops() (slackRefsDropped, refsRejected int) {
	return p.slackRefsDropped, p.refsRejected
}

// accumulateUsage folds one Generate call's token usage into the pipeline's
// running totals. usage may be nil (no-op).
func (p *Pipeline) accumulateUsage(usage *digest.Usage) {
	if usage == nil {
		return
	}
	p.totalInputTokens += usage.InputTokens()
	p.totalOutputTokens += usage.OutputTokens()
	p.totalAPITokens += usage.TotalAPITokens()
}

// logf logs through the pipeline's logger, which may be nil (a pipeline built
// without one, as several tests and the MCP path do).
func (p *Pipeline) logf(format string, args ...any) {
	if p.logger == nil {
		return
	}
	p.logger.Printf(format, args...)
}

// getPrompt resolves a prompt via prompts.Resolve: the store row, else the
// registered default.
//
// A non-empty override replaces the resolved template. A template
// whose %s count differs from the shipped default's is replaced by the
// default and leaves a note (LastPromptNote): formatting it with the default's
// argument list would append %!(EXTRA ...) to the prompt.
func (p *Pipeline) getPrompt(id, override string) string {
	tmpl := override
	if tmpl == "" {
		var err error
		tmpl, _, err = prompts.Resolve(p.promptStore, id, "")
		if err != nil {
			p.logf("ideas: %v — using the built-in default", err)
		}
		return tmpl
	}
	if got, want := prompts.CountVerbs(tmpl), prompts.CountVerbs(prompts.Defaults[id]); got != want {
		p.logf("ideas: the edited %s prompt has %d %%s placeholders, the default has %d — using the default", id, got, want)
		p.lastPromptNote = prompts.PlaceholderNote(got, want)
		return prompts.Defaults[id]
	}
	return tmpl
}

// RunOptions tunes one ideas run.
type RunOptions struct {
	// Prompt, when non-empty, replaces the store-resolved
	// ideas.consolidate template. The placeholder check applies to it.
	Prompt string
}

// LastPromptNote is "" or the sentence saying the last run fell back to the
// built-in template because the override had the wrong placeholder count.
func (p *Pipeline) LastPromptNote() string { return p.lastPromptNote }

// language returns the digest output language, defaulting via
// prompts.Directive when cfg is nil or unset.
func (p *Pipeline) language() string {
	if p.cfg == nil {
		return ""
	}
	return p.cfg.Digest.Language
}

// RunStreamDigests runs the stage-1 email/Jira/Linear pre-digest passes. It is
// deliberately not gated on ideas.enabled: the stream digests feed the
// Desktop Digests tab on their own (the consolidator is gated separately).
// Every pass always runs, regardless of whether an earlier one failed — a
// persistent single-source failure (a revoked Jira token, say) must never
// block the OTHER source's pass, the "one source's failure never blocks the
// other" principle carried over from the pre-split Run. Returns all pass errors, so a provider wait cannot hide an ordinary cause.
func (p *Pipeline) RunStreamDigests(ctx context.Context) error {
	p.lastPromptNote = ""
	// The workspace row (and its ideas floors, at the top of their tables)
	// is made before this run writes stream digests: made after, by Run, its
	// stream floor would start past them and they would never be mined.
	if err := p.db.EnsureWorkspaceRow(); err != nil {
		return fmt.Errorf("ideas: %w", err)
	}
	return errors.Join(p.runEmailDigests(ctx), p.runJiraDigests(ctx, time.Time{}), p.runLinearDigests(ctx))
}

// Run executes the ideas pipeline's stage-2 consolidator (runConsolidate)
// over whatever stage-1 material (stream_digests rows, Slack digest topics,
// meeting transcripts) has already accumulated — stage 1 is RunStreamDigests'
// job now, run on its own schedule and never gated on ideas.enabled, so Run
// no longer touches the Gmail/Jira passes at all. IDEA-01 makes this
// decoupling safe: unconsumed material just waits for the next Run, and
// floors stay honest regardless of how many RunStreamDigests cycles ran in
// between. Run returns the consolidator's proposed count and error.
func (p *Pipeline) Run(ctx context.Context) (proposed int, err error) {
	return p.RunWith(ctx, RunOptions{})
}

// RunWith is Run with run options.
func (p *Pipeline) RunWith(ctx context.Context, opts RunOptions) (proposed int, err error) {
	p.lastPromptNote = ""
	if p.cfg != nil && !p.cfg.Ideas.Enabled {
		return 0, nil
	}
	// The floor writes keep their strict "no workspace row" error (IDEA-01);
	// a fresh install has no row until something makes it, so make it here.
	if err := p.db.EnsureWorkspaceRow(); err != nil {
		return 0, fmt.Errorf("ideas: %w", err)
	}
	proposed, _, err = p.consolidate(ctx, time.Time{}, time.Time{}, nil, opts.Prompt)
	return proposed, err
}
