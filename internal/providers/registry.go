// Package providers is the single source of truth for the AI provider
// registry: which backends exist, their default per-tier models, and how a
// config resolves to concrete light/strong models. The Desktop app consumes
// the same registry through `watchtower ai models --json`, so model lists are
// never hardcoded in Swift.
package providers

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"

	"watchtower/internal/config"
	"watchtower/internal/providers/caps"
)

// Provider describes one AI backend.
type Provider struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	// Kind is "cli" (subprocess harness) or "http" (OpenAI-compatible server).
	Kind string `json:"kind"`
	// DefaultLight/DefaultStrong are the tier defaults used when the config
	// carries no override. Claude uses CLI aliases (they track the newest
	// model of each class without a Watchtower release).
	DefaultLight  string `json:"default_light"`
	DefaultStrong string `json:"default_strong"`
	// LiveModels reports whether the provider can list its models at runtime
	// (OpenAI-compatible `GET /v1/models`).
	LiveModels bool `json:"live_models"`
	// KnownModels lists CLI aliases beyond the tier defaults, so pickers can
	// suggest them (e.g. claude's opus). Not serialized directly: `ai models`
	// folds it into the same `models` field the live listing uses.
	KnownModels []string `json:"-"`
	// Caps is what the provider's transport offers (capabilities.go).
	Caps Capabilities `json:"capabilities"`
	// ReportName is the provider's name on the `AI:` line of
	// `watchtower diagnostics`, and ReportOption its option in the GitHub
	// bug form's AI provider dropdown (.github/ISSUE_TEMPLATE/bug_report.yml).
	// Both are pinned to internal/diagnostics/text.go by
	// TestDiagnostics_ProviderNamesPinned.
	ReportName   string `json:"-"`
	ReportOption string `json:"-"`
	// Subscription is set for a provider whose runs draw on the owner's own
	// plan; the zero value for one with none (a model server). It feeds the background
	// AI consent text of `watchtower ai background allow` (spec
	// 2026-11-17-background-ai-consent-design.md §5.1).
	Subscription Subscription `json:"-"`
	// RevisionWhenUsed keeps the provider out of RoutingRevision until the
	// config names it or its models. Set it on every provider added from now
	// on: without it, each stored revision would change with the release.
	RevisionWhenUsed bool `json:"-"`
}

// Subscription is how the consent text names a provider that runs on the
// owner's own plan.
type Subscription struct {
	// AgentName is the agent the owner runs ("Claude Code").
	AgentName string
	// Plan is the plan its runs draw on ("your Claude subscription").
	Plan string
	// Usage completes "These runs use …": the plan and the limits the runs
	// count toward.
	Usage string
	// Limit names whose usage limit a switch to the reserve follows
	// ("Claude's").
	Limit string
}

// registry order is the display order in UIs.
var registry = []Provider{
	{
		ID:            "claude",
		DisplayName:   "Claude",
		Kind:          "cli",
		DefaultLight:  "haiku",
		DefaultStrong: "opus",
		KnownModels:   []string{"haiku", "sonnet", "opus"},
		ReportName:    "Claude Code",
		ReportOption:  "Claude Code",
		Subscription: Subscription{
			AgentName: "Claude Code",
			Plan:      "your Claude subscription",
			Usage: "your own Claude subscription and count toward its usage limits, " +
				"the same as when you use Claude Code yourself",
			Limit: "Claude's",
		},
	},
	{
		ID:          "codex",
		DisplayName: "Codex",
		Kind:        "cli",
		// Models codex-cli 0.145 lists (`codex debug models`). It refuses
		// gpt-6-astra ("requires a newer version of Codex") and, on
		// ChatGPT sign-in, gpt-6-luna (board #666); a newer model stays
		// one pin away in Settings.
		DefaultLight:  "gpt-5.6-luna",
		DefaultStrong: "gpt-5.6-sol",
		ReportName:    "Codex",
		ReportOption:  "Codex",
		Subscription: Subscription{
			AgentName: "Codex",
			Plan:      "your ChatGPT plan",
			Usage: "your own ChatGPT plan and count toward its Codex usage limits, " +
				"the same as when you use Codex yourself",
			Limit: "Codex's",
		},
	},
	{
		ID:          "ollama",
		DisplayName: "Ollama / Local",
		Kind:        "http",
		// No default model on purpose: local installs vary too much for any
		// literal to be likely installed. Unconfigured resolves to "" and the
		// UI/CLI surfaces prompt the user to pick from the live list.
		LiveModels:   true,
		ReportName:   "Ollama",
		ReportOption: "Ollama (or another local server)",
	},
	{
		ID:          "copilot",
		DisplayName: "GitHub Copilot",
		Kind:        "cli",
		// "auto" lets Copilot pick: the models depend on the owner's plan and
		// organization, and the CLI has no command that lists them.
		DefaultLight:  "auto",
		DefaultStrong: "auto",
		ReportName:    "GitHub Copilot",
		ReportOption:  "GitHub Copilot",
		Subscription: Subscription{
			AgentName: "GitHub Copilot",
			Plan:      "your GitHub Copilot plan",
			Usage: "your own GitHub Copilot plan and count toward its usage limits, " +
				"the same as when you use GitHub Copilot yourself",
			Limit: "GitHub Copilot's",
		},
		RevisionWhenUsed: true,
	},
}

// init fills each row's Caps from the capability table by its id; a
// registry id without a row is a bug, caught at start.
func init() {
	for i := range registry {
		c, ok := caps.For(registry[i].ID)
		if !ok {
			panic("providers: no capability row for " + registry[i].ID)
		}
		registry[i].Caps = c
	}
}

// capsView is the harness registry's transport rows, installed by
// internal/harness at init (this package sits below harness, so the
// registry hands its view down instead of being imported). Nil, or false
// for an id, leaves that provider's row from the caps table.
var capsView atomic.Pointer[func(id string) (Capabilities, bool)]

// SetCapsView installs the harness registry's view of the transport rows:
// a provider whose module is registered with the LLM facet takes its Caps
// from the module. internal/harness calls it once, from its init.
func SetCapsView(f func(id string) (Capabilities, bool)) { capsView.Store(&f) }

// rows is every provider, in display order, with the registered modules'
// caps over the table's.
func rows() []Provider {
	out := make([]Provider, len(registry))
	copy(out, registry)
	f := capsView.Load()
	if f == nil || *f == nil {
		return out
	}
	for i := range out {
		if c, ok := (*f)(out[i].ID); ok {
			// ReservePeer stays the table's: it only seeds
			// config.DefaultFallbackPeers. Routing reads the config's
			// fallback list (ReservePeer, PairsFor over ai.fallback.peers).
			c.ReservePeer = out[i].Caps.ReservePeer
			out[i].Caps = c
		}
	}
	return out
}

// IDs is every registered provider id, in display order.
func IDs() []string {
	reg := rows()
	out := make([]string, len(reg))
	for i, p := range reg {
		out[i] = p.ID
	}
	return out
}

// CheckRegistryRows compares a per-provider table's row ids with the
// registry: every registered provider without a row in table and every
// row of no registered provider, one sorted problem each; nil when they
// match. The TestLLMTRANSPORT01_* completeness tests call it for each
// table a new provider must fill (docs/features/adding-a-harness.md).
func CheckRegistryRows(table string, rows []string) error {
	ids := IDs()
	var problems []string
	for _, id := range ids {
		if !slices.Contains(rows, id) {
			problems = append(problems, fmt.Sprintf("provider %q has no row in %s", id, table))
		}
	}
	for _, r := range rows {
		if !slices.Contains(ids, r) {
			problems = append(problems, fmt.Sprintf("%s has a row %q that is no registered provider", table, r))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	slices.Sort(problems)
	return errors.New(strings.Join(problems, "; "))
}

// All returns the registry in display order.
func All() []Provider {
	out := rows()
	return out
}

// Lookup returns the provider registered under id exactly; ok is false for
// an unknown or empty id (ByID would fall back to claude).
func Lookup(id string) (p Provider, ok bool) {
	for _, r := range rows() {
		if r.ID == id {
			return r, true
		}
	}
	return Provider{}, false
}

// ByID looks a provider up by id. An unknown or empty id resolves to claude,
// mirroring the historical "anything but codex is claude" wiring.
func ByID(id string) Provider {
	reg := rows()
	for _, p := range reg {
		if p.ID == id {
			return p
		}
	}
	return reg[0]
}

// ResolveModelsFor returns the concrete light/strong models the given
// provider should use under cfg. Precedence per tier:
//
//	ai.providers.<id>.models.<tier> → registry default when a bucket exists.
//
// Without a bucket: ai.models.<tier> → legacy ai.model → registry default.
//
// The config overrides describe the provider CONFIGURED IN THE FILE
// (cfg.AI.ConfiguredProviderID(), which the --provider flag never mutates):
// resolving any other provider — a per-command --provider override, or the
// `ai models` listing for a non-active provider — yields that provider's
// registry defaults, never the configured provider's models. Without this
// scoping, chat switched to Codex with "Auto" would hand it a Claude model
// and fail every message. (Comparing against cfg.AI.Provider would be
// useless on override paths: applyProviderOverride rewrites it before
// resolution.)
//
// The legacy ai.model value is ignored when it equals the retired
// config.DefaultAIModel constant: setup used to seed that literal into every
// config.yaml, so it means "never chose a model", not a deliberate pin.
// A pinned full Claude model id (`claude-opus-4-6`, `claude-haiku-4-5-20251001`)
// resolves to its family alias (`opus`, `haiku`): a pin written once — by an
// older setup, a Settings pick or a hand edit — otherwise stays on that release
// forever while the aliases move on to the newest model of the class.
// For `codex`, a pinned retired gpt-5 model (`gpt-5`, `gpt-5.4`,
// `gpt-5.4-mini`, `gpt-5.5`, `gpt-5.3-codex`) resolves to the tier default:
// OpenAI retired them from Codex (2026-08-31 … 2026-10-14), and a pin would
// fail every call. The gpt-5.6 models (`gpt-5.6-sol`, `gpt-5.6-luna`) are
// still offered and stay pinned.
// For single-model backends (ollama), an unset light tier follows the
// resolved strong model, so configuring one model configures both tiers.
// Ollama ships no default model — an unconfigured ollama resolves to empty
// strings, and the surfaces (`ai models`, Settings) tell the user to pick one.
func ResolveModelsFor(cfg *config.Config, providerID string) (light, strong string) {
	p := ByID(providerID)
	configured := p.ID == ByID(cfg.AI.ConfiguredProviderID()).ID
	bucket, hasBucket := cfg.AI.Providers[providerID]

	if hasBucket {
		strong = bucket.Models.Strong
	} else if configured {
		strong = cfg.AI.Models.Strong
		if strong == "" {
			if legacy := cfg.AI.Model; legacy != "" && legacy != config.DefaultAIModel {
				strong = legacy
			}
		}
	}
	if strong == "" {
		strong = p.DefaultStrong
	}
	strong = normalizePinnedModel(p, strong, p.DefaultStrong)

	if hasBucket {
		light = bucket.Models.Light
	} else if configured {
		light = cfg.AI.Models.Light
	}
	if light == "" {
		if p.ID == "ollama" {
			light = strong
		} else {
			light = p.DefaultLight
		}
	}
	return normalizePinnedModel(p, light, p.DefaultLight), strong
}

var (
	claudeFullModelID  = regexp.MustCompile(`^claude-(opus|sonnet|haiku)-[0-9]`)
	codexRetiredModels = regexp.MustCompile(`^gpt-5(\.[0-5])?(-|$)`)
)

// normalizePinnedModel keeps a pinned model from going stale: a full Claude
// id becomes its CLI family alias, a retired Codex model becomes the tier
// default. Any other value is returned as is.
func normalizePinnedModel(p Provider, model, tierDefault string) string {
	switch p.ID {
	case "claude":
		if m := claudeFullModelID.FindStringSubmatch(model); m != nil {
			return m[1]
		}
	case "codex":
		if codexRetiredModels.MatchString(model) {
			return tierDefault
		}
	}
	return model
}
