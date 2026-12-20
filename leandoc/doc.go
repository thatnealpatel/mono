// Leandoc answers questions about the declarations of a Lean project,
// its packages, and its toolchain: what matches a description, what a
// name is, what it refers to, and what refers to it. Answers are JSON
// on stdout.
//
//	leandoc [-C DIR] query [-project] QUERY...
//	leandoc [-C DIR] decl SYMBOL
//	leandoc [-C DIR] refs to|from SYMBOL
//	leandoc [-C DIR] view [-addr ADDRESS] [-port PORT]
//	leandoc help [query|decl|refs|view]
//
// The project is the one the working directory is in, or DIR is in:
// the nearest directory, going up, with a lean-toolchain. Only view
// starts a server; the rest read the index and exit.
//
// To read an existing build from a fresh workspace, select it explicitly:
//
//	leandoc -C /path/to/built/project decl Nat.add_comm
//
// Relative file names refer to that project root. The workspace's own
// changes are visible only after building and querying the workspace.
//
// Answers come from the compiled modules, not the sources. Only what
// lake build has built is found. A reference is a name in the term Lean
// elaborated, so it includes what tactics, notation, and instances put
// there, which a search of the source does not see.
//
// # Searching
//
// The query command is a BM25 search:
//
//	leandoc query sum of nonnegative terms
//
// It answers "mode": "search" with every match, best first. It is never
// cut short; pipe it through jq. A match has name, kind, signature,
// file, line, end_line, and a snippet of the docstring. The order is
// the ranking; there is no score.
//
// The project, its dependencies, and the toolchain are ranked together,
// as one corpus: a word counts by how rare it is in all of them. A
// declaration whose name or key is QUERY is first. With -project the
// matches are those of the project alone. This does not build indexes
// for dependencies or the toolchain:
//
//	leandoc query -project strip trace
//
// A symbol in QUERY is searched as the word Mathlib names it by: "∑ ≤"
// finds sum_le_sum, and statements that have those symbols, as "sum le"
// does. An ASCII operator such as + or = is one only where it stands
// alone, and brackets, arrows, and logical connectives have no word. A
// letter such as ζ is a word. A docstring is searched by its words
// only.
//
// A word of QUERY that starts with "-" is taken for a flag, and
// -project is the only one. After "--" every argument is a word.
//
// # Reading a declaration
//
// The decl command looks SYMBOL up exactly, as a name or as a key:
//
//	leandoc decl Finset.sum_le_sum
//
// It answers "mode": "exact" with one match for each declaration of
// that name. A match has name, kind, signature, docstring, file, line,
// end_line, and body, the source lines of the declaration. A miss
// answers "mode": "miss" with candidates, the names that share the last
// dotted component.
//
// A module with module docstrings has a match too, of kind "module",
// under the name of the module: its docstring is all of them, and its
// lines are the first, the header of the file. So a query finds what a
// file header cites.
//
// The lines from line to end_line are the declaration as Lean ranges
// it, and body is those lines. They start at the docstring and the
// attributes where there are any, not at the keyword.
//
// A key is the name, except for a private declaration, whose match has
// both. A declaration that an attribute such as to_additive generated
// has the lines that generated it as its body. One that Lean made on
// demand, such as X.eq_def or X.congr_simp, has the file and lines of
// X, whichever module first needed it.
//
// # Following references
//
// The refs command answers "mode": "refs" with key, the key SYMBOL
// stands for, and two lists of keys, proof and type:
//
//	leandoc refs from Nat.add_comm
//	leandoc refs to Nat.add_comm
//
// With from, they are the keys SYMBOL mentions in its proof term and in
// its statement. With to, they are the declarations that mention SYMBOL
// in their proof terms and in their statements. Each key is a SYMBOL to
// pass back unchanged, to refs or to decl.
//
// SYMBOL is a key, or a name that only one declaration has. Anything
// else answers "mode": "miss" with candidates and no lists: the keys
// that share the name, or what a miss of decl would offer. So empty
// lists are a declaration with no references, never a name that was
// not found.
//
// One call is one step. The caller chooses which keys to follow and
// when to stop.
//
// A ref says the term mentions the key, not that the proof needs it.
// With from, empty lists do not make a leaf: decl shows "unresolved":
// true where the proof was not loaded.
//
// With to, only the project is searched, not its packages or the
// toolchain. The answer is not cut short, and a name such as Nat has
// thousands of references to it.
//
// # Drawing a proof
//
// The view command serves a page that draws what a proof uses: pick a
// theorem, see the declarations its proof term mentions, and expand any
// of them in place. The address of the page holds the view, so a view
// is a link and Back undoes a change to one.
//
//	leandoc view -port 8000
//
//	-addr   address view listens on (default: 127.0.0.1)
//	-port   port view listens on (default: 8000)
//
// An agent sets what every open page shows by posting a view:
//
//	curl -d '{"root": "Nat.add_comm", "reveal": ["Nat.succ_add"]}' localhost:8000/api/jump
//
// The fields are root; open, the keys whose refs are drawn; pin, the
// keys drawn whatever their kind; statements, to draw type refs too;
// all, to draw every kind and not only theorems and axioms; select; and
// reveal, the keys to bring into view by opening a shortest path to
// each from the root. The answer is the view as worked out, its graph,
// and the number of open pages.
//
// Only the keys in open have their refs drawn, and the root is no
// exception: a view of a root alone is one node. A view that cannot be
// read is refused and not drawn as another: a field that is not one of
// these, a key that is no declaration, a select the view does not
// draw, and a reveal the root does not reach are all errors.
//
// # Reference: indexing
//
// A project selects the compiled module versions visible in its build.
// Checkouts share declarations, references, and search terms for unchanged
// modules. A changed private proof can also invalidate its importers.
// Dependencies and the toolchain have their own indexes.
//
// The first query after a build extracts missing modules. Only one command
// extracts at a time; warm queries do not wait for it. Indexes live in the
// user cache, normally ~/.cache/leandoc.
//
// # Reference: flags and exit status
//
//	-C      a directory of the project, given first (default: working directory)
//
// An answer (including a miss) or help goes to stdout with status 0.
// Errors go to stderr with status 1. The flags -h, -help, and --help
// print brief usage to stderr with status 2.
//
// # Reference: routes of view
//
//	GET  /                 the page
//	GET  /api/search?q=    what query answers, cut to the best 30; also limit
//	GET  /api/decl?key=    what decl answers for a key or a name
//	GET  /api/graph?root=  the graph of a view; also open, pin, statements, all
//	                       open= and pin= once for each key; statements=1, all=1
//	POST /api/jump         set the view of every open page
//	GET  /api/events       the views posted, as a page listens for them
//
// Every answer under /api but the events is JSON, in the words of the
// commands. A failure is {"error": MESSAGE} with a status of 400 or
// more.
//
// /api/search leads with the declarations named q, and then those that
// share its last component. /api/decl adds two fields to each match:
// html, the docstring as a page shows it, and links, the refs from the
// match, each with its key, name, and kind, with proof and type to say
// which list of refs it is in, and with known, false for a key that is
// in no index. A miss has the status 404. The nodes and edges of a
// graph use the same fields.
//
// # Security
//
// Leandoc provides no security properties. The view command serves
// anyone who can reach its address.
package main
