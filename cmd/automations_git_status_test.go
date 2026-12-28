package cmd

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/ownerconfirm"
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
