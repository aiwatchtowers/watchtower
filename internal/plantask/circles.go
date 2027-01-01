package plantask

// Node is a task as Circles reads it: it waits for the tasks On and Before. A
// task that depends on all the ones before it has them in Before, a part of one
// list, from its start, that such tasks share: the list is looked at once.
type Node struct {
	ID         int64
	On, Before []int64
}

// Circles finds the tasks that wait for each other, by ID: two tasks of one
// circle have the same number above 0 there, a task of no circle has none. So a
// dependency closes a circle when both its ends have the same number. An ID
// that no node has waits for nothing.
func Circles(nodes []Node) map[int64]int {
	of, _ := circles(nodes)
	return of
}

// circles is Tarjan's search for strongly connected components, with no
// recursion. A list of Before has a vertex for each start of it, so a task that
// waits for one has one edge, and the work grows with the length of the plan
// and not with its square. steps counts the vertices and edges looked at.
func circles(nodes []Node) (of map[int64]int, steps int) {
	m := len(nodes)
	at := make(map[int64]int, m) // a node's vertex
	longest := map[*int64][]int64{}
	for i, n := range nodes {
		at[n.ID] = i
		if len(n.Before) > 0 && len(n.Before) > len(longest[&n.Before[0]]) {
			longest[&n.Before[0]] = n.Before
		}
	}
	// Vertex m+i is link i of the lists laid end to end: it leads to the task
	// there and, unless it is the first of its list, to the link before it.
	type link struct {
		id    int64
		first bool
	}
	var links []link
	base := make(map[*int64]int, len(longest)) // the vertex of a list's first link
	for list, ids := range longest {
		base[list] = m + len(links)
		for i, id := range ids {
			links = append(links, link{id, i == 0})
		}
	}
	const none = -1
	vertex := func(id int64) int {
		if v, ok := at[id]; ok {
			return v
		}
		return none
	}
	edge := func(v, i int) (to int, more bool) {
		if v >= m {
			l := links[v-m]
			switch {
			case i == 0:
				return vertex(l.id), true
			case i == 1 && !l.first:
				return v - 1, true
			}
			return none, false
		}
		n := nodes[v]
		switch {
		case i < len(n.On):
			return vertex(n.On[i]), true
		case i == len(n.On) && len(n.Before) > 0:
			return base[&n.Before[0]] + len(n.Before) - 1, true
		}
		return none, false
	}

	of = map[int64]int{}
	all := m + len(links)
	order := make([]int, all) // 0: not seen yet
	low := make([]int, all)
	next := make([]int, all) // the edge to look at next
	open := make([]bool, all)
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
			var members []int64
			for open[v] { // down to v
				n := stack[len(stack)-1]
				stack, open[n] = stack[:len(stack)-1], false
				steps++
				if n < m {
					members = append(members, nodes[n].ID)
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
