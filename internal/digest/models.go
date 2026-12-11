package digest

import "context"

// Tier identifies the model class a pipeline source routes to. Concrete
// model names per tier live in the provider registry (internal/providers)
// and in each generator's configuration — never here.
type Tier string

const (
	TierLight  Tier = "light"
	TierStrong Tier = "strong"
)

// TierForSource classifies a pipeline source tag into a model tier.
// Lightweight classification/rollup tasks route to the light tier;
// quality-critical analysis routes to the strong tier. This is the single
// source→tier table for every Generator backend (Claude, Codex, Ollama).
func TierForSource(source string) Tier {
	switch source {
	case SourceLight, "digest.period", "digest.channel_batch", "people.batch", "customtrack.compose", "customtrack.shortlist", "memory.extract_episodes", "memory.extract_episodes_batch", "memory.extract_email_episodes", "memory.render_channel_digest", "meeting.followup", "ideas.digest_email", "ideas.digest_jira", "dictation.clean", "reactioncmd.command",
		// chat.title: a ≤60-char title from one exchange — bounded, fixed-shape output
		"chat.title",
		// terminal.title: a 3-6 word session name — same bounded shape
		"terminal.title",
		// workbench.ask_guard: the Stop ask guard's classifier — one turn's
		// final message to a fixed JSON verdict, inside a hook's budget
		"workbench.ask_guard",
		// The feedback-comment interpreter: a short comment + a fixed rating
		// turned into a bounded {rule_type, scope_key, weight, reason} list —
		// same shape/size class as ideas.digest_email/ideas.digest_jira above,
		// not the free-form synthesis the rest of the strong tier does
		// (decision 9, fix wave 4, task 6).
		"catchup.learn",
		// automation.llm: an owner automation's llm() call without
		// tier: strong (spec 2026-10-14-automations-design §5); the strong
		// twin automation.llm.strong stays strong by absence.
		"automation.llm",
		// instructions.suggest: the owner's repeated directions from 14 days of
		// workbench sessions to a bounded list of short lines Go validates
		"instructions.suggest",
		// media.summarize_link: a fetched public page to a ≤1200-rune summary
		// in a fixed JSON shape (the image twin media.describe stays strong)
		"media.summarize_link",
		// watchman.label: up to 20 past owner decisions to one of eight fixed
		// categories each, a JSON array Go validates (the twin watchman.decide
		// stays strong)
		"watchman.label",
		// watchman.draft: a target's text, or a session's title and first
		// prompt, to a one-line goal and a short criteria list Go clips
		"watchman.draft",
		// watchman.relevance: one open task, main's log over its paths and a
		// fixed JSON verdict Go validates against that log
		"watchman.relevance",
		// orchestrator.now: the Watchman tab's Now paragraph — a short
		// summary of the orchestrator's brief, clipped to 600 characters
		"orchestrator.now":
		return TierLight
	default:
		// Strong by absence, among others: coach.propose (the agent coach's
		// weekly edits to the owner's setup).
		return TierStrong
	}
}

// WithModelTier carries an explicit routing tier independently of the ledger's
// purpose/source. It changes no legacy call without this context value.
func WithModelTier(ctx context.Context, tier Tier) context.Context {
	return context.WithValue(ctx, modelTierKey{}, tier)
}

type modelTierKey struct{}

func ModelTierFromContext(ctx context.Context) (Tier, bool) {
	tier, ok := ctx.Value(modelTierKey{}).(Tier)
	return tier, ok && (tier == TierLight || tier == TierStrong)
}

// TierForContext resolves a routing override, then the caller's source tier.
func TierForContext(ctx context.Context) Tier {
	if tier, ok := ModelTierFromContext(ctx); ok {
		return tier
	}
	source, _ := SourceFromContext(ctx)
	return TierForSource(source)
}
