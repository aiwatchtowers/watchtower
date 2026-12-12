package sources

import (
	"context"
	"log"
	"math"
	"sync"
	"time"

	"watchtower/internal/db"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/wire"
	"watchtower/internal/planusage"
)

// Caps and constants of the usage slice (#2819).
const (
	usageRecordID  = "tower"
	usageSchema    = 1
	usageMinGap    = 60 * time.Second
	maxUsageLimits = 20
	maxUsageLabel  = 80
	maxUsagePlan   = 80
)

// UsageSpend is the tower's AI spend the usage record carries: the LLM
// usage report (`watchtower usage llm`) reduced to totals, one period each.
type UsageSpend struct {
	LedgerSince time.Time          // zero = nothing recorded yet
	Periods     []UsageSpendPeriod // "today", "7d", "30d", in that order
}

// UsageSpendPeriod is one period's spend: the four sections' costs and
// their total (nil = no priced call), tokens and calls over all four.
type UsageSpendPeriod struct {
	Period           string   `json:"period"`
	CostUSD          *float64 `json:"cost_usd"`
	CostIsEstimate   bool     `json:"cost_is_estimate"`
	CostIsLowerBound bool     `json:"cost_is_lower_bound"`
	Tokens           int64    `json:"tokens"`
	Calls            int64    `json:"calls"`
	Watchtower       *float64 `json:"watchtower"`
	OwnAutomations   *float64 `json:"own_automations"`
	Chats            *float64 `json:"chats"`
	Workbenches      *float64 `json:"workbenches"`
}

// UsageOptions wire the usage source. DB is required.
type UsageOptions struct {
	DB *db.DB
	// PlansEnabled (nil = enabled) reads the Mac's plan limits setting; a
	// read error counts as enabled (a storage failure, not the feature off).
	PlansEnabled func() (bool, error)
	// Spend (nil = spend_error "unavailable") builds the AI spend.
	Spend  func(ctx context.Context, now time.Time) (UsageSpend, error)
	Now    func() time.Time
	MinGap time.Duration // 0 = 60 s
}

// Usage is the `usage` slice (#2819), one record `usage-tower`: the Claude
// and Codex plan limits as planusage.ReadStatus publishes them (never
// fetched here, never written) and the tower's AI spend for today, 7 days
// and 30 days. Every commit marks the kind dirty and the spend reads the
// whole ledger, so the payload is rebuilt at most once per MinGap; in
// between Items serves the last one. A failed plan read is that provider's
// `error`/`storage`, a failed spend `spend: null` with a spend_error class:
// no error text reaches the phone. Wire shape: the Kit's UsageSnapshot.
func Usage(o UsageOptions) hubslices.Source {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.MinGap <= 0 {
		o.MinGap = usageMinGap
	}
	return &usageSource{o: o}
}

type usageSource struct {
	o     UsageOptions
	mu    sync.Mutex
	built time.Time
	item  *hubslices.Item
}

type usagePayload struct {
	Schema       int           `json:"schema"`
	GeneratedAt  wire.Time     `json:"generated_at"`
	PlansEnabled bool          `json:"plans_enabled"`
	Plans        []usagePlan   `json:"plans"`
	Spend        *usageSpendJS `json:"spend"`
	SpendError   string        `json:"spend_error"`
}

type usagePlan struct {
	Provider    string       `json:"provider"`
	State       string       `json:"state"` // ok | off | unavailable | error
	Reason      string       `json:"reason"`
	Plan        string       `json:"plan"`
	PlanClipped *bool        `json:"plan_clipped,omitempty"`
	FetchedAt   *wire.Time   `json:"fetched_at"`
	Limits      []usageLimit `json:"limits"`
	LimitsMore  int          `json:"limits_more"`
}

type usageLimit struct {
	Key             string     `json:"key"`
	Label           string     `json:"label"`
	LabelClipped    *bool      `json:"label_clipped,omitempty"`
	WindowMins      *int64     `json:"window_mins"`
	Percent         int        `json:"percent"`
	ResetsAt        *wire.Time `json:"resets_at"`
	Primary         bool       `json:"primary"`
	ProjectionState string     `json:"projection_state"`
	HitAt           *wire.Time `json:"hit_at"`
}

type usageSpendJS struct {
	LedgerSince *wire.Time         `json:"ledger_since"`
	Periods     []UsageSpendPeriod `json:"periods"`
}

func (s *usageSource) Kind() hubslices.Kind { return hubslices.KindUsage }

func (s *usageSource) Items(ctx context.Context) ([]hubslices.Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.o.Now()
	if s.item != nil && !now.Before(s.built) && now.Sub(s.built) < s.o.MinGap {
		return []hubslices.Item{*s.item}, nil
	}
	b, err := s.build(ctx, now)
	if err != nil {
		return nil, err
	}
	item := hubslices.Item{ID: usageRecordID, Payload: b}
	s.item, s.built = &item, now
	return []hubslices.Item{item}, nil
}

// build reads the plans and the spend into the encoded payload. A cancelled
// context (the hub stopping) is an error: nothing half-read is published or
// cached.
func (s *usageSource) build(ctx context.Context, now time.Time) ([]byte, error) {
	p := usagePayload{Schema: usageSchema, GeneratedAt: wire.Time{Time: now.UTC()}, PlansEnabled: true}
	if s.o.PlansEnabled != nil {
		on, err := s.o.PlansEnabled()
		if err != nil {
			log.Printf("hub slices: usage: reading the plan limits setting (published as on): %v", err)
		} else {
			p.PlansEnabled = on
		}
	}
	for _, provider := range planusage.Sources() {
		p.Plans = append(p.Plans, s.plan(provider, p.PlansEnabled, now))
	}
	if s.o.Spend == nil {
		p.SpendError = "unavailable"
	} else if spend, err := s.o.Spend(ctx, now); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		log.Printf("hub slices: usage: building the AI spend: %v", err)
		p.SpendError = "failed"
	} else {
		js := &usageSpendJS{Periods: spend.Periods}
		if js.Periods == nil {
			js.Periods = []UsageSpendPeriod{}
		}
		if !spend.LedgerSince.IsZero() {
			js.LedgerSince = &wire.Time{Time: spend.LedgerSince.UTC()}
		}
		p.Spend = js
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return wire.Marshal(p)
}

// plan is one provider's entry: PublicStatus' state, reason, plan, fetch
// time and limits, never its LastError or Breakdown.
func (s *usageSource) plan(provider string, enabled bool, now time.Time) usagePlan {
	out := usagePlan{Provider: provider, Limits: []usageLimit{}}
	st, err := planusage.ReadStatus(s.o.DB, provider, enabled, now)
	switch {
	case err != nil:
		log.Printf("hub slices: usage: reading the %s plan limits: %v", provider, err)
		out.State, out.Reason = "error", "storage"
		return out
	case st == nil:
		out.State, out.Reason = "unavailable", "not_fetched"
		return out
	}
	out.State = usageState(st.State)
	out.Reason = st.Reason
	out.Plan, out.PlanClipped = clipText(st.Plan, maxUsagePlan)
	out.FetchedAt = wireTime(st.FetchedAt)
	limits, more := clipList(st.Limits, maxUsageLimits)
	if more != nil {
		out.LimitsMore = *more
	}
	for _, l := range limits {
		ul := usageLimit{Key: l.Key, WindowMins: l.WindowDurationMinutes, Percent: int(math.Round(l.Percent)),
			ResetsAt: wireTime(l.ResetsAt), Primary: l.Key == "session" || l.Key == "weekly_all"}
		ul.Label, ul.LabelClipped = clipText(l.Label, maxUsageLabel)
		if l.Projection.Drawable {
			ul.ProjectionState, ul.HitAt = l.Projection.State, wireTime(l.Projection.HitAt)
		}
		out.Limits = append(out.Limits, ul)
	}
	return out
}

// usageState is PublicStatus.State on the wire: stale reads as ok (the
// phone judges staleness from fetched_at) and disabled as off.
func usageState(state string) string {
	switch state {
	case "ok", "stale":
		return "ok"
	case "unavailable", "error":
		return state
	case "disabled":
		return "off"
	}
	return "error"
}

func wireTime(t *time.Time) *wire.Time {
	if t == nil {
		return nil
	}
	return &wire.Time{Time: t.UTC()}
}
