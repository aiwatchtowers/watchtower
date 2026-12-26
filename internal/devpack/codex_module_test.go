package devpack

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The Codex harness module's workbench install and remove, set by
// codex_module_register_test.go: the guards here install and remove the
// Codex copy beside the Claude one, but this package cannot import the
// module. Both run with no codex binary found.
var (
	InstallCodexForTest func(ctx context.Context, o WorkbenchInstallOptions) (CodexInstallForTest, error)
	RemoveCodexForTest  func(ctx context.Context, o WorkbenchInstallOptions) (SkillStatus, error)
)

// CodexInstallForTest is the part of the module's CodexStatus the guards
// here read.
type CodexInstallForTest struct {
	Skill            bool
	SkillState       State
	SingleFileLayout bool
}

const codexTestBin = "/Users/example/Library/Application Support/Watchtower/bin/watchtower"

func codexOpts(folder string) WorkbenchInstallOptions {
	return WorkbenchInstallOptions{WorkbenchID: 7, Folder: folder, Bin: codexTestBin}
}

func codexSkillFile(folder string) string {
	return filepath.Join(folder, ".agents", "skills", WorkbenchSkillName, "SKILL.md")
}

func TestInstallCodex_SkillBytesEqualClaudeCopy(t *testing.T) {
	folder := fakeRepo(t)
	_, err := InstallCodexForTest(context.Background(), codexOpts(folder))
	require.NoError(t, err)
	_, err = InstallSkill(filepath.Join(folder, ".claude", "skills"), workbenchSkill())
	require.NoError(t, err)
	_, body := WorkbenchSkill()
	assert.Equal(t, string(body), readTestFile(t, codexSkillFile(folder)))
	assert.Equal(t, readTestFile(t, workbenchSkillFile(folder)), readTestFile(t, codexSkillFile(folder)), "I7")
	// The third skill: the same bytes in both copies.
	_, err = InstallSkill(filepath.Join(folder, ".claude", "skills"), BrowserPackSkill())
	require.NoError(t, err)
	_, browser := BrowserSkill()
	assert.Equal(t, string(browser), readTestFile(t, codexBrowserSkillFile(folder)))
	assert.Equal(t, readTestFile(t, browserSkillFile(folder)), readTestFile(t, codexBrowserSkillFile(folder)), "I7")
}
