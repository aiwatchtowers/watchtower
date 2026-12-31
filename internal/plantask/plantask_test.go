package plantask

import (
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const plan = "# Plan\n\n| Task | Depends on |\n|---|---|\n\n" +
	"### Task 1: Migration\n\n**Depends on:** none.\n\n**Files:** Modify `a/b.go`.\n\n- [ ] **Step 5:** Commit.\n\n---\n\n" +
	"### Task 2: Readers\n\nDepends on: Task 1\n\n" +
	"### Task 3: The merge step\n\n**Depends on:** Task 1, Task 2\n\n- [ ] Write `**Depends on:** Task 9` into the sample.\n\n" +
	"## Appendix\n\nDepends on: Task 8\n"

func TestTasks_TitlesAndDeps(t *testing.T) {
	assert.Equal(t, []Task{
		{N: 1, Title: "Migration"},
		{N: 2, Title: "Readers", DependsOn: []int{1}},
		{N: 3, Title: "The merge step", DependsOn: []int{1, 2}},
	}, Tasks(plan))
	assert.Nil(t, Tasks("# Plan\n\nno task here\n"))
}

func TestTasks_NoDependsLine(t *testing.T) {
	got := Tasks("### Task 4: Alone\n\nIt depends on the weather. A sample: `**Depends on:** Task 1`.\n")
	require.Len(t, got, 1)
	assert.Nil(t, got[0].DependsOn)
}

// The forms the plans of this repository use.
func TestTasks_DependsForms(t *testing.T) {
	for line, want := range map[string][]int{
		"Depends on: none":                             nil,
		"**Depends on:** none (lane order: after 2)":   nil,
		"**Depends on:** none. Task 19 waits for it.":  nil,
		"**Depends on:** all tasks.":                   nil,
		"- **Depends on:** Task 3, Task 5.":            {3, 5},
		"**Depends on: Task 3**":                       {3},
		"**Weight:** hard. **Depends on:** Task 6.":    {6},
		"**Depends on:** Task 3 (approved), Task 7":    {3, 7},
		"**Depends on:** Task 10, and the owner's say": {10},
		"**Depends on:** Task 7, 3 days later":         {7},
		"**Depends on:** Tasks 1, 2 and 4.":            {1, 2, 4},
		"**Depends on:** Tasks 1–3; the relay":         {1, 2, 3},
		"**Depends on:** Tasks 1–999999999":            nil,
		"**Depends on:** Task 2, Task 1000001":         {2},
		"**Depends on:** Task 3, Task 3, Task 9":       {3}, // 9 is the task itself
	} {
		got := Tasks("### Task 9: T\n\n" + line + "\n")
		require.Len(t, got, 1, line)
		assert.Equal(t, want, got[0].DependsOn, line)
	}
}

// "all" is every task with a lower number, wherever it is in the file, so it
// closes no circle; "all" in other prose names nothing.
func TestTasks_DependsOnAll(t *testing.T) {
	for line, want := range map[string][]int{
		"**Depends on:** all":                       {1, 2, 4},
		"**Depends on: all**":                       {1, 2, 4},
		"**Depends on:** All tasks.":                {1, 2, 4},
		"**Depends on:** ALL TASKS":                 {1, 2, 4},
		"**Depends on:** all above":                 {1, 2, 4},
		"**Depends on:** all tasks above.":          {1, 2, 4},
		"**Depends on:** all previous tasks":        {1, 2, 4},
		"**Depends on:** all previous.":             {1, 2, 4},
		"**Depends on:** all; run it last.":         {1, 2, 4},
		"**Depends on:** all. **Weight:** hard.":    {1, 2, 4},
		"**Depends on:** all tasks except Task 2.":  nil,
		"**Depends on:** all tasks, except Task 2.": nil,
		"**Depends on:** all the owner's answers":   nil,
		"**Depends on:** allowed hosts":             nil,
	} {
		got := Tasks("### Task 9: Later\n\n### Task 4: D\n\n### Task 1: A\n\n### Task 5: Closing\n\n" + line + "\n\n### Task 2: B\n\nDepends on: Task 1\n")
		require.Len(t, got, 5, line)
		assert.Equal(t, 5, got[3].N, line)
		assert.Equal(t, want, got[3].DependsOn, line)
		assert.Equal(t, []int{1}, got[4].DependsOn, line)
	}
}

// A range with a hyphen, an en dash or an em dash is each task in it.
func TestTasks_DependsRanges(t *testing.T) {
	for line, want := range map[string][]int{
		"Tasks 25–28":           {25, 26, 27, 28},
		"Tasks 25-28.":          {25, 26, 27, 28},
		"Tasks 25 — 28":         {25, 26, 27, 28},
		"Task 25 – Task 27":     {25, 26, 27},
		"Tasks 1-3, 5 and 7–8.": {1, 2, 3, 5, 7, 8},
		"Tasks 38-41":           {38, 39, 41}, // 40 is the task itself
	} {
		got := Tasks("### Task 40: T\n\n**Depends on:** " + line + "\n")
		require.Len(t, got, 1, line)
		assert.Equal(t, want, got[0].DependsOn, line)
	}
}

// A number as large as an int holds ends the list instead of looping on it
// (a loop up to math.MaxInt never ends).
func TestTasks_HugeTaskNumber(t *testing.T) {
	huge := strconv.Itoa(math.MaxInt)
	for _, line := range []string{"Task " + huge, "Tasks 1–" + huge, "Tasks " + huge + "–" + huge} {
		got := Tasks("### Task 9: T\n\nDepends on: " + line + "\n")
		require.Len(t, got, 1, line)
		assert.Nil(t, got[0].DependsOn, line)
	}
}

func TestRef_Forms(t *testing.T) {
	for _, c := range []struct {
		intent string
		path   string
		task   int
		ok     bool
	}{
		{"docs/superpowers/plans/2026-01-01-example.md — Task 7", "docs/superpowers/plans/2026-01-01-example.md", 7, true},
		{"From `docs/plan.md` – Task 12: keep tasks current", "docs/plan.md", 12, true},
		{"docs/plan.md - Task 3", "docs/plan.md", 3, true},
		{"docs/plan.md — Task 0", "", 0, false},
		{"no plan here — Task 3", "", 0, false},
		{"", "", 0, false},
	} {
		path, task, ok := Ref(c.intent)
		assert.Equal(t, c.ok, ok, c.intent)
		assert.Equal(t, c.path, path, c.intent)
		assert.Equal(t, c.task, task, c.intent)
	}
}

func TestBlock_EndsAtTheNextHeadingOrRule(t *testing.T) {
	assert.True(t, strings.HasPrefix(Block(plan, 1), "### Task 1: Migration"))
	assert.True(t, strings.HasSuffix(Block(plan, 1), "**Step 5:** Commit."))
	assert.NotContains(t, Block(plan, 2), "Task 3")
	assert.NotContains(t, Block(plan, 3), "Appendix")
	assert.Empty(t, Block(plan, 4), "no such task")
}

func TestRead_OutsideRootRefused(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	secret := filepath.Join(outside, "secret.md")
	require.NoError(t, os.WriteFile(secret, []byte("### Task 1: x"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "plan.md"), []byte("### Task 1: ok"), 0o600))
	require.NoError(t, os.Symlink(secret, filepath.Join(root, "link.md")))
	text, err := Read(root, "plan.md")
	require.NoError(t, err)
	assert.Equal(t, "### Task 1: ok", text)
	for _, p := range []string{"link.md", "../" + filepath.Base(outside) + "/secret.md", secret, "gone.md"} {
		_, err := Read(root, p)
		assert.Error(t, err, p)
	}
}

func TestRead_RegularFilesOnlyAndBounded(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, "dir.md"), 0o755))
	require.NoError(t, syscall.Mkfifo(filepath.Join(root, "fifo.md"), 0o600))
	for _, p := range []string{"dir.md", "fifo.md"} {
		_, err := Read(root, p)
		assert.ErrorIs(t, err, ErrNotRegular, p)
	}
	require.NoError(t, os.WriteFile(filepath.Join(root, "big.md"), make([]byte, 512<<10+1), 0o600))
	text, err := Read(root, "big.md")
	require.NoError(t, err)
	assert.Len(t, text, 512<<10)
}
