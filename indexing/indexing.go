// Package indexing builds and queries a SQLite
// FTS5 index of documented declarations.
package indexing

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"slices"
	"strings"

	_ "modernc.org/sqlite"
)

// SchemaVersion is stored in the
// database as user_version; Open refuses
// a mismatch.
const SchemaVersion = 2

// Tokenizer splits identifiers and
// queries into terms. Identifier
// columns are stored pre-tokenized so
// that camelCase and dotted names are
// searchable by their parts; prose
// columns are stored raw and stemmed by
// FTS5.
type Tokenizer interface {
	Tokenize(text string) []string
}

// Record is one declaration to index.
type Record struct {
	Name      string
	Qualname  string
	Kind      string
	Signature string
	Docstring string
	Examples  string
	File      string
	Line      int
	EndLine   int

	// Key names the declaration in edges. It defaults to Name.
	Key   string
	Edges []Edge

	// Unresolved reports that Edges may be incomplete.
	Unresolved bool

	// Shared marks a generated declaration
	// that other artifacts of a Store may
	// also have. Of the Shared records with
	// one Key, an Index that Store.Select
	// returns has those of the first
	// selected artifact that has any. Create
	// ignores it.
	Shared bool
}

// Edge is a reference to the declaration
// with key To. Callers choose the kinds.
type Edge struct {
	To   string
	Kind string
}

// Match is one declaration in an Envelope.
type Match struct {
	Name      string  `json:"name"`
	Qualname  string  `json:"qualname,omitempty"`
	Kind      string  `json:"kind"`
	Signature string  `json:"signature,omitempty"`
	Docstring string  `json:"docstring,omitempty"`
	Snippet   string  `json:"snippet,omitempty"`
	Body      string  `json:"body,omitempty"`
	File      string  `json:"file,omitempty"`
	Line      int     `json:"line,omitempty"`
	EndLine   int     `json:"end_line,omitempty"`
	Score     float64 `json:"score,omitempty"`

	// Key is set only when it differs from Name.
	Key        string `json:"key,omitempty"`
	Unresolved bool   `json:"unresolved,omitempty"`
}

// Envelope is the JSON result of a query.
// Mode is "exact", "miss", or "search".
type Envelope struct {
	Mode       string   `json:"mode"`
	Matches    []Match  `json:"matches"`
	Candidates []string `json:"candidates,omitempty"`
}

const schema = `
create table decls(
	id         integer primary key,
	name       text not null,
	qualname   text not null,
	kind       text not null,
	signature  text not null,
	docstring  text not null,
	file       text not null,
	line       integer not null,
	end_line   integer not null,
	key        text not null,
	unresolved integer not null,
	final      text not null
);
create table targets(
	id  integer primary key,
	key text not null
);
create table edge_kinds(
	id   integer primary key,
	name text not null
);
create table edges(
	src  integer not null,
	kind integer not null,
	dst  integer not null,
	primary key(src, kind, dst)
) without rowid;
create virtual table fts using fts5(
	name, signature, docstring, examples,
	tokenize='porter unicode61'
);
insert into fts(fts, rank) values('rank', 'bm25(10.0, 3.0, 1.0, 2.0)');
`

// Builder writes a new index. It writes
// to a temporary file and renames it into
// place on Close, so a failed build never
// leaves a partial index.
type Builder struct {
	path string
	tmp  string
	db   *sql.DB
	tx   *sql.Tx
	decl *sql.Stmt
	fts  *sql.Stmt
	edge *sql.Stmt
	tok  Tokenizer
	done bool
	last int64 // id of the last declaration added

	targets map[string]int64
	kinds   map[string]int64
}

var errBuilderClosed = errors.New("indexing: builder is closed")

// Create starts building the index at path.
func Create(path string, tok Tokenizer) (*Builder, error) {
	tmp := path + ".tmp"
	if err := os.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	db, err := sql.Open("sqlite", sqliteDSN(tmp, url.Values{
		"_pragma": {"journal_mode(off)", "synchronous(off)"},
	}))
	if err != nil {
		if cleanupErr := os.Remove(tmp); cleanupErr != nil && !errors.Is(cleanupErr, os.ErrNotExist) {
			return nil, errors.Join(err, cleanupErr)
		}
		return nil, err
	}
	b := &Builder{
		path: path, tmp: tmp, db: db, tok: tok,
		targets: make(map[string]int64),
		kinds:   make(map[string]int64),
	}
	if _, err := db.Exec(schema); err != nil {
		return nil, b.fail(err)
	}
	if _, err := db.Exec(fmt.Sprintf("pragma user_version = %d", SchemaVersion)); err != nil {
		return nil, b.fail(err)
	}
	b.tx, err = db.Begin()
	if err != nil {
		return nil, b.fail(err)
	}
	b.decl, b.fts, b.edge, err = prepare(b.tx)
	if err != nil {
		return nil, b.fail(err)
	}
	return b, nil
}

// prepare prepares in tx the statements that insert uses.
func prepare(tx *sql.Tx) (decl, fts, edge *sql.Stmt, err error) {
	decl, err = tx.Prepare(`insert into decls(id, name, qualname, kind, signature, docstring, file, line, end_line, key, unresolved, final)
		values(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err == nil {
		fts, err = tx.Prepare(`insert into fts(rowid, name, signature, docstring, examples) values(?, ?, ?, ?, ?)`)
	}
	if err == nil {
		edge, err = tx.Prepare(`insert or ignore into edges(src, kind, dst) values(?, ?, ?)`)
	}
	return decl, fts, edge, err
}

// insert adds r as the declaration id with the statements that prepare makes.
// number numbers an edge kind (if kind) or target.
func insert(decl, fts, edge *sql.Stmt, tok Tokenizer, id int64, r Record, number func(kind bool, s string) (int64, error)) error {
	if _, err := decl.Exec(id, r.Name, r.Qualname, r.Kind, r.Signature, r.Docstring, r.File, r.Line, r.EndLine, r.key(), r.Unresolved, final(r.Name)); err != nil {
		return err
	}
	if _, err := fts.Exec(id, shadow(tok, r.Name), shadow(tok, r.Signature), r.Docstring, r.Examples); err != nil {
		return err
	}
	for _, e := range r.Edges {
		kind, err := number(true, e.Kind)
		if err != nil {
			return err
		}
		dst, err := number(false, e.To)
		if err != nil {
			return err
		}
		if _, err := edge.Exec(id, kind, dst); err != nil {
			return err
		}
	}
	return nil
}

// key returns the Key of r, or its Name if it has none.
func (r Record) key() string {
	return cmp.Or(r.Key, r.Name)
}

// Add indexes one declaration and its edges.
func (b *Builder) Add(r Record) error {
	if b.done || b.decl == nil || b.fts == nil {
		return errBuilderClosed
	}
	err := insert(b.decl, b.fts, b.edge, b.tok, b.last+1, r, func(kind bool, s string) (int64, error) {
		if kind {
			return b.number(b.kinds, "insert into edge_kinds(id, name) values(?, ?)", s)
		}
		return b.number(b.targets, "insert into targets(id, key) values(?, ?)", s)
	})
	if err != nil {
		return err
	}
	b.last++
	return nil
}

func (b *Builder) number(seen map[string]int64, insert, s string) (int64, error) {
	if id, ok := seen[s]; ok {
		return id, nil
	}
	id := int64(len(seen) + 1)
	if _, err := b.tx.Exec(insert, id, s); err != nil {
		return 0, err
	}
	seen[s] = id
	return id, nil
}

// Abort abandons a build. It is safe
// to call more than once and after a
// successful Close.
func (b *Builder) Abort() error {
	if b.done {
		return nil
	}
	b.done = true

	var errs []error
	if err := b.closeStatements(); err != nil {
		errs = append(errs, err)
	}
	if b.tx != nil {
		if err := b.tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			errs = append(errs, err)
		}
		b.tx = nil
	}
	if b.db != nil {
		if err := b.db.Close(); err != nil {
			errs = append(errs, err)
		}
		b.db = nil
	}
	if b.tmp != "" {
		if err := os.Remove(b.tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (b *Builder) closeStatements() error {
	var errs []error
	for _, stmt := range []*sql.Stmt{b.decl, b.fts, b.edge} {
		if stmt != nil {
			if err := stmt.Close(); err != nil {
				errs = append(errs, err)
			}
		}
	}
	b.decl = nil
	b.fts = nil
	b.edge = nil
	return errors.Join(errs...)
}

func (b *Builder) fail(err error) error {
	if cleanupErr := b.Abort(); cleanupErr != nil {
		return errors.Join(err, cleanupErr)
	}
	return err
}

// Close commits the index and moves it into place.
func (b *Builder) Close() error {
	if b.done || b.tx == nil || b.db == nil {
		return errBuilderClosed
	}
	if err := b.tx.Commit(); err != nil {
		return b.fail(err)
	}
	b.tx = nil
	if err := b.closeStatements(); err != nil {
		return b.fail(err)
	}
	for _, s := range []string{
		"create index decls_name on decls(name)",
		"create index decls_final on decls(final)",
		"create index decls_key on decls(key)",
		"insert into fts(fts) values('optimize')",
	} {
		if _, err := b.db.Exec(s); err != nil {
			return b.fail(err)
		}
	}
	if err := b.db.Close(); err != nil {
		return b.fail(err)
	}
	b.db = nil
	if err := os.Rename(b.tmp, b.path); err != nil {
		return b.fail(err)
	}
	b.done = true
	return nil
}

// shadow returns the terms of text as tok splits
// them, separated by spaces.
func shadow(tok Tokenizer, text string) string {
	return strings.Join(tok.Tokenize(text), " ")
}

func final(name string) string {
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		name = name[i+1:]
	}
	return strings.ToLower(name)
}

// Index is an open, read-only index.
type Index struct {
	db       *sql.DB
	tok      Tokenizer
	selected *totals // of the visible declarations, if not every one is
}

// sqliteDSN constructs a file URI without allowing
// characters in path to be interpreted as URI syntax.
// OmitHost is needed to preserve relative paths as
// relative SQLite filenames rather than turning their
// first component into a URI authority.
func sqliteDSN(path string, query url.Values) string {
	u := url.URL{
		Scheme:   "file",
		Path:     path,
		RawQuery: query.Encode(),
		OmitHost: true,
	}
	return u.String()
}

// Open opens the index at path.
func Open(path string, tok Tokenizer) (*Index, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", sqliteDSN(path, url.Values{
		"immutable": {"1"},
		"mode":      {"ro"},
	}))
	if err != nil {
		return nil, err
	}
	var v int
	if err := db.QueryRow("pragma user_version").Scan(&v); err != nil {
		db.Close()
		return nil, err
	}
	if v != SchemaVersion {
		db.Close()
		return nil, fmt.Errorf("%s: schema version %d, want %d", path, v, SchemaVersion)
	}
	return &Index{db: db, tok: tok}, nil
}

func (ix *Index) Close() error {
	return ix.db.Close()
}

// Lookup resolves an exact name or key. The mode
// is "exact" when a declaration has it, and "miss"
// otherwise, with every name that has the same final
// dotted component as its candidates.
func (ix *Index) Lookup(name string) (*Envelope, error) {
	rows, err := ix.db.Query(`select name, qualname, kind, signature, docstring, file, line, end_line, key, unresolved
		from decls d where (name = ?1 or key = ?1) and `+ix.visible("d.id")+` order by `+ix.position("d.id"), name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var matches []Match
	for rows.Next() {
		var m Match
		if err := rows.Scan(&m.Name, &m.Qualname, &m.Kind, &m.Signature, &m.Docstring, &m.File, &m.Line, &m.EndLine, &m.Key, &m.Unresolved); err != nil {
			return nil, err
		}
		if m.Key == m.Name {
			m.Key = ""
		}
		matches = append(matches, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(matches) > 0 {
		return &Envelope{Mode: "exact", Matches: matches}, nil
	}

	candidates, err := ix.candidates(final(name))
	if err != nil {
		return nil, err
	}
	return &Envelope{Mode: "miss", Matches: []Match{}, Candidates: candidates}, nil
}

// Edges returns the edges out of the declarations
// with the given key, ordered by kind and target.
func (ix *Index) Edges(key string) ([]Edge, error) {
	rows, err := ix.db.Query(`select distinct t.key, k.name
		from decls d
		join edges e on e.src = d.id
		join edge_kinds k on k.id = e.kind
		join targets t on t.id = e.dst
		where d.key = ? and `+ix.visible("d.id")+` order by k.name, t.key`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Edge
	for rows.Next() {
		var e Edge
		if err := rows.Scan(&e.To, &e.Kind); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Sources returns the keys of the declarations with an edge of
// the given kind to key, in order. It reads every edge.
func (ix *Index) Sources(key, kind string) ([]string, error) {
	rows, err := ix.db.Query(`select distinct d.key
		from targets t
		join edges e on e.dst = t.id
		join edge_kinds k on k.id = e.kind
		join decls d on d.id = e.src
		where t.key = ? and k.name = ? and `+ix.visible("d.id")+` order by d.key`, key, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (ix *Index) candidates(final string) ([]string, error) {
	rows, err := ix.db.Query(`select distinct name from decls d
		where final = ? and `+ix.visible("d.id")+` order by name`, final)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// SearchN ranks declarations by BM25 against the query terms and
// returns the n best, or all of them if n is negative. Results
// carry a docstring snippet rather than the full docstring; use
// Lookup for the full record.
func (ix *Index) SearchN(query string, n int) (*Envelope, error) {
	return Search(query, n, ix)
}

// The parameters of FTS5's bm25.
const (
	bm25K1 = 1.2
	bm25B  = 0.75
)

// A posting is a declaration that has a term.
type posting struct {
	id   int64
	pos  int64   // orders the declarations of an index
	rank float64 // of the term alone, as its index ranks it
	size float64 // terms in the declaration
}

// A hit is a declaration that has a term of the query.
type hit struct {
	index int
	id    int64
	pos   int64 // orders the declarations of an index
	score float64
	named bool // the query is its name or key
}

// Search ranks the declarations of the indexes together, as
// SearchN ranks those of one, and returns the n best, or all of
// them if n is negative. The indexes must have the same tokenizer.
//
// A score is the BM25 of the declaration in the union of the
// indexes. Each index ranks by its own statistics: a term that is
// in most of a small index counts for little there, however rare
// it is in the others, so the ranks of two indexes do not compare.
// Search takes the frequency of each term in each declaration back
// out of the rank its index gave it, and scores it by how rare the
// term is and how long declarations are in all the indexes.
//
// A declaration that has the query as its name or key is before
// the others: its terms are those of every longer name that
// contains it, and BM25 does not tell them apart by much.
func Search(query string, n int, indexes ...*Index) (*Envelope, error) {
	env := &Envelope{Mode: "search", Matches: []Match{}}
	if len(indexes) == 0 {
		return env, nil
	}
	var terms []string
	for _, t := range indexes[0].tok.Tokenize(query) {
		if !slices.Contains(terms, t) {
			terms = append(terms, t)
		}
	}
	if len(terms) == 0 {
		return env, nil
	}

	var rows, size float64 // of all the indexes
	local := make([]*stats, len(indexes))
	for i, ix := range indexes {
		var err error
		if local[i], err = ix.stats(terms); err != nil {
			return nil, err
		}
		rows += local[i].visible.rows
		size += local[i].visible.size
	}

	scores := make([]map[int64]*hit, len(indexes))
	for i := range indexes {
		scores[i] = make(map[int64]*hit)
	}
	for t := range terms {
		var with float64
		for i := range indexes {
			with += float64(len(local[i].postings[t]))
		}
		weight := idf(rows, with)
		for i := range indexes {
			st := local[i]
			localWeight := idf(st.all.rows, st.with[t])
			for _, p := range st.postings[t] {
				// rank = weight × f×(k1+1) / (f +
				// k), for the frequency f of the
				// term in the declaration, with the
				// statistics of every declaration
				// that the database has.
				r := p.rank / localWeight
				// The column weights are integers. Undo rounding from
				// the physical rank so adding hidden rows cannot break
				// a tie in the selection.
				f := math.Round(r * st.all.norm(p.size) / (bm25K1 + 1 - r))
				k := bm25K1 * (1 - bm25B + bm25B*p.size*rows/size)
				h := scores[i][p.id]
				if h == nil {
					h = &hit{index: i, id: p.id, pos: p.pos}
					scores[i][p.id] = h
				}
				h.score += weight * f * (bm25K1 + 1) / (f + k)
			}
		}
	}

	var hits []hit
	for i, ix := range indexes {
		named, err := ix.named(strings.TrimSpace(query))
		if err != nil {
			return nil, err
		}
		for _, h := range scores[i] {
			h.named = slices.Contains(named, h.id)
			hits = append(hits, *h)
		}
	}
	slices.SortFunc(hits, func(a, b hit) int {
		if a.named != b.named {
			if a.named {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.index, b.index), cmp.Compare(a.pos, b.pos))
	})
	if n >= 0 && len(hits) > n {
		hits = hits[:n]
	}

	want := make([][]int64, len(indexes))
	for _, h := range hits {
		want[h.index] = append(want[h.index], h.id)
	}
	found := make([]map[int64]Match, len(indexes))
	for i, ix := range indexes {
		var err error
		if found[i], err = ix.matches(matchExpr(terms), want[i]); err != nil {
			return nil, err
		}
	}
	for _, h := range hits {
		m := found[h.index][h.id]
		m.Score = h.score
		env.Matches = append(env.Matches, m)
	}
	return env, nil
}

// named returns the ids of the declarations with the name or key.
func (ix *Index) named(name string) ([]int64, error) {
	rows, err := ix.db.Query("select id from decls d where (name = ?1 or key = ?1) and "+ix.visible("d.id"), name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// idf is the weight FTS5's bm25 gives a term that with of rows
// declarations have.
func idf(rows, with float64) float64 {
	if w := math.Log((rows - with + 0.5) / (with + 0.5)); w > 0 {
		return w
	}
	return 1e-6
}

// totals are the sizes of an index.
type totals struct {
	rows float64 // declarations
	size float64 // terms in them
}

// norm is the k of BM25 for a declaration of size terms.
func (t totals) norm(size float64) float64 {
	return bm25K1 * (1 - bm25B + bm25B*size*t.rows/t.size)
}

// stats are what Search needs of an index for some terms.
type stats struct {
	all      totals      // of every declaration in the database
	visible  totals      // of the declarations of the index
	with     []float64   // by term, the declarations in the database that have it
	postings [][]posting // by term, the declarations of the index that have it
}

// stats reads the statistics of the terms in one
// transaction, so that ranks and totals agree while a
// Store publishes.
func (ix *Index) stats(terms []string) (*stats, error) {
	tx, err := ix.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	st := new(stats)
	if st.all, err = readTotals(tx); err != nil {
		return nil, err
	}
	st.visible = st.all
	if ix.selected != nil {
		st.visible = *ix.selected
	}
	for _, t := range terms {
		ps, with, err := ix.postings(tx, t)
		if err != nil {
			return nil, err
		}
		st.postings = append(st.postings, ps)
		st.with = append(st.with, with)
	}
	return st, nil
}

// readTotals reads the record FTS5 keeps of
// its averages: the number of rows, then the
// number of terms in each column, as varints.
// A database that never had a row has none.
func readTotals(tx *sql.Tx) (totals, error) {
	var block []byte
	err := tx.QueryRow("select block from fts_data where id = 1").Scan(&block)
	if errors.Is(err, sql.ErrNoRows) {
		return totals{}, nil
	}
	if err != nil {
		return totals{}, fmt.Errorf("indexing: totals: %w", err)
	}
	var t totals
	t.rows, block = varint(block)
	for len(block) > 0 {
		var n float64
		n, block = varint(block)
		t.size += n
	}
	return t, nil
}

// postings returns the declarations of ix that have the term, and the number of
// declarations in the database that have it.
func (ix *Index) postings(tx *sql.Tx, term string) ([]posting, float64, error) {
	rows, err := tx.Query(`select fts.rowid, -rank, s.sz, `+ix.visible("fts.rowid")+`, `+ix.position("fts.rowid")+`
		from fts join fts_docsize s on s.id = fts.rowid
		where fts match ?`, matchExpr([]string{term}))
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []posting
	var with float64
	for rows.Next() {
		var p posting
		var sizes []byte
		var visible bool
		var pos sql.NullInt64 // of a declaration that is not visible
		if err := rows.Scan(&p.id, &p.rank, &sizes, &visible, &pos); err != nil {
			return nil, 0, err
		}
		with++
		if !visible {
			continue
		}
		p.pos = pos.Int64
		p.size = docsize(sizes)
		out = append(out, p)
	}
	return out, with, rows.Err()
}

// docsize sums the varints of a row of
// fts_docsize: the number of terms in
// each column of a declaration.
func docsize(b []byte) float64 {
	var size float64
	for len(b) > 0 {
		var n float64
		n, b = varint(b)
		size += n
	}
	return size
}

// varint reads one SQLite varint from the front of b: seven bits
// to a byte, most significant first, and all eight of a ninth.
func varint(b []byte) (float64, []byte) {
	var v uint64
	for i, c := range b {
		if i == 8 {
			return float64(v<<8 | uint64(c)), b[9:]
		}
		v = v<<7 | uint64(c&0x7f)
		if c < 0x80 {
			return float64(v), b[i+1:]
		}
	}
	return float64(v), nil
}

// matches returns the declarations with the given ids as Search
// reports them, with the snippet that expr selects.
func (ix *Index) matches(expr string, ids []int64) (map[int64]Match, error) {
	out := make(map[int64]Match, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	query := `select d.id, d.name, d.qualname, d.kind, d.signature, d.file, d.line,
			d.end_line, d.key, d.unresolved, snippet(fts, 2, '', '', '…', 16)
		from fts join decls d on d.id = fts.rowid
		where fts match ?`
	// Always restrict materialization to
	// the requested rows. For a large list,
	// unary + keeps SQLite from restarting
	// the FTS search for each id.
	rowid := "fts.rowid"
	if len(ids) > 500 {
		rowid = "+fts.rowid"
	}
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	query += " and " + rowid + " in (select value from json_each(?))"
	rows, err := ix.db.Query(query, expr, string(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var m Match
		if err := rows.Scan(&id, &m.Name, &m.Qualname, &m.Kind, &m.Signature, &m.File, &m.Line,
			&m.EndLine, &m.Key, &m.Unresolved, &m.Snippet); err != nil {
			return nil, err
		}
		if m.Key == m.Name {
			m.Key = ""
		}
		out[id] = m
	}
	return out, rows.Err()
}

func matchExpr(terms []string) string {
	quoted := make([]string, len(terms))
	for i, t := range terms {
		quoted[i] = `"` + strings.ReplaceAll(t, `"`, `""`) + `"`
	}
	return strings.Join(quoted, " OR ")
}
