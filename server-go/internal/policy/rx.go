package policy

import (
	"strings"
	"sync"
	"unicode"

	"github.com/dlclark/regexp2"
	"golang.org/x/text/unicode/norm"
)

// The plugin's patterns use look-around (Python re), which Go's regexp lacks: regexp2 runs them as written.

var rxCache sync.Map

// Rx compiles (and caches) a Python-style pattern. Invalid patterns never match.
func Rx(p string) *regexp2.Regexp {
	if v, ok := rxCache.Load(p); ok {
		return v.(*regexp2.Regexp)
	}
	r, err := regexp2.Compile(p, regexp2.None)
	if err != nil {
		r = nil
	}
	rxCache.Store(p, r)
	return r
}

// Match reports whether pattern p matches s.
func Match(p, s string) bool {
	r := Rx(p)
	if r == nil {
		return false
	}
	ok, _ := r.MatchString(s)
	return ok
}

// Find returns the groups of the first match (index 0 = whole match), nil when none.
func Find(p, s string) []string {
	r := Rx(p)
	if r == nil {
		return nil
	}
	m, _ := r.FindStringMatch(s)
	if m == nil {
		return nil
	}
	gs := m.Groups()
	out := make([]string, len(gs))
	for i, g := range gs {
		if len(g.Captures) > 0 {
			out[i] = g.String()
		}
	}
	return out
}

// FindAll returns the groups of every match.
func FindAll(p, s string) [][]string {
	r := Rx(p)
	if r == nil {
		return nil
	}
	var out [][]string
	m, _ := r.FindStringMatch(s)
	for m != nil {
		gs := m.Groups()
		row := make([]string, len(gs))
		for i, g := range gs {
			if len(g.Captures) > 0 {
				row[i] = g.String()
			}
		}
		out = append(out, row)
		m, _ = r.FindNextMatch(m)
	}
	return out
}

// Split splits s around pattern p.
func Split(p, s string) []string {
	r := Rx(p)
	if r == nil {
		return []string{s}
	}
	var out []string
	last := 0
	m, _ := r.FindStringMatch(s)
	rs := []rune(s)
	for m != nil {
		out = append(out, string(rs[last:m.Index]))
		last = m.Index + m.Length
		m, _ = r.FindNextMatch(m)
	}
	return append(out, string(rs[last:]))
}

// Replace replaces every match of p.
func Replace(p, s, with string) string {
	r := Rx(p)
	if r == nil {
		return s
	}
	out, err := r.Replace(s, with, -1, -1)
	if err != nil {
		return s
	}
	return out
}

// Norm: NFKC, lower case, letters and digits only (policy._norm).
func Norm(s string) string {
	s = strings.ToLower(norm.NFKC.String(s))
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.Mn, r) {
			if r == '_' {
				continue
			}
			b.WriteRune(r)
		}
	}
	return b.String()
}
