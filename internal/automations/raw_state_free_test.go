package automations_test

import (
	"slices"
	"testing"

	"watchtower/internal/automations/automationstest"
	"watchtower/internal/db"
)

// An earlier snapshot that no longer parses counts as every source. A value set
// without reading the old one first is free of it; one read and set back is not.
func TestState_FreeOfAnUnreadableSnapshot(t *testing.T) {
	for name, tc := range map[string]struct {
		first string
		want  []string
	}{
		"set anew":          {`state.set("v", "new")`, nil},
		"read and set back": {`state.set("v", state.get("v"))`, []string{"email", "meetings", "slack"}},
	} {
		t.Run(name, func(t *testing.T) {
			agent := &automationstest.FakeAgent{}
			f := newExFixture(t, exOpts{backends: rawToolBackends(agent)})
			a := f.seedText(t, "raw", withoutMail(rawToolRecipe(
				`if (state.get("done")) { agent(state.get("v")); } else { `+tc.first+`; state.set("done", true); } return 1`)), false)
			f.ranBefore(t, a, db.TriggerCatchUp, "not a recipe")
			setState(t, f.d, a.ID, `{"v":"old"}`)
			for range 2 {
				id := f.enqueue(t, a, db.TriggerManual)
				f.step(t, 1)
				f.wantRun(t, id, db.RunSucceeded, "")
			}
			reqs := agent.Requests()
			if len(reqs) != 1 {
				t.Fatalf("%d requests; want 1", len(reqs))
			}
			got := slices.Clone(reqs[0].RawSources)
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("sources %v; want %v", got, tc.want)
			}
		})
	}
}
