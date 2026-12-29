package plantask

import "slices"

// Circles finds the tasks that wait for each other: two tasks of one circle
// have the same number above 0 there, a task of no circle has none. So a
// dependency closes a circle when both its ends have the same number.
func Circles(tasks []Task) map[int]int {
	of, _ := circles(tasks)
	return of
}

// circles is Tarjan's search for strongly connected components, with no
// recursion. A task that depends on all the tasks before it has one edge, to a
// node that stands for them, so the work grows with the length of the plan and
// not with its square. steps counts the nodes and edges looked at.
func circles(tasks []Task) (of map[int]int, steps int) {
	sorted := slices.Clone(tasks)
	slices.SortFunc(sorted, func(a, b Task) int { return a.N - b.N })
	m := len(sorted)
	at := make(map[int]int, m) // a task's place in sorted, which is its node
	for i, t := range sorted {
		at[t.N] = i
	}
	// Node m+i is the tasks 0..i together: it leads to task i and to node m+i-1.
	const none = -1
	edge := func(v, i int) (to int, more bool) {
		switch {
		case v >= m && i == 0:
			return v - m, true
		case v > m && i == 1:
			return v - 1, true
		case v >= m:
			return none, false
		case sorted[v].All:
			if i > 0 || v == 0 {
				return none, false
			}
			return m + v - 1, true
		case i >= len(sorted[v].DependsOn):
			return none, false
		}
		if to, ok := at[sorted[v].DependsOn[i]]; ok {
			return to, true
		}
		return none, true // names a task the plan does not have
	}

	of = map[int]int{}
	order := make([]int, 2*m) // 0: not seen yet
	low := make([]int, 2*m)
	next := make([]int, 2*m) // the edge to look at next
	open := make([]bool, 2*m)
	var walk, stack []int
	seen, found := 0, 0
	enter := func(v int) {
		seen++
		steps++
		order[v], low[v], open[v] = seen, seen, true
		walk, stack = append(walk, v), append(stack, v)
	}
	for start := range m {
		if order[start] != 0 {
			continue
		}
		enter(start)
		for len(walk) > 0 {
			v := walk[len(walk)-1]
			if to, more := edge(v, next[v]); more {
				next[v]++
				steps++
				switch {
				case to == none:
				case order[to] == 0:
					enter(to)
				case open[to]:
					low[v] = min(low[v], order[to])
				}
				continue
			}
			walk = walk[:len(walk)-1]
			if len(walk) > 0 {
				up := walk[len(walk)-1]
				low[up] = min(low[up], low[v])
			}
			if low[v] != order[v] {
				continue
			}
			var members []int
			for open[v] { // down to v
				n := stack[len(stack)-1]
				stack, open[n] = stack[:len(stack)-1], false
				steps++
				if n < m {
					members = append(members, sorted[n].N)
				}
			}
			if len(members) > 1 {
				found++
				for _, n := range members {
					of[n] = found
				}
			}
		}
	}
	return of, steps
}
