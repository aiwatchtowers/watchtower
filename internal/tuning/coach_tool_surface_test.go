package tuning

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/coach"
	"watchtower/internal/db"
)

var updateToolSurface = flag.Bool("update", false, "rewrite testdata/coach_tool_surface.golden.json")

// legacyDestinations is every destination value the coach's LLM tools have
// ever taken: the tool surface keeps them whatever the table stores.
var legacyDestinations = []string{
	coach.DestSession, coach.DestProcedure, coach.DestChat, coach.DestPromptAdd,
	coach.DestSettingsAllow, coach.DestClaudeMDUser, coach.DestClaudeSkillUser, coach.DestCodexSkillUser,
	coach.DestPackOverlay, coach.DestCodexAgentsMDUser, coach.DestCodexRulesAllow,
	coach.DestRepoClaudeMD, coach.DestRepoAgentsMD, coach.DestRepoClaudeSkill, coach.DestRepoCodexSkill,
	coach.DestRepoWorkflow,
}

// TestCoachToolSurfaceUnchanged pins what the tuning chat's model sees: every
// tool's name, description and input schema, and what the destination-bearing
// tools return for rows of every legacy destination value — listed, filtered
// by each value, and filed through propose_tuning_edit. The golden was
// captured before coach_proposals stored the neutral (destination, harness)
// pair (harness modules, Task 8); a diff here is a change of the LLM tool
// surface. A tool registered without a golden entry fails too.
func TestCoachToolSurfaceUnchanged(t *testing.T) {
	f := proposeFixture(t)
	got := map[string]any{}

	var surface []map[string]any
	for _, tl := range append(ReadTools(f.deps), ProposalTools(f.deps)...) {
		schema, err := json.Marshal(tl.InputSchema)
		require.NoError(t, err)
		surface = append(surface, map[string]any{"name": tl.Name, "description": tl.Description,
			"schema": json.RawMessage(schema)})
	}
	got["tools"] = surface

	for i, dest := range legacyDestinations {
		p := db.CoachProposal{Fingerprint: "fp-" + dest, Kind: "add", Destination: dest, Title: "t " + dest,
			Why: "w", Metric: "corrections", BeforeText: "b", AfterText: "a", Sources: 2, Origin: "weekly"}
		if strings.Contains(dest, "skill") || dest == coach.DestPackOverlay {
			p.Skill = fmt.Sprintf("s%d", i)
		}
		if dest == coach.DestPromptAdd {
			p.PromptID = "digest.channel"
		}
		_, err := f.d.InsertCoachProposal(p, testNow)
		require.NoError(t, err)
	}
	listed, err := f.call(t, "list_coach_proposals", `{"limit":100}`)
	require.NoError(t, err)
	got["list_all"] = listed
	byDest := map[string]any{}
	for _, dest := range legacyDestinations {
		res, err := f.call(t, "list_coach_proposals", fmt.Sprintf(`{"destination":%q}`, dest))
		require.NoError(t, err)
		byDest[dest] = res
	}
	got["list_by_destination"] = byDest
	one, err := f.call(t, "list_coach_proposals", `{"id":5}`)
	require.NoError(t, err)
	got["list_one"] = one

	_, err = f.propose(0, skillEdit(nil))
	require.NoError(t, err)
	proposed, err := f.call(t, "list_coach_proposals", fmt.Sprintf(`{"destination":%q}`, coach.DestClaudeSkillUser))
	require.NoError(t, err)
	got["proposed"] = proposed

	for _, name := range []string{"list_skills", "get_agent_instructions"} {
		res, err := f.call(t, name, `{}`)
		require.NoError(t, err)
		got[name] = res
	}

	raw, err := json.MarshalIndent(got, "", "  ")
	require.NoError(t, err)
	text := normalizePaths(string(raw), f)
	path := filepath.Join("testdata", "coach_tool_surface.golden.json")
	if *updateToolSurface {
		require.NoError(t, os.MkdirAll("testdata", 0o755))
		require.NoError(t, os.WriteFile(path, []byte(text+"\n"), 0o600))
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(want), text+"\n")

	var golden struct {
		Tools []struct{ Name string } `json:"tools"`
	}
	require.NoError(t, json.Unmarshal(want, &golden))
	names := map[string]bool{}
	for _, tl := range golden.Tools {
		names[tl.Name] = true
	}
	for _, tl := range append(ReadTools(f.deps), ProposalTools(f.deps)...) {
		assert.True(t, names[tl.Name], "tool %s has no golden entry", tl.Name)
	}
}

// normalizePaths replaces the fixture's temp folders with placeholders.
func normalizePaths(s string, f *fixture) string {
	s = strings.ReplaceAll(s, f.home, "<home>")
	if w, err := f.d.GetWorkbench(f.wb); err == nil && w.FolderPath != "" {
		s = strings.ReplaceAll(s, w.FolderPath, "<workbench>")
	}
	return s
}
