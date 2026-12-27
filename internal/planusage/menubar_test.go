package planusage

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func menuCopies(p string) (MenuCopy, bool) {
	switch p {
	case "claude":
		return MenuCopy{Title: "Claude", Layout: LayoutCompact}, true
	case "codex":
		return MenuCopy{Title: "Codex", Layout: LayoutGrouped}, true
	}
	return MenuCopy{}, false
}

func TestMenuBar(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	fresh := now.Add(-time.Minute)
	old := now.Add(-time.Hour)
	week, fiveH := int64(10080), int64(300)
	hit := now.Add(time.Hour)
	status := func(state string, fetched *time.Time, limits ...PublicLimit) *PublicStatus {
		return &PublicStatus{State: state, FetchedAt: fetched, Limits: limits}
	}
	claude := func(s *PublicStatus) ProviderResult { return ProviderResult{Provider: "claude", Status: s} }
	codex := func(s *PublicStatus) ProviderResult { return ProviderResult{Provider: "codex", Status: s} }
	cases := []struct {
		name string
		rs   []ProviderResult
		want string
	}{
		{"nothing", nil, ""},
		{"compact fresh", []ProviderResult{claude(status("ok", &fresh,
			PublicLimit{Key: "weekly_all", Percent: 12.4}, PublicLimit{Key: "session", Percent: 40.5}))},
			"Claude 5h 41% · 7d 12%"},
		{"compact warning at 70", []ProviderResult{claude(status("ok", &fresh, PublicLimit{Key: "session", Percent: 70}))},
			"⚠︎ Claude 5h 70%"},
		{"compact stale keeps numbers, no warning", []ProviderResult{claude(status("stale", &old, PublicLimit{Key: "session", Percent: 90}))},
			"Claude 5h 90%"},
		{"compact unavailable", []ProviderResult{claude(status("unavailable", &fresh, PublicLimit{Key: "session", Percent: 9}))}, ""},
		{"grouped most restrictive", []ProviderResult{codex(status("ok", &fresh,
			PublicLimit{Key: "a", Percent: 30, WindowDurationMinutes: &fiveH},
			PublicLimit{Key: "b", Percent: 20, WindowDurationMinutes: &week,
				Projection: PublicProjection{State: "will_hit", Drawable: true, HitAt: &hit}}))},
			"⚠︎ Codex 7d 20%"},
		{"grouped stale hides", []ProviderResult{codex(status("ok", &old, PublicLimit{Key: "a", Percent: 30}))}, ""},
		{"both, unknown provider left out", []ProviderResult{
			claude(status("ok", &fresh, PublicLimit{Key: "session", Percent: 1})),
			{Provider: "other", Status: status("ok", &fresh, PublicLimit{Key: "session", Percent: 99})},
			codex(status("ok", &fresh, PublicLimit{Key: "a", Percent: 5}))},
			"Claude 5h 1% · Codex Quota 5%"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, MenuBar(Envelope{Providers: c.rs}, menuCopies, now))
		})
	}
}
