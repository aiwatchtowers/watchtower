package agy

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness"
)

// The coach's files of agy: the owner's GEMINI.md, a workbench's AGENTS.md
// and .agents/skills. A repository's GEMINI.md is read by the agent and is
// never the file an edit lands in.
func TestCoachFacet(t *testing.T) {
	h, err := harness.Lookup(ID)
	require.NoError(t, err)
	c, ok := harness.As[harness.CoachFolders](h)
	require.True(t, ok)
	assert.Equal(t, []string{"AGENTS.md", "GEMINI.md"}, c.InstructionFiles(), "the first one is the file the coach edits")
	assert.Equal(t, []string{".agents/skills", "~/.gemini/config/skills"}, c.SkillFolders(nil))
	assert.Equal(t, map[string]string{
		"instructions_user": "instructions_user:agy",
		"instructions_repo": "instructions_repo:agy",
		"skill_repo":        "skill_repo:agy",
	}, c.CoachDestinations())

	f, ok := harness.As[harness.CoachUserFile](h)
	require.True(t, ok)
	assert.Equal(t, "GEMINI.md", f.CoachUserFile())
}

// No variable is known to move the owner's folder, so the login shell is not
// asked: one that is broken cannot make the folder unknown.
func TestCoachFolders_NeverAsksTheLoginShell(t *testing.T) {
	home := t.TempDir()
	user, repo := module{}.CoachFolders(home, func() map[string]string {
		t.Error("the login shell was asked")
		return nil
	})
	assert.Equal(t, filepath.Join(home, ".gemini"), user)
	assert.Equal(t, ".agents", repo)
}
