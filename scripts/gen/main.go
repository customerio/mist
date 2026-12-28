// Command gen writes random templates drawn from the SPEC.md grammar, with random
// data, in harvest.rb's format for oracle.mjs. Deterministic for a given seed.
//
//	go run ./scripts/gen -n 5000 -seed 1 > /tmp/generated.json
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
)

var (
	names = []string{"a", "b", "c", "x", "xs", "n", "s", "user", "items", "size", "first", "f-g", "f", "tz"}
	props = []string{"a", "b", "name", "id", "k", "size", "first", "last", "nested"}
	keys  = []string{"0", "1", "-1", "01", "b?", " a", "a b", "f-g"} // map keys that props can't reach
	// A bare "{" before a tag makes "{{%", which bails, so text uses "{ ".
	words  = []string{"", " ", "hi", "  \n ", "\t", "\u00a0", "é", "{ ", "}", "%", "<p>", "\r\n", "\u2003", "\u3000x"}
	blanks = []string{"", " ", "  ", "\n", " \t "}
	// Rarer blanks, most of which mist bails on between tokens.
	oddBlanks = []string{"\r", "\v", "\f", "\r\n", " \u00a0", "\u2003", "\u3000", "\u2028", "\u1680", "\ufeff", "\u180e", "\u0085", "\u202f"}
	dates     = []string{"'%Y-%m-%d'", "'%s'", "'%H:%M:%S.%L %N'", "'%a %b %e %-l%P %z'", "'%A %B %-d, %Y %I:%M %p'", "'%j %U %W %u %w %y %C %q'", "'%:z %^a %#B %_5d %-m%%'", "'%Q %'", "f"}
	zones     = []string{"'UTC'", "'America/New_York'", "'Asia/Kolkata'", "'Australia/Adelaide'", "'US/Pacific'", "-330", "300", "tz"}
)

type gen struct {
	r     *rand.Rand
	loops []loop
	data  map[string]any
	b     strings.Builder
	// wild templates also draw the constructs mist mostly bails on, which would bail
	// nearly every template if all of them could.
	wild bool
	// liquid is set inside a liquid tag, where a newline ends the line.
	liquid bool
}

// odd is a 1 in n chance in a wild template, and never in a tame one.
func (g *gen) odd(n int) bool { return g.wild && g.r.IntN(n) == 0 }

// mostly is true except for a 1 in n chance in a wild template, or 1 in 4n in a tame one.
func (g *gen) mostly(n int) bool {
	if g.wild {
		return g.r.IntN(n) > 0
	}
	return g.r.IntN(4*n) > 0
}

// loop is an enclosing for's variable and a guess at one of its items, nil if unknown.
type loop struct {
	name  string
	item  any
	small bool // every item is a small number, so it can bound a range
}

func (g *gen) pick(xs []string) string { return xs[g.r.IntN(len(xs))] }
func (g *gen) ws() string {
	b := g.pick(blanks)
	if g.odd(6) {
		b = g.pick(oddBlanks)
	}
	if g.liquid {
		return strings.ReplaceAll(b, "\n", " ")
	}
	return b
}
func (g *gen) pickF(xs []float64) float64 { return xs[g.r.IntN(len(xs))] }

func (g *gen) path() string {
	if len(g.loops) > 0 && g.r.IntN(8) == 0 {
		return "forloop." + g.pick([]string{"index", "index0", "rindex", "rindex0", "first", "last", "length", "name", "parentloop", "i"})
	}
	if g.mostly(3) {
		p, _ := g.typedPath()
		return p
	}
	var p string
	if len(g.loops) > 0 && g.r.IntN(2) == 0 {
		p = g.loops[g.r.IntN(len(g.loops))].name
	} else {
		p = g.pick(names)
	}
	for range g.r.IntN(3) {
		switch g.r.IntN(7) {
		case 0:
			p += fmt.Sprintf("[%d]", g.r.IntN(5)-2)
		case 1:
			p += fmt.Sprintf("[%q]", g.pick(props))
		case 4:
			p += "[" + g.pick([]string{"", " "}) + g.pick(names[:6]) + g.pick([]string{"", " "}) + "]"
		case 5:
			p += "." + g.pick([]string{"0", "1", "-1", "01", "b?", " a"})
		default:
			p += "." + g.pick(props)
		}
	}
	return p
}

// typedPath walks the data from a root it defines, so most steps hit a key, index or
// size rather than a scalar. It returns the path and the value it reaches; assigns and
// captures can still change what a root holds by the time it renders.
func (g *gen) typedPath() (string, any) {
	var p string
	var v any
	if len(g.loops) > 0 && g.r.IntN(2) == 0 {
		l := g.loops[g.r.IntN(len(g.loops))]
		p, v = l.name, l.item
	} else {
		var roots []string
		for _, k := range names {
			if _, ok := g.data[k]; ok {
				roots = append(roots, k)
			}
		}
		if len(roots) == 0 {
			return g.pick(names), nil
		}
		p = g.pick(roots)
		v = g.data[p]
	}
	for range g.r.IntN(4) {
		switch x := v.(type) {
		case map[string]any:
			if len(x) == 0 {
				return p, v
			}
			k := g.pick(sortedKeys(x))
			p, v = p+g.keyRef(k), x[k]
		case []any:
			if len(x) == 0 {
				return p, v
			}
			i := g.r.IntN(len(x))
			switch g.r.IntN(5) {
			case 0:
				p, i = p+".first", 0
			case 1:
				p, i = p+".last", len(x)-1
			case 2:
				p += fmt.Sprintf("[%d]", i-len(x))
			default:
				p += fmt.Sprintf("[%d]", i)
			}
			v = x[i]
		case string:
			if g.r.IntN(3) == 0 {
				return p + ".size", float64(len(x))
			}
			return p, v
		default:
			return p, v
		}
	}
	return p, v
}

func sortedKeys(m map[string]any) []string { return slices.Sorted(maps.Keys(m)) }

// keyRef is a step to map key k: .k where the key allows it, else ["k"].
func (g *gen) keyRef(k string) string {
	if g.r.IntN(3) > 0 && strings.Trim(k, "abcdefghijklmnopqrstuvwxyz0123456789-?") == "" {
		return "." + k
	}
	if g.r.IntN(2) == 0 {
		return "['" + k + "']"
	}
	return fmt.Sprintf("[%q]", k)
}

type found struct {
	path string
	v    any
}

// find returns paths, two steps deep at most, to the values in the data that match ok,
// from roots in names other than loop variables, and with items from loop variables'
// known items.
func (g *gen) find(names []string, items bool, ok func(any) bool) []found {
	var fs []found
	var walk func(p string, v any, depth int)
	walk = func(p string, v any, depth int) {
		if ok(v) {
			fs = append(fs, found{p, v})
		}
		if depth == 2 {
			return
		}
		switch x := v.(type) {
		case map[string]any:
			for _, k := range sortedKeys(x) {
				walk(p+g.keyRef(k), x[k], depth+1)
			}
		case []any:
			for i, e := range x {
				walk(p+fmt.Sprintf("[%d]", i), e, depth+1)
			}
		}
	}
	for _, l := range g.loops {
		if items && l.item != nil {
			walk(l.name, l.item, 0)
		}
	}
	for _, k := range names {
		if v, in := g.data[k]; in && !slices.ContainsFunc(g.loops, func(l loop) bool { return l.name == k }) {
			walk(k, v, 0)
		}
	}
	return fs
}

// bound is a range bound: a literal, or a path to a small number that no assign,
// capture or counter can rebind (liquidjs would build the whole range of a large one).
func (g *gen) bound() string {
	if g.r.IntN(2) == 0 {
		if g.odd(2) {
			return g.pick([]string{"2.5", "'2'", "-1.5", "'a'"})
		}
		return g.pick([]string{"1", "0", "-2", "3", "5"})
	}
	var small, seen []string
	for _, l := range slices.Backward(g.loops) { // an inner loop shadows an outer one
		if l.small && !slices.Contains(names[:6], l.name) && !slices.Contains(seen, l.name) {
			small = append(small, l.name)
		}
		seen = append(seen, l.name)
	}
	for _, f := range g.find(names[6:], false, func(v any) bool {
		f, ok := v.(float64)
		return ok && math.Abs(f) <= 20 && (f == math.Trunc(f) || g.r.IntN(4) == 0)
	}) {
		small = append(small, f.path)
	}
	if len(small) == 0 {
		return "2"
	}
	return g.pick(small)
}

// collection is a for loop's collection, mostly a range or a path to an array, and
// the loop it binds.
func (g *gen) collection(name string) (string, loop) {
	l := loop{name: name}
	if g.r.IntN(3) == 0 {
		l.item, l.small = 1.0, true
		return g.rangeLit(), l
	}
	arrs := g.find(names, true, func(v any) bool { _, ok := v.([]any); return ok })
	if len(arrs) == 0 || !g.mostly(2) {
		return g.path(), l
	}
	f := arrs[g.r.IntN(len(arrs))]
	if a := f.v.([]any); len(a) > 0 {
		l.item = a[g.r.IntN(len(a))]
	}
	return f.path, l
}

func (g *gen) rangeLit() string {
	ws := func() string { return g.pick([]string{"", "", " "}) }
	return "(" + ws() + g.bound() + ws() + ".." + ws() + g.bound() + ws() + ")"
}

// nonNil is expr, but only a wild template draws the nil literal.
func (g *gen) nonNil() string {
	for {
		if e := g.expr(); e != "nil" && e != "null" || g.odd(2) {
			return e
		}
	}
}

// outExpr is mostly a path to a scalar, since output bails on arrays, objects and nil.
func (g *gen) outExpr() string {
	if g.r.IntN(12) == 0 {
		return g.loose()
	}
	if g.mostly(2) {
		fs := g.find(names, true, func(v any) bool {
			switch v.(type) {
			case float64, string, bool:
				return true
			}
			return false
		})
		if len(fs) > 0 && g.r.IntN(3) > 0 {
			return fs[g.r.IntN(len(fs))].path
		}
	}
	return g.nonNil()
}

func (g *gen) expr() string {
	switch g.r.IntN(9) {
	case 0:
		if g.odd(3) {
			return fmt.Sprintf("'%s'", g.pick([]string{"}}", "%}", "a}}b", "{{ x }}", "{%", "-%}"}))
		}
		return fmt.Sprintf("'%s'", g.pick([]string{"", "a", "b", "A", "10", "2", "now", `it\'s`, `a\\b`, `\u00e9\n`, `\101\q`, `"`}))
	case 1:
		return g.pick([]string{fmt.Sprint(g.r.IntN(21) - 10), "1.5", "-0.25", "2.", "+3", "0.1", "10.0", "-2.5", "-1.5", "-3.75"})
	case 2:
		return g.pick([]string{"true", "false", "nil", "null"})
	case 3:
		if g.r.IntN(3) == 0 {
			if g.odd(3) {
				return fmt.Sprintf(`"%s"`, g.pick([]string{"}}", "x }} y", "%}", "{%- if %}"}))
			}
			return fmt.Sprintf(`"%s"`, g.pick([]string{"", "a", "b", "10", "it's", `a\"b`, `\n`, "'", "A", "now"}))
		}
		if g.r.IntN(8) == 0 {
			return g.rangeLit()
		}
	}
	return g.path()
}

// filters returns an optional chain of the supported built-in filters.
func (g *gen) filters() string {
	var f string
	for range g.r.IntN(3) {
		switch g.r.IntN(10) {
		case 9:
			// strip_html only on generated data: liquidjs hangs on an unclosed '<' after text.
			if f == "" {
				f = " | strip_html"
				continue
			}
			f += " | " + g.pick([]string{"where: '" + g.pick(props) + "'", "where: '" + g.pick(props) + "', " + g.expr(), "join", "join: " + g.expr(),
				"map: '" + g.pick(props) + "'", "sum", "sum: '" + g.pick(props) + "'", "sort", "sort: '" + g.pick(props) + "'",
				"find: '" + g.pick(props) + "'", "find: '" + g.pick(props) + "', " + g.expr(), "push: " + g.expr(), "reverse",
				"nope", "nope: " + g.expr(), "my_filter: " + g.expr() + ", " + g.expr(),
				"compact", "uniq", "sort_natural", "sort_natural: '" + g.pick(props) + "'", "concat: " + g.expr(), "url_decode", "base64_encode", "base64_decode",
				"hmac_sha256: " + g.expr(), "at_most: " + g.expr(), "replace_last: " + g.expr() + ", " + g.expr(), "remove_last: " + g.expr(),
				"has: '" + g.pick(props) + "'", "has: '" + g.pick(props) + "', " + g.expr(), "find_index: '" + g.pick(props) + "', " + g.expr(), "reject: '" + g.pick(props) + "'",
				"xml_escape", "cgi_escape", "uri_escape", "normalize_whitespace", "number_of_words", "number_of_words: " + g.pick([]string{"'cjk'", "'auto'", "n"}),
				"slugify", "slugify: " + g.pick([]string{"'raw'", "'pretty'", "'ascii'", "'latin'", "'none'", "s"}) + g.pick([]string{"", ", true", ", " + g.expr()}),
				"array_to_sentence_string", "array_to_sentence_string: " + g.expr(), "date_to_xmlschema", "date_to_rfc822", "date_to_string", "date_to_long_string",
				"date_to_string: 'ordinal'" + g.pick([]string{"", ", 'US'", ", s"}), "pop", "shift", "unshift: " + g.expr(), "group_by: '" + g.pick(props) + "'",
				g.pick([]string{"where_exp", "find_exp", "group_by_exp", "reject_exp", "find_index_exp", "has_exp"}) + ": '" + g.pick([]string{"x", "x", "a", "item"}) + "', '" + g.exp() + "'",
				"jsonify", "inspect", "to_integer", "sha256", "raw"})
		case 6, 7:
			f += " | " + g.pick([]string{"downcase", "upcase", "strip", "lstrip", "rstrip", "escape", "escape_once", "url_encode", "json", "first", "last",
				"strip_newlines", "newline_to_br", "size", "abs", "ceil", "floor", "round"})
		case 8:
			f += " | " + g.pick([]string{"append", "prepend", "replace", "replace_first", "remove", "remove_first", "strip", "truncate", "truncatewords", "split", "slice", "plus", "minus", "times", "divided_by", "modulo", "at_least", "round"}) + ": " + g.expr()
			if g.r.IntN(3) == 0 {
				f += ", " + g.expr()
			}
		case 0:
			f += " | default"
		case 5:
			f += " | date"
			if g.r.IntN(4) > 0 {
				f += ": " + g.pick(dates)
				if g.r.IntN(2) == 0 {
					f += ", " + g.pick(zones)
				}
			}
		case 1:
			af := g.pick([]string{"allow_false: true", "allow_false: false"})
			k := g.r.IntN(5) + 2
			if g.odd(2) {
				k = g.r.IntN(2)
			}
			switch k {
			case 0:
				f += " | default: " + af + ", " + g.expr()
			case 1:
				f += " | default: " + af
			case 2:
				f += " | default: " + g.expr()
			default:
				f += " | default: " + g.expr() + ", " + af
			}
		case 2, 3:
			f += " | default: " + g.expr()
		default:
			f += " | capitalize"
		}
	}
	return f
}

// exp is an expression filter's expression over its item, which is mostly x.
func (g *gen) exp() string {
	e := g.pick([]string{"x", "x." + g.pick(props), "x." + g.pick(props), "x.size", "a", "item." + g.pick(props), "missing"})
	switch g.r.IntN(6) {
	case 5:
		e += " " + g.loose()
	case 0, 1:
		e += " " + g.pick([]string{"==", "!=", ">", "<=", "contains"}) + " " + g.pick([]string{`"a"`, `""`, "1", "2", "true", "x." + g.pick(props), "b"})
	case 2:
		e += " " + g.pick([]string{"and", "or"}) + " x." + g.pick(props)
	}
	if g.r.IntN(4) == 0 {
		e += " | " + g.pick([]string{"default: true", "size", "upcase", "default: false"})
	}
	return e
}

// loose is a run of operands and operators outside cond's grammar: stray operands,
// not, chained comparisons and dangling operators.
func (g *gen) loose() string {
	var parts []string
	for range 1 + g.r.IntN(4) {
		switch g.r.IntN(4) {
		case 0:
			parts = append(parts, g.pick([]string{"and", "or", "not", "not", "==", "!=", "contains", "<", ">="}))
		case 1:
			parts = append(parts, g.cmp())
		default:
			parts = append(parts, g.expr())
		}
	}
	return strings.Join(parts, " ")
}

// assigned is an assign's value, sometimes with operators.
func (g *gen) assigned() string {
	if g.odd(20) {
		return g.pick([]string{"blank", "empty"})
	}
	if g.odd(20) {
		return g.braced()
	}
	if g.r.IntN(10) == 0 {
		return g.loose()
	}
	return g.expr()
}

func (g *gen) cond() string {
	if g.r.IntN(8) == 0 {
		return g.loose()
	}
	c := g.cmp()
	for range g.r.IntN(4) {
		c += " " + g.pick([]string{"and", "or"}) + " " + g.cmp()
	}
	if g.r.IntN(6) == 0 {
		c += g.filters()
	}
	return c
}

// braced is an output nested in tag markup, which Ruby Liquid reads as its path.
func (g *gen) braced() string { return "{{" + g.path() + "}}" }

func (g *gen) cmp() string {
	if g.odd(20) {
		return g.braced()
	}
	kw := g.pick([]string{"blank", "empty"})
	if g.r.IntN(2) == 0 {
		if g.r.IntN(10) == 0 {
			return kw
		}
		return g.expr()
	}
	op := g.pick([]string{"==", "!=", "<", ">", "<=", ">=", "contains", "contains"})
	if op != "contains" && g.r.IntN(4) == 0 {
		if g.r.IntN(2) == 0 {
			return kw + g.ws() + op + g.ws() + g.expr()
		}
		return g.expr() + g.ws() + op + g.ws() + kw
	}
	if op == "contains" {
		return g.expr() + " " + g.ws() + op + " " + g.ws() + g.nonNil()
	}
	if op[0] == '<' || op[0] == '>' {
		return g.ordered() + g.ws() + op + g.ws() + g.ordered()
	}
	return g.expr() + g.ws() + op + g.ws() + g.expr()
}

// ordered is half the time a number or string, or a path to one, and otherwise any operand.
func (g *gen) ordered() string {
	if g.r.IntN(2) == 0 {
		return g.expr()
	}
	fs := g.find(names, true, func(v any) bool {
		switch v.(type) {
		case float64, string:
			return true
		}
		return false
	})
	if len(fs) == 0 || g.r.IntN(4) == 0 {
		return g.pick([]string{fmt.Sprint(g.r.IntN(21) - 10), "1.5", "-2.5", "'a'", "'10'", "'é'", "'😀'", "''", "nil", "true"})
	}
	return fs[g.r.IntN(len(fs))].path
}

func (g *gen) open(tag string) string {
	l, r := g.pick([]string{"{%", "{%-"}), g.pick([]string{"%}", "-%}"})
	return l + g.pick([]string{" ", " ", " ", " ", " ", " ", "\u00a0", "\r", "\f", "\v"}) + g.ws() + tag + g.ws() + " " + r
}

func (g *gen) block(depth int) {
	for range g.r.IntN(4) + 1 {
		switch k := g.r.IntN(10); {
		case k < 3:
			g.b.WriteString(g.pick(words))
		case k < 5:
			l, r := g.pick([]string{"{{", "{{-"}), g.pick([]string{"}}", "-}}"})
			if g.r.IntN(20) == 0 {
				g.b.WriteString(l + g.ws() + g.pick([]string{"blank", "empty"}) + g.ws() + r)
				break
			}
			g.b.WriteString(l + g.ws() + g.outExpr() + g.filters() + g.ws() + r)
		case k == 5 && depth < 4:
			tag := g.pick([]string{"if", "unless"})
			g.b.WriteString(g.open(tag + " " + g.cond()))
			g.block(depth + 1)
			for range g.r.IntN(3) {
				g.b.WriteString(g.open("elsif " + g.cond()))
				g.block(depth + 1)
			}
			if g.r.IntN(2) == 0 {
				g.b.WriteString(g.open("else"))
				g.block(depth + 1)
			}
			g.b.WriteString(g.open("end" + tag))
		case k == 6 && depth < 4:
			coll, l := g.collection(g.pick([]string{"i", "item", "x"}))
			sep := " "
			for _, m := range []string{"limit", "offset"} {
				if g.r.IntN(4) == 0 {
					n := g.pick([]string{"2", " 1", "-1", "0", "9", "3"})
					if g.odd(3) {
						n = g.pick([]string{"n", "1.5", "'2'"})
					}
					coll += sep + m + ":" + n
					sep = g.pick([]string{" ", ", ", ","})
				}
			}
			if g.r.IntN(4) == 0 {
				coll += " reversed"
			}
			g.b.WriteString(g.open("for " + l.name + " in " + coll))
			g.loops = append(g.loops, l)
			g.block(depth + 1)
			if g.r.IntN(3) == 0 {
				g.b.WriteString(g.open("if "+g.cond()) + g.open(g.pick([]string{"break", "continue"})) + g.open("endif"))
				g.block(depth + 1)
			}
			g.loops = g.loops[:len(g.loops)-1]
			if g.r.IntN(3) == 0 {
				g.b.WriteString(g.open("else"))
				g.block(depth + 1)
			}
			g.b.WriteString(g.open("endfor"))
		case k == 7 && g.r.IntN(3) == 0 && depth < 4:
			g.b.WriteString(g.open("case " + g.expr() + g.filters()))
			if g.r.IntN(4) == 0 {
				g.block(depth + 1) // never rendered
			}
			for range g.r.IntN(4) {
				vals := g.expr()
				for range g.r.IntN(3) {
					vals += g.pick([]string{", ", " or ", ","}) + g.expr()
				}
				g.b.WriteString(g.open("when " + vals))
				g.block(depth + 1)
			}
			if g.r.IntN(2) == 0 {
				g.b.WriteString(g.open("else"))
				g.block(depth + 1)
			}
			g.b.WriteString(g.open("endcase"))
		case k == 7:
			g.b.WriteString(g.open("assign " + g.pick(names[:6]) + g.ws() + "=" + g.ws() + g.assigned() + g.filters()))
		case k == 8 && g.r.IntN(2) == 0 && depth < 4:
			c := g.pick(names[:6])
			if g.r.IntN(4) == 0 {
				q := g.pick([]string{`"`, "'"})
				if g.odd(4) {
					q = `"'`
				}
				c = q[:1] + c + q[len(q)-1:]
			}
			g.b.WriteString(g.open("capture " + c))
			g.block(depth + 1)
			g.b.WriteString(g.open("endcapture"))
		case k == 9 && g.r.IntN(2) == 0:
			switch g.r.IntN(4) {
			case 0:
				if g.r.IntN(6) == 0 {
					g.b.WriteString(g.open("echo"))
					break
				}
				g.b.WriteString(g.open("echo " + g.outExpr() + g.filters()))
			case 1:
				g.b.WriteString(g.open(g.pick([]string{"increment ", "decrement "}) + g.pick(names[:6])))
			case 2:
				c := g.pick([]string{"", "\n # more"})
				if g.odd(3) {
					c = "\n x"
				}
				g.b.WriteString(g.open("# " + g.pick(words) + c))
			default:
				lines := []string{"liquid"}
				g.liquid = true
				for range g.r.IntN(4) + 1 {
					switch g.r.IntN(12) {
					case 0:
						lines = append(lines, "echo "+g.outExpr()+g.filters())
					case 1:
						lines = append(lines, "assign "+g.pick(names[:6])+" = "+g.expr()+g.filters())
					case 2:
						lines = append(lines, "if "+g.cond(), "echo "+g.expr(), "endif")
					case 3:
						coll, _ := g.collection("i")
						lines = append(lines, "for i in "+coll, "echo i")
						if g.r.IntN(2) == 0 {
							lines = append(lines, "if "+g.cond(), g.pick([]string{"break", "continue"}), "endif")
						}
						lines = append(lines, "endfor")
					case 4:
						lines = append(lines, "case "+g.expr(), "when "+g.expr(), "echo "+g.expr())
						if g.r.IntN(2) == 0 {
							lines = append(lines, "else", "echo "+g.expr())
						}
						lines = append(lines, "endcase")
					case 5:
						lines = append(lines, "unless "+g.cond(), "echo "+g.expr(), "endunless")
					case 6:
						lines = append(lines, "capture "+g.pick(names[:6]), "echo "+g.outExpr()+g.filters(), "endcapture")
					case 7:
						lines = append(lines, "cycle "+g.nonNil()+", "+g.nonNil())
					case 8:
						lines = append(lines, g.pick([]string{"increment ", "decrement "})+g.pick(names[:6]))
					case 9:
						lines = append(lines, "# "+g.pick([]string{"note", "", "{{ x }}", "%}"}))
					case 10:
						lines = append(lines, "echo")
					default:
						lines = append(lines, "for i in (1..3)", "echo i", "endfor")
					}
				}
				g.liquid = false
				g.b.WriteString(g.open(strings.Join(lines, g.pick([]string{"\n", "\n  ", "\n\n"}))))
			}
		case k == 8 && g.r.IntN(3) == 0:
			c := g.pick([]string{"", "", "'g': ", "a: ", "1: "})
			for i := range g.r.IntN(3) + 1 {
				if i > 0 {
					c += ", "
				}
				c += g.nonNil()
			}
			g.b.WriteString(g.open("cycle " + c))
		case k == 8:
			g.b.WriteString("{% comment %}" + g.pick(words) + "{{ x }}{% endcomment %}")
		default:
			g.b.WriteString("{% raw %}{{ " + g.pick(words) + " }}{% endraw %}")
		}
	}
}

// dateString is a random date string in the forms V8's Date.parse reads, valid or not,
// with the near misses (two-digit years, month prefixes, odd zones) mist must bail on.
func (g *gen) dateString() string {
	day := fmt.Sprint(g.r.IntN(33))
	mon := g.r.IntN(14)
	year := g.pick([]string{"2024", "1970", "1969", "2000", "2038", "1999", "24", "0999"})
	names := []string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"}
	name := g.pick([]string{"Jan", "Feb", "Mar", "apr", "MAY", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec", "Marc", "Sept"})
	if mon >= 1 && mon <= 12 && g.r.IntN(2) == 0 {
		name = names[mon-1]
	}
	var d string
	switch g.r.IntN(8) {
	case 0:
		d = day + " " + name + " " + year
	case 1:
		d = name + " " + day + g.pick([]string{" ", ", "}) + year
	case 2:
		d = fmt.Sprintf("%d/%s/%s", mon, day, year)
	case 3:
		d = fmt.Sprintf("%s/%02d/%s", year, mon, day)
	case 4:
		d = fmt.Sprintf("%s-%02d-%02s", year, mon, day)
	case 5:
		d = fmt.Sprintf("%s-%02d-%02sT%02d:%02d:%02d", year, mon, day, g.r.IntN(25), g.r.IntN(61), g.r.IntN(61))
	case 6:
		d = name + " " + day + " " + fmt.Sprintf("%02d:%02d:%02d", g.r.IntN(25), g.r.IntN(61), g.r.IntN(61)) + " " + year
	default:
		d = fmt.Sprintf("%s-%02d-%02s %02d:%02d", year, mon, day, g.r.IntN(25), g.r.IntN(61))
	}
	if g.r.IntN(3) == 0 {
		d = g.pick([]string{"Mon", "Fri,", "Sunday", "thu", "Xyz"}) + " " + d
	}
	if g.r.IntN(2) == 0 {
		switch g.r.IntN(3) {
		case 0:
			d += fmt.Sprintf(" %d:%02d", g.r.IntN(25), g.r.IntN(61))
		case 1:
			d += fmt.Sprintf(" %02d:%02d:%02d", g.r.IntN(25), g.r.IntN(61), g.r.IntN(61))
		default:
			d += fmt.Sprintf(" %d:%02d %s", g.r.IntN(14), g.r.IntN(60), g.pick([]string{"AM", "PM", "pm", "am"}))
		}
	}
	if g.r.IntN(2) == 0 {
		d += " " + g.pick([]string{"UTC", "GMT", "UT", "Z", "EST", "PDT", "cst", "CET", "+0530", "-0700", "GMT+0100", "UTC-0330", "+05:30", "+2400"})
	}
	if g.r.IntN(5) == 0 {
		d += g.pick([]string{" (Coordinated Universal Time)", " (x (y))", " ("})
	}
	return d
}

func (g *gen) value(depth int) any {
	switch g.r.IntN(10) {
	case 0:
		return nil
	case 1:
		return g.r.IntN(2) == 0
	case 2:
		return float64(g.r.IntN(21) - 10)
	case 3:
		return g.pickF([]float64{0.5, -1.25, 99.99, 0.1 + 0.2, 1e21, 1e-7, 2.5e-8, 123456789012345680000, 1700000000, 1710460800.5, -86400,
			-2.5, -1.75, -12.5, 1699963200, 1699965000.25, 1710504000})
	case 4:
		if g.r.IntN(4) == 0 {
			return g.dateString()
		}
		return g.pick([]string{"", "a", "b", "A", "10", "2", " x ", "  ", "\u00a0", "\u0085", "hELLO wORLD", "élodie", "иВАН", "ßtraße", "ΣΟΦΙΑΣ",
			"now", "1700000000", "2024-02-29", "2024-03-10T07:30:00Z", "2024-11-03 01:30:00", "2024-03-15T10:20:30.5+05:45", "2024-02-30", "Mar 5 2024", "%d/%m", "Europe/Paris",
			"a,b,,c", "one two  three", "a&amp;b<c>", "😀 hi", " 12 ", "0x1f", "Hello World, and more words than fit",
			"a\r\nb\rc\n", "<b>hi</b> <script>s</script>t<!-- c -->", "<style>x</style><p>p", "a%20b+%C3%A9", "%zz", "aGk=", "aG k=x",
			"2024-03-10T12:00:00Z", "2023-11-14 12:30:00", "a}}b{%c%}", "\u2003x\u3000", "a\vb\fc",
			"The quick brown fox jumps over the lazy dog, then naps in the warm afternoon sun",
			"one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen sixteen seventeen",
			"ééééééééééééééééééééééééé ééééééééééééééééééééééééé éé", "😀😀😀😀😀😀😀😀😀😀😀😀😀😀😀😀😀😀😀😀😀😀😀😀😀 tail words here"})
	case 5, 6:
		if depth < 3 {
			m := map[string]any{}
			for range g.r.IntN(4) {
				k := g.pick(props)
				if g.r.IntN(4) == 0 {
					k = g.pick(keys)
				}
				m[k] = g.value(depth + 1)
			}
			return m
		}
	case 7, 8:
		if depth < 3 {
			var a []any
			for range g.r.IntN(4) {
				a = append(a, g.value(depth+1))
			}
			return a
		}
	}
	return 1.0
}

func main() {
	n := flag.Int("n", 5000, "number of cases")
	seed := flag.Uint64("seed", 1, "random seed")
	flag.Parse()
	g := &gen{r: rand.New(rand.NewPCG(*seed, 0))}
	var cases []map[string]any
	for i := range *n {
		g.b.Reset()
		data := map[string]any{}
		for _, k := range names {
			// size and first are mostly defined: undefined, they resolve to liquidjs built-ins and bail.
			if g.r.IntN(3) > 0 || (k == "size" || k == "first") && g.r.IntN(8) > 0 {
				data[k] = g.value(0)
			}
		}
		g.data = data
		g.wild = g.r.IntN(6) == 0
		g.block(0)
		cases = append(cases, map[string]any{"src": "generated", "name": fmt.Sprintf("gen-%d-%d", *seed, i), "tpl": g.b.String(), "data": data})
	}
	if err := json.NewEncoder(os.Stdout).Encode(cases); err != nil {
		panic(err)
	}
}
