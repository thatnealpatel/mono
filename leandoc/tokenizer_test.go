package main

import (
	"slices"
	"testing"
)

func TestTokenize(t *testing.T) {
	tok := LeanTokenizer{}
	tests := []struct {
		name  string
		input string
		want  []string
	}{
		{
			name:  "dotted name",
			input: "List.map",
			want:  []string{"list", "map", "list.map"},
		},
		{
			name:  "camel case",
			input: "ContinuousOn",
			want:  []string{"continuouson", "continuous", "on"},
		},
		{
			name:  "underscore split",
			input: "map_append",
			want:  []string{"map", "append", "map_append"},
		},
		{
			name:  "dotted and camel",
			input: "Mathlib.Topology.ContinuousOn",
			want:  []string{"mathlib", "topology", "continuouson", "continuous", "on", "mathlib.topology.continuouson"},
		},
		{
			name:  "backtick wrapped",
			input: "`unit`",
			want:  []string{"unit"},
		},
		{
			name:  "paren wrapped",
			input: "(alpha)",
			want:  []string{"alpha"},
		},
		{
			name:  "stop words filtered",
			input: "by where let have sorry",
			want:  nil,
		},
		{
			name:  "symbols without a word",
			input: "→ ← ↦ := => -> <- ¬ ∧ ∨ ⟨ ⟩ / - ( ) ,",
			want:  nil,
		},
		{
			name:  "symbols by their Mathlib names",
			input: "∑ ≤ ↔ ∀ ∃ ∈ ∉ ≥ <= + =",
			want:  []string{"sum", "le", "iff", "forall", "exists", "mem", "notmem", "ge", "le", "add", "eq"},
		},
		{
			name:  "one letter that is not ASCII",
			input: "ζ",
			want:  []string{"ζ"},
		},
		{
			name:  "symbols beside words",
			input: "ζ(s) =0 a≤b ∑i, x<-y",
			want:  []string{"ζ", "le", "sum"},
		},
		{
			name:  "statement",
			input: "∑ i ∈ s, f i ≤ ∑ i ∈ s, g i",
			want:  []string{"sum", "mem", "le", "sum", "mem"},
		},
		{
			name:  "ASCII punctuation inside a word",
			input: "Proofs/Lemmas f(x)|y *bold* a+b",
			want:  []string{"proofs", "lemmas", "bold"},
		},
		{
			name:  "hyphenated",
			input: "eight-knot-local-q-33",
			want:  []string{"eight-knot-local-q-33"},
		},
		{
			name:  "subscript",
			input: "ZMod.χ₈",
			want:  []string{"zmod", "χ₈", "zmod.χ₈"},
		},
		{
			name:  "short tokens filtered",
			input: "a x",
			want:  nil,
		},
		{
			name:  "mixed real signature",
			input: "theorem AccPt.nhds_inter {x : α}",
			want:  []string{"theorem", "accpt", "acc", "pt", "nhds", "inter", "nhds_inter", "accpt.nhds_inter", "α"},
		},
		{
			name:  "all uppercase",
			input: "TFIDF BM25",
			want:  []string{"tfidf", "bm25"},
		},
		{
			name:  "underscore prefix",
			input: "_root_.Nat",
			want:  []string{"root", "nat", "root_.nat"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tok.Tokenize(tt.input)
			if !slices.Equal(got, tt.want) {
				t.Errorf("Tokenize(%q)\n got: %v\nwant: %v", tt.input, got, tt.want)
			}
		})
	}
}
