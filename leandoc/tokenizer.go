package main

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

type LeanTokenizer struct{}

// Tokenize splits text into the terms of the index. A name gives its
// parts and itself. A symbol gives the word Mathlib names it by, so
// that "∑ ≤" finds sum_le_sum and a statement with those symbols. A
// symbol with no such word gives nothing, and ends the word before it.
func (LeanTokenizer) Tokenize(text string) []string {
	var tokens []string
	for field := range strings.FieldsSeq(text) {
		runes := []rune(field)
		for i := 0; i < len(runes); {
			word := inWord(runes, i)
			j := i + 1
			for j < len(runes) && inWord(runes, j) == word {
				j++
			}
			if run := string(runes[i:j]); word {
				tokens = addWordTokens(tokens, run)
			} else {
				tokens = addSymbolTokens(tokens, run, j-i == len(runes))
			}
			i = j
		}
	}
	return tokens
}

// inWord reports whether runes[i] is part of a name or a word: a
// letter, a number, or what joins them in Nat.add_comm, zero_add', and
// eight-knot. A hyphen that joins nothing is a symbol, as in "->".
func inWord(runes []rune, i int) bool {
	r := runes[i]
	alnum := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) }
	if r == '-' {
		return i > 0 && i+1 < len(runes) && alnum(runes[i-1]) && alnum(runes[i+1])
	}
	return alnum(r) || strings.ContainsRune("._'", r)
}

func addWordTokens(tokens []string, w string) []string {
	w = strings.Trim(w, "._'-")
	wLower := strings.ToLower(w)
	if !isWord(wLower) || leanStopWords[wLower] {
		return tokens
	}
	hasDot := strings.Contains(w, ".")
	for part := range strings.SplitSeq(w, ".") {
		part = strings.Trim(part, "_")
		partLower := strings.ToLower(part)
		if !isWord(partLower) || leanStopWords[partLower] {
			continue
		}
		hasUnderscore := strings.Contains(part, "_")
		if hasUnderscore {
			for sub := range strings.SplitSeq(part, "_") {
				subLower := strings.ToLower(sub)
				if !isWord(subLower) || leanStopWords[subLower] {
					continue
				}
				tokens = addCamelTokens(tokens, sub)
			}
			tokens = append(tokens, partLower)
		} else {
			tokens = addCamelTokens(tokens, part)
		}
	}
	if hasDot {
		tokens = append(tokens, wLower)
	}
	return tokens
}

// addSymbolTokens adds the words for a run of symbols: the word for
// the run if it has one, as "<=" does, and failing that the word for
// each of its symbols. ASCII punctuation is an operator only where it
// stands alone: "a + b" has one, and "a/b", "*bold*", and "(x)" have
// none.
func addSymbolTokens(tokens []string, run string, alone bool) []string {
	if word, ok := symbolWords[run]; ok {
		if word != "" && (alone || run[0] >= utf8.RuneSelf) {
			tokens = append(tokens, word)
		}
		return tokens
	}
	for _, r := range run {
		if word := symbolWords[string(r)]; word != "" && r >= utf8.RuneSelf {
			tokens = append(tokens, word)
		}
	}
	return tokens
}

// symbolWords gives the words Mathlib's naming convention has for
// symbols. A connective whose word is a stop word is left out, and so
// are symbols whose word depends on what they are applied to.
var symbolWords = map[string]string{
	"∑": "sum", "∏": "prod", "∫": "integral",
	"≤": "le", "≥": "ge", "<": "lt", ">": "gt", "=": "eq", "≠": "ne",
	"<=": "le", ">=": "ge", "!=": "ne", "==": "beq",
	"+": "add", "*": "mul", "^": "pow", "∣": "dvd", "•": "smul", "∘": "comp",
	"∈": "mem", "∉": "notmem", "∅": "empty",
	"∪": "union", "∩": "inter", "⊆": "subset", "⊂": "ssubset", "⊇": "superset", "⊃": "ssuperset",
	"⋃": "iunion", "⋂": "iinter", "⊔": "sup", "⊓": "inf", "⨆": "isup", "⨅": "iinf",
	"⊤": "top", "⊥": "bot", "∞": "infty", "√": "sqrt", "‖": "norm",
	"∀": "forall", "∃": "exists", "↔": "iff", "<->": "iff",
	// Not the comparisons they contain.
	":=": "", "=>": "", "->": "", "<-": "",
}

func addCamelTokens(tokens []string, s string) []string {
	camel := splitCamel(s)
	lower := strings.ToLower(s)
	if len(camel) > 1 {
		tokens = append(tokens, lower)
	}
	for _, c := range camel {
		if isWord(c) && !leanStopWords[c] {
			tokens = append(tokens, c)
		}
	}
	return tokens
}

func splitCamel(s string) []string {
	var parts []string
	var buf strings.Builder
	var prevLower bool
	for _, r := range s {
		if unicode.IsUpper(r) && prevLower && buf.Len() > 0 {
			parts = append(parts, buf.String())
			buf.Reset()
		}
		buf.WriteRune(unicode.ToLower(r))
		prevLower = unicode.IsLower(r)
	}
	if buf.Len() > 0 {
		parts = append(parts, buf.String())
	}
	return parts
}

// isWord reports whether s is worth a term. One ASCII character is
// not: it is a variable. One letter that is not ASCII is, as ζ is.
func isWord(s string) bool {
	if utf8.RuneCountInString(s) < 2 {
		r, _ := utf8.DecodeRuneInString(s)
		return r >= utf8.RuneSelf && unicode.IsLetter(r)
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

// Hand-curated; should be replaced with
// corpus-derived frequency cutoff.
var leanStopWords = map[string]bool{
	"an": true, "the": true, "in": true, "of": true,
	"to": true, "for": true, "is": true, "and": true,
	"or": true, "with": true, "by": true, "at": true, "from": true,
	"that": true, "this": true, "it": true, "not": true, "but": true,
	"if": true, "then": true, "else": true, "do": true,
	"let": true, "have": true, "show": true, "fun": true,
	"match": true, "return": true, "where": true,
	"import": true, "open": true, "section": true,
	"end": true, "namespace": true, "variable": true,
	"sorry": true, "rfl": true,
	"set_option": true, "deriving": true,
}
