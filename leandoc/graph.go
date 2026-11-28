package main

import (
	"slices"
	"sort"
)

type graphQuery struct {
	root       string
	open       map[string]bool // nodes whose links are drawn
	pinned     map[string]bool // nodes drawn whatever their kind
	statements bool            // draw statement references too
	all        bool            // draw every kind of declaration
}

// draws keeps to proofs, theorems, and
// axioms unless asked for more: the
// definitions and instances a proof term
// mentions outnumber them and say little
// about the argument.
func (q *graphQuery) draws(l link) bool {
	if q.pinned[l.Key] {
		return true
	}
	if !l.Proof && !(q.statements && l.Statement) {
		return false
	}
	return q.all || !l.Known || l.Kind == "theorem" || l.Kind == "axiom"
}

type unreachedError struct {
	root, key string
}

func (e *unreachedError) Error() string {
	return e.root + " does not reach " + e.key
}

// reveal opens a shortest path from the root to each target. The path keeps to
// links q draws if one does; failing that, what q would not draw is pinned.
func (q *graphQuery) reveal(targets []string, links func(key string) ([]link, error)) error {
	for _, t := range targets {
		if t == q.root {
			continue
		}
		path, err := q.pathTo(t, links, q.draws)
		if path == nil && err == nil {
			path, err = q.pathTo(t, links, func(link) bool { return true })
		}
		if err != nil {
			return err
		}
		if path == nil {
			return &unreachedError{q.root, t}
		}
		for _, s := range path {
			if !q.draws(s.link) {
				q.pinned[s.Key] = true
			}
			q.open[s.from] = true
		}
	}
	return nil
}

type step struct {
	from string
	link
}

// pathTo returns a shortest path from the root to target, or nil. All but its
// last link are ones follow accepts.
func (q *graphQuery) pathTo(target string, links func(key string) ([]link, error), follow func(link) bool) ([]step, error) {
	via := map[string]*step{q.root: nil}
	for queue := []string{q.root}; len(queue) > 0; queue = queue[1:] {
		from := queue[0]
		ls, err := links(from)
		if err != nil {
			return nil, err
		}
		for _, l := range ls {
			if _, seen := via[l.Key]; seen || l.Key != target && !follow(l) {
				continue
			}
			via[l.Key] = &step{from, l}
			if l.Key == target {
				var path []step
				for s := via[target]; s != nil; s = via[s.from] {
					path = append(path, *s)
				}
				slices.Reverse(path)
				return path, nil
			}
			if l.Known {
				queue = append(queue, l.Key)
			}
		}
	}
	return nil, nil
}

type graphNode struct {
	node
	Open  bool    `json:"open"`
	More  bool    `json:"more"`            // has links to draw when open
	Layer int     `json:"layer"`           // column, counted from the root
	Row   float64 `json:"row"`             // position down the column
	Cycle int     `json:"cycle,omitempty"` // numbered from 1; its members reach each other
}

type graphEdge struct {
	From      string `json:"from"`
	To        string `json:"to"`
	Proof     bool   `json:"proof"`
	Statement bool   `json:"statement"`
}

type graph struct {
	Nodes []graphNode `json:"nodes"`
	Edges []graphEdge `json:"edges"`
}

func buildGraph(q *graphQuery, root node, links func(key string) ([]link, error)) (*graph, error) {
	g := &graph{Nodes: []graphNode{{node: root}}, Edges: []graphEdge{}}
	at := map[string]int{root.Key: 0}
	var out [][]int // out[i] lists the nodes node i refers to
	for i := 0; i < len(g.Nodes); i++ {
		out = append(out, nil)
		n := g.Nodes[i]
		if !n.Known {
			continue
		}
		ls, err := links(n.Key)
		if err != nil {
			return nil, err
		}
		open := q.open[n.Key]
		for _, l := range ls {
			if l.Key == n.Key || !q.draws(l) {
				continue
			}
			g.Nodes[i].More = true
			if !open {
				break
			}
			j, ok := at[l.Key]
			if !ok {
				j = len(g.Nodes)
				at[l.Key] = j
				g.Nodes = append(g.Nodes, graphNode{node: l.node})
			}
			out[i] = append(out[i], j)
			g.Edges = append(g.Edges, graphEdge{
				From: n.Key, To: l.Key, Proof: l.Proof,
				// Unless asked for, a statement reference is drawn
				// only where it is all that joins the two.
				Statement: l.Statement && (q.statements || !l.Proof),
			})
		}
		g.Nodes[i].Open = open && g.Nodes[i].More
	}
	place(g, out)
	return g, nil
}

func place(g *graph, out [][]int) {
	comp, members := components(out)
	in := make([][]int, len(out))
	for i, js := range out {
		for _, j := range js {
			in[j] = append(in[j], i)
		}
	}

	// A component goes one layer past
	// the deepest that refers to it.
	// components numbers it after all
	// those it refers to.
	layer := make([]int, len(members))
	for c := len(members) - 1; c >= 0; c-- {
		for _, i := range members[c] {
			for _, j := range out[i] {
				if comp[j] != c {
					layer[comp[j]] = max(layer[comp[j]], layer[c]+1)
				}
			}
		}
	}
	var layers [][]int // components by layer, in order of discovery
	cycles := 0
	seen := make([]bool, len(members))
	for i := range g.Nodes {
		c := comp[i]
		if seen[c] {
			continue
		}
		seen[c] = true
		for len(layers) <= layer[c] {
			layers = append(layers, nil)
		}
		layers[layer[c]] = append(layers[layer[c]], c)
		if len(members[c]) > 1 {
			cycles++
			for _, m := range members[c] {
				g.Nodes[m].Cycle = cycles
			}
		}
		for _, m := range members[c] {
			g.Nodes[m].Layer = layer[c]
		}
	}

	// Down a layer, a component sits level
	// with the mean of what refers to it,
	// moved down to clear its neighbors.
	// Components that want the same place
	// share it evenly.
	for _, cs := range layers {
		want := make(map[int]float64, len(cs))
		for _, c := range cs {
			var sum float64
			var n int
			for _, m := range members[c] {
				for _, p := range in[m] {
					if comp[p] != c {
						sum += g.Nodes[p].Row
						n++
					}
				}
			}
			if n > 0 {
				want[c] = sum / float64(n)
			}
		}
		sort.SliceStable(cs, func(i, j int) bool { return want[cs[i]] < want[cs[j]] })
		var next float64
		for i := 0; i < len(cs); {
			j, size := i, 0
			for ; j < len(cs) && want[cs[j]] == want[cs[i]]; j++ {
				size += len(members[cs[j]])
			}
			row := want[cs[i]] - float64(size-1)/2
			if i > 0 {
				row = max(row, next)
			}
			for ; i < j; i++ {
				for _, m := range members[cs[i]] {
					g.Nodes[m].Row = row
					row++
				}
			}
			next = row
		}
	}
}

// components finds the strongly connected components of the
// graph whose node i has edges to out[i]. A component is
// numbered after every other component it has an edge to.
func components(out [][]int) (comp []int, members [][]int) {
	const unseen = -1
	comp = make([]int, len(out))
	index := make([]int, len(out))
	low := make([]int, len(out))
	for i := range out {
		comp[i], index[i] = unseen, unseen
	}
	var stack []int
	next := 0
	var visit func(i int)
	visit = func(i int) {
		index[i], low[i] = next, next
		next++
		stack = append(stack, i)
		for _, j := range out[i] {
			switch {
			case index[j] == unseen:
				visit(j)
				low[i] = min(low[i], low[j])
			case comp[j] == unseen: // still on the stack
				low[i] = min(low[i], index[j])
			}
		}
		if low[i] != index[i] {
			return
		}
		var ms []int
		for {
			j := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			comp[j] = len(members)
			ms = append(ms, j)
			if j == i {
				break
			}
		}
		slices.Sort(ms)
		members = append(members, ms)
	}
	for i := range out {
		if index[i] == unseen {
			visit(i)
		}
	}
	return comp, members
}
