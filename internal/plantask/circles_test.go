package plantask

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func planOfDeps(deps ...string) string {
	var b strings.Builder
	for i, d := range deps {
		fmt.Fprintf(&b, "### Task %d: Part %d\n\nDepends on: %s\n\n", i+1, i+1, d)
	}
	return b.String()
}

// circleNodes are the tasks of a plan as Circles reads them.
func circleNodes(tasks []Task) (nodes []Node) {
	var numbers []int64
	for _, t := range tasks {
		numbers = append(numbers, int64(t.N))
	}
	slices.Sort(numbers)
	for _, t := range tasks {
		n := Node{ID: int64(t.N)}
		if t.All {
			n.Before = numbers[:len(t.DependsOn)]
		} else {
			for _, on := range t.DependsOn {
				n.On = append(n.On, int64(on))
			}
		}
		nodes = append(nodes, n)
	}
	return nodes
}

func circlesOf(tasks []Task) map[int]int {
	of := map[int]int{}
	for id, circle := range Circles(circleNodes(tasks)) {
		of[int(id)] = circle
	}
	return of
}

func TestCircles(t *testing.T) {
	for _, c := range []struct {
		name string
		deps []string
		want [][]int // the circles
	}{
		{"none", []string{"none", "Task 1", "Task 2", "all"}, nil},
		{"two", []string{"Task 2", "Task 1", "Task 1"}, [][]int{{1, 2}}},
		{"three, and two", []string{"Task 3", "Task 1", "Task 2", "Task 5", "Task 4, Task 1"}, [][]int{{1, 2, 3}, {4, 5}}},
		{"through all", []string{"none", "Task 4", "none", "all"}, [][]int{{2, 4}}},
		{"all of all", []string{"Task 4", "all", "all", "all"}, [][]int{{1, 2, 3, 4}}},
		{"a task the plan lacks", []string{"Task 9", "Task 1"}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			of := circlesOf(Tasks(planOfDeps(c.deps...)))
			n := 0
			for _, circle := range c.want {
				for _, task := range circle {
					n++
					assert.NotZero(t, of[task], "task %d", task)
					assert.Equal(t, of[circle[0]], of[task], "task %d", task)
				}
			}
			assert.Len(t, of, n)
		})
	}
}

// TestCircles_AsAPlainWalk compares with the definition: a dependency closes a
// circle when the task it names leads back.
func TestCircles_AsAPlainWalk(t *testing.T) {
	r := rand.New(rand.NewPCG(21, 281))
	for range 200 {
		deps := make([]string, 2+r.IntN(9))
		for i := range deps {
			switch r.IntN(4) {
			case 0:
				deps[i] = "none"
			case 1:
				deps[i] = "all"
			default:
				deps[i] = fmt.Sprintf("Tasks %d and %d", 1+r.IntN(len(deps)), 1+r.IntN(len(deps)))
			}
		}
		tasks := Tasks(planOfDeps(deps...))
		on := map[int][]int{}
		for _, task := range tasks {
			on[task.N] = task.DependsOn
		}
		var leads func(from, to int, seen map[int]bool) bool
		leads = func(from, to int, seen map[int]bool) bool {
			if from == to {
				return true
			}
			if seen[from] {
				return false
			}
			seen[from] = true
			for _, n := range on[from] {
				if leads(n, to, seen) {
					return true
				}
			}
			return false
		}
		of := circlesOf(tasks)
		for _, task := range tasks {
			for _, n := range task.DependsOn {
				require.Equal(t, leads(n, task.N, map[int]bool{}), of[n] != 0 && of[n] == of[task.N], "%d on %d in %q", task.N, n, deps)
			}
		}
	}
}

// TestTasks_AllGrowsWithThePlan: a plan twice as long, every task of it on all
// the others before, costs about twice as much, not four times.
func TestTasks_AllGrowsWithThePlan(t *testing.T) {
	cost := func(n int) (steps, numbers int) {
		deps := make([]string, n)
		for i := range deps {
			deps[i] = "all tasks"
		}
		text := planOfDeps(deps...)
		tasks := Tasks(text)
		require.Len(t, tasks[n-1].DependsOn, n-1)
		_, steps = circles(circleNodes(tasks))
		return steps, sharedInts(tasks)
	}
	steps, numbers := cost(1000)
	twiceSteps, twiceNumbers := cost(2000)
	assert.Less(t, twiceSteps, 3*steps)
	assert.Less(t, twiceNumbers, 3*numbers)
}

// sharedInts counts the places in memory that the lists of tasks take.
func sharedInts(tasks []Task) int {
	places := map[*int]bool{}
	for _, t := range tasks {
		for i := range t.DependsOn {
			places[&t.DependsOn[i]] = true
		}
	}
	return len(places)
}

func TestTasks_All(t *testing.T) {
	got := Tasks(planOfDeps("all", "all", "Tasks 1 and 2", "all previous tasks"))
	assert.Nil(t, got[0].DependsOn)
	assert.Equal(t, []int{1}, got[1].DependsOn)
	assert.Equal(t, []int{1, 2, 3}, got[3].DependsOn)
	assert.Equal(t, []bool{true, true, false, true}, []bool{got[0].All, got[1].All, got[2].All, got[3].All})
	// A caller that adds to one list changes no other.
	_ = append(got[1].DependsOn, 99)
	assert.Equal(t, []int{1, 2, 3}, got[3].DependsOn)
}

func TestTasks_Unread(t *testing.T) {
	for text, want := range map[string]string{
		"none": "", "None.": "", "none (first)": "", "nothing": "", "n/a": "", "—": "", "-": "", "": "", "no other task": "",
		"all": "", "Task 1": "", "Tasks 1 and 3": "", "Task 2": "", // itself
		"the storage part":  "the storage part",
		"task 1":            "task 1",
		"after Task 1":      "after Task 1",
		"all but Task 3":    "all but Task 3",
		"Tasks 1–9999":      "Tasks 1–9999",
		"nonetheless early": "nonetheless early",
		"No dependencies.":  "", "no tasks (first)": "", "no": "", "nothing. **Blocks:** Task 3": "", "None — it runs alone": "", "none · **Spec:** 3": "",
		"No deploy until Task 3 is done": "No deploy until Task 3 is done",
		"no-op until Task 3 is done":     "no-op until Task 3 is done",
		"none until Task 3 is done":      "none until Task 3 is done",
		"nothing but Task 3":             "nothing but Task 3",
	} {
		assert.Equal(t, want, Tasks(planOfDeps("none", text))[1].Unread, "%q", text)
	}
}
