// Package indexing builds and queries a SQLite
// FTS5 index of documented declarations.
package indexing

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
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
	b.decl, err = b.tx.Prepare(`insert into decls(name, qualname, kind, signature, docstring, file, line, end_line, key, unresolved, final)
		values(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err == nil {
		b.fts, err = b.tx.Prepare(`insert into fts(rowid, name, signature, docstring, examples) values(?, ?, ?, ?, ?)`)
	}
	if err == nil {
		b.edge, err = b.tx.Prepare(`insert or ignore into edges(src, kind, dst) values(?, ?, ?)`)
	}
	if err != nil {
		return nil, b.fail(err)
	}
	return b, nil
}

// Add indexes one declaration and its edges.
func (b *Builder) Add(r Record) error {
	if b.done || b.decl == nil || b.fts == nil {
		return errBuilderClosed
	}
	key := r.Key
	if key == "" {
		key = r.Name
	}
	res, err := b.decl.Exec(r.Name, r.Qualname, r.Kind, r.Signature, r.Docstring, r.File, r.Line, r.EndLine, key, r.Unresolved, final(r.Name))
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	if _, err := b.fts.Exec(id, b.shadow(r.Name), b.shadow(r.Signature), r.Docstring, r.Examples); err != nil {
		return err
	}
	for _, e := range r.Edges {
		kind, err := b.number(b.kinds, "insert into edge_kinds(id, name) values(?, ?)", e.Kind)
		if err != nil {
			return err
		}
		dst, err := b.number(b.targets, "insert into targets(id, key) values(?, ?)", e.To)
		if err != nil {
			return err
		}
		if _, err := b.edge.Exec(id, kind, dst); err != nil {
			return err
		}
	}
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

func (b *Builder) shadow(text string) string {
	return strings.Join(b.tok.Tokenize(text), " ")
}

func final(name string) string {
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		name = name[i+1:]
	}
	return strings.ToLower(name)
}

// Index is an open, read-only index.
type Index struct {
	db  *sql.DB
	tok Tokenizer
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
		from decls where name = ?1 or key = ?1 order by id`, name)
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
		where d.key = ? order by k.name, t.key`, key)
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
		where t.key = ? and k.name = ? order by d.key`, key, kind)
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
	rows, err := ix.db.Query(`select distinct name from decls
		where final = ? order by name`, final)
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
	env := &Envelope{Mode: "search", Matches: []Match{}}
	terms := ix.tok.Tokenize(query)
	if len(terms) == 0 {
		return env, nil
	}
	rows, err := ix.db.Query(`select d.name, d.qualname, d.kind, d.signature, d.file, d.line,
			d.end_line, d.key, d.unresolved, snippet(fts, 2, '', '', '…', 16), -rank
		from fts join decls d on d.id = fts.rowid
		where fts match ? order by rank limit ?`, matchExpr(terms), n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var m Match
		if err := rows.Scan(&m.Name, &m.Qualname, &m.Kind, &m.Signature, &m.File, &m.Line,
			&m.EndLine, &m.Key, &m.Unresolved, &m.Snippet, &m.Score); err != nil {
			return nil, err
		}
		if m.Key == m.Name {
			m.Key = ""
		}
		env.Matches = append(env.Matches, m)
	}
	return env, rows.Err()
}

func matchExpr(terms []string) string {
	quoted := make([]string, len(terms))
	for i, t := range terms {
		quoted[i] = `"` + strings.ReplaceAll(t, `"`, `""`) + `"`
	}
	return strings.Join(quoted, " OR ")
}
