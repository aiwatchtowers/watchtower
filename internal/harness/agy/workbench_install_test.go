package agy

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/devpack"
	"watchtower/internal/harness"
)

const installBin = "/opt/acme bin/watchtower"

// installFolder is a workbench folder that is a git repository.
func installFolder(t *testing.T) (string, devpack.WorkbenchInstallOptions) {
	t.Helper()
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q")
	return dir, devpack.WorkbenchInstallOptions{WorkbenchID: 7, Folder: dir, Bin: installBin}
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	return string(out)
}

func writeFolderFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}

func install(t *testing.T, o devpack.WorkbenchInstallOptions) devpack.FolderReport {
	t.Helper()
	rep, err := module{}.InstallFolder(t.Context(), o)
	require.NoError(t, err)
	return rep
}

func fileState(t *testing.T, rep devpack.FolderReport, rel string) devpack.FolderFile {
	t.Helper()
	for _, f := range rep.Files {
		if f.Path == rel {
			return f
		}
	}
	t.Fatalf("no %s in %+v", rel, rep.Files)
	return devpack.FolderFile{}
}

func excluded(t *testing.T, dir string) string {
	t.Helper()
	path := strings.TrimSpace(gitIn(t, dir, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude"))
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	require.NoError(t, err)
	return string(b)
}

// The files a fresh folder gets: every hook of the module, gated on a
// Watchtower terminal and never failing, and the MCP server of the workbench.
func TestInstallAgy_FreshFolder(t *testing.T) {
	dir, o := installFolder(t)
	rep := install(t, o)
	assert.Equal(t, devpack.StateInstalled, fileState(t, rep, hooksRel).State)
	assert.Equal(t, []string{hooksPath(dir), mcpPath(dir)}, module{}.HookConfigPaths(dir))

	var hooks map[string]map[string][]map[string]any
	require.NoError(t, json.Unmarshal([]byte(folderText(t, hooksPath(dir))), &hooks))
	require.Len(t, hooks, 1)
	ours := hooks[devpack.WorkbenchMCPServerName]
	require.Len(t, ours, len(adapter{}.HookSpecs()))
	for _, spec := range (adapter{}).HookSpecs() {
		entries := ours[spec.Event]
		require.Len(t, entries, 1, spec.Event)
		handler := entries[0]
		if spec.Event == hookPreToolUse || spec.Event == hookPostToolUse {
			assert.Equal(t, "*", handler["matcher"])
			handler = handler["hooks"].([]any)[0].(map[string]any)
		}
		assert.Equal(t, map[string]any{"type": "command", "timeout": float64(spec.TimeoutSec),
			"command": `[ -z "$WATCHTOWER_TERMINAL_SESSION_ID" ] || '` + installBin + `' ` + spec.Subcommand + ` || true`}, handler)
	}
	assert.JSONEq(t, `{"mcpServers":{"watchtower-workbench":{"command":"`+installBin+`","args":["mcp","--workbench","7"]}}}`,
		folderText(t, mcpPath(dir)))
}

func TestInstallAgy_Idempotent(t *testing.T) {
	dir, o := installFolder(t)
	install(t, o)
	hooks, mcp, lines := folderText(t, hooksPath(dir)), folderText(t, mcpPath(dir)), excluded(t, dir)
	rep := install(t, o)
	assert.Equal(t, devpack.StateUnchanged, fileState(t, rep, hooksRel).State)
	assert.Equal(t, devpack.StateUnchanged, fileState(t, rep, mcpRel).State)
	assert.Empty(t, rep.Excluded)
	assert.Equal(t, hooks, folderText(t, hooksPath(dir)))
	assert.Equal(t, mcp, folderText(t, mcpPath(dir)))
	assert.Equal(t, lines, excluded(t, dir))

	// A moved binary replaces our commands, never adds a second set.
	o.Bin = "/opt/acme/watchtower"
	rep = install(t, o)
	assert.Equal(t, devpack.StateUpdated, fileState(t, rep, hooksRel).State)
	assert.NotContains(t, folderText(t, hooksPath(dir)), installBin)
	assert.Equal(t, len(adapter{}.HookSpecs()), strings.Count(folderText(t, hooksPath(dir)), "workbench hook --agent agy"))
}

func TestInstallAgy_MalformedFileUntouched(t *testing.T) {
	for name, c := range map[string]struct{ rel, content string }{
		"hooks no JSON":        {hooksRel, `{"mine": `},
		"hooks not an object":  {hooksRel, `[]`},
		"hooks trailing text":  {hooksRel, `{} // mine`},
		"hooks our name taken": {hooksRel, `{"watchtower-workbench": 1}`},
		"hooks event no list":  {hooksRel, `{"watchtower-workbench": {"Stop": 1}}`},
		"hooks twice":          {hooksRel, `{"watchtower-workbench": {}, "watchtower-workbench": {}}`},
		"mcp no JSON":          {mcpRel, `{"mcpServers": `},
		"mcp servers a list":   {mcpRel, `{"mcpServers": []}`},
		"mcp entry a string":   {mcpRel, `{"mcpServers": {"watchtower-workbench": "x"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			dir, o := installFolder(t)
			writeFolderFile(t, filepath.Join(dir, c.rel), c.content)
			_, err := module{}.InstallFolder(t.Context(), o)
			require.ErrorIs(t, err, devpack.ErrMalformedSettings)
			assert.ErrorContains(t, err, c.rel)
			assert.Equal(t, c.content, folderText(t, filepath.Join(dir, c.rel)))
			entries, err := os.ReadDir(filepath.Join(dir, ".agents"))
			require.NoError(t, err)
			assert.Len(t, entries, 1, "nothing else is written")

			part, err := module{}.FolderStatus(t.Context(), o, true)
			require.NoError(t, err)
			assert.Equal(t, harness.PartBroken, part.State)
			assert.Contains(t, part.Summary, "needs repair")
		})
	}
}

// ownerHooks is an owner's file in a layout of their own: a group beside
// ours, and a handler of theirs in our group.
const ownerHooks = `{
	"lint":   {"PostToolUse": [ {"matcher": "edit", "hooks": [{"type":"command","command":"make lint"}]} ]},
	"watchtower-workbench": {"Stop": [{"type":"command","command":"say done"}], "note": 12345678901234567890}
}
`

func TestProj04_AgyInstallKeepsOwnerHooks(t *testing.T) {
	dir, o := installFolder(t)
	writeFolderFile(t, hooksPath(dir), ownerHooks)
	writeFolderFile(t, mcpPath(dir), `{"mcpServers": {"mine": {"url": "https://example.com/mcp"}}, "other": [1,2]}`)
	gitIn(t, dir, "add", ".agents")
	gitIn(t, dir, "commit", "-qm", "x")

	rep := install(t, o)
	hooks := folderText(t, hooksPath(dir))
	assert.Contains(t, hooks, strings.Split(ownerHooks, "\n")[1], "the owner's group keeps its bytes")
	assert.Contains(t, hooks, "say done")
	assert.Contains(t, hooks, "12345678901234567890")
	assert.Contains(t, hooks, "workbench hook --agent agy ask-guard-stop")
	mcp := folderText(t, mcpPath(dir))
	assert.Contains(t, mcp, `"mine": {"url": "https://example.com/mcp"}`)
	assert.Contains(t, mcp, `"other": [1,2]`)

	f := fileState(t, rep, hooksRel)
	assert.Equal(t, devpack.StateUpdated, f.State)
	assert.Contains(t, f.Diff, "+")
	assert.Contains(t, f.Diff, "workbench hook --agent agy")
	assert.NotContains(t, f.Diff, "make lint", "the diff is what changed")
	assert.NotContains(t, excluded(t, dir), "hooks.json", "a tracked file stays in git's sight")
	assert.NotContains(t, excluded(t, dir), "mcp_config.json")

	// Our MCP entry keeps what the owner added to it.
	writeFolderFile(t, mcpPath(dir), `{"mcpServers": {"watchtower-workbench": {"command": "/old", "args": [], "disabled": true}}}`)
	install(t, o)
	assert.JSONEq(t, `{"mcpServers": {"watchtower-workbench": {"command": "`+installBin+`", "args": ["mcp","--workbench","7"], "disabled": true}}}`,
		folderText(t, mcpPath(dir)))

	// The removal takes ours out and only ours.
	_, err := module{}.RemoveFolder(t.Context(), o)
	require.NoError(t, err)
	hooks = folderText(t, hooksPath(dir))
	assert.NotContains(t, hooks, "workbench hook --agent agy")
	assert.Contains(t, hooks, "say done")
	assert.Contains(t, hooks, "make lint")
	assert.Equal(t, "{}\n", folderText(t, mcpPath(dir)), "the owner's file stays, emptied of ours")
}

// An owner's own command that only mentions ours is theirs.
func TestInstallAgy_WrapperIsTheOwners(t *testing.T) {
	dir, o := installFolder(t)
	const wrapper = `{"mine": {"Stop": [{"type":"command","command":"echo hi; watchtower workbench hook --agent agy ask-guard-stop"}]}}`
	writeFolderFile(t, hooksPath(dir), wrapper)
	install(t, o)
	assert.Contains(t, folderText(t, hooksPath(dir)), strings.TrimSuffix(strings.TrimPrefix(wrapper, "{"), "}"))
	_, err := module{}.RemoveFolder(t.Context(), o)
	require.NoError(t, err)
	assert.JSONEq(t, wrapper, folderText(t, hooksPath(dir)))
}

func TestInstallAgy_CreatedFilesExcluded(t *testing.T) {
	t.Run("in a repository", func(t *testing.T) {
		dir, o := installFolder(t)
		install(t, o)
		install(t, o)
		for _, rel := range []string{hooksRel, mcpRel} {
			assert.Equal(t, 1, strings.Count(excluded(t, dir), "/"+rel+"\n"), rel)
		}
		assert.Empty(t, gitIn(t, dir, "status", "--porcelain"))
		_, err := module{}.RemoveFolder(t.Context(), o)
		require.NoError(t, err)
		assert.NotContains(t, excluded(t, dir), hooksRel)
	})
	t.Run("in a linked worktree", func(t *testing.T) {
		main, o := installFolder(t)
		gitIn(t, main, "commit", "-q", "--allow-empty", "-m", "x")
		dir := filepath.Join(t.TempDir(), "linked")
		gitIn(t, main, "worktree", "add", "-q", dir)
		o.Folder = dir
		install(t, o)
		assert.Contains(t, excluded(t, main), "/"+hooksRel+"\n", "the common file")
		assert.Empty(t, gitIn(t, dir, "status", "--porcelain"))
	})
	t.Run("the owner's untracked file", func(t *testing.T) {
		dir, o := installFolder(t)
		writeFolderFile(t, hooksPath(dir), ownerHooks)
		install(t, o)
		assert.NotContains(t, excluded(t, dir), hooksRel)
		assert.Contains(t, excluded(t, dir), mcpRel)
	})
	t.Run("outside git", func(t *testing.T) {
		dir := t.TempDir()
		install(t, devpack.WorkbenchInstallOptions{WorkbenchID: 7, Folder: dir, Bin: installBin})
		assert.FileExists(t, hooksPath(dir))
		assert.NoDirExists(t, filepath.Join(dir, ".git"))
	})
	t.Run("git cannot answer", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, ".git", "info"), 0o755)) // no repository git reads
		install(t, devpack.WorkbenchInstallOptions{WorkbenchID: 7, Folder: dir, Bin: installBin})
		assert.FileExists(t, hooksPath(dir))
	})
	t.Run("the exclude file cannot be written", func(t *testing.T) {
		dir, o := installFolder(t)
		require.NoError(t, os.RemoveAll(filepath.Join(dir, ".git", "info")))
		writeFolderFile(t, filepath.Join(dir, ".git", "info"), "no folder")
		_, err := module{}.InstallFolder(t.Context(), o)
		assert.ErrorContains(t, err, "couldn't hide the files from git")
		assert.FileExists(t, hooksPath(dir))
		assert.FileExists(t, mcpPath(dir))
	})
}

// The MCP file goes first and the hooks last, each whole or not at all.
func TestInstallAgy_Atomic(t *testing.T) {
	dir, o := installFolder(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".agents"), 0o755))
	boom := errors.New("disk full")
	seam(t, func(path string) error {
		if filepath.Base(path) == "hooks.json" {
			assert.FileExists(t, mcpPath(dir), "the MCP file is in already")
			return boom
		}
		return nil
	})
	_, err := module{}.InstallFolder(t.Context(), o)
	require.ErrorIs(t, err, boom)
	assert.NoFileExists(t, hooksPath(dir))
	left, err := filepath.Glob(filepath.Join(dir, ".agents", ".*"))
	require.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(dir, filepath.FromSlash(devpack.FolderRecordRel))}, left, "no temp file stays")

	part, err := module{}.FolderStatus(t.Context(), o, true)
	require.NoError(t, err)
	assert.Equal(t, harness.PartBroken, part.State)
	assert.Contains(t, part.Summary, "hooks missing")
}

func seam(t *testing.T, f func(path string) error) {
	t.Helper()
	beforeRename = f
	t.Cleanup(func() { beforeRename = func(string) error { return nil } })
}

func TestInstallAgy_ConcurrentEditMergedOnce(t *testing.T) {
	const first, second = `{"mine": {"Stop": []}}`, `{"mine": {"Stop": []}, "more": {"Stop": []}}`
	t.Run("one edit is merged", func(t *testing.T) {
		dir, o := installFolder(t)
		writeFolderFile(t, hooksPath(dir), first)
		edits := 0
		seam(t, func(path string) error {
			if filepath.Base(path) == "hooks.json" && edits == 0 {
				edits++
				writeFolderFile(t, path, second)
			}
			return nil
		})
		install(t, o)
		got := folderText(t, hooksPath(dir))
		assert.Contains(t, got, `"more": {"Stop": []}`)
		assert.Contains(t, got, "workbench hook --agent agy")
	})
	t.Run("a second edit wins", func(t *testing.T) {
		dir, o := installFolder(t)
		writeFolderFile(t, hooksPath(dir), first)
		content := second
		seam(t, func(path string) error {
			if filepath.Base(path) == "hooks.json" {
				content += "\n"
				writeFolderFile(t, path, content)
			}
			return nil
		})
		_, err := module{}.InstallFolder(t.Context(), o)
		assert.ErrorContains(t, err, "folder changed while integrating")
		assert.Equal(t, content, folderText(t, hooksPath(dir)))
	})
	t.Run("a file made meanwhile is kept", func(t *testing.T) {
		dir, o := installFolder(t)
		seam(t, func(path string) error {
			if filepath.Base(path) == "hooks.json" {
				if _, err := os.Stat(path); err != nil {
					writeFolderFile(t, path, first)
				}
			}
			return nil
		})
		install(t, o)
		assert.Contains(t, folderText(t, hooksPath(dir)), `"mine": {"Stop": []}`)
	})
}

func TestInstallAgy_SkillBytesEqualClaudeCopy(t *testing.T) {
	dir, o := installFolder(t)
	install(t, o)
	core := o.CoreSkill()
	assert.Equal(t, core.Content, folderText(t, filepath.Join(dir, ".agents", "skills", core.Name, "SKILL.md")))
	_, _, _, errs := devpack.InstallSkillPair(filepath.Join(dir, ".claude", "skills"), o)
	require.Empty(t, errs)
	assert.Equal(t, folderText(t, filepath.Join(dir, ".claude", "skills", core.Name, "SKILL.md")),
		folderText(t, filepath.Join(dir, ".agents", "skills", core.Name, "SKILL.md")))
}

// A .agents that leads out of the folder is refused: nothing lands there.
func TestInstallAgy_LinkOutsideTheFolderIsRefused(t *testing.T) {
	dir, o := installFolder(t)
	outside := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, ".agents")))
	_, err := module{}.InstallFolder(t.Context(), o)
	require.ErrorIs(t, err, devpack.ErrSymlinkOutsideFolder)
	entries, err := os.ReadDir(outside)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestAgyFolderStatus(t *testing.T) {
	dir, o := installFolder(t)
	status := func(found bool) harness.WorkbenchPart {
		part, err := module{}.FolderStatus(t.Context(), o, found)
		require.NoError(t, err)
		return part
	}
	assert.Equal(t, harness.PartAbsent, status(false).State)
	assert.Equal(t, harness.PartNotSetUp, status(true).State)
	assert.False(t, module{}.FolderSetUp(dir))
	install(t, o)
	part := status(true)
	assert.Equal(t, harness.PartReady, part.State)
	assert.True(t, part.Skill)
	require.NotNil(t, part.MCP)
	assert.True(t, *part.MCP)
	assert.True(t, module{}.FolderSetUp(dir))
	assert.Equal(t, harness.PartAbsent, status(false).State)

	// One hook gone: the status names it.
	var hooks map[string]map[string]any
	require.NoError(t, json.Unmarshal([]byte(folderText(t, hooksPath(dir))), &hooks))
	delete(hooks[devpack.WorkbenchMCPServerName], hookPreInvocation)
	b, err := json.Marshal(hooks)
	require.NoError(t, err)
	writeFolderFile(t, hooksPath(dir), string(b))
	part = status(true)
	assert.Equal(t, harness.PartBroken, part.State)
	assert.Contains(t, part.Summary, hookPreInvocation)

	// The folder is another workbench's now: the removal leaves it alone.
	install(t, o)
	other := o
	other.WorkbenchID = 8
	_, err = module{}.RemoveFolder(t.Context(), other)
	require.NoError(t, err)
	assert.FileExists(t, hooksPath(dir))
	_, err = module{}.RemoveFolder(t.Context(), o)
	require.NoError(t, err)
	assert.NoFileExists(t, hooksPath(dir))
	assert.NoFileExists(t, mcpPath(dir))
}

func folderText(t *testing.T, path string) string {
	t.Helper()
	return string(readFile(t, path))
}
