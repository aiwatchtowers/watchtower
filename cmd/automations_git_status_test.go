package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/ownerconfirm"
	"watchtower/internal/tools"
)

// git-status and its comparison only read: an agent may run them, and the
// owner is asked nothing.
func TestAutomationsGitStatus_OpenToAgents(t *testing.T) {
	f := newChoiceFolder(t)
	f.conflict(t)
	before := pushRow(t, f.d, f.path)
	asked := withOwnerDesktop(t, ownerconfirm.Reply{Decision: ownerconfirm.Denied}, nil)
	t.Setenv(agentEnvMarkers[0], "1")

	recipes := runAutomationsJSON(t, "git-status")["recipes"].([]any)
	require.Len(t, recipes, 1)
	got := recipes[0].(map[string]any)
	assert.Equal(t, f.path, got["path"])
	assert.Equal(t, db.PushConflict, got["state"])
	assert.Equal(t, "In Git · differs from main", got["line"])
	assert.Equal(t, true, got["needs_notice"])
	assert.Equal(t, []any{"compare"}, got["banner"].(map[string]any)["buttons"])

	c := f.compared(t)
	assert.Equal(t, recipeSaying("theirs"), c["main_text"])
	assert.Equal(t, gitAt(t, f.origin, "rev-parse", "main:"+choiceRecipe), c["main_blob"])

	assert.Empty(t, *asked)
	assert.Equal(t, before, pushRow(t, f.d, f.path))
}

func TestAutomationsGitStatus_NothingToShow(t *testing.T) {
	newAutoCLI(t)
	out, err := runAutomations(t, "git-status", "--json")
	require.NoError(t, err)
	assert.JSONEq(t, `{"recipes":[]}`, out)
	out, err = runAutomations(t, "git-status")
	require.NoError(t, err)
	assert.Contains(t, out, "No recipes in In Git folders")
}

func TestAutomationsGitStatus_Text(t *testing.T) {
	f := newChoiceFolder(t)
	f.conflict(t)
	out, err := runAutomations(t, "git-status")
	require.NoError(t, err)
	assert.Contains(t, out, f.path+": In Git · differs from main")
	assert.Contains(t, out, "Your version runs on this Mac.")

	out, err = runAutomations(t, "git-status", "--compare", f.path)
	require.NoError(t, err)
	assert.Contains(t, out, recipeSaying("theirs"))
	assert.Contains(t, out, recipeSaying("mine"))
	assert.Contains(t, out, "main blob: "+gitAt(t, f.origin, "rev-parse", "main:"+choiceRecipe)+
		"\ngeneration: "+strconv.FormatInt(pushRow(t, f.d, f.path).Generation, 10)+"\n")
}

func TestAutomationsGitStatus_CompareOfAnUnknownPath(t *testing.T) {
	newAutoCLI(t)
	out, err := runAutomations(t, "git-status", "--compare", filepath.Join(os.TempDir(), "none.md"), "--json")
	require.ErrorIs(t, err, db.ErrAutomationPushNotFound)
	assert.NotContains(t, out, "main_blob")
}

// Under On This Mac Only an agent gets neither main's text, whose origin
// nothing here tells, nor what `automations show` hides of the approved one,
// nor the output of the repository's check. The app always gets all of it.
func TestLocalOnly_GitStatusOfARecipe(t *testing.T) {
	f := newChoiceFolder(t)
	f.conflict(t)
	raw := &rawFixture{c: f.autoCLI, config: flagConfig}
	everything := []string{config.LocalOnlySlack, config.LocalOnlyEmail, config.LocalOnlyMeetings}
	kept := tools.KeptOnThisMac(everything...)
	const check = "digest.md: return 'mine'"
	setCheck := func(t *testing.T, state, detail string) {
		t.Helper()
		_, err := f.d.Exec(`UPDATE automation_pushes SET state = ?, detail = ? WHERE path = ?`, state, detail, f.path)
		require.NoError(t, err)
	}
	run := func(t *testing.T, args ...string) (map[string]any, string) {
		t.Helper()
		code, out, errOut := raw.run(t, append([]string{"automations", "git-status", "--json"}, args...)...)
		require.Zero(t, code, errOut)
		var got map[string]any
		require.NoError(t, json.Unmarshal([]byte(out), &got), out)
		return got, errOut
	}
	banner := func(t *testing.T) (map[string]any, string) {
		t.Helper()
		got, errOut := run(t)
		return got["recipes"].([]any)[0].(map[string]any)["banner"].(map[string]any), errOut
	}
	setCheck(t, db.PushRefusedHook, check)
	blob := gitAt(t, f.origin, "rev-parse", "main:"+choiceRecipe)
	a := f.automation(t)

	raw.tick(t, true, everything...)
	wantOwner := func(t *testing.T) {
		t.Helper()
		c, errOut := run(t, "--compare", f.path)
		assert.Equal(t, recipeSaying("theirs"), c["main_text"])
		assert.Contains(t, c["mine_text"], recipeSaying("mine"))
		assert.NotContains(t, errOut, "hidden")
		b, errOut := banner(t)
		assert.Contains(t, b["text"], check)
		assert.Equal(t, check, b["tooltip"])
		assert.NotContains(t, errOut, "hidden")
	}
	wantAgent := func(t *testing.T, mine string) {
		t.Helper()
		c, errOut := run(t, "--compare", f.path)
		assert.Equal(t, map[string]any{"main_text": kept, "mine_text": mine, "main_blob": blob,
			"generation": float64(pushRow(t, f.d, f.path).Generation)}, c)
		assert.Contains(t, errOut, "1 hidden: "+kept)
	}
	t.Run("the app", wantOwner)
	t.Run("agent", func(t *testing.T) {
		t.Setenv(agentEnvMarkers[0], "1")
		wantAgent(t, recipeSaying("mine"))
		b, errOut := banner(t)
		assert.Equal(t, map[string]any{"title": "Not pushed to main", "text": tools.HiddenText, "tooltip": tools.HiddenText,
			"buttons": []any{"edit"}}, b)
		assert.Contains(t, errOut, "1 hidden: "+kept)
		code, out, errOut := raw.run(t, "automations", "git-status", "--compare", f.path)
		require.Zero(t, code, errOut)
		assert.Contains(t, out, "On main:\n"+kept)
		assert.NotContains(t, out, "theirs")
	})
	t.Run("agent, a banner without output", func(t *testing.T) {
		t.Setenv(agentEnvMarkers[0], "1")
		setCheck(t, db.PushConflict, "")
		defer setCheck(t, db.PushRefusedHook, check)
		b, errOut := banner(t)
		assert.Equal(t, "Your version runs on this Mac.", b["text"])
		assert.NotContains(t, errOut, "hidden")
	})
	t.Run("agent, nothing ticked", func(t *testing.T) {
		t.Setenv(agentEnvMarkers[0], "1")
		raw.tick(t, true)
		defer raw.tick(t, true, everything...)
		wantOwner(t)
	})
	t.Run("agent, an earlier run had the mark", func(t *testing.T) {
		t.Setenv(agentEnvMarkers[0], "1")
		_, err := f.d.Exec(`INSERT INTO automation_runs (automation_id, trigger, status, recipe_hash, recipe_snapshot)
			VALUES (?, 'manual', 'succeeded', 'earlier', ?)`, a.ID, automations.InstructionOriginLine)
		require.NoError(t, err)
		wantAgent(t, kept)
		_, err = f.d.Exec(`DELETE FROM automation_runs WHERE automation_id = ?`, a.ID)
		require.NoError(t, err)
		wantAgent(t, recipeSaying("mine"))
	})
	t.Run("agent, only the approved text has the mark", func(t *testing.T) {
		t.Setenv(agentEnvMarkers[0], "1")
		_, err := f.d.Exec(`UPDATE automation_pushes SET recipe_text = ? || recipe_text WHERE path = ?`, "# "+automations.InstructionOriginLine+"\n", f.path)
		require.NoError(t, err)
		wantAgent(t, kept)
	})
	t.Run("the app, of unknown origin", wantOwner)
	t.Run("agent, not in the app's list", func(t *testing.T) {
		t.Setenv(agentEnvMarkers[0], "1")
		_, err := f.d.Exec(`UPDATE automation_pushes SET recipe_text = ? WHERE path = ?`, recipeSaying("mine"), f.path)
		require.NoError(t, err)
		_, err = f.d.Exec(`DELETE FROM automations WHERE id = ?`, a.ID)
		require.NoError(t, err)
		wantAgent(t, kept)
	})

	// The hint is a command that prints main's text.
	require.NoError(t, os.Remove(filepath.Join(f.dir, ".git", "objects", blob[:2], blob[2:])))
	compare := func(t *testing.T) string {
		t.Helper()
		code, out, errOut := raw.run(t, "automations", "git-status", "--compare", f.path)
		require.NotZero(t, code)
		assert.Empty(t, out)
		assert.Contains(t, errOut, "main's version of this recipe is not on this Mac")
		return errOut
	}
	t.Run("the app, main's recipe not on this Mac", func(t *testing.T) {
		assert.Contains(t, compare(t), "git -C '"+f.dir+"' show")
	})
	t.Run("agent, main's recipe not on this Mac", func(t *testing.T) {
		t.Setenv(agentEnvMarkers[0], "1")
		got := compare(t)
		assert.NotContains(t, got, "git -C")
		assert.NotContains(t, got, " show ")
		raw.tick(t, true)
		assert.Contains(t, compare(t), "git -C", "nothing ticked")
	})
}
