package cmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/devpack"
)

// L2 (task 11, fix round 1): what the removal keeps of the browser skill, the
// preset and the browser allow line is shown, and "Nothing left installed."
// is never printed beside it.
func TestIntegrateWorkbenchRemove_NamesAKeptBrowserSkill(t *testing.T) {
	useFakeWorkbenchClaude(t)
	p := testWorkbench(t)
	require.NoError(t, runWorkbenchInstall(context.Background(), &bytes.Buffer{}, p))
	skill := filepath.Join(p.FolderPath, ".claude", "skills", devpack.BrowserSkillName, "SKILL.md")
	body, err := os.ReadFile(skill)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(skill, append(body, []byte("\nthe owner's own line\n")...), 0o644))

	var out bytes.Buffer
	require.NoError(t, runWorkbenchRemove(context.Background(), &out, p))
	assert.Contains(t, out.String(), "kept: skill "+devpack.BrowserSkillName+" drifted")
	assert.NotContains(t, out.String(), "Nothing left installed.")
}

func TestPrintWorkbenchLeftovers_NamesBrowserPermissionAndPreset(t *testing.T) {
	var out bytes.Buffer
	printWorkbenchLeftovers(&out, devpack.WorkbenchStatus{
		ClaudeFound:       true,
		BrowserPermission: true,
		Flow:              devpack.SkillStatus{Name: devpack.FlowSkillName, State: devpack.StateDrifted, Path: "/f/skill"},
	})
	assert.Contains(t, out.String(), "still present: browser permission")
	assert.Contains(t, out.String(), "kept: skill "+devpack.FlowSkillName+" drifted")
	assert.NotContains(t, out.String(), "Nothing left installed.")

	out.Reset()
	missing := devpack.SkillStatus{State: devpack.StateMissing}
	printWorkbenchLeftovers(&out, devpack.WorkbenchStatus{ClaudeFound: true,
		Skill: missing, Flow: missing, Browser: missing, LegacySkill: missing})
	assert.Contains(t, out.String(), "Nothing left installed.", "a clean folder still says so")
}

func TestPrintWorkbenchInstallBody_ReportsTheBrowserPieces(t *testing.T) {
	var out bytes.Buffer
	printWorkbenchInstallBody(&out, devpack.WorkbenchInstallReport{
		Browser:                  devpack.SkillStatus{Name: devpack.BrowserSkillName, State: devpack.StateInstalled, Path: "/f"},
		BrowserPermissionChanged: true,
	}, nil)
	assert.Contains(t, out.String(), "browser  "+devpack.BrowserSkillName+" installed")
	assert.Contains(t, out.String(), "browser  allow rule")
}
