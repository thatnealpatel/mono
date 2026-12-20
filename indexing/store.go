package indexing

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"time"

	"modernc.org/sqlite"
)

// storeVersion is the user_version of a
// Store. It differs from SchemaVersion
// so that Open and OpenStore refuse each
// other's files.
const storeVersion = 1000 + SchemaVersion

// The declarations of an artifact have
// the ids from lo up to hi, which one
// transaction assigns. size counts the
// indexed terms.
const storeSchema = schema + `
create table artifacts(
	key  text primary key,
	lo   integer not null,
	hi   integer not null,
	size integer not null
);
create table shared(
	id  integer primary key,
	key text not null
);
create unique index targets_key on targets(key);
create unique index edge_kinds_name on edge_kinds(name);
create index decls_name on decls(name);
create index decls_final on decls(final);
create index decls_key on decls(key);
`

// busyTimeout is how long a connection
// waits for another to release a lock.
const (
	busyWait    = 10 * time.Second
	busyTimeout = "busy_timeout(10000)"
)

// Store is a database of immutable
// artifacts, each a list of records, that
// processes publish to concurrently.
// Select makes an Index of some of them.
type Store struct {
	path string
	db   *sql.DB
	tok  Tokenizer
}

// OpenStore opens the store at path, creating it if it
// does not exist.
func OpenStore(path string, tok Tokenizer) (*Store, error) {
	db, err := sql.Open("sqlite", sqliteDSN(path, url.Values{
		"_pragma": {busyTimeout, "synchronous(normal)"},
		"_txlock": {"immediate"},
	}))
	if err != nil {
		return nil, err
	}
	s := &Store{path: path, db: db, tok: tok}
	if err := s.init(); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return s, nil
}

// init creates the schema of an empty
// database, or checks that of an existing
// store, and puts it in WAL mode, so that
// readers do not wait for Publish. An
// existing store needs no write lock; the
// transaction of a creator excludes the
// others.
func (s *Store) init() error {
	v, err := s.version(s.db)
	if err != nil {
		return err
	}
	if v != storeVersion {
		if err := s.create(); err != nil {
			return err
		}
	}
	return s.wal()
}

// wal puts the store in WAL mode.
// Changing the mode fails at once,
// without the busy timeout, while another
// connection reads, so wal retries until
// the timeout.
func (s *Store) wal() error {
	var mode string
	if err := s.db.QueryRow("pragma journal_mode").Scan(&mode); err != nil || mode == "wal" {
		return err
	}
	deadline := time.Now().Add(busyWait)
	for {
		err := s.db.QueryRow("pragma journal_mode = wal").Scan(&mode)
		var e *sqlite.Error
		if err == nil || !errors.As(err, &e) || e.Code()&0xff != 5 || time.Now().After(deadline) { // SQLITE_BUSY
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// create creates the schema of an empty database.
func (s *Store) create() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	v, err := s.version(tx)
	if err != nil || v == storeVersion {
		return err
	}
	var n int
	if err := tx.QueryRow("select count(*) from sqlite_schema").Scan(&n); err != nil {
		return err
	}
	if n != 0 {
		return fmt.Errorf("%s: not an index store", s.path)
	}
	if _, err := tx.Exec(storeSchema); err != nil {
		return err
	}
	if _, err := tx.Exec(fmt.Sprintf("pragma user_version = %d", storeVersion)); err != nil {
		return err
	}
	return tx.Commit()
}

// version returns the user_version of the
// database, or an error if it is neither
// empty nor a store.
func (s *Store) version(q interface {
	QueryRow(string, ...any) *sql.Row
}) (int, error) {
	var v int
	if err := q.QueryRow("pragma user_version").Scan(&v); err != nil {
		return 0, err
	}
	if v != 0 && v != storeVersion {
		return 0, fmt.Errorf("%s: schema version %d, want store version %d", s.path, v, storeVersion)
	}
	return v, nil
}

// Close closes the store. Indexes it selected stay open.
func (s *Store) Close() error {
	return s.db.Close()
}

// Missing returns the keys, each once and in order, of the
// artifacts that the store does not have.
func (s *Store) Missing(keys []string) ([]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	list, err := json.Marshal(keys)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`select j.value from json_each(?) j
		where not exists (select 1 from artifacts a where a.key = j.value)
		group by j.value order by min(j.key)`, string(list))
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

// Publish adds the artifacts that the store does not have,
// in one transaction. An artifact with no records is present
// all the same.
func (s *Store) Publish(artifacts map[string][]Record) error {
	if len(artifacts) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	decl, fts, edge, err := prepare(tx)
	if err != nil {
		return err
	}
	defer decl.Close()
	defer fts.Close()
	defer edge.Close()

	numbers := make(map[[2]string]int64)
	number := func(kind bool, v string) (int64, error) {
		table, col := "targets", "key"
		if kind {
			table, col = "edge_kinds", "name"
		}
		if id, ok := numbers[[2]string{table, v}]; ok {
			return id, nil
		}
		if _, err := tx.Exec("insert or ignore into "+table+"("+col+") values(?)", v); err != nil {
			return 0, err
		}
		var id int64
		if err := tx.QueryRow("select id from "+table+" where "+col+" = ?", v).Scan(&id); err != nil {
			return 0, err
		}
		numbers[[2]string{table, v}] = id
		return id, nil
	}

	var next int64
	if err := tx.QueryRow("select coalesce(max(id), 0) + 1 from decls").Scan(&next); err != nil {
		return err
	}
	for _, key := range slices.Sorted(maps.Keys(artifacts)) {
		var present bool
		if err := tx.QueryRow("select exists(select 1 from artifacts where key = ?)", key).Scan(&present); err != nil {
			return err
		}
		if present {
			continue
		}
		lo := next
		for _, r := range artifacts[key] {
			if err := insert(decl, fts, edge, s.tok, next, r, number); err != nil {
				return err
			}
			if r.Shared {
				if _, err := tx.Exec("insert into shared(id, key) values(?, ?)", next, r.key()); err != nil {
					return err
				}
			}
			next++
		}
		size, err := sizes(tx, "select sz from fts_docsize where id >= ? and id < ?", lo, next)
		if err != nil {
			return err
		}
		if _, err := tx.Exec("insert into artifacts(key, lo, hi, size) values(?, ?, ?, ?)",
			key, lo, next, size); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// sizes sums the docsize of the rows of fts_docsize that query
// selects.
func sizes(q *sql.Tx, query string, args ...any) (float64, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var total float64
	for rows.Next() {
		var sz []byte
		if err := rows.Scan(&sz); err != nil {
			return 0, err
		}
		total += docsize(sz)
	}
	return total, rows.Err()
}

// visible returns an SQL condition that the
// declaration with the id that expr gives is
// in ix. An Index of a Store has those of
// some artifacts, less the Shared ones an
// earlier artifact has: the temporary table
// sel of its connection has the ids of each
// artifact, from lo up to hi, and hidden has
// the Shared ones.
func (ix *Index) visible(expr string) string {
	if ix.selected == nil {
		return "1"
	}
	return fmt.Sprintf("coalesce(%[1]s < (select hi from temp.sel where lo <= %[1]s order by lo desc limit 1) and %[1]s not in temp.hidden, 0)", expr)
}

// position returns an SQL expression that
// orders the declaration with the id that
// expr gives as the order of the selection,
// then of its artifact, would.
func (ix *Index) position(expr string) string {
	if ix.selected == nil {
		return expr
	}
	return fmt.Sprintf("(%[1]s + (select base - lo from temp.sel where lo <= %[1]s order by lo desc limit 1))", expr)
}

// Select returns an index of the artifacts with the
// keys, in order. It has the declarations of each,
// but of the Shared records with one Key only those
// of the first artifact that has any. It does not
// change as the store publishes, and stays open when
// the store closes.
func (s *Store) Select(keys []string) (*Index, error) {
	missing, err := s.Missing(keys)
	if err != nil {
		return nil, err
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("indexing: no artifact %q", missing[0])
	}
	db, err := sql.Open("sqlite", sqliteDSN(s.path, url.Values{
		"_pragma": {busyTimeout},
	}))
	if err != nil {
		return nil, err
	}
	// The temporary tables belong to one connection.
	db.SetMaxOpenConns(1)
	ix := &Index{db: db, tok: s.tok}
	if err := ix.choose(keys); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return ix, nil
}

// choose makes ix the selection of the
// artifacts with the keys.
func (ix *Index) choose(keys []string) error {
	tx, err := ix.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	list, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	// Each selection needs one interval per nonempty artifact, not a second copy
	// of its postings. base is its offset in selection order.
	if _, err := tx.Exec(`create temp table sel(lo integer primary key, hi integer not null, base integer not null, size integer not null);
		create temp table hidden(id integer primary key)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`insert into temp.sel
		select a.lo, a.hi, sum(a.hi-a.lo) over (order by j.ord) - (a.hi-a.lo), a.size
		from (select value, min(key) as ord from json_each(?) group by value) j
		join artifacts a on a.key=j.value where a.lo<a.hi`, string(list)); err != nil {
		return err
	}
	// A shared declaration can have several
	// owners. Suppress only the records in
	// later selected artifacts, never a genuine
	// name clash.
	if _, err := tx.Exec(`insert into temp.hidden
		select id from (
			select d.id, s.base, min(s.base) over (partition by d.key) as first
			from temp.sel s join shared d on d.id>=s.lo and d.id<s.hi
		) where base != first`); err != nil {
		return err
	}
	var sel totals
	if err := tx.QueryRow(`select total(hi-lo) - (select count(*) from temp.hidden), total(size) from temp.sel`).Scan(&sel.rows, &sel.size); err != nil {
		return err
	}
	size, err := sizes(tx, "select sz from fts_docsize where id in temp.hidden")
	if err != nil {
		return err
	}
	sel.size -= size
	if err := tx.Commit(); err != nil {
		return err
	}
	ix.selected = &sel
	return nil
}
