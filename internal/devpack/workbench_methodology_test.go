package devpack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func flowSkillFile(folder string) string {
	return filepath.Join(folder, ".claude", "skills", FlowSkillName, "SKILL.md")
}

func codexFlowSkillFile(folder string) string {
	return filepath.Join(folder, ".agents", "skills", FlowSkillName, "SKILL.md")
}

func TestInstallWorkbench_WritesTheCoreAndThePreset(t *testing.T) {
	folder := fakeRepo(t)
	rep, err := InstallWorkbench(context.Background(), workbenchOpts(folder, newFakeClaude()))
	require.NoError(t, err)
	assert.Equal(t, StateInstalled, rep.Skill.State)
	assert.Equal(t, StateInstalled, rep.Flow.State)
	assert.False(t, rep.SingleFileLayout)
	assert.Equal(t, flowSkill().Content, readTestFile(t, flowSkillFile(folder)))
	assert.Contains(t, excludeOf(t, folder), ".claude/skills/"+FlowSkillName+"/")
}

// PROJ-04 (spec §4.3): preset none removes the preset only when its bytes
// are ours; an edited or foreign copy stays byte-identical and is reported.
func TestProj04_PresetNoneRemovesOnlyOurFlow(t *testing.T) {
	ctx := context.Background()
	none := func(folder string, f *fakeClaude) WorkbenchInstallOptions {
		o := workbenchOpts(folder, f)
		o.PresetNone = true
		return o
	}
	t.Run("ours is removed", func(t *testing.T) {
		folder, f := fakeRepo(t), newFakeClaude()
		_, err := InstallWorkbench(ctx, workbenchOpts(folder, f))
		require.NoError(t, err)
		rep, err := InstallWorkbench(ctx, none(folder, f))
		require.NoError(t, err)
		assert.Equal(t, StateRemoved, rep.Flow.State)
		assert.False(t, exists(filepath.Dir(flowSkillFile(folder))))
		assert.Equal(t, workbenchSkill().Content, readTestFile(t, workbenchSkillFile(folder)), "the core stays")
	})
	t.Run("an edited copy is kept", func(t *testing.T) {
		folder, f := fakeRepo(t), newFakeClaude()
		_, err := InstallWorkbench(ctx, workbenchOpts(folder, f))
		require.NoError(t, err)
		edited := flowSkill().Content + "\nOur own review rule.\n"
		writeTestFile(t, flowSkillFile(folder), edited)
		rep, err := InstallWorkbench(ctx, none(folder, f))
		require.NoError(t, err)
		assert.Equal(t, StateDrifted, rep.Flow.State)
		assert.Equal(t, edited, readTestFile(t, flowSkillFile(folder)))
	})
	t.Run("a foreign file is never touched", func(t *testing.T) {
		folder := fakeRepo(t)
		foreign := "---\nname: watchtower-flow\ndescription: mine\n---\nMy flow.\n"
		writeTestFile(t, flowSkillFile(folder), foreign)
		rep, err := InstallWorkbench(ctx, none(folder, newFakeClaude()))
		require.NoError(t, err)
		assert.Equal(t, StateForeign, rep.Flow.State)
		assert.Equal(t, foreign, readTestFile(t, flowSkillFile(folder)))
	})
}

// PROJ-04 (spec §4.3): an owner-edited v8 single file is kept as it is and
// gets no preset beside it — it carries its own copy of the methodology.
func TestProj04_DriftedV8KeepsSingleFileNoFlow(t *testing.T) {
	ctx := context.Background()
	edited := v8Skill(t) + "\nMy own note.\n"
	t.Run("claude", func(t *testing.T) {
		folder := fakeRepo(t)
		writeTestFile(t, workbenchSkillFile(folder), edited)
		require.NoError(t, writeShippedDigest(filepath.Dir(workbenchSkillFile(folder)), v8CoreSHA256))
		rep, err := InstallWorkbench(ctx, workbenchOpts(folder, newFakeClaude()))
		require.NoError(t, err)
		assert.Equal(t, StateDrifted, rep.Skill.State)
		assert.True(t, rep.SingleFileLayout)
		assert.Equal(t, edited, readTestFile(t, workbenchSkillFile(folder)))
		assert.False(t, exists(filepath.Dir(flowSkillFile(folder))), "no preset beside a single-file skill")
	})
	t.Run("codex", func(t *testing.T) {
		folder := fakeRepo(t)
		writeTestFile(t, codexSkillFile(folder), edited)
		st, err := InstallCodex(ctx, codexOpts(folder), codexNotFound)
		require.NoError(t, err)
		assert.Equal(t, StateDrifted, st.SkillState)
		assert.True(t, st.SingleFileLayout)
		assert.Equal(t, edited, readTestFile(t, codexSkillFile(folder)))
		assert.False(t, exists(filepath.Dir(codexFlowSkillFile(folder))))
	})
}

// An owner-edited v10 core carries no methodology, so the preset still goes
// in beside it.
func TestInstallWorkbench_AnEditedV9CoreStillGetsThePreset(t *testing.T) {
	folder := fakeRepo(t)
	writeTestFile(t, workbenchSkillFile(folder), workbenchSkill().Content+"\nMy note.\n")
	rep, err := InstallWorkbench(context.Background(), workbenchOpts(folder, newFakeClaude()))
	require.NoError(t, err)
	assert.Equal(t, StateDrifted, rep.Skill.State)
	assert.False(t, rep.SingleFileLayout)
	assert.Equal(t, StateInstalled, rep.Flow.State)
}

func TestShippedCoreDigestsAreTheFixtures(t *testing.T) {
	for fixture, want := range map[string]string{"watchtower-workbench-v8.md": v8CoreSHA256, "watchtower-workbench-v9.md": v9CoreSHA256,
		"watchtower-workbench-v10.md": v10CoreSHA256, "watchtower-workbench-v11.md": v11CoreSHA256,
		"watchtower-workbench-v12.md": v12CoreSHA256, "watchtower-workbench-v13.md": v13CoreSHA256,
		"watchtower-workbench-v14.md": v14CoreSHA256, "watchtower-workbench-v15.md": v15CoreSHA256,
		"watchtower-workbench-v16.md": v16CoreSHA256, "watchtower-workbench-v17.md": v17CoreSHA256,
		"watchtower-workbench-v18.md": v18CoreSHA256, "watchtower-workbench-v19.md": v19CoreSHA256,
		"watchtower-workbench-v20.md": v20CoreSHA256, "watchtower-workbench-v21.md": v21CoreSHA256,
		"watchtower-workbench-v22.md": v22CoreSHA256,
		"watchtower-workbench-v23.md": v23CoreSHA256,
		"watchtower-workbench-v24.md": v24CoreSHA256,
		"watchtower-workbench-v25.md": v25CoreSHA256,
		"watchtower-workbench-v26.md": v26CoreSHA256,
		"watchtower-workbench-v27.md": v27CoreSHA256,
		"watchtower-workbench-v28.md": v28CoreSHA256,
		"watchtower-workbench-v29.md": v29CoreSHA256,
		"watchtower-workbench-v30.md": v30CoreSHA256,
		"watchtower-workbench-v31.md": v31CoreSHA256,
		"watchtower-workbench-v32.md": v32CoreSHA256} {
		b, err := os.ReadFile(filepath.Join("testdata", fixture))
		require.NoError(t, err)
		sum := sha256.Sum256(b)
		assert.Equal(t, want, hex.EncodeToString(sum[:]), fixture)
	}
	// The third skill carries the digest of its embedded bytes, the one its
	// install writes beside it (PROJ-04), and the pack marker.
	_, body := BrowserSkill()
	sum := sha256.Sum256(body)
	assert.Equal(t, hex.EncodeToString(sum[:]), browserSkill().SHA256)
	assert.True(t, HasMarker(string(body)))
}

// Spec §4.3: the shipped v8 … v21 bytes count as ours even
// without the sidecar.
func TestInstallWorkbench_AdoptsTheShippedSingleFileWithoutASidecar(t *testing.T) {
	for _, fixture := range []string{"watchtower-workbench-v8.md", "watchtower-workbench-v9.md", "watchtower-workbench-v10.md",
		"watchtower-workbench-v11.md", "watchtower-workbench-v12.md", "watchtower-workbench-v13.md",
		"watchtower-workbench-v14.md", "watchtower-workbench-v15.md", "watchtower-workbench-v16.md", "watchtower-workbench-v17.md", "watchtower-workbench-v18.md", "watchtower-workbench-v19.md", "watchtower-workbench-v20.md", "watchtower-workbench-v21.md", "watchtower-workbench-v22.md", "watchtower-workbench-v23.md", "watchtower-workbench-v24.md", "watchtower-workbench-v25.md", "watchtower-workbench-v26.md", "watchtower-workbench-v27.md", "watchtower-workbench-v28.md", "watchtower-workbench-v29.md", "watchtower-workbench-v30.md", "watchtower-workbench-v31.md", "watchtower-workbench-v32.md"} {
		t.Run(fixture, func(t *testing.T) {
			shipped, err := os.ReadFile(filepath.Join("testdata", fixture))
			require.NoError(t, err)
			folder := fakeRepo(t)
			writeTestFile(t, workbenchSkillFile(folder), string(shipped))
			rep, err := InstallWorkbench(context.Background(), workbenchOpts(folder, newFakeClaude()))
			require.NoError(t, err)
			assert.Equal(t, StateUpdated, rep.Skill.State)
			assert.Equal(t, StateInstalled, rep.Flow.State)
			assert.Equal(t, workbenchSkill().Content, readTestFile(t, workbenchSkillFile(folder)))
		})
	}
}

// PROJ-02 (spec §9): a removal takes our preset out of both skill
// directories, with its exclude line; an edited one stays with its line.
func TestProj02_RemoveTakesOurPresetAndKeepsAnEditedOne(t *testing.T) {
	ctx := context.Background()
	install := func(t *testing.T) (string, WorkbenchInstallOptions) {
		folder := fakeRepo(t)
		o := workbenchOpts(folder, newFakeClaude())
		_, err := InstallWorkbench(ctx, o)
		require.NoError(t, err)
		_, err = InstallCodex(ctx, codexOpts(folder), codexNotFound)
		require.NoError(t, err)
		return folder, o
	}
	folder, o := install(t)
	require.NoError(t, RemoveWorkbench(ctx, o))
	_, err := RemoveCodex(ctx, codexOpts(folder))
	require.NoError(t, err)
	assert.False(t, exists(filepath.Dir(flowSkillFile(folder))))
	assert.False(t, exists(filepath.Dir(codexFlowSkillFile(folder))))
	assert.NotContains(t, excludeOf(t, folder), FlowSkillName)

	folder, o = install(t)
	edited := flowSkill().Content + "\nOurs now.\n"
	writeTestFile(t, flowSkillFile(folder), edited)
	require.NoError(t, RemoveWorkbench(ctx, o))
	assert.Equal(t, edited, readTestFile(t, flowSkillFile(folder)))
	assert.Contains(t, excludeOf(t, folder), ".claude/skills/"+FlowSkillName+"/")
}

func TestSyncMethodology_FollowsThePresetInBothSkillDirs(t *testing.T) {
	ctx := context.Background()
	folder := fakeRepo(t)
	o := workbenchOpts(folder, newFakeClaude())
	_, err := InstallWorkbench(ctx, o)
	require.NoError(t, err)
	_, err = InstallCodex(ctx, codexOpts(folder), codexNotFound)
	require.NoError(t, err)

	o.PresetNone = true
	rep, err := SyncMethodology(t.Context(), o)
	require.NoError(t, err)
	assert.Equal(t, StateRemoved, rep.Claude.State)
	assert.Equal(t, StateRemoved, rep.Codex.State)
	assert.Equal(t, MethodologyLayout{Core: true}, FolderMethodologyLayout(folder))

	o.PresetNone = false
	rep, err = SyncMethodology(t.Context(), o)
	require.NoError(t, err)
	assert.Equal(t, StateInstalled, rep.Claude.State)
	assert.Equal(t, StateInstalled, rep.Codex.State)
	assert.Equal(t, MethodologyLayout{Core: true, Flow: true, FlowPresent: true}, FolderMethodologyLayout(folder))
}

// An owner-edited preset is present but not ours (the brief's mismatch check).
func TestFolderMethodologyLayout_SeesAnEditedPreset(t *testing.T) {
	ctx := context.Background()
	folder := fakeRepo(t)
	_, err := InstallWorkbench(ctx, workbenchOpts(folder, newFakeClaude()))
	require.NoError(t, err)
	_, body := FlowSkill()
	writeTestFile(t, flowSkillFile(folder), string(body)+"\nMy own step.\n")
	assert.Equal(t, MethodologyLayout{Core: true, FlowPresent: true}, FolderMethodologyLayout(folder))
}

// A folder without the core skill (never set up) is left alone.
func TestSyncMethodology_LeavesAFolderWithoutTheCoreAlone(t *testing.T) {
	folder := fakeRepo(t)
	rep, err := SyncMethodology(t.Context(), workbenchOpts(folder, newFakeClaude()))
	require.NoError(t, err)
	assert.Equal(t, MethodologyReport{}, rep)
	assert.False(t, exists(filepath.Join(folder, ".claude")))
	assert.Equal(t, MethodologyLayout{}, FolderMethodologyLayout(folder))
}

func TestFolderMethodologyLayout_SeesASingleFileCore(t *testing.T) {
	folder := fakeRepo(t)
	writeTestFile(t, workbenchSkillFile(folder), v8Skill(t)+"\nedited\n")
	assert.Equal(t, MethodologyLayout{Core: true, SingleFile: true}, FolderMethodologyLayout(folder))
}

// Spec §4.3: a preset change upgrades a pre-v10 core of ours to the split
// layout before it syncs the preset (with none, the v8 single file would
// still carry the whole methodology); an owner-edited core stays as it is
// (PROJ-04).
func TestSyncMethodology_UpgradesAPreV9CoreOfOurs(t *testing.T) {
	for _, tc := range []struct {
		name    string
		sidecar bool
	}{{"with the sidecar", true}, {"the shipped bytes without it", false}} {
		t.Run(tc.name, func(t *testing.T) {
			folder := fakeRepo(t)
			writeTestFile(t, workbenchSkillFile(folder), v8Skill(t))
			writeTestFile(t, codexSkillFile(folder), v8Skill(t))
			if tc.sidecar {
				require.NoError(t, writeShippedDigest(filepath.Dir(workbenchSkillFile(folder)), v8CoreSHA256))
				require.NoError(t, writeShippedDigest(filepath.Dir(codexSkillFile(folder)), v8CoreSHA256))
			}
			o := workbenchOpts(folder, newFakeClaude())
			o.PresetNone = true

			rep, err := SyncMethodology(t.Context(), o)

			require.NoError(t, err)
			assert.Equal(t, workbenchSkill().Content, readTestFile(t, workbenchSkillFile(folder)))
			assert.Equal(t, workbenchSkill().Content, readTestFile(t, codexSkillFile(folder)))
			assert.Equal(t, StateMissing, rep.Claude.State)
			assert.False(t, rep.SingleFileLayout)
			assert.Equal(t, MethodologyLayout{Core: true}, FolderMethodologyLayout(folder))
		})
	}
	t.Run("an edited v8 is left alone", func(t *testing.T) {
		folder := fakeRepo(t)
		edited := v8Skill(t) + "\nMy own note.\n"
		writeTestFile(t, workbenchSkillFile(folder), edited)
		require.NoError(t, writeShippedDigest(filepath.Dir(workbenchSkillFile(folder)), v8CoreSHA256))
		o := workbenchOpts(folder, newFakeClaude())

		rep, err := SyncMethodology(t.Context(), o)

		require.NoError(t, err)
		assert.Equal(t, edited, readTestFile(t, workbenchSkillFile(folder)))
		assert.True(t, rep.SingleFileLayout)
		assert.False(t, exists(filepath.Dir(flowSkillFile(folder))))
	})
}

// DEV-04 for the preset: a copy an earlier pack wrote (its digest in the
// sidecar) becomes the shipped version; one the owner edited is kept.
func TestInstallWorkbench_UpgradesAnUneditedEarlierFlow(t *testing.T) {
	earlier := strings.Replace(flowSkill().Content, MarkerKey+": v16", MarkerKey+": v15", 1)
	require.NotEqual(t, flowSkill().Content, earlier)
	sum := sha256.Sum256([]byte(earlier))
	for _, c := range []struct {
		name, onDisk, after string
		want                State
	}{
		{"unedited", earlier, flowSkill().Content, StateUpdated},
		{"edited", earlier + "\nMy own step.\n", earlier + "\nMy own step.\n", StateDrifted},
	} {
		t.Run(c.name, func(t *testing.T) {
			folder := fakeRepo(t)
			writeTestFile(t, flowSkillFile(folder), c.onDisk)
			require.NoError(t, writeShippedDigest(filepath.Dir(flowSkillFile(folder)), hex.EncodeToString(sum[:])))
			rep, err := InstallWorkbench(context.Background(), workbenchOpts(folder, newFakeClaude()))
			require.NoError(t, err)
			assert.Equal(t, c.want, rep.Flow.State)
			assert.Equal(t, c.after, readTestFile(t, flowSkillFile(folder)))
		})
	}
}
