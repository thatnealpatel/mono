package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"patel.codes/indexing"
)

func fixture(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("builds a Lean project")
	}
	pin, err := os.ReadFile("testdata/proj/lean-toolchain")
	if err != nil {
		t.Fatal(err)
	}
	_, version, _ := strings.Cut(strings.TrimSpace(string(pin)), ":")
	// Lake would download a missing toolchain.
	list, err := exec.Command("elan", "toolchain", "list").Output()
	if err != nil || !strings.Contains(string(list), version) {
		t.Skipf("Lean %s is not installed", version)
	}

	root := realTempDir(t)
	if err := os.CopyFS(root, os.DirFS("testdata/proj")); err != nil {
		t.Fatal(err)
	}
	lakeBuild(t, root)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(realTempDir(t), "cache"))
	return root
}

// realTempDir resolves symlinks so that
// paths compare equal with the ones
// lake reports.
func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func lakeBuild(t *testing.T, root string) {
	t.Helper()
	cmd := exec.Command("lake", "build")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("lake build: %v\n%s", err, out)
	}
}

func openFixture(t *testing.T, root string, toolchain ...string) *catalog {
	t.Helper()
	cache, err := cacheDir()
	if err != nil {
		t.Fatal(err)
	}
	env, err := readLakeEnv(t.Context(), root, cache)
	if err != nil {
		t.Fatal(err)
	}
	all, err := corpora(root, env, false)
	if err != nil {
		t.Fatal(err)
	}
	cat := &catalog{root: root, env: env}
	t.Cleanup(cat.Close)
	for _, c := range all {
		switch c.kind {
		case "packages":
			continue
		case "toolchain":
			// Indexing all of it takes minutes.
			c.mods = slices.DeleteFunc(c.mods, func(m module) bool {
				return !slices.Contains(toolchain, m.name)
			})
		}
		if len(c.mods) == 0 {
			continue
		}
		ix, err := cat.openCorpus(t.Context(), cache, c, io.Discard)
		if err != nil {
			t.Fatalf("%s: %v", c.kind, err)
		}
		cat.indexes = append(cat.indexes, ix)
		if c.kind == "project" {
			cat.project = ix
		}
	}
	return cat
}

func envelope(t *testing.T, write func(w io.Writer) error) indexing.Envelope {
	t.Helper()
	var buf bytes.Buffer
	if err := write(&buf); err != nil {
		t.Fatal(err)
	}
	var env indexing.Envelope
	if err := json.Unmarshal(buf.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, buf.String())
	}
	if !strings.Contains(buf.String(), `"matches":[`) {
		t.Errorf("matches must always be an array: %s", buf.String())
	}
	return env
}

func query(t *testing.T, cat *catalog, q string) indexing.Envelope {
	t.Helper()
	return envelope(t, func(w io.Writer) error { return writeQuery(w, cat, q) })
}

func lookup(t *testing.T, cat *catalog, name string) indexing.Envelope {
	t.Helper()
	return envelope(t, func(w io.Writer) error { return writeDecl(w, cat, name) })
}

func exact(t *testing.T, cat *catalog, name string) indexing.Match {
	t.Helper()
	env := lookup(t, cat, name)
	if env.Mode != "exact" || len(env.Matches) != 1 {
		t.Fatalf("lookup %s: env = %+v, want one exact match", name, env)
	}
	return env.Matches[0]
}

func TestRefs(t *testing.T) {
	cat := openFixture(t, fixture(t))
	const (
		helper = "_private.Demo.Basic.0.Demo.helper"
		aux    = "_private.Demo.Sealed.0.Demo.sealed_aux"
	)
	tests := []struct {
		dir, symbol, want string
	}{
		{"from", "Demo.sealed_eq", `{"mode":"refs","key":"Demo.sealed_eq","proof":["` + aux + `"],"type":["Demo.sealed","Eq","Nat","OfNat.ofNat","instOfNatNat"]}`},
		{"from", "Demo.postulate", `{"mode":"refs","key":"Demo.postulate","proof":[],"type":["Demo.first","Eq","Nat","OfNat.ofNat","instOfNatNat"]}`},
		{"from", "Demo.absent", `{"mode":"miss","candidates":[]}`},
		{"from", "second", `{"mode":"miss","candidates":["Demo.second"]}`},
		{"to", helper, `{"mode":"refs","key":"` + helper + `","proof":["Demo.uses_helper"],"type":[]}`},
		// A private declaration is found by its name too.
		{"to", "Demo.helper", `{"mode":"refs","key":"` + helper + `","proof":["Demo.uses_helper"],"type":[]}`},
		{"to", "Demo.sealed", `{"mode":"refs","key":"Demo.sealed","proof":["Demo.sealed_twice","` + aux + `"],` +
			`"type":["Demo.sealed_eq","Demo.sealed_twice","` + aux + `"]}`},
		// Nothing refers to it, which is not a miss.
		{"to", "Demo.uses_helper", `{"mode":"refs","key":"Demo.uses_helper","proof":[],"type":[]}`},
		{"to", "Demo.absent", `{"mode":"miss","candidates":[]}`},
	}
	for _, tt := range tests {
		var buf bytes.Buffer
		if err := writeRefs(&buf, cat, tt.dir, tt.symbol); err != nil {
			t.Fatal(err)
		}
		if got, want := strings.TrimSpace(buf.String()), tt.want; got != want {
			t.Errorf("refs %s %s = %s, want %s", tt.dir, tt.symbol, got, want)
		}
	}
}

func TestLookup(t *testing.T) {
	cat := openFixture(t, fixture(t), "Init.Prelude", "Init.Data.Nat.Basic")
	const basic = "Src/Demo/Basic.lean"

	tests := []struct {
		name string
		want indexing.Match
	}{
		{"AfterSection", indexing.Match{
			Name: "Demo.second",
			Kind: "def", Signature: "Demo.second : Nat",
			File: basic, Line: 12, EndLine: 12,
			Body: "def second : Nat := first + 1",
		}},
		{"BeforeCommand", indexing.Match{
			Name: "Demo.exampleFlag",
			Kind: "def", Signature: "Demo.exampleFlag : Bool",
			File: basic, Line: 14, EndLine: 14,
			Body: "def exampleFlag := false",
		}},
		{"Attribute", indexing.Match{
			Name: "Demo.second_eq",
			Kind: "theorem", Signature: "Demo.second_eq : Demo.second = 2",
			File: basic, Line: 17, EndLine: 17,
			Body: "@[simp] theorem second_eq : second = 2 := rfl",
		}},
		{"AnonymousInstance", indexing.Match{
			Name: "Demo.instInhabitedFinOfNatNat_demo",
			Kind: "instance", Signature: "Demo.instInhabitedFinOfNatNat_demo : Inhabited (Fin 3)",
			File: basic, Line: 19, EndLine: 19,
			Body: "instance : Inhabited (Fin 3) := ⟨0⟩",
		}},
		{"EquationClauses", indexing.Match{
			Name: "Demo.zero_add'",
			Kind: "theorem", Signature: "Demo.zero_add' (n : Nat) : 0 + n = n",
			Docstring: "Addition with zero on the left, by cases.",
			File:      basic, Line: 21, EndLine: 24,
			Body: "/-- Addition with zero on the left, by cases. -/\n" +
				"theorem zero_add' : ∀ n : Nat, 0 + n = n\n" +
				"  | 0 => rfl\n" +
				"  | n + 1 => congrArg Nat.succ (zero_add' n)",
		}},
		{"Private", indexing.Match{
			Name: "Demo.helper",
			Kind: "theorem", Signature: "Demo.helper (n : Nat) : n + 0 = n",
			Key:  "_private.Demo.Basic.0.Demo.helper",
			File: basic, Line: 26, EndLine: 26,
			Body: "private theorem helper (n : Nat) : n + 0 = n := rfl",
		}},
		{"Axiom", indexing.Match{
			Name: "Demo.postulate",
			Kind: "axiom", Signature: "Demo.postulate : Demo.first = 1",
			File: basic, Line: 31, EndLine: 31,
			Body: "axiom postulate : first = 1",
		}},
		{"OtherModule", indexing.Match{
			Name: "Demo.sealed_twice",
			Kind: "theorem", Signature: "Demo.sealed_twice : Demo.sealed + Demo.sealed = 14",
			Docstring: "Uses a theorem from another module.",
			File:      "Src/Demo/Use.lean", Line: 7, EndLine: 9,
			Body: "/-- Uses a theorem from another module. -/\n" +
				"public theorem sealed_twice : sealed + sealed = 14 := by\n" +
				"  rw [sealed_eq]",
		}},
		// Unfold.lean, Twin.lean, and Twin2.lean each made it,
		// from the definition in Basic.lean.
		{"GeneratedInOtherModule", indexing.Match{
			Name: "Demo.second.eq_def",
			Kind: "theorem", Signature: "Demo.second.eq_def : Demo.second = Demo.first + 1",
			File: basic, Line: 12, EndLine: 12,
			Body: "def second : Nat := first + 1",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, want := exact(t, cat, tt.want.Name), tt.want; got != want {
				t.Errorf("lookup %s = %+v, want %+v", want.Name, got, want)
			}
		})
	}

	t.Run("SameNameInTwoModules", func(t *testing.T) {
		env := lookup(t, cat, "Demo.twin")
		var files []string
		for _, m := range env.Matches {
			files = append(files, m.File)
		}
		slices.Sort(files)
		if want := []string{"Src/Demo/Twin.lean", "Src/Demo/Twin2.lean"}; !slices.Equal(files, want) {
			t.Errorf("files of Demo.twin = %v, want %v", files, want)
		}
	})

	t.Run("ByKey", func(t *testing.T) {
		if got, want := exact(t, cat, "_private.Demo.Basic.0.Demo.helper").Name, "Demo.helper"; got != want {
			t.Errorf("name = %q, want %q", got, want)
		}
	})

	t.Run("Miss", func(t *testing.T) {
		env := lookup(t, cat, "second")
		if got, want := env.Mode, "miss"; got != want {
			t.Errorf("mode = %q, want %q", got, want)
		}
		if got, want := env.Candidates, []string{"Demo.second"}; !slices.Equal(got, want) {
			t.Errorf("candidates = %v, want %v", got, want)
		}
	})

	t.Run("Toolchain", func(t *testing.T) {
		if got := exact(t, cat, "Nat"); got.Kind != "inductive" || !strings.HasSuffix(got.File, "src/lean/Init/Prelude.lean") {
			t.Errorf("Nat = %+v, want the inductive type in Init/Prelude.lean", got)
		}
		m := exact(t, cat, "Nat.add_comm")
		if got, want := m.Signature, "Nat.add_comm (n m : Nat) : n + m = m + n"; got != want {
			t.Errorf("signature = %q, want %q", got, want)
		}
		if !strings.HasPrefix(m.Body, "protected theorem add_comm") || !strings.Contains(m.Body, "\n  | ") {
			t.Errorf("body = %q, want the theorem with its equation clauses", m.Body)
		}
	})
}

func TestSearch(t *testing.T) {
	cat := openFixture(t, fixture(t))

	env := query(t, cat, "theorem from another module")
	if env.Mode != "search" || len(env.Matches) == 0 {
		t.Fatalf("env = %+v, want search matches", env)
	}
	if m := env.Matches[0]; m.Name != "Demo.sealed_twice" || m.Score != 0 || m.Body != "" {
		t.Errorf("first match = %+v, want Demo.sealed_twice without score or body", m)
	}
}

// The project is a few declarations beside those of the
// toolchain, and most of them have "Demo" in their name, so the word
// counts for little in the project's own index. Ranked with the
// toolchain, where it is rare, they lead.
func TestQueryRanksIndexesTogether(t *testing.T) {
	cat := openFixture(t, fixture(t), "Init.Prelude", "Init.Data.Nat.Basic")

	project := func(m indexing.Match) bool { return strings.HasPrefix(m.File, "Src/") }
	all := query(t, cat, "demo add zero")
	if !slices.ContainsFunc(all.Matches, func(m indexing.Match) bool { return !project(m) }) {
		t.Fatalf("query has %d matches, and none of the toolchain", len(all.Matches))
	}
	if top := all.Matches[0]; !project(top) || top.Name != "Demo.zero_add'" {
		t.Errorf("top = %s in %s, want Demo.zero_add' of the project", top.Name, top.File)
	}

	// Only the project index is warm for
	// this query. Opening the complete
	// toolchain instead of the fixture
	// subset would require another dump.
	t.Chdir(t.TempDir())
	var stderr bytes.Buffer
	only := envelope(t, func(w io.Writer) error {
		if cli(t.Context(), []string{"-C", cat.root, "query", "-project", "demo add zero"}, w, &stderr) != 0 {
			t.Fatal(stderr.String())
		}
		return nil
	})
	if stderr.Len() != 0 {
		t.Errorf("warm project query: %s", stderr.String())
	}
	if i := slices.IndexFunc(only.Matches, func(m indexing.Match) bool { return !project(m) }); i >= 0 {
		t.Errorf("query -project has %s in %s", only.Matches[i].Name, only.Matches[i].File)
	}
	var want []string
	for _, m := range all.Matches {
		if project(m) {
			want = append(want, cmp.Or(m.Key, m.Name))
		}
	}
	var got []string
	for _, m := range only.Matches {
		got = append(got, cmp.Or(m.Key, m.Name))
	}
	slices.Sort(want)
	slices.Sort(got)
	if len(got) == 0 || !slices.Equal(got, want) {
		t.Errorf("query -project = %v, want the project's matches of query, %v", got, want)
	}

	// The name of a declaration finds it first.
	if top := query(t, cat, "Nat.add_comm").Matches[0]; top.Name != "Nat.add_comm" {
		t.Errorf("top of Nat.add_comm = %s", top.Name)
	}
}

func TestQuerySymbols(t *testing.T) {
	cat := openFixture(t, fixture(t))

	// zero_add' states 0 + n = n.
	for _, q := range []string{"+ =", "zero +"} {
		env := query(t, cat, q)
		if !slices.ContainsFunc(env.Matches, func(m indexing.Match) bool { return m.Name == "Demo.zero_add'" }) {
			t.Errorf("query %s has %d matches and not Demo.zero_add'", q, len(env.Matches))
		}
	}
	if env := query(t, cat, "⟨ ⟩ :="); len(env.Matches) != 0 {
		t.Errorf("query of symbols without words has %d matches, want 0", len(env.Matches))
	}
}

func TestModuleDoc(t *testing.T) {
	cat := openFixture(t, fixture(t))

	want := indexing.Match{
		Name: "Demo.Twin", Kind: "module", Signature: "module Demo.Twin",
		Snippet: "# Twins\n\nSource: `fixture-note-17`, lines 3–9.",
		File:    "Src/Demo/Twin.lean", Line: 3, EndLine: 5,
	}
	env := query(t, cat, "fixture-note-17")
	if len(env.Matches) != 1 || env.Matches[0] != want {
		t.Errorf("query fixture-note-17 = %+v, want only %+v", env.Matches, want)
	}

	want.Snippet = ""
	want.Docstring = "# Twins\n\nSource: `fixture-note-17`, lines 3–9."
	want.Body = "/-! # Twins\n\nSource: `fixture-note-17`, lines 3–9. -/"
	if got := exact(t, cat, "Demo.Twin"); got != want {
		t.Errorf("decl Demo.Twin = %+v, want %+v", got, want)
	}
	// A module with no docstring of its own has no record.
	if env := lookup(t, cat, "Demo.Twin2"); env.Mode != "miss" {
		t.Errorf("decl Demo.Twin2 = %+v, want a miss", env)
	}
}

func TestEdges(t *testing.T) {
	cat := openFixture(t, fixture(t))
	const helper = "_private.Demo.Basic.0.Demo.helper"

	tests := []struct {
		key  string
		kind string
		want []string
	}{
		{"Demo.uses_helper", edgeValue, []string{"Nat", helper}},
		{"Demo.sealed_eq", edgeValue, []string{"_private.Demo.Sealed.0.Demo.sealed_aux"}},
		{"Demo.sealed_eq", edgeType, []string{"Demo.sealed", "Eq", "Nat", "OfNat.ofNat", "instOfNatNat"}},
		{"Demo.first_pos", edgeValue, []string{"Nat.one_pos"}},
		{"Demo.postulate", edgeValue, nil},
		{helper, edgeType, []string{"Eq", "HAdd.hAdd", "Nat", "OfNat.ofNat", "instAddNat", "instHAdd", "instOfNatNat"}},
	}
	for _, tt := range tests {
		edges, err := cat.edges(tt.key)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, e := range edges {
			if e.Kind == tt.kind {
				got = append(got, e.To)
			}
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s edges of %s = %v, want %v", tt.kind, tt.key, got, tt.want)
		}
	}

	for _, name := range []string{"Demo.sealed_twice", "Demo.postulate"} {
		if exact(t, cat, name).Unresolved {
			t.Errorf("%s is unresolved", name)
		}
	}
}

func TestViewPage(t *testing.T) {
	rec := httptest.NewRecorder()
	newViewer(nil).handler().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if got, want := rec.Code, http.StatusOK; got != want {
		t.Errorf("status = %d, want %d: %s", got, want, rec.Body)
	}
}

func TestView(t *testing.T) {
	cat := openFixture(t, fixture(t))
	srv := httptest.NewServer(newViewer(cat).handler())
	defer srv.Close()
	get := func(path string, v any) int {
		t.Helper()
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
				t.Fatalf("%s: %v", path, err)
			}
		}
		return resp.StatusCode
	}
	const helper = "_private.Demo.Basic.0.Demo.helper"

	for _, path := range []string{"/api/decl?key=Demo.nothing", "/api/graph?root=Demo.nothing"} {
		if got, want := get(path, nil), http.StatusNotFound; got != want {
			t.Errorf("%s: status = %d, want %d", path, got, want)
		}
	}
	// An error is JSON too.
	resp, err := http.Get(srv.URL + "/api/graph?root=Demo.nothing")
	if err != nil {
		t.Fatal(err)
	}
	var failed struct{ Error string }
	if err := json.NewDecoder(resp.Body).Decode(&failed); err != nil {
		t.Errorf("error body: %v", err)
	}
	resp.Body.Close()
	if got, want := failed.Error, errNoDecl.Error(); !strings.HasPrefix(got, want) {
		t.Errorf("error = %q, want prefix %q", got, want)
	}
	if got, want := resp.Header.Get("Content-Type"), "application/json"; got != want {
		t.Errorf("Content-Type = %q, want %q", got, want)
	}

	// A miss is the answer decl gives, under 404.
	resp, err = http.Get(srv.URL + "/api/decl?key=second")
	if err != nil {
		t.Fatal(err)
	}
	var miss declAnswer
	if err := json.NewDecoder(resp.Body).Decode(&miss); err != nil {
		t.Errorf("miss body: %v", err)
	}
	resp.Body.Close()
	if miss.Mode != "miss" || !slices.Equal(miss.Candidates, []string{"Demo.second"}) || resp.StatusCode != http.StatusNotFound {
		t.Errorf("decl second = %d %+v, want 404 and a miss with candidate Demo.second", resp.StatusCode, miss)
	}

	for _, tt := range []struct {
		q    string
		want indexing.Match
	}{
		{"helper", indexing.Match{
			Name: "Demo.helper", Key: helper, Kind: "theorem", Signature: "Demo.helper (n : Nat) : n + 0 = n",
			File: "Src/Demo/Basic.lean", Line: 26, EndLine: 26,
		}},
		{"theorem+from+another+module", indexing.Match{
			Name: "Demo.sealed_twice", Kind: "theorem", Signature: "Demo.sealed_twice : Demo.sealed + Demo.sealed = 14",
			Snippet: "Uses a theorem from another module.",
			File:    "Src/Demo/Use.lean", Line: 7, EndLine: 9,
		}},
	} {
		var found indexing.Envelope
		get("/api/search?q="+tt.q, &found)
		if found.Mode != "search" || len(found.Matches) == 0 || found.Matches[0] != tt.want {
			t.Errorf("search %s = %+v, want %+v first", tt.q, found, tt.want)
		}
	}
	var found indexing.Envelope
	get("/api/search?q=demo&limit=2", &found)
	if got, want := len(found.Matches), 2; got != want {
		t.Errorf("search with limit=2: %d matches, want %d", got, want)
	}
	if got, want := get("/api/search?q=demo&limit=all", nil), http.StatusBadRequest; got != want {
		t.Errorf("search with limit=all: status = %d, want %d", got, want)
	}

	// A name does as well as a key, as for decl.
	for _, symbol := range []string{helper, "Demo.helper"} {
		var a declAnswer
		get("/api/decl?key="+symbol, &a)
		if a.Mode != "exact" || len(a.Matches) != 1 || a.Matches[0].Key != helper {
			t.Errorf("decl %s = %+v, want the one match with key %s", symbol, a, helper)
		}
	}

	var a declAnswer
	get("/api/decl?key=Demo.uses_helper", &a)
	if a.Mode != "exact" || len(a.Matches) != 1 {
		t.Fatalf("decl Demo.uses_helper = %+v, want one exact match", a)
	}
	d := a.Matches[0]
	// The catalog leaves out the toolchain,
	// so Nat is in no index.
	for _, want := range []link{
		{node: node{Key: helper, Name: "Demo.helper", Kind: "theorem", Known: true}, Proof: true},
		{node: node{Key: "Nat", Name: "Nat"}, Proof: true, Type: true},
	} {
		if !slices.Contains(d.Links, want) {
			t.Errorf("links = %+v, want %+v among them", d.Links, want)
		}
	}
	// The match is the one decl gives.
	if got, want := d.Match, exact(t, cat, "Demo.uses_helper"); got != want {
		t.Errorf("match = %+v, want %+v", got, want)
	}
	if d.HTML != "" {
		t.Errorf("html = %q, want none without a docstring", d.HTML)
	}
	a = declAnswer{}
	get("/api/decl?key=Demo.zero_add'", &a)
	if len(a.Matches) != 1 {
		t.Fatalf("decl Demo.zero_add' = %+v, want one match", a)
	}
	if got, want := a.Matches[0].Docstring, "Addition with zero on the left, by cases."; got != want {
		t.Errorf("docstring = %q, want %q", got, want)
	}
	if got, want := strings.TrimSpace(string(a.Matches[0].HTML)), "<p>Addition with zero on the left, by cases.</p>"; got != want {
		t.Errorf("html = %q, want %q", got, want)
	}

	// A view that cannot be read is refused,
	// not drawn as some other view.
	for _, tt := range []struct {
		query string
		want  int
	}{
		{"root=Demo.sealed_twice", http.StatusOK},
		{"root=Demo.sealed_twice&open=Demo.sealed_twice&pin=Demo.sealed&statements=1&all=0", http.StatusOK},
		{"", http.StatusNotFound},
		{"root=Demo.sealed_twice&open=nope", http.StatusNotFound},
		{"root=Demo.sealed_twice&open=Demo.sealed_twice,Demo.sealed_eq", http.StatusNotFound},
		{"root=Demo.sealed_twice&pin=nope", http.StatusNotFound},
		{"root=Demo.sealed_twice&all=banana", http.StatusBadRequest},
		{"root=Demo.sealed_twice&statements=", http.StatusBadRequest},
		{"root=Demo.sealed_twice&opens=Demo.sealed_twice", http.StatusBadRequest},
		{"root=Demo.sealed_twice&root=Demo.sealed_eq", http.StatusBadRequest},
	} {
		var g graph
		if got := get("/api/graph?"+tt.query, &g); got != tt.want {
			t.Errorf("graph?%s: status = %d, want %d", tt.query, got, tt.want)
		}
	}
	// The root is drawn closed unless it is open, as any node is.
	var closed graph
	get("/api/graph?root=Demo.sealed_twice", &closed)
	if got, want := shape(&closed), "Demo.sealed_twice@0+"; got != want {
		t.Errorf("graph of a root that is not open = %s, want %s", got, want)
	}

	var g graph
	get("/api/graph?root=Demo.sealed_twice&open=Demo.sealed_twice&open=Demo.sealed_eq", &g)
	nodes, edges := strings.Fields(shape(&g)), strings.Fields(edgesOf(&g))
	for _, want := range []string{"Demo.sealed_twice@0-", "Demo.sealed_eq@1-", "Demo.sealed_aux@2+", "Eq.mpr@1"} {
		if !slices.Contains(nodes, want) {
			t.Errorf("nodes = %v, want %s among them", nodes, want)
		}
	}
	for _, want := range []string{"Demo.sealed_twice>Demo.sealed_eq", "Demo.sealed_eq>_private.Demo.Sealed.0.Demo.sealed_aux"} {
		if !slices.Contains(edges, want) {
			t.Errorf("edges = %v, want %s among them", edges, want)
		}
	}
}

func TestJump(t *testing.T) {
	cat := openFixture(t, fixture(t))
	srv := httptest.NewServer(newViewer(cat).handler())
	// Close waits for the streams, which end
	// with the cleanups registered after it.
	t.Cleanup(srv.Close)
	const (
		aux    = "_private.Demo.Sealed.0.Demo.sealed_aux"
		helper = "_private.Demo.Basic.0.Demo.helper"
	)

	type event struct {
		id, name string
		jump     jump
	}
	listen := func(heard string) func() event {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		req, err := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/events", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Last-Event-ID", heard)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		lines := bufio.NewScanner(resp.Body)
		return func() event {
			t.Helper()
			var e event
			for lines.Scan() && lines.Text() != "" {
				field, value, _ := strings.Cut(lines.Text(), ": ")
				switch field {
				case "id":
					e.id = value
				case "event":
					e.name = value
				case "data":
					if err := json.Unmarshal([]byte(value), &e.jump); err != nil {
						t.Fatalf("event data %q: %v", value, err)
					}
				}
			}
			if e.id == "" {
				t.Fatalf("events: stream ended: %v", lines.Err())
			}
			return e
		}
	}
	post := func(body string, v any) int {
		t.Helper()
		resp, err := http.Post(srv.URL+"/api/jump", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			v = &struct{ Error string }{}
		}
		if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
			t.Fatalf("jump %s: status %d: %v", body, resp.StatusCode, err)
		}
		return resp.StatusCode
	}

	for _, tt := range []struct {
		name, body string
		want       int
	}{
		{"NotJSON", `root=Demo.sealed_twice`, http.StatusBadRequest},
		{"UnknownField", `{"root": "Demo.sealed_twice", "pinned": []}`, http.StatusBadRequest},
		{"UnknownRoot", `{"root": "Demo.nothing"}`, http.StatusNotFound},
		{"Unreached", `{"root": "Demo.sealed_twice", "reveal": ["Demo.uses_helper"]}`, http.StatusUnprocessableEntity},
		{"UnknownReveal", `{"root": "Demo.sealed_twice", "reveal": ["Demo.nothing"]}`, http.StatusNotFound},
		{"UnknownOpen", `{"root": "Demo.sealed_twice", "open": ["Demo.nothing"]}`, http.StatusNotFound},
		{"UnknownPin", `{"root": "Demo.sealed_twice", "pin": ["Demo.nothing"]}`, http.StatusNotFound},
		{"UnknownSelect", `{"root": "Demo.uses_helper", "open": ["Demo.uses_helper"], "select": "Demo.nothing"}`, http.StatusUnprocessableEntity},
		{"UndrawnSelect", `{"root": "Demo.uses_helper", "select": "` + helper + `"}`, http.StatusUnprocessableEntity},
	} {
		if got := post(tt.body, nil); got != tt.want {
			t.Errorf("%s: status = %d, want %d", tt.name, got, tt.want)
		}
	}

	// The refused jumps were not passed on,
	// or this page would hear a "last".
	first := listen("")
	var res jumped
	if got, want := post(`{"root": "Demo.sealed_twice", "reveal": ["`+aux+`"]}`, &res), http.StatusOK; got != want {
		t.Fatalf("jump: status = %d, want %d", got, want)
	}
	view := jump{Root: "Demo.sealed_twice", Open: []string{"Demo.sealed_eq", "Demo.sealed_twice"}, Pin: []string{}, Select: aux}
	if got, want := res.Pages, 1; got != want {
		t.Errorf("pages = %d, want %d", got, want)
	}
	if got, want := *res.View, view; !reflect.DeepEqual(got, want) {
		t.Errorf("view = %+v, want %+v", got, want)
	}
	if got, want := strings.Fields(shape(res.Graph)), "Demo.sealed_aux@2+"; !slices.Contains(got, want) {
		t.Errorf("nodes = %v, want %s among them", got, want)
	}
	heard := first()
	if got, want := heard, (event{heard.id, "jump", view}); !reflect.DeepEqual(got, want) {
		t.Errorf("open page heard %+v, want %+v", got, want)
	}
	if got, want := listen("")(), (event{heard.id, "last", view}); !reflect.DeepEqual(got, want) {
		t.Errorf("new page heard %+v, want %+v", got, want)
	}

	back := listen(heard.id)
	if got, want := listen("another.1")(), (event{heard.id, "jump", view}); !reflect.DeepEqual(got, want) {
		t.Errorf("page that missed the jump heard %+v, want %+v", got, want)
	}
	res = jumped{}
	if got, want := post(`{"root": "Demo.uses_helper", "open": ["Demo.uses_helper"]}`, &res), http.StatusOK; got != want {
		t.Fatalf("second jump: status = %d, want %d", got, want)
	}
	if got, want := res.Pages, 4; got != want {
		t.Errorf("pages = %d, want %d", got, want)
	}
	if got, want := res.View.Select, "Demo.uses_helper"; got != want {
		t.Errorf("select = %q, want %q, the root", got, want)
	}
	born, _, _ := strings.Cut(heard.id, ".")
	for _, next := range []func() event{first, back} {
		if got, want := next(), (event{born + ".2", "jump", *res.View}); !reflect.DeepEqual(got, want) {
			t.Errorf("heard %+v, want %+v", got, want)
		}
	}
}

func TestConcurrentBuild(t *testing.T) {
	root := fixture(t)
	cache, err := cacheDir()
	if err != nil {
		t.Fatal(err)
	}
	env, err := readLakeEnv(t.Context(), root, cache)
	if err != nil {
		t.Fatal(err)
	}
	all, err := corpora(root, env, false)
	if err != nil {
		t.Fatal(err)
	}
	project := all[0]

	// Read the start of the build. The
	// builder holds the lock until we read
	// its completion message, even if Lean
	// finishes first.
	r, w := io.Pipe()
	defer r.Close()
	go func() {
		cat := &catalog{root: root, env: env}
		defer cat.Close()
		ix, err := cat.openCorpus(t.Context(), cache, project, w)
		if err == nil {
			ix.Close()
		}
		w.CloseWithError(err)
	}()
	log := bufio.NewReader(r)
	if _, err := log.ReadString('\n'); err != nil {
		t.Fatal(err)
	}

	// A different cold index must wait too, and be able to give up without
	// interrupting the first build.
	other := &corpus{kind: "toolchain", id: shortHash(env.sysroot), mods: []module{{name: "Init.Prelude"}}}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	var stderr bytes.Buffer
	// Break the deadlock if the waiter ignores cancellation.
	guard := time.AfterFunc(5*time.Second, func() { r.Close() })
	cat := &catalog{root: root, env: env}
	defer cat.Close()
	ix, err := cat.openCorpus(ctx, cache, other, &stderr)
	guard.Stop()
	if ix != nil {
		ix.Close()
	}
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(stderr.String(), "waiting") {
		t.Errorf("second build: %v, stderr = %q", err, stderr.String())
	}
	if _, err := io.Copy(io.Discard, log); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	ix, err = cat.openCorpus(t.Context(), cache, project, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if got, err := ix.Lookup("Demo.first"); err != nil || got.Mode != "exact" || stderr.Len() != 0 {
		t.Fatalf("reopening first index: %v, %v, stderr = %q", got, err, stderr.String())
	}
}

func TestLibraryReuse(t *testing.T) {
	// Model two independently restored Lake
	// builds. Log every import so that a
	// correct answer from a redundant build
	// still fails the test.
	dir := realTempDir(t)
	t.Setenv("XDG_CACHE_HOME", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	write := func(path, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0755); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "lake"), `#!/bin/sh
set -eu
if [ "$2" = printenv ]; then
  printf '%s\n' "$PWD/.lake/packages/lib" "$PWD/src-${PWD##*/}" "${PWD%/*}/lean"
  exit
fi
cat "$5" >> ../imports
if [ -f rebuild ]; then echo 99 > .lake/packages/lib/Demo.olean.hash; fi
if grep -qx Demo "$5"; then
  echo '{"name":"Demo.n","kind":"def","module":"Demo","source":"Demo","line":1,"endLine":1}'
fi
`)
	checkout := func(name, hash string) string {
		root := filepath.Join(dir, name)
		lib := filepath.Join(root, ".lake/packages/lib")
		write(filepath.Join(lib, "Demo.olean"), "")
		write(filepath.Join(lib, "Demo.olean.hash"), hash)
		write(filepath.Join(root, "src-"+name, "Demo.lean"), name)
		return root
	}
	a, b := checkout("a", "000a"), checkout("b", "a")
	write(filepath.Join(a, ".lake/packages/lib/mk_all.olean"), "")
	check := func(root, imports string) {
		t.Helper()
		cat, err := openCatalog(t.Context(), root, false, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		defer cat.Close()
		m := exact(t, cat, "Demo.n")
		name := filepath.Base(root)
		if m.File != "src-"+name+"/Demo.lean" || m.Body != name {
			t.Fatalf("%s: got %+v", root, m)
		}
		data, err := os.ReadFile(filepath.Join(dir, "imports"))
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != imports {
			t.Fatalf("imports = %q, want %q", data, imports)
		}
		write(filepath.Join(dir, "imports"), "")
	}
	check(a, "Demo\nmk_all\n")
	check(b, "")
	write(filepath.Join(b, ".lake/packages/lib/Demo.olean.server.hash"), "ab")
	check(b, "Demo\n")
	write(filepath.Join(b, ".lake/packages/lib/Demo.trace"), `{"depHash":"cd"}`)
	check(b, "Demo\n")
	check(a, "")

	// An artifact changed between key
	// selection and publication.
	c := checkout("c", "42")
	write(filepath.Join(c, "rebuild"), "")
	if _, err := openCatalog(t.Context(), c, false, io.Discard); err == nil || !strings.Contains(err.Error(), "changed during indexing") {
		t.Fatalf("concurrent rebuild: %v", err)
	}
	check(checkout("d", "42"), "Demo\nDemo\n")
}

func TestProjectKeys(t *testing.T) {
	root := realTempDir(t)
	env := &lakeEnv{sysroot: filepath.Join(root, "lean"), libs: []string{root}}
	write := func(file, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, file), []byte(text), 0644); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"A", "B", "C", "D"} {
		write(name+".olean", "")
		write(name+".trace", `{"outputs":{"o":["a.olean"]}}`)
		write(name+".ilean", `{"directImports":[]}`)
	}
	write("A.ilean", `{"decls":{"directImports":[1,2,3]},"directImports":[["B",false,false,false]]}`)
	write("B.ilean", `{"directImports":[["C",false,false,false]]}`)
	keys := func() []module {
		t.Helper()
		sets, err := corpora(root, env, true)
		if err != nil {
			t.Fatal(err)
		}
		return sets[0].mods
	}
	a := keys()
	write("C.trace", `{"outputs":{"o":["000a.olean"]}}`)
	if !slices.Equal(a, keys()) {
		t.Fatal("zero padding changed a key")
	}
	write("C.trace", `{"outputs":{"o":["a.olean","b.olean.private"]}}`)
	for i, m := range keys() {
		if (a[i].hash == m.hash) != (m.name == "D") {
			t.Errorf("unexpected invalidation of %s", m.name)
		}
	}
	// Without import metadata it is not safe to reuse an apparently
	// unchanged importer after another module's private body changes.
	if err := os.Remove(filepath.Join(root, "B.ilean")); err != nil {
		t.Fatal(err)
	}
	b := keys()
	write("C.trace", `{"outputs":{"o":["a.olean","c.olean.private"]}}`)
	if b[0].hash == keys()[0].hash {
		t.Error("reused A without knowing B's imports")
	}
}

func TestRebuild(t *testing.T) {
	root := fixture(t)
	peer := fixture(t)
	cache, err := cacheDir()
	if err != nil {
		t.Fatal(err)
	}
	indexes := func() []string {
		t.Helper()
		paths, err := filepath.Glob(filepath.Join(cache, "project-*.db"))
		if err != nil {
			t.Fatal(err)
		}
		return paths
	}

	openFixture(t, root).Close()
	first := indexes()
	if len(first) != 1 {
		t.Fatalf("indexes = %v, want one", first)
	}
	built, err := os.Stat(first[0])
	if err != nil {
		t.Fatal(err)
	}

	// Lake restored or rebuilt the same
	// project in another checkout.
	openFixture(t, peer).Close()
	if got := indexes(); !slices.Equal(got, first) {
		t.Fatalf("second checkout has indexes %v, want %v", got, first)
	}
	if again, err := os.Stat(first[0]); err != nil || !os.SameFile(again, built) {
		t.Errorf("index was rebuilt for an unchanged build: %v, %v", again, err)
	}

	src := filepath.Join(root, "Src", "Demo", "Sealed.lean")
	f, err := os.OpenFile(src, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("\npublic def Demo.added : Nat := 3\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	cat := openFixture(t, root)
	if env := lookup(t, cat, "Demo.added"); env.Mode != "miss" {
		t.Errorf("unbuilt declaration: env = %+v, want a miss", env)
	}
	cat.Close()

	lakeBuild(t, root)
	cat = openFixture(t, root)
	if got := exact(t, cat, "Demo.added"); got.Line != 13 {
		t.Errorf("Demo.added = %+v, want line 13", got)
	}
	if second := indexes(); !slices.Equal(second, first) {
		t.Errorf("indexes = %v, want the same store %v", second, first)
	}
	cat.Close()

	if got := lookup(t, openFixture(t, peer), "Demo.added"); got.Mode != "miss" {
		t.Fatalf("other checkout sees local change: %+v", got)
	}

	// Moving a module's lines changes only its server hash.
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, append([]byte("\n"), data...), 0o644); err != nil {
		t.Fatal(err)
	}
	lakeBuild(t, root)
	if got, want := exact(t, openFixture(t, root), "Demo.added").Line, 14; got != want {
		t.Errorf("Demo.added is at line %d after its lines moved, want %d", got, want)
	}
}

// TestProjectSelection exercises two
// builds sharing a store. Check the
// input to Lean as well as the results:
// a redundant full dump would otherwise
// give the right answers.
func TestProjectSelection(t *testing.T) {
	root := fixture(t)
	lake, err := exec.LookPath("lake")
	if err != nil {
		t.Fatal(err)
	}
	bin := realTempDir(t)
	log := filepath.Join(bin, "imports")
	t.Setenv("LAKE_LOG", log)
	t.Setenv("REAL_LAKE", lake)
	wrapper := `#!/bin/sh
if [ "$2" = lean ]; then cat "$5" >> "$LAKE_LOG"; fi
exec "$REAL_LAKE" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "lake"), []byte(wrapper), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	edit := func(file, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "Src", "Demo", file+".lean"), []byte(text), 0644); err != nil {
			t.Fatal(err)
		}
	}
	proof := func(h string) {
		edit("Expose", "module\nnamespace Demo\npublic theorem h1 : 1 < 2 := by decide\n"+
			"public theorem h2 : 1 < 2 := Nat.lt_succ_self 1\n"+
			"@[expose] public def one : Fin 2 := ⟨1, by have := "+h+"; exact this⟩\nend Demo\n")
	}
	// Lean can merge same-type theorems without reporting a clash. A lookup
	// by name in that joint environment loses one docstring.
	edit("Left", "/-- Left. -/\ntheorem Demo.same : 1 < 2 := by decide\n")
	edit("Right", "\n/-- Right. -/\ntheorem Demo.same : 1 < 2 := Nat.lt_succ_self 1\n")
	proof("h1")
	edit("Exposed", "module\npublic import Demo.Expose\nnamespace Demo\n"+
		"public theorem exposed : one.val = 1 := by unfold one; rfl\nend Demo\n")
	lakeBuild(t, root)
	a := openFixture(t, root)
	check := func(cat *catalog, h string) {
		t.Helper()
		twins, err := cat.lookup("Demo.same")
		if err != nil {
			t.Fatal(err)
		}
		if len(twins.Matches) != 2 || twins.Matches[0].Docstring != "Left." || twins.Matches[1].Docstring != "Right." || twins.Matches[0].Line != 1 || twins.Matches[1].Line != 2 {
			t.Errorf("same-type theorems: %+v", twins.Matches)
		}
		edges, err := cat.edges("Demo.exposed")
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(edges, indexing.Edge{To: h, Kind: edgeValue}) {
			t.Errorf("%s: got edges %v", h, edges)
		}
		if m := exact(t, cat, "Demo.second_eq"); m.Signature != "Demo.second_eq : Demo.second = 2" {
			t.Errorf("sibling notation leaked: %s", m.Signature)
		}
	}
	check(a, "Demo.h1")
	proof("h2")
	edit("Note", "import Demo.Basic\nnotation \"SECOND\" => Demo.second\n")
	lakeBuild(t, root)
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	b := openFixture(t, root)
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(string(data)); !slices.Equal(got, []string{"Demo.Expose", "Demo.Exposed", "Demo.Note"}) {
		t.Errorf("dumped %v", got)
	}
	check(b, "Demo.h2")
	check(a, "Demo.h1")
	// A cold dump with the sibling present must
	// give the same results.
	t.Setenv("XDG_CACHE_HOME", realTempDir(t))
	fresh := openFixture(t, root)
	check(fresh, "Demo.h2")
	if got, want := query(t, b, "second"), query(t, fresh, "second"); !reflect.DeepEqual(got, want) {
		t.Errorf("incremental query = %+v, fresh = %+v", got, want)
	}
}

func TestDocHTML(t *testing.T) {
	const doc = "A sum <b> $\\sum (i=0}^{q} y_i$"
	if got, want := string(docHTML(doc)), `<pre>A sum &lt;b&gt; $\sum (i=0}^{q} y_i$</pre>`; got != want {
		t.Errorf("docHTML(%q) = %q, want %q", doc, got, want)
	}
}

func TestSpinFile(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	spin(f, func() string { return "frame" })()
	data, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(data), ""; got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
}
