package automations_test

import (
	"slices"
	"strings"
	"testing"

	"watchtower/internal/automations"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// An instruction of unknown origin may quote any source, in the recipe as it is
// or as it once ran. The recipe's own runs refuse nothing because of it.
func TestRecipeRawSources_InstructionOfUnknownOrigin(t *testing.T) {
	plain := withoutMail(rawToolRecipe(`agent(String(state.get("v"))); return 1`))
	marked := strings.Replace(plain, "permissions:\n", automations.InstructionOriginLine+"\npermissions:\n", 1)
	for name, tc := range map[string]struct {
		recipe string
		past   []string
		want   []string
	}{
		"now":              {marked, nil, tools.AllLocalSources()},
		"now and before":   {marked, []string{marked}, tools.AllLocalSources()},
		"dropped since":    {plain, []string{marked, plain}, tools.AllLocalSources()},
		"never":            {plain, []string{plain}, nil},
		"no longer parses": {strings.Replace(marked, "name:", "nome:", 1), nil, tools.AllLocalSources()},
	} {
		t.Run(name, func(t *testing.T) {
			agent := &automationstest.FakeAgent{}
			f := newExFixture(t, exOpts{backends: rawToolBackends(agent)})
			a := f.seedText(t, "raw", tc.recipe, name == "no longer parses")
			for _, text := range tc.past {
				f.ranBefore(t, a, db.TriggerCatchUp, text)
			}
			if got := automations.RecipeRawSources(f.d, &a, f.reg); !slices.Equal(got, tc.want) {
				t.Errorf("%v; want %v", got, tc.want)
			}
			if got := automations.InstructionOriginUnknown(f.d, &a); got != (tc.want != nil) {
				t.Errorf("unknown origin = %v", got)
			}
			if len(tc.past) == 0 {
				return
			}
			setState(t, f.d, a.ID, `{"v":"text"}`)
			id := f.enqueue(t, a, db.TriggerManual)
			f.step(t, 1)
			f.wantRun(t, id, db.RunSucceeded, "")
			if reqs := agent.Requests(); len(reqs) != 1 || len(reqs[0].RawSources) != 0 {
				t.Errorf("requests = %+v; want one without raw sources", reqs)
			}
		})
	}
}
