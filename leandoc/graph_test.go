package main

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func testLinks(lines ...string) func(string) ([]link, error) {
	links := make(map[string][]link)
	for _, line := range lines {
		from, to, _ := strings.Cut(line, ":")
		for _, f := range strings.Fields(to) {
			name := strings.TrimRight(f, "~*")
			kind := "def"
			if strings.ToUpper(name) == name {
				kind = "theorem"
			}
			links[from] = append(links[from], link{
				node:  node{Key: name, Name: name, Kind: kind, Known: true},
				Proof: !strings.HasSuffix(f, "~"),
				Type:  f != name,
			})
		}
	}
	return func(key string) ([]link, error) { return links[key], nil }
}

func testGraph(t *testing.T, q *graphQuery, links func(string) ([]link, error)) *graph {
	t.Helper()
	g, err := buildGraph(q, node{Key: q.root, Name: q.root, Kind: "theorem", Known: true}, links)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func shape(g *graph) string {
	var parts []string
	for _, n := range g.Nodes {
		s := n.Name + "@" + string(rune('0'+n.Layer))
		switch {
		case n.Open:
			s += "-"
		case n.More:
			s += "+"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " ")
}

func edgesOf(g *graph) string {
	var parts []string
	for _, e := range g.Edges {
		s := e.From + ">" + e.To
		switch {
		case e.Proof && e.Type:
			s += "*"
		case e.Type:
			s += "~"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " ")
}

func TestGraph(t *testing.T) {
	links := testLinks("A: B C d E~ F*", "B: D", "C: D B", "D: G", "d: G")
	tests := []struct {
		name  string
		q     graphQuery
		nodes string
		edges string
	}{
		{"Closed", graphQuery{}, "A@0+", ""},
		{"Open", graphQuery{open: set([]string{"A"})},
			"A@0- B@1+ C@1+ F@1", "A>B A>C A>F"},
		{"Shared", graphQuery{open: set([]string{"A", "B", "C"})},
			"A@0- B@2- C@1- F@1 D@3+", "A>B A>C A>F B>D C>D C>B"},
		{"Collapsed", graphQuery{open: set([]string{"B", "C"})}, "A@0+", ""},
		{"Statements", graphQuery{open: set([]string{"A"}), statements: true},
			"A@0- B@1+ C@1+ E@1 F@1", "A>B A>C A>E~ A>F*"},
		{"AllKinds", graphQuery{open: set([]string{"A"}), all: true},
			"A@0- B@1+ C@1+ d@1+ F@1", "A>B A>C A>d A>F"},
		{"Pinned", graphQuery{open: set([]string{"A"}), pinned: set([]string{"d", "E"})},
			"A@0- B@1+ C@1+ d@1+ E@1 F@1", "A>B A>C A>d A>E~ A>F"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.q.root = "A"
			g := testGraph(t, &tt.q, links)
			if got, want := shape(g), tt.nodes; got != want {
				t.Errorf("nodes = %s, want %s", got, want)
			}
			if got, want := edgesOf(g), tt.edges; got != want {
				t.Errorf("edges = %s, want %s", got, want)
			}
		})
	}
}

func TestReveal(t *testing.T) {
	links := testLinks("A: B C d E~ F*", "B: D", "C: D B", "D: G", "d: G h", "h: K")
	tests := []struct {
		name   string
		reveal []string
		nodes  string
		pinned string
	}{
		{"Root", []string{"A"}, "A@0+", ""},
		{"Drawn", []string{"G"}, "A@0- B@1- C@1+ F@1 D@2- G@3", ""},
		{"Statement", []string{"E"}, "A@0- B@1+ C@1+ E@1 F@1", "E"},
		{"Hidden", []string{"h"}, "A@0- B@1+ C@1+ d@1- F@1 G@2 h@2+", "d h"},
		{"Several", []string{"D", "h"}, "A@0- B@1- C@1+ d@1- F@1 D@2+ G@2 h@2+", "d h"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q := &graphQuery{root: "A", open: set(nil), pinned: set(nil)}
			if err := q.reveal(tt.reveal, links); err != nil {
				t.Fatal(err)
			}
			if got, want := shape(testGraph(t, q, links)), tt.nodes; got != want {
				t.Errorf("nodes = %s, want %s", got, want)
			}
			if got, want := strings.Join(keys(q.pinned), " "), tt.pinned; got != want {
				t.Errorf("pinned = %s, want %s", got, want)
			}
		})
	}

	q := &graphQuery{root: "A", open: set(nil), pinned: set(nil)}
	var lost *unreachedError
	if err := q.reveal([]string{"Z"}, links); !errors.As(err, &lost) || lost.key != "Z" {
		t.Errorf("reveal Z: %v, want it unreached", err)
	}
}

func TestGraphCycle(t *testing.T) {
	links := testLinks("A: B X", "B: C", "C: D", "D: B E")
	g := testGraph(t, &graphQuery{root: "A", open: set([]string{"A", "B", "C", "D"})}, links)

	if got, want := edgesOf(g), "A>B A>X B>C C>D D>B D>E"; got != want {
		t.Errorf("edges = %s, want %s", got, want)
	}
	if got, want := shape(g), "A@0- B@1- X@1 C@1- D@1- E@2"; got != want {
		t.Errorf("nodes = %s, want %s", got, want)
	}
	var cycle []string
	for _, n := range g.Nodes {
		switch {
		case n.Cycle == 1:
			cycle = append(cycle, n.Name)
		case n.Cycle != 0:
			t.Errorf("%s is in cycle %d, want only one cycle", n.Name, n.Cycle)
		}
	}
	if got, want := cycle, []string{"B", "C", "D"}; !slices.Equal(got, want) {
		t.Errorf("cycle = %v, want %v", got, want)
	}
}

func TestGraphRows(t *testing.T) {
	links := testLinks("A: B C D", "B: E", "C: F G", "D: C")
	g := testGraph(t, &graphQuery{root: "A", open: set([]string{"A", "B", "C", "D"})}, links)

	row := make(map[string]float64)
	taken := make(map[[2]float64]string)
	for _, n := range g.Nodes {
		row[n.Name] = n.Row
		at := [2]float64{float64(n.Layer), n.Row}
		if other, ok := taken[at]; ok {
			t.Errorf("%s and %s share layer %d, row %v", other, n.Name, n.Layer, n.Row)
		}
		taken[at] = n.Name
	}
	if got, want := row["E"], row["B"]; got != want {
		t.Errorf("row of E = %v, want %v, level with B", got, want)
	}
	if row["B"] >= row["D"] {
		t.Errorf("row of B = %v, want above D at %v", row["B"], row["D"])
	}

	links = testLinks("A: B X Y", "B: C", "C: B")
	g = testGraph(t, &graphQuery{root: "A", open: set([]string{"A", "B", "C"})}, links)
	for _, n := range g.Nodes {
		row[n.Name] = n.Row
	}
	if d := row["C"] - row["B"]; d != 1 && d != -1 {
		t.Errorf("rows of B and C = %v and %v, want them adjacent", row["B"], row["C"])
	}
}

func TestComponents(t *testing.T) {
	// 0 → 1 ⇄ 2 → 3, and 4 alone.
	comp, members := components([][]int{{1}, {2}, {1, 3}, nil, nil})
	if got, want := len(members), 4; got != want {
		t.Fatalf("components = %d, want %d: %v", got, want, members)
	}
	if comp[1] != comp[2] || !slices.Equal(members[comp[1]], []int{1, 2}) {
		t.Errorf("comp = %v, members = %v: want 1 and 2 together", comp, members)
	}
	if !(comp[3] < comp[1] && comp[1] < comp[0]) {
		t.Errorf("comp = %v, want 3 before {1,2} before 0", comp)
	}
}

// A script may declare a function twice, and the second is the one
// every caller gets: view.js had a place that laid the graph out and
// a place that wrote where a declaration is, and drew nothing.
func TestViewScriptDeclaresEachFunctionOnce(t *testing.T) {
	seen := make(map[string]bool)
	for _, m := range regexp.MustCompile(`(?m)^(?:async )?function (\w+)\(`).FindAllStringSubmatch(viewScript, -1) {
		if seen[m[1]] {
			t.Errorf("view.js declares function %s more than once", m[1])
		}
		seen[m[1]] = true
	}
	if len(seen) < 20 {
		t.Errorf("found %d functions in view.js, want all of them", len(seen))
	}
}
