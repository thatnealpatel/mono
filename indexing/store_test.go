package indexing

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func openStore(t *testing.T, path string) *Store {
	t.Helper()
	s, err := OpenStore(path, wordTokenizer{})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func publish(t *testing.T, s *Store, artifacts map[string][]Record) {
	t.Helper()
	if err := s.Publish(artifacts); err != nil {
		t.Fatalf("Publish: %v", err)
	}
}

func selectIndex(t *testing.T, s *Store, keys ...string) *Index {
	t.Helper()
	ix, err := s.Select(keys)
	if err != nil {
		t.Fatalf("Select(%q): %v", keys, err)
	}
	t.Cleanup(func() { ix.Close() })
	return ix
}

// artifacts of a store. Gen.inst is
// Shared: "c" has two distinct ones,
// which hide those of "a" and "b" when
// "c" is selected first. Dup.same is in
// "a" and "b" alike but for its file,
// so its matches tie. "noise" is never
// selected, but has "strip" everywhere.
var storeArtifacts = map[string][]Record{
	"a": {
		{Name: "Proj.strip_trace", Kind: "theorem", Signature: "Proj.strip_trace : strip trace bound", File: "a.lean",
			Edges: []Edge{{To: "Nat", Kind: "type"}, {To: "Gen.inst", Kind: "value"}}},
		{Name: "Dup.same", Kind: "theorem", Signature: "Dup.same : strip twin", File: "a.lean"},
		{Name: "Gen.inst", Kind: "instance", Signature: "Gen.inst : strip generated", File: "a.lean", Shared: true,
			Edges: []Edge{{To: "Hidden.dep", Kind: "value"}}},
	},
	"b": {
		{Name: "Lib.trace_strip", Kind: "theorem", Signature: "Lib.trace_strip : trace on a strip", Docstring: "A trace.", File: "b.lean",
			Edges: []Edge{{To: "Nat", Kind: "type"}}},
		{Name: "Dup.same", Kind: "theorem", Signature: "Dup.same : strip twin", File: "b.lean"},
		{Name: "Gen.inst", Kind: "instance", Signature: "Gen.inst : strip generated trace trace trace", File: "b.lean", Shared: true},
		{Name: "Lib.other", Key: "Gen.inst", Kind: "def", Signature: "Lib.other : unshared strip", File: "b.lean"},
	},
	"c": {
		{Name: "Gen.inst", Kind: "instance", Signature: "Gen.inst : strip generated", File: "c1.lean", Shared: true,
			Edges: []Edge{{To: "Nat", Kind: "value"}}},
		{Name: "Gen.inst", Kind: "instance", Signature: "Gen.inst : strip generated twice", File: "c2.lean", Shared: true},
		{Name: "Lib.trace", Kind: "def", Signature: "Lib.trace : matrix trace", Docstring: "The trace of a matrix.", File: "c.lean"},
	},
	"empty": {},
	"noise": noise(30),
}

func noise(n int) []Record {
	var out []Record
	for i := range n {
		out = append(out, Record{Name: fmt.Sprintf("Noise.strip%02d", i), Kind: "theorem",
			Signature: strings.Repeat("strip noise ", i%5+1), File: "noise.lean", Shared: i%2 == 0,
			Edges: []Edge{{To: "Nat", Kind: "type"}}})
	}
	return out
}

// visible is what an Index of
// storeArtifacts selected in the order
// c, a, empty, b has.
func visible() []Record {
	var out []Record
	out = append(out, storeArtifacts["c"]...)
	for _, r := range storeArtifacts["a"] {
		if !r.Shared {
			out = append(out, r)
		}
	}
	for _, r := range storeArtifacts["b"] {
		if !r.Shared {
			out = append(out, r)
		}
	}
	return out
}

// newStore publishes storeArtifacts in an order
// other than that of the selection: noise and
// b, then a and empty, then c.
func newStore(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "store.db")
	s := openStore(t, path)
	for _, batch := range [][]string{{"noise", "b"}, {"a", "empty"}, {"c"}} {
		m := make(map[string][]Record)
		for _, k := range batch {
			m[k] = storeArtifacts[k]
		}
		publish(t, s, m)
	}
	return s, path
}

var (
	storeQueries = []string{"strip trace", "Gen.inst", "Dup.same", "strip", "generated twice", "matrix", "nothing"}
	storeNames   = []string{"Gen.inst", "Dup.same", "Lib.other", "Proj.strip_trace", "Noise.strip00", "Bogus.inst", "Other.same"}
	storeKeys    = []string{"Gen.inst", "Proj.strip_trace", "Lib.trace_strip", "Noise.strip01", "Nat", "Hidden.dep"}
)

// observe returns everything that the queries of an
// index report.
func observe(t *testing.T, ixs ...*Index) map[string]any {
	t.Helper()
	out := make(map[string]any)
	for _, n := range storeNames {
		env, err := ixs[0].Lookup(n)
		if err != nil {
			t.Fatal(err)
		}
		out["lookup "+n] = env
	}
	for _, k := range storeKeys {
		edges, err := ixs[0].Edges(k)
		if err != nil {
			t.Fatal(err)
		}
		out["edges "+k] = edges
		for _, kind := range []string{"type", "value"} {
			src, err := ixs[0].Sources(k, kind)
			if err != nil {
				t.Fatal(err)
			}
			out["sources "+k+" "+kind] = src
		}
	}
	for _, q := range storeQueries {
		for _, n := range []int{-1, 1, 3} {
			env, err := Search(q, n, ixs...)
			if err != nil {
				t.Fatal(err)
			}
			out[fmt.Sprintf("search %q %d", q, n)] = env
		}
	}
	return out
}

// sameObservations compares all visible answers including
// scores and order.
func sameObservations(t *testing.T, got, want map[string]any) {
	t.Helper()
	for k, w := range want {
		if !reflect.DeepEqual(got[k], w) {
			t.Errorf("%s = %+v, want %+v", k, got[k], w)
		}
	}
}

// An index of a store reports what a new index of
// just the records it has would, alone or with
// another index, in the order of the selection
// rather than of publication.
func TestStoreSelectMatchesFreshIndex(t *testing.T) {
	s, _ := newStore(t)
	ix := selectIndex(t, s, "c", "a", "empty", "b")
	fresh := build(t, visible())
	got, want := observe(t, ix), observe(t, fresh)
	sameObservations(t, got, want)

	other := build(t, []Record{
		{Name: "Dup.same", Kind: "theorem", Signature: "Dup.same : strip twin", File: "other.lean"},
		{Name: "Other.same", Kind: "def", Signature: "Other.same : trace", File: "other.lean"},
	})
	sameObservations(t, observe(t, ix, other), observe(t, fresh, other))
	sameObservations(t, observe(t, other, ix), observe(t, other, fresh))

	// The fixture means something: ties, hidden duplicates,
	// and physical statistics that differ from those of the
	// selection.
	dup := want[`search "Dup.same" -1`].(*Envelope).Matches
	if len(dup) < 2 || dup[0].File != "a.lean" || dup[1].File != "b.lean" || dup[0].Score != dup[1].Score {
		t.Errorf("Dup.same matches do not tie in selection order: %+v", dup)
	}
	gen := want["lookup Gen.inst"].(*Envelope).Matches
	if len(gen) != 3 || gen[0].File != "c1.lean" || gen[1].File != "c2.lean" || gen[2].Name != "Lib.other" {
		t.Errorf("Lookup(Gen.inst) = %+v", gen)
	}
}

// A selection does not change as the store
// publishes, even while it is searched.
func TestStoreSelectIsolation(t *testing.T) {
	s, path := newStore(t)
	ix := selectIndex(t, s, "c", "a", "empty", "b")
	want := observe(t, ix)

	other := openStore(t, path)
	var wg sync.WaitGroup
	results := make(chan map[string]any, 1)
	stop := make(chan struct{})
	wg.Go(func() {
		defer close(results)
		for {
			select {
			case <-stop:
				return
			default:
			}
			results <- observe(t, ix)
		}
	})
	for i := range 10 {
		publish(t, other, map[string][]Record{
			fmt.Sprintf("late%d", i): append(noise(10+i), Record{Name: "Gen.inst", Shared: true, Signature: "strip trace", File: "late.lean"},
				Record{Name: "Dup.same", Signature: "Dup.same : strip twin", File: "late.lean"}),
		})
		sameObservations(t, <-results, want)
	}
	close(stop)
	for got := range results {
		sameObservations(t, got, want)
	}
	wg.Wait()
	sameObservations(t, observe(t, ix), want)

	// A new selection sees the publications.
	later := selectIndex(t, s, "late0", "c")
	env, err := later.Lookup("Gen.inst")
	if err != nil || len(env.Matches) != 1 || env.Matches[0].File != "late.lean" {
		t.Errorf("Lookup(Gen.inst) of later selection = %+v, %v", env, err)
	}
	// Records below its first span are not visible.
	if env, err := later.SearchN("Gen.inst", -1); err != nil || len(env.Matches) != 1 || env.Matches[0].File != "late.lean" {
		t.Errorf("SearchN(Gen.inst) of later selection = %+v, %v", env, err)
	}
}

func TestStoreReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	s, err := OpenStore(path, wordTokenizer{})
	if err != nil {
		t.Fatal(err)
	}
	publish(t, s, map[string][]Record{"a": storeArtifacts["a"], "empty": nil})
	ix := selectIndex(t, s, "a")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Select([]string{"a"}); err == nil {
		t.Error("Select after Close succeeded")
	}
	if env, err := ix.Lookup("Dup.same"); err != nil || len(env.Matches) != 1 {
		t.Errorf("Lookup after Store.Close = %+v, %v", env, err)
	}

	s = openStore(t, path)
	missing, err := s.Missing([]string{"b", "a", "empty", "b", "c"})
	if err != nil || !slices.Equal(missing, []string{"b", "c"}) {
		t.Errorf("Missing = %v, %v, want [b c]", missing, err)
	}
	// Present keys are ignored, whatever their records.
	publish(t, s, map[string][]Record{"a": storeArtifacts["b"], "b": storeArtifacts["b"]})
	again := selectIndex(t, s, "a")
	sameObservations(t, observe(t, again), observe(t, ix))
	if err := ix.Close(); err != nil {
		t.Fatal(err)
	}
	if env, err := again.Lookup("Dup.same"); err != nil || len(env.Matches) != 1 {
		t.Errorf("Lookup after closing another index = %+v, %v", env, err)
	}

	if _, err := s.Select([]string{"a", "nope"}); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Errorf("Select of a missing key: %v", err)
	}
	empty := selectIndex(t, s, "empty")
	if env, err := empty.SearchN("strip", -1); err != nil || len(env.Matches) != 0 {
		t.Errorf("Search of an empty selection = %+v, %v", env, err)
	}
	if env, err := empty.Lookup("Dup.same"); err != nil || env.Mode != "miss" || env.Candidates != nil {
		t.Errorf("Lookup of an empty selection = %+v, %v", env, err)
	}
}

func TestStorePublishIsAtomic(t *testing.T) {
	s, _ := newStore(t)
	if _, err := s.db.Exec(`create trigger boom before insert on decls when new.name = 'Boom'
		begin select raise(abort, 'boom'); end`); err != nil {
		t.Fatal(err)
	}
	err := s.Publish(map[string][]Record{
		"x": {{Name: "X.fine", Signature: "strip"}},
		"y": {{Name: "Y.fine"}, {Name: "Boom"}},
	})
	if err == nil {
		t.Fatal("Publish succeeded")
	}
	if missing, err := s.Missing([]string{"x", "y"}); err != nil || len(missing) != 2 {
		t.Errorf("Missing after failed Publish = %v, %v", missing, err)
	}
	var n int
	if err := s.db.QueryRow("select count(*) from decls where name in ('X.fine', 'Y.fine')").Scan(&n); err != nil || n != 0 {
		t.Errorf("failed Publish left %d records, %v", n, err)
	}
	if _, err := s.db.Exec("drop trigger boom"); err != nil {
		t.Fatal(err)
	}
	publish(t, s, map[string][]Record{"x": {{Name: "X.fine", Signature: "strip"}}})
	ix := selectIndex(t, s, "c", "a", "empty", "b")
	sameObservations(t, observe(t, ix), observe(t, build(t, visible())))
}

func TestStoreRefusesOtherFiles(t *testing.T) {
	dir := t.TempDir()
	immutable := filepath.Join(dir, "index.db")
	b, err := Create(immutable, wordTokenizer{})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(immutable, wordTokenizer{}); err == nil {
		t.Error("OpenStore accepted an immutable index")
	}
	store := filepath.Join(dir, "store.db")
	openStore(t, store).Close()
	if _, err := Open(store, wordTokenizer{}); err == nil {
		t.Error("Open accepted a store")
	}
}

// Processes that open a new store at once and
// publish overlapping artifacts leave each
// artifact once.
func TestStoreConcurrentProcesses(t *testing.T) {
	const procs = 16
	path := filepath.Join(t.TempDir(), "store.db")
	var cmds []*exec.Cmd
	var gates []io.WriteCloser
	var outs []*strings.Builder
	for i := range procs {
		cmd := exec.Command(os.Args[0], "-test.run=^TestStoreHelperProcess$")
		cmd.Env = append(os.Environ(), "INDEXING_STORE_HELPER="+path, "INDEXING_STORE_PROC="+strconv.Itoa(i))
		gate, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out := new(strings.Builder)
		cmd.Stdout, cmd.Stderr = out, out
		outs = append(outs, out)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds, gates = append(cmds, cmd), append(gates, gate)
	}
	for _, g := range gates {
		g.Close()
	}
	for i, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Errorf("process %d: %v\n%s", i, err, outs[i])
		}
	}

	s := openStore(t, path)
	keys := []string{"shared"}
	for i := range procs {
		keys = append(keys, fmt.Sprintf("own%d", i))
	}
	if missing, err := s.Missing(keys); err != nil || len(missing) != 0 {
		t.Fatalf("Missing = %v, %v", missing, err)
	}
	var mode string
	if err := s.db.QueryRow("pragma journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Errorf("journal_mode = %q, %v, want wal", mode, err)
	}
	ix := selectIndex(t, s, keys...)
	var n int
	if err := ix.db.QueryRow("select count(*) from decls").Scan(&n); err != nil || n != 50+procs {
		t.Errorf("store has %d records, want %d: %v", n, 50+procs, err)
	}
	if env, err := ix.Lookup("Shared.big00"); err != nil || len(env.Matches) != 1 {
		t.Errorf("Lookup(Shared.big00) = %+v, %v", env, err)
	}
}

func TestStoreHelperProcess(t *testing.T) {
	path := os.Getenv("INDEXING_STORE_HELPER")
	if path == "" {
		t.Skip("helper process")
	}
	io.Copy(io.Discard, os.Stdin) // until every process has started
	s, err := OpenStore(path, wordTokenizer{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var big []Record
	for i := range 50 {
		big = append(big, Record{Name: fmt.Sprintf("Shared.big%02d", i), Signature: "strip trace"})
	}
	proc := os.Getenv("INDEXING_STORE_PROC")
	if err := s.Publish(map[string][]Record{
		"shared":     big,
		"own" + proc: {{Name: "Own" + proc, Signature: "strip"}},
	}); err != nil {
		t.Fatal(err)
	}
}

// TestBroadMatches checks the rows
// materialized before Search assembles
// the answer. Looking only at the
// answer would miss hidden rows read
// and discarded by a broad search.
func TestBroadMatches(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "store.db"))
	publish(t, s, map[string][]Record{"current": noise(502)})
	ix := selectIndex(t, s, "current")
	publish(t, s, map[string][]Record{"later": noise(1000)})
	ids := make([]int64, 501)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	for _, n := range []int{500, 501} {
		got, err := ix.matches(`"strip"`, ids[:n])
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != n {
			t.Errorf("requested %d matches, materialized %d", n, len(got))
		}
	}
}
