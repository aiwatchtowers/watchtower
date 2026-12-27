package planusage

import (
	"context"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/harness"
)

// Subscription sources describe published quota data, independently of the AI
// transport configuration. A source owns its storage, identity and history
// policy; aggregation applies the same freshness and projection gates to all.
type subscriptionRow struct {
	status               *db.PlanUsageStatus
	scope                string
	identityKnown        bool
	ordinaryUsageAllowed *bool
}
type subscriptionSource struct {
	title            string // the product's name on screens: "Claude"
	tool             string // the tool that spends it: "Claude Code"
	optional         bool   // quiet until its first reading (harness.PlanUsageCopy.Optional)
	identityRequired bool
	load             func(ReadStore) (subscriptionRow, error)
	normalize        func(WindowLimit) WindowLimit
	history          func(ReadStore, subscriptionRow, string, time.Time, time.Time, time.Time) ([]db.PlanUsageSample, error)
}

var subscriptionSourceOrder = []string{"claude", "codex"}
var subscriptionSources = map[string]subscriptionSource{
	"claude": {
		title: "Claude",
		tool:  "Claude Code",
		load: func(store ReadStore) (subscriptionRow, error) {
			status, err := store.GetPlanUsageStatus()
			return subscriptionRow{status: status, identityKnown: true}, err
		},
		normalize: groupedWindow,
		history: func(store ReadStore, _ subscriptionRow, key string, since, fetched, reset time.Time) ([]db.PlanUsageSample, error) {
			return store.PlanUsageHistory(key, since, fetched, reset)
		},
	},
	"codex": {
		title:            "Codex",
		tool:             "Codex",
		identityRequired: true,
		load: func(store ReadStore) (subscriptionRow, error) {
			row, err := store.GetCodexPlanUsageStatus()
			if err != nil || row == nil {
				return subscriptionRow{}, err
			}
			return subscriptionRow{status: &row.PlanUsageStatus, scope: row.Scope, identityKnown: row.IdentityKnown, ordinaryUsageAllowed: row.OrdinaryUsageAllowed}, nil
		},
		normalize: func(l WindowLimit) WindowLimit { return l },
		history: func(store ReadStore, row subscriptionRow, key string, since, fetched, reset time.Time) ([]db.PlanUsageSample, error) {
			return store.CodexPlanUsageHistory(row.scope, key, since, fetched, reset)
		},
	},
}

// ModuleSources are the harness modules, in registry order, whose limits the
// generic poller reads and stores: every one outside the table above that has
// Caps.Quota, the PlanUsage facet and a plan-usage presentation.
func ModuleSources() []harness.Harness {
	var out []harness.Harness
	for _, h := range harness.All() {
		if _, ok := moduleSource(h); ok {
			out = append(out, h)
		}
	}
	return out
}

// modulePlanCopy is a module source's presentation; ok is false for a
// harness that is none.
func modulePlanCopy(h harness.Harness) (harness.PlanUsageCopy, bool) {
	if _, own := subscriptionSources[string(h.ID())]; own || !h.Caps().Quota {
		return harness.PlanUsageCopy{}, false
	}
	if _, reads := harness.As[harness.PlanUsage](h); !reads {
		return harness.PlanUsageCopy{}, false
	}
	p, ok := harness.As[harness.Presenter](h)
	if !ok {
		return harness.PlanUsageCopy{}, false
	}
	usage := p.Presentation().PlanUsage
	return usage, usage.HasUsage
}

// moduleSource is a module's source: unscoped rows under its id, in the
// stored form of Claude's.
func moduleSource(h harness.Harness) (subscriptionSource, bool) {
	usage, ok := modulePlanCopy(h)
	if !ok {
		return subscriptionSource{}, false
	}
	id := string(h.ID())
	return subscriptionSource{
		title:    usage.Title,
		tool:     h.Info().ProductName,
		optional: usage.Optional,
		load: func(store ReadStore) (subscriptionRow, error) {
			status, err := store.PlanUsageOf(id).GetPlanUsageStatusContext(context.Background())
			return subscriptionRow{status: status, identityKnown: true}, err
		},
		normalize: groupedWindow,
		history: func(store ReadStore, _ subscriptionRow, key string, since, fetched, reset time.Time) ([]db.PlanUsageSample, error) {
			return store.PlanUsageOf(id).PlanUsageHistory(key, since, fetched, reset)
		},
	}, true
}

// groupedWindow gives a stored limit the window length of its group.
func groupedWindow(l WindowLimit) WindowLimit {
	return ClaudeWindowLimit(Limit{Key: l.Key, Label: l.Label, Group: l.Group, Percent: l.Percent, ResetsAt: l.ResetsAt, Projection: l.Projection})
}

// findSource is the source called name.
func findSource(name string) (subscriptionSource, bool) {
	if src, ok := subscriptionSources[name]; ok {
		return src, true
	}
	if h, err := harness.Lookup(harness.ID(name)); err == nil && name != "" {
		return moduleSource(h)
	}
	return subscriptionSource{}, false
}

// Sources returns the stable public subscription order, without exposing the
// registry: the table's sources, then the modules'.
func Sources() []string {
	out := append([]string(nil), subscriptionSourceOrder...)
	for _, h := range ModuleSources() {
		out = append(out, string(h.ID()))
	}
	return out
}

// SourceTitle is a subscription's product name on screens ("Claude"); an
// unknown source reads as its own name.
func SourceTitle(name string) string {
	if src, ok := findSource(name); ok {
		return src.title
	}
	return name
}

// SourceTool is the tool that spends a subscription ("Claude Code"); an
// unknown source reads as its own name.
func SourceTool(name string) string {
	if src, ok := findSource(name); ok {
		return src.tool
	}
	return name
}

// HasSource validates a subscription product, not an AI transport.
func HasSource(name string) bool { _, ok := findSource(name); return ok }
