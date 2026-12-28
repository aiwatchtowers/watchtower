package sources

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"math"
	"slices"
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
	maxUsageLimits = 20
	maxUsageLabel  = 80
	maxUsageKey    = 80
	maxUsagePlan   = 80
)

// usageMinGap is the default rebuild gap. The spend moves with every AI call,
// so on a busy tower each rebuild is one more save, and every save costs the
// hosted relay row writes. A write right after a build is served from the
// cache until the first pass at least usageMinGap after that build, so a
// change reaches the published record within FullDiffEvery + usageMinGap
// (6 min) of the write.
const usageMinGap = 5 * hubslices.FullDiffEvery

// usageRetryGap is the gap after a build with a failed read, so one busy
// database does not leave an error on the phone for usageMinGap. It doubles
// with each such build in a row, up to the full gap: a read that stays broken
// must not keep the record on the short gap.
const usageRetryGap = hubslices.FullDiffEvery / 2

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
	// Start and End bound the window the period totals, as the Mac drew it:
	// today runs from the Mac's local midnight to the next one, 7d and 30d
	// end at the build time. The phone reads "today" and "counted since"
	// from them instead of its own calendar.
	Start wire.Time `json:"start"`
	End   wire.Time `json:"end"`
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
	MinGap time.Duration // 0 = usageMinGap (5 min)
}

// Usage is the `usage` slice (#2819), one record `usage-tower`: every
// source's plan limits as planusage.ReadStatus publishes them (never
// fetched here, never written) and the tower's AI spend for today, 7 days
// and 30 days. Every commit marks the kind dirty and the spend reads the
// whole ledger, so the payload is rebuilt at most once per MinGap (sooner
// after a failed read, usageRetryGap); in between Items serves the last one
// (a change shows within one full-diff period plus the gap). A rebuild whose
// only change is the clock keeps the cached bytes, so an idle tower is not
// republished. A failed plan read is that provider's `error`/`storage`, a
// failed spend `spend: null` with a spend_error class: no error text reaches
// the phone. Wire shape: the Kit's UsageSnapshot.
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
	// content is the cached payload without its clock fields (see
	// usageContent): a rebuild whose content matches keeps the cached bytes.
	content []byte
	// failing remembers which reads failed on the last build, so a lasting
	// failure is logged once when it starts, not on every rebuild.
	failing map[string]bool
	// gap is set by a finished build only: a cancelled one keeps the old item
	// and its gap. retry is the last gap after a failed read (nextGap).
	gap, retry time.Duration
}

// logChange logs msg when the read named key starts failing; a success
// (err nil) clears it so the next failure logs again.
func (s *usageSource) logChange(key string, err error, format string, args ...any) {
	if err == nil {
		delete(s.failing, key)
		return
	}
	if s.failing[key] {
		return
	}
	if s.failing == nil {
		s.failing = map[string]bool{}
	}
	s.failing[key] = true
	log.Printf(format, append(args, err)...)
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
	Title       string       `json:"title"` // product name on screens, from the planusage registry
	Tool        string       `json:"tool"`  // the tool that spends the plan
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
	KeyClipped      *bool      `json:"key_clipped,omitempty"`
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
	if s.item != nil && !now.Before(s.built) && now.Sub(s.built) < s.gap {
		return []hubslices.Item{*s.item}, nil
	}
	p, err := s.build(ctx, now)
	if err != nil {
		return nil, err
	}
	content, err := usageContent(p)
	if err != nil {
		return nil, err
	}
	s.built = now
	s.gap = s.nextGap()
	if s.item != nil && bytes.Equal(content, s.content) {
		return []hubslices.Item{*s.item}, nil
	}
	b, err := wire.Marshal(p)
	if err != nil {
		return nil, err
	}
	item := hubslices.Item{ID: usageRecordID, Payload: b}
	s.item, s.content = &item, content
	return []hubslices.Item{item}, nil
}

// nextGap is the least time from the build just finished to the next one.
func (s *usageSource) nextGap() time.Duration {
	if len(s.failing) == 0 {
		s.retry = 0
		return s.o.MinGap
	}
	s.retry = min(max(2*s.retry, usageRetryGap), s.o.MinGap)
	return s.retry
}

// usageContent is the payload without what moves with the clock alone:
// generated_at and the rolling periods' start and end. The publisher saves
// on a payload change, so an idle tower would otherwise republish on every
// rebuild; with it, a rebuild that changed nothing else keeps the cached
// bytes. Today's start and end stay in, so the Mac's day change publishes.
func usageContent(p usagePayload) ([]byte, error) {
	p.GeneratedAt = wire.Time{}
	if p.Spend != nil {
		spend := *p.Spend
		spend.Periods = slices.Clone(spend.Periods)
		for i := range spend.Periods {
			if spend.Periods[i].Period != "today" {
				spend.Periods[i].Start, spend.Periods[i].End = wire.Time{}, wire.Time{}
			}
		}
		p.Spend = &spend
	}
	return wire.Marshal(p)
}

// build reads the plans and the spend into the payload. A cancelled
// context (the hub stopping) is an error: nothing half-read is published or
// cached.
func (s *usageSource) build(ctx context.Context, now time.Time) (usagePayload, error) {
	p := usagePayload{Schema: usageSchema, GeneratedAt: wire.Time{Time: now.UTC()}, PlansEnabled: true}
	if s.o.PlansEnabled != nil {
		on, err := s.o.PlansEnabled()
		s.logChange("setting", err, "hub slices: usage: reading the plan limits setting (published as on): %v")
		if err == nil {
			p.PlansEnabled = on
		}
	}
	for _, provider := range planusage.Sources() {
		if plan, ok := s.plan(provider, p.PlansEnabled, now); ok {
			p.Plans = append(p.Plans, plan)
		}
	}
	if s.o.Spend == nil {
		p.SpendError = "unavailable"
	} else if spend, err := s.o.Spend(ctx, now); err != nil {
		if ctx.Err() != nil {
			return usagePayload{}, ctx.Err()
		}
		s.logChange("spend", err, "hub slices: usage: building the AI spend: %v")
		p.SpendError = "failed"
	} else {
		s.logChange("spend", nil, "")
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
		return usagePayload{}, err
	}
	return p, nil
}

// plan is one provider's entry: PublicStatus' state, reason, plan, fetch
// time and limits, never its LastError or Breakdown. ok is false for an
// optional source that was never read: the phone shows no card for it.
func (s *usageSource) plan(provider string, enabled bool, now time.Time) (plan usagePlan, ok bool) {
	out := usagePlan{Provider: provider, Title: planusage.SourceTitle(provider), Tool: planusage.SourceTool(provider), Limits: []usageLimit{}}
	st, err := planusage.ReadStatus(s.o.DB, provider, enabled, now)
	s.logChange("plan:"+provider, err, "hub slices: usage: reading the %s plan limits: %v", provider)
	switch {
	case err != nil:
		out.State, out.Reason = "error", "storage"
		return out, true
	case planusage.NeverRead(provider, st):
		return usagePlan{}, false
	case st == nil:
		out.State, out.Reason = "unavailable", "not_fetched"
		return out, true
	}
	out.State = usageState(st.State)
	out.Reason = st.Reason
	out.Plan, out.PlanClipped = clipText(st.Plan, maxUsagePlan)
	out.FetchedAt = wireTime(st.FetchedAt)
	limits, more := keepMostRestrictive(st.Limits, maxUsageLimits)
	if more != nil {
		out.LimitsMore = *more
	}
	for _, l := range limits {
		ul := usageLimit{WindowMins: l.WindowDurationMinutes, Percent: usagePercent(l.Percent),
			ResetsAt: wireTime(l.ResetsAt), Primary: usagePrimary(l.Key)}
		ul.Key, ul.KeyClipped = usageKey(l.Key)
		ul.Label, ul.LabelClipped = clipText(l.Label, maxUsageLabel)
		if l.Projection.Drawable {
			ul.ProjectionState, ul.HitAt = l.Projection.State, wireTime(l.Projection.HitAt)
		}
		out.Limits = append(out.Limits, ul)
	}
	return out, true
}

// usagePercent is a limit's percent on the wire, rounded, except that a
// window under 100 % never rounds up to 100: the phone reads 100 as reached.
func usagePercent(raw float64) int {
	pct := int(math.Round(raw))
	if raw < 100 && pct >= 100 {
		return 99
	}
	return pct
}

func usagePrimary(key string) bool { return key == "session" || key == "weekly_all" }

// usageKey is the limit's key on the wire. A key past maxUsageKey runes
// keeps its head and ends in "~" plus the first 8 hex digits of the full
// key's SHA-256: two long keys of one bucket that differ only in the cut
// tail stay distinct, and a key reads the same on every rebuild.
func usageKey(key string) (string, *bool) {
	runes := []rune(key)
	if len(runes) <= maxUsageKey {
		return key, nil
	}
	sum := sha256.Sum256([]byte(key))
	digest := hex.EncodeToString(sum[:4])
	clipped := true
	return string(runes[:maxUsageKey-1-len(digest)]) + "~" + digest, &clipped
}

// keepMostRestrictive drops the least telling limits past the cap. It ranks
// a reached window (100 %) first, then a drawable will_hit projection by
// the earliest hit, then the primary windows, then the highest percent;
// ties keep the stored order. The kept limits come back in their stored
// order, so the cap never reorders what the phone shows; more is the number
// dropped (nil = none).
func keepMostRestrictive(limits []planusage.PublicLimit, limit int) ([]planusage.PublicLimit, *int) {
	if len(limits) <= limit {
		return limits, nil
	}
	idx := make([]int, len(limits))
	for i := range idx {
		idx[i] = i
	}
	slices.SortStableFunc(idx, func(i, j int) int {
		return compareRestrictive(limits[i], limits[j])
	})
	kept, _ := clipList(idx, limit)
	kept = slices.Clone(kept)
	slices.Sort(kept)
	out := make([]planusage.PublicLimit, 0, len(kept))
	for _, i := range kept {
		out = append(out, limits[i])
	}
	more := len(limits) - len(out)
	return out, &more
}

// compareRestrictive orders a before b (-1) when a is the more telling limit.
func compareRestrictive(a, b planusage.PublicLimit) int {
	if c := preferTrue(a.Percent >= 100, b.Percent >= 100); c != 0 {
		return c
	}
	ha, hb := usageHit(a), usageHit(b)
	if c := preferTrue(ha != nil, hb != nil); c != 0 {
		return c
	}
	if ha != nil && hb != nil && !ha.Equal(*hb) {
		return ha.Compare(*hb)
	}
	if c := preferTrue(usagePrimary(a.Key), usagePrimary(b.Key)); c != 0 {
		return c
	}
	switch {
	case a.Percent > b.Percent:
		return -1
	case a.Percent < b.Percent:
		return 1
	}
	return 0
}

// usageHit is the time a drawable will_hit projection reaches the limit,
// nil for any other projection.
func usageHit(l planusage.PublicLimit) *time.Time {
	if !l.Projection.Drawable || l.Projection.State != "will_hit" {
		return nil
	}
	return l.Projection.HitAt
}

// preferTrue orders the side that is true first.
func preferTrue(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return -1
	}
	return 1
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
