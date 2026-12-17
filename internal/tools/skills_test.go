package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// seedSkills writes a small catalog: one enabled skill and one disabled one.
func seedSkills(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"status-update.md": "---\ndescription: Draft a status update.\nenabled: true\n---\n# Draft a status update\n\nAsk the owner what it should say.\n",
		"quiet-skill.md":   "---\ndescription: Switched off.\nenabled: false\n---\n# Quiet\n\nBody.\n",
	}
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
	}
	return dir
}

func callLoadSkill(t *testing.T, dir, name string) (loadSkillResult, error) {
	t.Helper()
	reg := New(openDB(t))
	require.NoError(t, reg.Register(NewLoadSkill(dir)))
	data, err := reg.CallRead(context.Background(), "load_skill", json.RawMessage(`{"name":`+strconv.Quote(name)+`}`), Binding{})
	if err != nil {
		return loadSkillResult{}, err
	}
	var out loadSkillResult
	require.NoError(t, remarshal(data, &out))
	return out, nil
}

func TestLoadSkill_HappyPath(t *testing.T) {
	got, err := callLoadSkill(t, seedSkills(t), "status-update")
	require.NoError(t, err)
	assert.Equal(t, "status-update", got.Name)
	assert.True(t, got.Enabled)
	assert.Contains(t, got.Body, "Ask the owner what it should say.")
	assert.NotContains(t, got.Body, "description:", "the frontmatter block is stripped")
}

// A disabled skill still loads — the enable toggle gates the listing, not the
// read.
func TestLoadSkill_DisabledStillLoads(t *testing.T) {
	got, err := callLoadSkill(t, seedSkills(t), "quiet-skill")
	require.NoError(t, err)
	assert.False(t, got.Enabled)
}

func TestLoadSkill_UnknownName(t *testing.T) {
	_, err := callLoadSkill(t, seedSkills(t), "does-not-exist")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no skill named")
}

// Every name that could escape the skills directory is rejected on the name
// itself, before any path is built.
func TestLoadSkill_RejectsTraversal(t *testing.T) {
	dir := seedSkills(t)
	secret := filepath.Join(filepath.Dir(dir), "secret.md")
	require.NoError(t, os.WriteFile(secret, []byte("---\ndescription: S.\n---\ntop secret\n"), 0o644))

	for _, name := range []string{"../secret", "../../etc/passwd", "sub/dir", "Status-Update", "status_update", ".."} {
		_, err := callLoadSkill(t, dir, name)
		var verr *ValidationError
		require.ErrorAs(t, err, &verr, name)
		assert.Contains(t, verr.Msg, "invalid skill name", name)
		assert.NotContains(t, verr.Msg, "top secret", name)
	}
}

func TestLoadSkill_BlankName(t *testing.T) {
	_, err := callLoadSkill(t, seedSkills(t), "  ")
	var verr *ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Contains(t, verr.Msg, "name is required")
}

// With no skills directory the tool still exists but degrades to a soft
// "unavailable" answer.
func TestLoadSkill_NoDir(t *testing.T) {
	_, err := callLoadSkill(t, "", "status-update")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no skills directory is configured")
}

func callLoadSkillSection(t *testing.T, dir, name, section string) (loadSkillResult, error) {
	t.Helper()
	reg := New(openDB(t))
	require.NoError(t, reg.Register(NewLoadSkill(dir)))
	args := `{"name":` + strconv.Quote(name) + `,"section":` + strconv.Quote(section) + `}`
	data, err := reg.CallRead(context.Background(), "load_skill", json.RawMessage(args), Binding{})
	if err != nil {
		return loadSkillResult{}, err
	}
	var out loadSkillResult
	require.NoError(t, remarshal(data, &out))
	return out, nil
}

// Spec 2026-12-17 §5: a section of the watchtower-workbench skill comes from
// the binary's on-demand guide, even on a server with no skills directory.
func TestLoadSkill_WorkbenchSectionFromTheGuideWithoutADir(t *testing.T) {
	got, err := callLoadSkillSection(t, "", "watchtower-workbench", "Setup")
	require.NoError(t, err)
	assert.Equal(t, "watchtower-workbench", got.Name)
	assert.Equal(t, "Setup", got.Section)
	assert.True(t, strings.HasPrefix(got.Body, "## Setup\n"))
	assert.Contains(t, got.Body, "Only after the owner agrees")
	assert.NotContains(t, got.Body, "## Design, spec and plan reviews", "one section only")
}

// A section the body keeps is served too.
func TestLoadSkill_WorkbenchSectionFromTheBody(t *testing.T) {
	got, err := callLoadSkillSection(t, "", "watchtower-workbench", "finishing a session")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(got.Body, "## Finishing a session\n"))
}

func TestLoadSkill_UnknownSectionListsTheSections(t *testing.T) {
	_, err := callLoadSkillSection(t, "", "watchtower-workbench", "Nope")
	var verr *ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Contains(t, verr.Msg, `no section "Nope"`)
	assert.Contains(t, verr.Msg, "Tool reference")
	assert.Contains(t, verr.Msg, "Rules")

	_, err = callLoadSkillSection(t, seedSkills(t), "status-update", "Nope")
	require.ErrorAs(t, err, &verr)
}

// A persona skill's section: from its ## heading to the next.
func TestLoadSkill_PersonaSkillSection(t *testing.T) {
	dir := t.TempDir()
	content := "---\ndescription: Two parts.\nenabled: true\n---\n# Two parts\n\n## First\n\nOne.\n\n## Second\n\nTwo.\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "two-parts.md"), []byte(content), 0o644))
	got, err := callLoadSkillSection(t, dir, "two-parts", "Second")
	require.NoError(t, err)
	assert.Equal(t, "## Second\n\nTwo.", got.Body)
	assert.Equal(t, "Two parts.", got.Description)

	_, err = callLoadSkillSection(t, dir, "two-parts", "Third")
	var verr *ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Contains(t, verr.Msg, `no section "Third"`)
	assert.Contains(t, verr.Msg, "First")
	assert.Contains(t, verr.Msg, "Second")
}
