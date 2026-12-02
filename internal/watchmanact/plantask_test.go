package watchmanact

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// planTask2 is this plan's own Task 2 block
// (docs/superpowers/plans/2026-12-01-watchman-autofinish.md).
const planTask2 = "### Task 2: GitHub and git readers\n\n**Depends on:** none.\n\n**Files:** Create `internal/watchmanact/ghpr.go`, `internal/watchmanact/ghpr_test.go`.\n\n" +
	"**Interfaces — Produces:**\n" +
	"- `type RunFunc = func(ctx context.Context, dir, name string, args ...string) ([]byte, error)` (alias for `TwinDeps.Run`'s type).\n" +
	"- `FetchRef(ctx, run, dir, branch string) error` (`git fetch origin <branch>`); `DefaultBranch(ctx, run, dir string) (string, error)`.\n\n" +
	"- [ ] **Step 1: Failing tests** with a fake `RunFunc`: `TestReadPR_NoPRIsNil`.\n" +
	"- [ ] **Step 5:** Commit `feat(watchman): gh/git readers for the merge step`.\n"

// planTask1 has the bulleted **Files** form, with line suffixes and
// identifiers in parentheses.
const planTask1 = "### Task 1: Migration 00214\n\n**Depends on:** none.\n\n**Files:**\n" +
	"- Create: `internal/db/migrations/00214_watchman_autofinish.sql` (copy the rebuild shape: `-- +goose NO TRANSACTION`, `PRAGMA foreign_keys = OFF;`)\n" +
	"- Modify: `internal/db/schema.sql:4096-4149`, `internal/db/watchman_items.go` (`WatchmanItem`, `watchmanItemCols`), `internal/db/watchman_stalls.go` (`WatchmanStallRow.RestartedFrom int64`), goldens via `go test ./internal/db/ -run 'TestSchemaGolden' -update`\n" +
	"- Test: `./internal/db/watchman_autofinish_test.go`, `Makefile`, `go.mod`\n" +
	"- Note: `internal/ignored.go`\n\n" +
	"**Schema (exact):** `internal/not_files.go`\n"

func TestPlanTaskPaths(t *testing.T) {
	plan := "# Plan\n\n" + planTask1 + "\n---\n\n" + planTask2 + "\n---\n\n### Task 3: Next\n\n**Files:** Modify `internal/x.go`.\n"
	assert.Equal(t, []string{"internal/watchmanact/ghpr.go", "internal/watchmanact/ghpr_test.go"}, planTaskPaths(plan, 2))
	assert.Equal(t, []string{"internal/db/migrations/00214_watchman_autofinish.sql", "internal/db/schema.sql", "internal/db/watchman_items.go",
		"internal/db/watchman_stalls.go", "internal/db/watchman_autofinish_test.go", "go.mod"}, planTaskPaths(plan, 1))
	assert.Equal(t, []string{"internal/x.go"}, planTaskPaths(plan, 3))
	assert.Nil(t, planTaskPaths(plan, 4), "no such task")
	assert.Contains(t, planTaskBlock(plan, 2), "**Step 5:**")
	assert.NotContains(t, planTaskBlock(plan, 2), "Task 3")
}

func TestPlanRef(t *testing.T) {
	for _, c := range []struct {
		intent string
		path   string
		task   int
		ok     bool
	}{
		{"docs/superpowers/plans/2026-12-01-watchman-autofinish.md — Task 7", "docs/superpowers/plans/2026-12-01-watchman-autofinish.md", 7, true},
		{"From `docs/plan.md` – Task 12: keep tasks current", "docs/plan.md", 12, true},
		{"docs/plan.md - Task 3", "docs/plan.md", 3, true},
		{"docs/plan.md — Task 0", "", 0, false},
		{"no plan here — Task 3", "", 0, false},
		{"", "", 0, false},
	} {
		path, task, ok := planRef(c.intent)
		assert.Equal(t, c.ok, ok, c.intent)
		assert.Equal(t, c.path, path, c.intent)
		assert.Equal(t, c.task, task, c.intent)
	}
}

func TestBacktickedPaths(t *testing.T) {
	assert.Equal(t, []string{"a/b.go", "c.md"},
		backtickedPaths("touch `a/b.go:12`, `c.md`, `WatchmanItem`, `Row.Field`, `../etc/passwd`, `/abs/x.go`, `-flag.go`, `a b.go`"))
}
