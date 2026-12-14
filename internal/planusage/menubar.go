package planusage

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// Layouts of a subscription's menu-bar part (harness.PlanUsageCopy.Layout).
const (
	// LayoutCompact shows the 5-hour and the weekly limit, saved numbers
	// included while a refresh is stale or failed.
	LayoutCompact = "compact"
	// LayoutGrouped shows the most restrictive limit of a fresh reading.
	LayoutGrouped = "grouped"
)

// MenuCopy is how one subscription reads in the menu bar: its title and
// layout, from the module's presentation row.
type MenuCopy struct {
	Title  string
	Layout string
}

// MenuBar is the menu-bar text of the plan limits ("Claude 5h 40% · 7d 12%
// · Codex 7d 80%", "⚠︎ " first when a limit is near or will be hit), the Go
// twin of the Desktop's PlansPresentation.menuBar; "" when no subscription
// has a number to show. copyOf answers a provider's copy; a provider it
// does not know (ok=false) is left out.
func MenuBar(env Envelope, copyOf func(provider string) (MenuCopy, bool), now time.Time) string {
	var parts []string
	warning := false
	for _, r := range env.Providers {
		c, ok := copyOf(r.Provider)
		if !ok || r.Status == nil {
			continue
		}
		var text string
		var warn bool
		switch c.Layout {
		case LayoutCompact:
			text, warn = compactPart(r.Status, now)
		case LayoutGrouped:
			text, warn = groupedPart(r.Status, now)
		}
		if text == "" {
			continue
		}
		title := c.Title
		if title == "" {
			title = SourceTitle(r.Provider)
		}
		parts = append(parts, title+" "+text)
		warning = warning || warn
	}
	if len(parts) == 0 {
		return ""
	}
	prefix := ""
	if warning {
		prefix = "⚠︎ "
	}
	return prefix + strings.Join(parts, " · ")
}

func menuStale(s *PublicStatus, now time.Time) bool {
	if s.State != "ok" || s.FetchedAt == nil {
		return true
	}
	return now.Sub(*s.FetchedAt) > 900*time.Second || s.FetchedAt.After(now.Add(time.Minute))
}

func willHit(l PublicLimit) bool { return l.Projection.Drawable && l.Projection.State == "will_hit" }

func pct(p float64) int { return int(math.Round(p)) }

func compactPart(s *PublicStatus, now time.Time) (string, bool) {
	switch s.State {
	case "ok", "stale", "error":
	default:
		return "", false
	}
	var parts []string
	warn := false
	stale := menuStale(s, now)
	for _, k := range []struct{ key, short string }{{"session", "5h"}, {"weekly_all", "7d"}} {
		for _, l := range s.Limits {
			if l.Key != k.key {
				continue
			}
			parts = append(parts, fmt.Sprintf("%s %d%%", k.short, pct(l.Percent)))
			if !stale {
				warn = warn || l.Percent >= 70 || willHit(l)
			}
			break
		}
	}
	return strings.Join(parts, " · "), warn
}

func groupedPart(s *PublicStatus, now time.Time) (string, bool) {
	if menuStale(s, now) || len(s.Limits) == 0 {
		return "", false
	}
	limits := append([]PublicLimit(nil), s.Limits...)
	sort.SliceStable(limits, func(i, j int) bool { return moreRestrictive(limits[i], limits[j]) })
	c := limits[0]
	return fmt.Sprintf("%s %d%%", windowShort(c.WindowDurationMinutes), pct(c.Percent)), c.Percent >= 100 || willHit(c)
}

// moreRestrictive: a hit limit first, then one that will be hit (sooner
// first), then the higher percent, then the key.
func moreRestrictive(a, b PublicLimit) bool {
	aHit, bHit := a.Percent >= 100, b.Percent >= 100
	if aHit != bHit {
		return aHit
	}
	aWill, bWill := willHit(a), willHit(b)
	if aWill != bWill {
		return aWill
	}
	if aWill && a.Projection.HitAt != nil && b.Projection.HitAt != nil && !a.Projection.HitAt.Equal(*b.Projection.HitAt) {
		return a.Projection.HitAt.Before(*b.Projection.HitAt)
	}
	if !aHit && !aWill && a.Percent != b.Percent {
		return a.Percent > b.Percent
	}
	return a.Key < b.Key
}

func windowShort(minutes *int64) string {
	if minutes == nil || *minutes <= 0 {
		return "Quota"
	}
	m := *minutes
	switch {
	case m%1440 == 0:
		return fmt.Sprintf("%dd", m/1440)
	case m%60 == 0:
		return fmt.Sprintf("%dh", m/60)
	}
	return fmt.Sprintf("%dm", m)
}
