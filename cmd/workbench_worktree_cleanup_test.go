package cmd

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/sessioncleanup"
)

const worktreeCleanupGolden = "testdata/worktree_cleanup.golden.json"

func runWorktreeCleanup(t *testing.T, wb int64, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	return runWorkbench(t, append([]string{"worktree-cleanup", strconv.FormatInt(wb, 10)}, args...)...)
}

// worktreeCleanupState runs the command with --json and decodes its state.
func worktreeCleanupState(t *testing.T, wb int64, args ...string) worktreeCleanupJSON {
	t.Helper()
	out, errOut, err := runWorktreeCleanup(t, wb, append(args, "--json")...)
	require.NoError(t, err, "%s%s", out, errOut)
	var s worktreeCleanupJSON
	require.NoError(t, json.Unmarshal([]byte(out), &s), out)
	return s
}

func folderRow(t *testing.T, s worktreeCleanupJSON, path string) cacheFolderJSON {
	t.Helper()
	for _, f := range s.Folders {
		if f.Path == path {
			return f
		}
	}
	t.Fatalf("no row %s in %+v", path, s.Folders)
	return cacheFolderJSON{}
}

func storedSettings(t *testing.T, database *db.DB, wb int64) db.WorktreeCleanupSettings {
	t.Helper()
	s, err := database.WorktreeCleanup(context.Background(), wb)
	require.NoError(t, err)
	return s
}

// addBenchFolder makes a git repository beside the fixture's and adds it to
// the workbench as a second live folder.
func (f *cleanupFixture) addBenchFolder(name string) string {
	f.t.Helper()
	dir := filepath.Join(f.base, name)
	f.gitIn(f.base, "init", "-q", "-b", "main", name)
	_, err := f.database.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, ?, 1, 'owner', ?)`, f.wb, dir, name)
	require.NoError(f.t, err)
	return dir
}

// commitAt commits an empty file at rel (directories made) in dir.
func (f *cleanupFixture) commitAt(dir, rel string) {
	f.t.Helper()
	require.NoError(f.t, os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o755))
	f.commit(dir, rel)
}

// TestWorktreeCleanupCmd_JSONShapeForTheDesktop pins the whole wire shape
// the Desktop's Worktrees section decodes (T7 decodes this golden): a
// non-default mode, detected kinds from tracked markers at any depth in
// every folder of the workbench (P14: Package.swift at the home folder's
// root, package.json two levels down in the second folder), an off kind
// not detected now, an owner row and an agent row naming its session, and
// a refused add. Run with -update to rewrite it.
func TestWorktreeCleanupCmd_JSONShapeForTheDesktop(t *testing.T) {
	f := newCleanupFixture(t)
	f.commit(f.repo, "Package.swift")
	second := f.addBenchFolder("second")
	f.commitAt(second, "app/web/package.json")
	ctx := context.Background()
	require.NoError(t, f.database.SetWorktreeCleanupMode(ctx, f.wb, db.CleanupCachesOnly))
	require.NoError(t, f.database.SetCacheKindOff(ctx, f.wb, "target", true))
	for _, r := range []db.CacheFolderRow{
		{Path: ".cache", AddedBy: db.CacheAddedByOwner, CreatedAt: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)},
		{Path: ".derived-mobile", AddedBy: db.CacheAddedByAgent, SessionLabel: "Phone tabs",
			CreatedAt: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)},
	} {
		r.State = db.CacheFolderAdded
		_, _, err := f.database.AddCacheFolder(ctx, f.wb, r)
		require.NoError(t, err)
	}

	out, errOut, err := runWorktreeCleanup(t, f.wb, "--add", ".scratch", "--json")
	require.NoError(t, err, "a refused add exits 0 with --json: %s", errOut)
	var s worktreeCleanupJSON
	require.NoError(t, json.Unmarshal([]byte(out), &s), out)
	require.Equal(t, f.wb, s.WorkbenchID)
	assert.True(t, folderRow(t, s, "node_modules").Detected, "a marker two levels down in the second folder detects (P14)")
	assert.True(t, folderRow(t, s, ".build").Detected, "a marker at the home folder's root detects (P14)")

	if *updateSessionReportGolden {
		require.NoError(t, os.WriteFile(worktreeCleanupGolden, []byte(out), 0o644))
	}
	want, err := os.ReadFile(worktreeCleanupGolden)
	require.NoError(t, err, "run with -update to write the golden")
	assert.JSONEq(t, string(want), out, "the Desktop's golden is stale: run with -update")
	assert.Len(t, storedSettings(t, f.database, f.wb).Rows, 3, "the refused add wrote nothing")
}

// TestWorktreeCleanupCmd_EmptyStateIsEmptyLists: with no rows and nothing
// detected the lists are [] (not null), and refused is null.
func TestWorktreeCleanupCmd_EmptyStateIsEmptyLists(t *testing.T) {
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir()) // not a git repository
	require.NoError(t, err)
	out, errOut, err := runWorktreeCleanup(t, wb, "--json")
	require.NoError(t, err, errOut)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(out), &raw), out)
	assert.JSONEq(t, `[]`, string(raw["folders"]))
	assert.JSONEq(t, `[]`, string(raw["detect_errors"]))
	assert.JSONEq(t, `null`, string(raw["refused"]))
	assert.JSONEq(t, `"remove_merged"`, string(raw["mode"]))
	assert.JSONEq(t, `true`, string(raw["mode_is_default"]))
}

// TestWorktreeCleanupCmd_ModeFlagIsDashedJSONIsUnderscored pins the mapping
// the Desktop relies on: --mode takes remove-merged / caches-only / leave,
// the JSON (and the database) say remove_merged / caches_only / leave.
func TestWorktreeCleanupCmd_ModeFlagIsDashedJSONIsUnderscored(t *testing.T) {
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	for _, c := range []struct {
		flag, json string
		isDefault  bool
	}{
		{"caches-only", "caches_only", false},
		{"leave", "leave", false},
		{"remove-merged", "remove_merged", true},
	} {
		s := worktreeCleanupState(t, wb, "--mode", c.flag)
		assert.Equal(t, c.json, s.Mode, c.flag)
		assert.Equal(t, c.isDefault, s.ModeIsDefault, c.flag)
		assert.Equal(t, db.WorktreeCleanupMode(c.json), storedSettings(t, database, wb).Mode, c.flag)
	}
	_, _, err = runWorktreeCleanup(t, wb, "--mode", "caches_only")
	requireExitCode(t, err, 2)
}

// TestWorktreeCleanupCmd_AddRefusalTextIsTheEngines: the refusal the CLI
// prints is sessioncleanup's own code and text, whatever the code (one of
// the path checks, the git checks, or one added later such as trash_name),
// and nothing is stored.
func TestWorktreeCleanupCmd_AddRefusalTextIsTheEngines(t *testing.T) {
	f := newCleanupFixture(t)
	f.commitAt(f.repo, "src/generated/a.txt")
	for _, raw := range []string{"src/generated", ".scratch", "/abs", "../up", ".env", "node_modules", "logs/a*b"} {
		want := sessioncleanup.CheckCacheFolderAdd(context.Background(), sessioncleanup.SystemGit{}, []string{f.repo}, raw)
		require.NotNil(t, want, raw)
		s := worktreeCleanupState(t, f.wb, "--add", raw)
		require.NotNil(t, s.Refused, raw)
		assert.Equal(t, refusedJSON{Code: want.Code, Message: want.Message}, *s.Refused, raw)
	}
	assert.Empty(t, storedSettings(t, f.database, f.wb).Rows)

	// Without --json the refusal is the error, verbatim.
	_, _, err := runWorktreeCleanup(t, f.wb, "--add", ".scratch")
	require.Error(t, err)
	assert.Equal(t, "git does not ignore .scratch. Only folders git ignores can be caches.", err.Error())
}

// TestWorktreeCleanupCmd_AddStoresAnOwnersRow: an ignored, untracked folder
// is stored cleaned, as the owner's.
func TestWorktreeCleanupCmd_AddStoresAnOwnersRow(t *testing.T) {
	f := newCleanupFixture(t)
	require.NoError(t, os.WriteFile(filepath.Join(f.repo, ".gitignore"), []byte(".scratch/\n"), 0o644))
	s := worktreeCleanupState(t, f.wb, "--add", "./.scratch/")
	assert.Nil(t, s.Refused)
	row := folderRow(t, s, ".scratch")
	assert.Equal(t, cacheSourceAdded, row.Source)
	assert.Equal(t, db.CacheAddedByOwner, row.AddedBy)
	assert.True(t, row.Enabled)
	_, err := time.Parse(time.RFC3339, row.AddedAt)
	assert.NoError(t, err, row.AddedAt)
}

// TestWorktreeCleanupCmd_OffRowShownWhenNotDetected (P15): a kind switched
// off stays on the list though nothing detects it, stored under its
// canonical name whatever the case typed; --on removes the row.
func TestWorktreeCleanupCmd_OffRowShownWhenNotDetected(t *testing.T) {
	f := newCleanupFixture(t)
	s := worktreeCleanupState(t, f.wb, "--off", "TARGET")
	row := folderRow(t, s, "target")
	assert.Equal(t, cacheSourceDetected, row.Source)
	assert.False(t, row.Detected)
	assert.False(t, row.Enabled)
	assert.Equal(t, "Rust or Maven", row.Label)
	rows := storedSettings(t, f.database, f.wb).Rows
	require.Len(t, rows, 1)
	assert.Equal(t, "target", rows[0].Path, "the canonical kind name is stored")
	assert.Equal(t, db.CacheFolderOff, rows[0].State)

	s = worktreeCleanupState(t, f.wb, "--on", "Target")
	assert.Empty(t, s.Folders)
	assert.Empty(t, storedSettings(t, f.database, f.wb).Rows)
}

// TestWorktreeCleanupCmd_DetectedKindSwitchedOffStaysDetected: an off row
// of a kind still detected reads detected and not enabled.
func TestWorktreeCleanupCmd_DetectedKindSwitchedOffStaysDetected(t *testing.T) {
	f := newCleanupFixture(t)
	f.commit(f.repo, "package.json")
	row := folderRow(t, worktreeCleanupState(t, f.wb, "--off", "node_modules"), "node_modules")
	assert.True(t, row.Detected)
	assert.False(t, row.Enabled)
	assert.Equal(t, "package.json", row.Marker)
}

// TestWorktreeCleanupCmd_UnknownKindIsRefused: --off and --on take only a
// CacheKinds name (a usage error, nothing written).
func TestWorktreeCleanupCmd_UnknownKindIsRefused(t *testing.T) {
	f := newCleanupFixture(t)
	for _, flag := range []string{"--off", "--on"} {
		_, _, err := runWorktreeCleanup(t, f.wb, flag, "dist")
		requireExitCode(t, err, 2)
		assert.Contains(t, err.Error(), "not a cache kind")
	}
	assert.Empty(t, storedSettings(t, f.database, f.wb).Rows)
}

// TestWorktreeCleanupCmd_OneWriteFlagPerCall: two changes, or a change
// beside --disk, are usage errors and write nothing.
func TestWorktreeCleanupCmd_OneWriteFlagPerCall(t *testing.T) {
	f := newCleanupFixture(t)
	_, _, err := runWorktreeCleanup(t, f.wb, "--mode", "leave", "--off", "target")
	requireExitCode(t, err, 2)
	_, _, err = runWorktreeCleanup(t, f.wb, "--mode", "leave", "--disk")
	requireExitCode(t, err, 2)
	s := storedSettings(t, f.database, f.wb)
	assert.True(t, s.ModeIsDefault)
	assert.Empty(t, s.Rows)
}

// TestWorktreeCleanupCmd_OwnerRemovesAnAgentsRow (P17): the CLI is the
// owner, so it removes a row an agent added as well as its own.
func TestWorktreeCleanupCmd_OwnerRemovesAnAgentsRow(t *testing.T) {
	f := newCleanupFixture(t)
	_, _, err := f.database.AddCacheFolder(context.Background(), f.wb, db.CacheFolderRow{
		Path: ".derived-mobile", State: db.CacheFolderAdded, AddedBy: db.CacheAddedByAgent, SessionLabel: "Phone tabs"})
	require.NoError(t, err)
	s := worktreeCleanupState(t, f.wb, "--remove", ".derived-mobile")
	assert.Empty(t, s.Folders)
	assert.Empty(t, storedSettings(t, f.database, f.wb).Rows)

	// A path not on the list is no error; an off row is not an added row.
	require.NoError(t, f.database.SetCacheKindOff(context.Background(), f.wb, "target", true))
	worktreeCleanupState(t, f.wb, "--remove", "target")
	assert.Len(t, storedSettings(t, f.database, f.wb).Rows, 1, "--remove never takes an off row")
}

// TestWorktreeCleanupCmd_WritesRefusedUnderAnAgent (P19): under an agent
// marker every write flag fails and nothing changes; the read stays open.
func TestWorktreeCleanupCmd_WritesRefusedUnderAnAgent(t *testing.T) {
	f := newCleanupFixture(t)
	require.NoError(t, os.WriteFile(filepath.Join(f.repo, ".gitignore"), []byte(".scratch/\n"), 0o644))
	ctx := context.Background()
	_, _, err := f.database.AddCacheFolder(ctx, f.wb, db.CacheFolderRow{
		Path: ".cache", State: db.CacheFolderAdded, AddedBy: db.CacheAddedByOwner})
	require.NoError(t, err)
	require.NoError(t, f.database.SetCacheKindOff(ctx, f.wb, "target", true))
	before := storedSettings(t, f.database, f.wb)

	t.Setenv("CLAUDECODE", "1")
	for _, args := range [][]string{
		{"--mode", "leave"}, {"--add", ".scratch"}, {"--remove", ".cache"}, {"--off", "node_modules"}, {"--on", "target"},
	} {
		_, _, err := runWorktreeCleanup(t, f.wb, append(args, "--json")...)
		require.Error(t, err, args)
		assert.Contains(t, err.Error(), "refusing to change the worktree cleanup under an AI agent", args)
	}
	assert.Equal(t, before, storedSettings(t, f.database, f.wb))
	worktreeCleanupState(t, f.wb) // reading is allowed
}

// TestWorktreeCleanupCmd_FailedWriteExitsNonZeroAndChangesNothing (F2): a
// write the database aborts exits non-zero with the error, and the stored
// state is what it was. A statement is atomic, so a crash mid-write leaves
// the same: the old value.
func TestWorktreeCleanupCmd_FailedWriteExitsNonZeroAndChangesNothing(t *testing.T) {
	f := newCleanupFixture(t)
	require.NoError(t, os.WriteFile(filepath.Join(f.repo, ".gitignore"), []byte(".scratch/\n"), 0o644))
	ctx := context.Background()
	_, _, err := f.database.AddCacheFolder(ctx, f.wb, db.CacheFolderRow{
		Path: ".cache", State: db.CacheFolderAdded, AddedBy: db.CacheAddedByOwner})
	require.NoError(t, err)
	require.NoError(t, f.database.SetCacheKindOff(ctx, f.wb, "target", true))
	_, err = f.database.Exec(`
		CREATE TRIGGER wt_test_fail_mode BEFORE UPDATE OF worktree_cleanup ON projects
		BEGIN SELECT RAISE(ABORT, 'disk I/O error (test)'); END;`)
	require.NoError(t, err)
	_, err = f.database.Exec(`
		CREATE TRIGGER wt_test_fail_ins BEFORE INSERT ON workbench_cache_folders
		BEGIN SELECT RAISE(ABORT, 'disk I/O error (test)'); END;`)
	require.NoError(t, err)
	_, err = f.database.Exec(`
		CREATE TRIGGER wt_test_fail_del BEFORE DELETE ON workbench_cache_folders
		BEGIN SELECT RAISE(ABORT, 'disk I/O error (test)'); END;`)
	require.NoError(t, err)
	before := storedSettings(t, f.database, f.wb)

	for _, args := range [][]string{
		{"--mode", "leave"}, {"--add", ".scratch"}, {"--remove", ".cache"}, {"--off", "node_modules"}, {"--on", "target"},
	} {
		out, _, err := runWorktreeCleanup(t, f.wb, append(args, "--json")...)
		require.Error(t, err, args)
		assert.Contains(t, err.Error(), "disk I/O error (test)", args)
		assert.Empty(t, out, "no state is printed for a failed write: %v", args)
	}
	assert.Equal(t, before, storedSettings(t, f.database, f.wb))
}

// TestWorktreeCleanupCmd_DetectionErrorIsNamed (F15): a folder whose git
// fails is named in detect_errors; the other folder's rows still show and
// the read exits 0.
func TestWorktreeCleanupCmd_DetectionErrorIsNamed(t *testing.T) {
	f := newCleanupFixture(t)
	f.commit(f.repo, "package.json")
	broken := filepath.Join(f.base, "broken")
	require.NoError(t, os.MkdirAll(broken, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(broken, ".git"), []byte("gitdir: "+filepath.Join(f.base, "gone")+"\n"), 0o644))
	_, err := f.database.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, ?, 1, 'owner', 'broken')`, f.wb, broken)
	require.NoError(t, err)

	s := worktreeCleanupState(t, f.wb)
	require.Len(t, s.DetectErrors, 1)
	assert.Equal(t, broken, s.DetectErrors[0].Folder)
	assert.NotEmpty(t, s.DetectErrors[0].Error)
	assert.True(t, folderRow(t, s, "node_modules").Detected)
}

// fakeDiskSizer sizes a node_modules folder at 100 bytes and anything else
// (a worktree root) at 1000; known is false when unknown is set.
type fakeDiskSizer struct{ unknown bool }

func (s fakeDiskSizer) Size(_ context.Context, root string, _ time.Duration) (int64, bool) {
	if filepath.Base(root) == "node_modules" {
		return 100, !s.unknown
	}
	return 1000, !s.unknown
}

// diskFixture is the cleanup fixture with two linked worktrees: "busy" was
// seen in a session ledger an hour before the fake clock, "idle" has
// nothing newer than its creation, 100 h before the clock; idle holds a
// node_modules beside its package.json.
func diskFixture(t *testing.T, sizer sessioncleanup.Sizer) *cleanupFixture {
	t.Helper()
	f := newCleanupFixture(t)
	now := time.Now().Add(100 * time.Hour)
	idle := filepath.Join(f.base, "idle")
	f.gitIn(f.repo, "worktree", "add", "-q", "-b", "idle", idle, "main")
	require.NoError(t, os.WriteFile(filepath.Join(idle, "package.json"), []byte("{}\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(idle, "node_modules", "left-pad"), 0o755))
	busy := filepath.Join(f.base, "busy")
	f.gitIn(f.repo, "worktree", "add", "-q", "-b", "busy", busy, "main")
	_, err := f.database.RecordSessionWorktree(context.Background(), nil, f.session, busy, "busy",
		db.AgentStateStamp(now.Add(-time.Hour)))
	require.NoError(t, err)
	orig := worktreeCleanupDeps
	worktreeCleanupDeps = func(d *db.DB) sessioncleanup.Deps {
		deps := orig(d)
		deps.Sizer, deps.Clock = sizer, func() time.Time { return now }
		return deps
	}
	t.Cleanup(func() { worktreeCleanupDeps = orig })
	return f
}

func diskUsageOf(t *testing.T, wb int64) (sessioncleanup.DiskUsage, map[string]json.RawMessage) {
	t.Helper()
	out, errOut, err := runWorktreeCleanup(t, wb, "--disk", "--json")
	require.NoError(t, err, errOut)
	var u sessioncleanup.DiskUsage
	require.NoError(t, json.Unmarshal([]byte(out), &u), out)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(out), &raw), out)
	return u, raw
}

// TestWorktreeCleanupCmd_DiskCountsWorktreesIdleAndCaches (P25): the
// linked worktrees (not main), the idle ones by the clock, the cache
// folders of the workbench's set and the worktrees' own bytes; read-only.
func TestWorktreeCleanupCmd_DiskCountsWorktreesIdleAndCaches(t *testing.T) {
	f := diskFixture(t, fakeDiskSizer{})
	u, raw := diskUsageOf(t, f.wb)
	assert.Equal(t, sessioncleanup.DiskUsage{Worktrees: 2, Idle: 1, CacheBytes: 100, TotalBytes: 2000}, u)
	assert.ElementsMatch(t, []string{"worktrees", "idle", "cache_bytes", "total_bytes", "partial"}, lineKeys(raw))

	// A kind switched off is no cache: its bytes leave the count.
	require.NoError(t, f.database.SetCacheKindOff(context.Background(), f.wb, "node_modules", true))
	u, _ = diskUsageOf(t, f.wb)
	assert.Equal(t, int64(0), u.CacheBytes)

	out, _, err := runWorktreeCleanup(t, f.wb, "--disk")
	require.NoError(t, err)
	assert.Contains(t, out, "2 worktrees, 1 idle")
}

// TestWorktreeCleanupCmd_DiskOverBudgetIsPartial (F14): a spent budget
// (injected as zero, never waited on) or a size walk cut short is partial
// with what was counted, exit 0.
func TestWorktreeCleanupCmd_DiskOverBudgetIsPartial(t *testing.T) {
	t.Run("budget spent", func(t *testing.T) {
		f := diskFixture(t, fakeDiskSizer{})
		orig := worktreeCleanupDiskBudget
		worktreeCleanupDiskBudget = 0
		t.Cleanup(func() { worktreeCleanupDiskBudget = orig })
		u, _ := diskUsageOf(t, f.wb)
		assert.True(t, u.Partial)
		out, _, err := runWorktreeCleanup(t, f.wb, "--disk")
		require.NoError(t, err)
		assert.Contains(t, out, "at least")
	})
	t.Run("walk cut short", func(t *testing.T) {
		f := diskFixture(t, fakeDiskSizer{unknown: true})
		u, _ := diskUsageOf(t, f.wb)
		assert.Equal(t, sessioncleanup.DiskUsage{Worktrees: 2, Idle: 1, CacheBytes: 100, TotalBytes: 2000, Partial: true}, u)
	})
}

// TestWorktreeCleanupCmd_DiskWithNoRepositoryIsZero: a workbench whose
// folder is not a git repository counts nothing and is not partial.
func TestWorktreeCleanupCmd_DiskWithNoRepositoryIsZero(t *testing.T) {
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	u, _ := diskUsageOf(t, wb)
	assert.Equal(t, sessioncleanup.DiskUsage{}, u)
}

// TestWorktreeCleanupCmd_UnknownWorkbenchIsExit1: a database error (here,
// no such workbench) exits 1 with the error.
func TestWorktreeCleanupCmd_UnknownWorkbenchIsExit1(t *testing.T) {
	writeActionsConfig(t)
	_, _, err := runWorktreeCleanup(t, 999, "--json")
	require.ErrorIs(t, err, db.ErrWorkbenchNotFound)
}

// TestWorktreeCleanupCmd_AddRefusesAKindNameInAnyCase: a kind's name is
// refused whatever its ASCII case (the rows compare NOCASE, so a stored
// "Target" would drop a later --off target), and --off target then works.
func TestWorktreeCleanupCmd_AddRefusesAKindNameInAnyCase(t *testing.T) {
	f := newCleanupFixture(t)
	f.commitAt(f.repo, ".gitignore")
	for _, raw := range []string{"Target", "Node_Modules"} {
		s := worktreeCleanupState(t, f.wb, "--add", raw)
		require.NotNil(t, s.Refused, raw)
		assert.Equal(t, sessioncleanup.RefusalAlreadyDetected, s.Refused.Code, raw)
	}
	assert.Empty(t, storedSettings(t, f.database, f.wb).Rows)

	worktreeCleanupState(t, f.wb, "--off", "target")
	rows := storedSettings(t, f.database, f.wb).Rows
	require.Len(t, rows, 1)
	assert.Equal(t, "target", rows[0].Path)
	assert.Equal(t, db.CacheFolderOff, rows[0].State)
}

// TestWorktreeCleanupCmd_ReadNeverCreatesTheDatabase: a read (and --disk)
// against a missing database fails without creating the file.
func TestWorktreeCleanupCmd_ReadNeverCreatesTheDatabase(t *testing.T) {
	f := newCleanupFixture(t)
	cfg, err := loadWorkbenchCLIConfig()
	require.NoError(t, err)
	dbPath := cfg.DBPath()
	require.NoError(t, f.database.Close())
	require.NoError(t, os.Remove(dbPath))
	for _, extra := range []string{"-wal", "-shm"} {
		_ = os.Remove(dbPath + extra)
	}
	for _, args := range [][]string{nil, {"--disk"}, {"--mode", "leave"}} {
		_, _, err := runWorktreeCleanup(t, f.wb, args...)
		require.Error(t, err, args)
		_, statErr := os.Stat(dbPath)
		assert.True(t, os.IsNotExist(statErr), "%v created %s", args, dbPath)
	}
}

// TestWorktreeCleanupCmd_OlderDatabaseIsRefusedUnchanged: a database
// without migration 00235 gets the clear upgrade error for a read and for a
// write, and neither changes it.
func TestWorktreeCleanupCmd_OlderDatabaseIsRefusedUnchanged(t *testing.T) {
	f := newCleanupFixture(t)
	_, err := f.database.Exec(`DROP TABLE workbench_cache_folders`)
	require.NoError(t, err)
	cfg, err := loadWorkbenchCLIConfig()
	require.NoError(t, err)
	_, err = f.database.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	require.NoError(t, err)
	before, err := os.ReadFile(cfg.DBPath())
	require.NoError(t, err)
	for _, args := range [][]string{nil, {"--disk"}, {"--mode", "leave"}, {"--off", "target"}} {
		_, _, err := runWorktreeCleanup(t, f.wb, args...)
		require.Error(t, err, args)
		assert.Contains(t, err.Error(), "migration 00235", args)
		assert.Contains(t, err.Error(), "open the Watchtower app to upgrade it", args)
	}
	after, err := os.ReadFile(cfg.DBPath())
	require.NoError(t, err)
	assert.True(t, string(before) == string(after), "the database file changed")
}
