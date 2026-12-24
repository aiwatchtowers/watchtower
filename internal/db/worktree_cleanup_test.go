package db

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newCleanupWorkbench(t *testing.T, d *DB) int64 {
	t.Helper()
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	return wb
}

// TestMigration00235_UpDownRoundTrip: the column and the table come with Up,
// go with Down and come back with a second Up; the CHECK refuses an unknown
// mode (F1).
func TestMigration00235_UpDownRoundTrip(t *testing.T) {
	t.Parallel()
	d, err := Open(filepath.Join(t.TempDir(), "worktree-cleanup.db"))
	require.NoError(t, err)
	defer d.Close()

	present := func() (column, table bool) {
		column = columnNames(t, d.DB, "projects")["worktree_cleanup"]
		var n int
		require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM sqlite_master
			WHERE type = 'table' AND name = 'workbench_cache_folders'`).Scan(&n))
		return column, n == 1
	}
	col, tbl := present()
	assert.True(t, col, "Up adds projects.worktree_cleanup")
	assert.True(t, tbl, "Up creates workbench_cache_folders")

	require.NoError(t, gooseDownTo(d.DB, "migrations", 232))
	col, tbl = present()
	assert.False(t, col, "Down drops projects.worktree_cleanup")
	assert.False(t, tbl, "Down drops workbench_cache_folders")

	require.NoError(t, gooseUp(d.DB, "migrations"))
	col, tbl = present()
	assert.True(t, col, "re-Up restores the column")
	assert.True(t, tbl, "re-Up restores the table")

	wb := newCleanupWorkbench(t, d)
	_, err = d.Exec(`UPDATE projects SET worktree_cleanup = 'sometimes' WHERE id = ?`, wb)
	require.Error(t, err, "the CHECK refuses an unknown mode")
	_, err = d.Exec(`INSERT INTO workbench_cache_folders (workbench_id, path, state, added_by)
		VALUES (?, 'x', 'maybe', 'owner')`, wb)
	require.Error(t, err, "the CHECK refuses an unknown state")
}

func TestWorktreeCleanup_DefaultIsRemoveMerged(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	wb := newCleanupWorkbench(t, d)

	s, err := d.WorktreeCleanup(ctx, wb)
	require.NoError(t, err)
	assert.Equal(t, CleanupRemoveMerged, s.Mode)
	assert.True(t, s.ModeIsDefault)
	assert.Empty(t, s.Rows)

	require.NoError(t, d.SetWorktreeCleanupMode(ctx, wb, CleanupLeave))
	s, err = d.WorktreeCleanup(ctx, wb)
	require.NoError(t, err)
	assert.Equal(t, CleanupLeave, s.Mode)
	assert.False(t, s.ModeIsDefault)

	require.NoError(t, d.SetWorktreeCleanupMode(ctx, wb, CleanupRemoveMerged))
	var raw *string
	require.NoError(t, d.QueryRow(`SELECT worktree_cleanup FROM projects WHERE id = ?`, wb).Scan(&raw))
	assert.Nil(t, raw, "remove_merged is stored as NULL")
	s, err = d.WorktreeCleanup(ctx, wb)
	require.NoError(t, err)
	assert.Equal(t, CleanupRemoveMerged, s.Mode)
	assert.True(t, s.ModeIsDefault)

	require.Error(t, d.SetWorktreeCleanupMode(ctx, wb, "sometimes"), "an unknown mode is refused")
	require.ErrorIs(t, d.SetWorktreeCleanupMode(ctx, wb+100, CleanupLeave), ErrWorkbenchNotFound)
	_, err = d.WorktreeCleanup(ctx, wb+100)
	require.ErrorIs(t, err, ErrWorkbenchNotFound)
}

// TestWorktreeCleanup_FailedWriteLeavesTheOldValue: a write that fails
// changes nothing (F2).
func TestWorktreeCleanup_FailedWriteLeavesTheOldValue(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	wb := newCleanupWorkbench(t, d)
	require.NoError(t, d.SetWorktreeCleanupMode(ctx, wb, CleanupCachesOnly))
	_, _, err := d.AddCacheFolder(ctx, wb, CacheFolderRow{Path: ".derived", State: CacheFolderAdded, AddedBy: CacheAddedByOwner})
	require.NoError(t, err)
	require.NoError(t, d.SetCacheKindOff(ctx, wb, "node_modules", true))
	before, err := d.WorktreeCleanup(ctx, wb)
	require.NoError(t, err)

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	require.Error(t, d.SetWorktreeCleanupMode(cancelled, wb, CleanupLeave))
	_, _, err = d.AddCacheFolder(cancelled, wb, CacheFolderRow{Path: ".other", State: CacheFolderAdded, AddedBy: CacheAddedByAgent})
	require.Error(t, err)
	_, err = d.RemoveCacheFolder(cancelled, wb, ".derived", false)
	require.Error(t, err)
	require.Error(t, d.SetCacheKindOff(cancelled, wb, "node_modules", false))
	require.Error(t, d.SetCacheKindOff(cancelled, wb, "target", true))

	// Failures inside the add's transaction, after BEGIN: the CHECK on
	// added_by, and the FK of an unknown workbench.
	_, _, err = d.AddCacheFolder(ctx, wb, CacheFolderRow{Path: ".bad", State: CacheFolderAdded, AddedBy: "maybe"})
	require.Error(t, err, "the CHECK refuses an unknown writer")
	_, _, err = d.AddCacheFolder(ctx, wb+100, CacheFolderRow{Path: ".bad", State: CacheFolderAdded, AddedBy: CacheAddedByOwner})
	require.Error(t, err, "the FK refuses an unknown workbench")
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM workbench_cache_folders WHERE path = '.bad'`).Scan(&n))
	assert.Zero(t, n, "a failed add leaves no row")

	after, err := d.WorktreeCleanup(ctx, wb)
	require.NoError(t, err)
	assert.Equal(t, before, after, "failed writes leave the mode and the rows as they were")
}

func TestCacheFolders_PathIgnoresCase(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	wb := newCleanupWorkbench(t, d)
	_, _, err := d.AddCacheFolder(ctx, wb, CacheFolderRow{Path: ".cache", State: CacheFolderAdded, AddedBy: CacheAddedByAgent})
	require.NoError(t, err)

	stored, existed, err := d.AddCacheFolder(ctx, wb, CacheFolderRow{Path: ".Cache", State: CacheFolderAdded, AddedBy: CacheAddedByOwner})
	require.NoError(t, err)
	assert.True(t, existed, ".Cache is the same folder as .cache on APFS")
	assert.Equal(t, ".cache", stored.Path)
	assert.Equal(t, CacheAddedByAgent, stored.AddedBy)

	removed, err := d.RemoveCacheFolder(ctx, wb, ".CACHE", true)
	require.NoError(t, err)
	assert.True(t, removed, "remove matches without case too")
}

func TestCacheFolders_AddRefusesAnOffRow(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	wb := newCleanupWorkbench(t, d)
	for _, state := range []string{CacheFolderOff, "", "maybe"} {
		_, _, err := d.AddCacheFolder(ctx, wb, CacheFolderRow{Path: "node_modules", State: state, AddedBy: CacheAddedByAgent})
		require.Error(t, err, "state %q", state)
	}
	s, err := d.WorktreeCleanup(ctx, wb)
	require.NoError(t, err)
	assert.Empty(t, s.Rows, "the add path never switches a kind off")
}

// TestWorktreeCleanup_ReadIsOneSnapshot: a second handle (another process)
// flips the mode and a row together in one transaction while this handle
// reads; every read sees both halves of a flip or neither.
func TestWorktreeCleanup_ReadIsOneSnapshot(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "snapshot.db")
	reader, err := Open(path)
	require.NoError(t, err)
	defer reader.Close()
	writer, err := Open(path)
	require.NoError(t, err)
	defer writer.Close()
	ctx := context.Background()
	wb := newCleanupWorkbench(t, writer)

	done := make(chan error, 1)
	go func() {
		for i := range 100 {
			err := writer.WithTx(func(tx *sql.Tx) error {
				if i%2 == 0 {
					if _, err := tx.Exec(`UPDATE projects SET worktree_cleanup = 'leave' WHERE id = ?`, wb); err != nil {
						return err
					}
					_, err := tx.Exec(`INSERT INTO workbench_cache_folders (workbench_id, path, state, added_by)
						VALUES (?, '.flip', 'added', 'owner')`, wb)
					return err
				}
				if _, err := tx.Exec(`UPDATE projects SET worktree_cleanup = NULL WHERE id = ?`, wb); err != nil {
					return err
				}
				_, err := tx.Exec(`DELETE FROM workbench_cache_folders WHERE workbench_id = ?`, wb)
				return err
			})
			if err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for {
		select {
		case err := <-done:
			require.NoError(t, err)
			return
		default:
		}
		s, err := reader.WorktreeCleanup(ctx, wb)
		require.NoError(t, err)
		assert.Equal(t, s.Mode == CleanupLeave, len(s.Rows) == 1, "mode and rows come from one snapshot")
	}
}

func TestCacheFolders_AddKeepsTheFirstWriter(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	wb := newCleanupWorkbench(t, d)
	first := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	stored, existed, err := d.AddCacheFolder(ctx, wb, CacheFolderRow{
		Path: ".derived-mobile", State: CacheFolderAdded, AddedBy: CacheAddedByAgent,
		SessionLabel: "Phone tabs", CreatedAt: first,
	})
	require.NoError(t, err)
	assert.False(t, existed)
	want := CacheFolderRow{Path: ".derived-mobile", State: CacheFolderAdded, AddedBy: CacheAddedByAgent,
		SessionLabel: "Phone tabs", CreatedAt: first}
	assert.Equal(t, want, stored)

	stored, existed, err = d.AddCacheFolder(ctx, wb, CacheFolderRow{
		Path: ".derived-mobile", State: CacheFolderAdded, AddedBy: CacheAddedByOwner,
	})
	require.NoError(t, err)
	assert.True(t, existed, "the second writer learns the path was there")
	assert.Equal(t, want, stored, "the first writer's who, label and date stay")

	s, err := d.WorktreeCleanup(ctx, wb)
	require.NoError(t, err)
	assert.Equal(t, []CacheFolderRow{want}, s.Rows)

	// An owner row with no label stores NULL and takes the default date.
	stored, existed, err = d.AddCacheFolder(ctx, wb, CacheFolderRow{Path: ".cache", State: CacheFolderAdded, AddedBy: CacheAddedByOwner})
	require.NoError(t, err)
	assert.False(t, existed)
	assert.Empty(t, stored.SessionLabel)
	assert.WithinDuration(t, time.Now(), stored.CreatedAt, time.Hour)
	var label *string
	require.NoError(t, d.QueryRow(`SELECT session_label FROM workbench_cache_folders WHERE path = '.cache'`).Scan(&label))
	assert.Nil(t, label)
}

// TestCacheFolders_ConcurrentAddAndRemoveSerialise: two handles on one file
// (two processes: the owner's CLI and the agent's MCP server) race adds and
// removes of the same paths on the same workbench. Every statement lands
// under busy_timeout (no SQLITE_BUSY), each path is stored once, and exactly
// one writer of a contended add or remove wins it.
func TestCacheFolders_ConcurrentAddAndRemoveSerialise(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "cache-folders.db")
	owner, err := Open(path)
	require.NoError(t, err)
	defer owner.Close()
	agent, err := Open(path)
	require.NoError(t, err)
	defer agent.Close()
	ctx := context.Background()
	wb := newCleanupWorkbench(t, owner)
	handles := []*DB{owner, agent}
	writers := []string{CacheAddedByOwner, CacheAddedByAgent}

	const goroutines = 20
	churn := []string{"churn/a", "churn/b", "churn/c"}
	toRemove := []string{"gone/a", "gone/b", "gone/c"}
	toAdd := []string{"kept/a", "kept/b", "kept/c"}
	for _, p := range toRemove {
		_, _, err := owner.AddCacheFolder(ctx, wb, CacheFolderRow{Path: p, State: CacheFolderAdded, AddedBy: CacheAddedByAgent})
		require.NoError(t, err)
	}

	type addResult struct {
		writer  string
		stored  CacheFolderRow
		existed bool
	}
	var (
		mu      sync.Mutex
		errs    []error
		adds    = map[string][]addResult{}
		removed = map[string]int{}
		wg      sync.WaitGroup
	)
	for g := range goroutines {
		wg.Go(func() {
			h, who := handles[g%2], writers[g%2]
			note := func(err error) {
				if err != nil {
					mu.Lock()
					errs = append(errs, err)
					mu.Unlock()
				}
			}
			// Add and remove the same paths over and over.
			for i := range 10 {
				p := churn[(g+i)%len(churn)]
				if (g+i)%2 == 0 {
					_, _, err := h.AddCacheFolder(ctx, wb, CacheFolderRow{Path: p, State: CacheFolderAdded, AddedBy: who})
					note(err)
				} else {
					_, err := h.RemoveCacheFolder(ctx, wb, p, false)
					note(err)
				}
			}
			// Then every goroutine adds every kept path and removes every gone one.
			for _, p := range toAdd {
				stored, existed, err := h.AddCacheFolder(ctx, wb, CacheFolderRow{
					Path: p, State: CacheFolderAdded, AddedBy: who, SessionLabel: fmt.Sprintf("writer %d", g),
				})
				note(err)
				mu.Lock()
				adds[p] = append(adds[p], addResult{writer: fmt.Sprintf("writer %d", g), stored: stored, existed: existed})
				mu.Unlock()
			}
			for _, p := range toRemove {
				ok, err := h.RemoveCacheFolder(ctx, wb, p, false)
				note(err)
				if ok {
					mu.Lock()
					removed[p]++
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	require.Empty(t, errs, "no write fails, SQLITE_BUSY included")

	for _, p := range toRemove {
		assert.Equal(t, 1, removed[p], "exactly one remover of %s wins", p)
	}
	for _, p := range toAdd {
		results := adds[p]
		require.Len(t, results, goroutines)
		var firsts []addResult
		for _, r := range results {
			if !r.existed {
				firsts = append(firsts, r)
			}
		}
		require.Len(t, firsts, 1, "exactly one adder of %s is first", p)
		for _, r := range results {
			assert.Equal(t, firsts[0].stored, r.stored, "every adder of %s gets the first writer's row", p)
		}
		assert.Equal(t, firsts[0].writer, firsts[0].stored.SessionLabel, "the stored row is the first writer's")
	}

	s, err := owner.WorktreeCleanup(ctx, wb)
	require.NoError(t, err)
	got := map[string]int{}
	for _, r := range s.Rows {
		got[r.Path]++
	}
	for p, n := range got {
		assert.Equal(t, 1, n, "%s is stored once", p)
	}
	for _, p := range toAdd {
		assert.Contains(t, got, p)
	}
	for _, p := range toRemove {
		assert.NotContains(t, got, p)
	}
	for p := range got {
		assert.Contains(t, append(append([]string{}, toAdd...), churn...), p, "no stray row")
	}
}

// TestCacheFolders_AgentRemoveNeverTakesAnOwnersRow (F17).
func TestCacheFolders_AgentRemoveNeverTakesAnOwnersRow(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	wb := newCleanupWorkbench(t, d)
	_, _, err := d.AddCacheFolder(ctx, wb, CacheFolderRow{Path: ".cache", State: CacheFolderAdded, AddedBy: CacheAddedByOwner})
	require.NoError(t, err)
	_, _, err = d.AddCacheFolder(ctx, wb, CacheFolderRow{Path: ".agent-cache", State: CacheFolderAdded, AddedBy: CacheAddedByAgent})
	require.NoError(t, err)

	removed, err := d.RemoveCacheFolder(ctx, wb, ".cache", true)
	require.NoError(t, err)
	assert.False(t, removed, "an agent's remove skips the owner's row")
	removed, err = d.RemoveCacheFolder(ctx, wb, ".agent-cache", true)
	require.NoError(t, err)
	assert.True(t, removed, "an agent removes an agent's row")

	s, err := d.WorktreeCleanup(ctx, wb)
	require.NoError(t, err)
	require.Len(t, s.Rows, 1)
	assert.Equal(t, ".cache", s.Rows[0].Path)

	removed, err = d.RemoveCacheFolder(ctx, wb, ".cache", false)
	require.NoError(t, err)
	assert.True(t, removed, "the owner removes the owner's row")
}

func TestCacheFolders_KindOffAndOn(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	wb := newCleanupWorkbench(t, d)

	require.NoError(t, d.SetCacheKindOff(ctx, wb, "node_modules", true))
	require.NoError(t, d.SetCacheKindOff(ctx, wb, "node_modules", true), "a second off is a no-op")
	s, err := d.WorktreeCleanup(ctx, wb)
	require.NoError(t, err)
	require.Len(t, s.Rows, 1)
	assert.Equal(t, CacheFolderOff, s.Rows[0].State)
	assert.Equal(t, CacheAddedByOwner, s.Rows[0].AddedBy)

	removed, err := d.RemoveCacheFolder(ctx, wb, "node_modules", false)
	require.NoError(t, err)
	assert.False(t, removed, "remove takes only added rows, never an off")

	require.NoError(t, d.SetCacheKindOff(ctx, wb, "node_modules", false))
	s, err = d.WorktreeCleanup(ctx, wb)
	require.NoError(t, err)
	assert.Empty(t, s.Rows)
}

func TestCacheFolders_WorkbenchDeleteCascades(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	wb := newCleanupWorkbench(t, d)
	_, _, err := d.AddCacheFolder(ctx, wb, CacheFolderRow{Path: ".cache", State: CacheFolderAdded, AddedBy: CacheAddedByOwner})
	require.NoError(t, err)
	require.NoError(t, d.SetCacheKindOff(ctx, wb, "target", true))

	require.NoError(t, d.DeleteWorkbench(wb))
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM workbench_cache_folders WHERE workbench_id = ?`, wb).Scan(&n))
	assert.Zero(t, n, "the workbench's delete takes its rows")

	_, _, err = d.AddCacheFolder(ctx, wb, CacheFolderRow{Path: ".cache", State: CacheFolderAdded, AddedBy: CacheAddedByAgent})
	require.Error(t, err, "a row for a deleted workbench is refused (F16)")
}
