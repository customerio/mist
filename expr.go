package mist

import (
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

func (r *renderer) setSrc(b, e int) { r.src, r.base, r.p = r.tpl[b:e], b, 0 }

func (r *renderer) pos() int { return r.base + r.p }

func (r *renderer) peek() byte {
	if r.p < len(r.src) {
		return r.src[r.p]
	}
	return 0
}

// ws skips ASCII whitespace and U+00A0, both in liquidjs's BLANK class.
// ponytail: its other Unicode blanks bail; decoding them here would stop ws inlining.
func (r *renderer) ws() {
	s, i := r.src, r.p
	for i < len(s) {
		if c := s[i]; isBlank(c) {
			i++
		} else if c == 0xC2 && i+1 < len(s) && s[i+1] == 0xA0 {
			i += 2
		} else {
			break
		}
	}
	r.p = i
}

func (r *renderer) end() {
	r.ws()
	if r.p < len(r.src) {
		bail(r.pos(), "unexpected-token", "unexpected %q", r.src[r.p:])
	}
	r.raiseUndef()
}

// raiseUndef fails on a pending strict undefined variable.
func (r *renderer) raiseUndef() {
	if r.undef.set {
		panic(bailout{&Error{Kind: ErrUndefined, Code: "undefined", Pos: r.undef.pos, Msg: r.undef.path, Path: r.undef.names()}})
	}
}

// delim ends a block delimiter tag. RubyLax drops its markup, as Ruby's block.rb does.
func (r *renderer) delim() {
	if r.rubyLax() {
		r.p = len(r.src)
	}
	r.end()
}

func isIdentStart(c byte) bool { return identByte[c] == 2 }

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isIdentChar(c byte) bool { return identByte[c] != 0 }

// wordRune is the length of the non-ASCII rune at s[i] when liquidjs counts it as a
// word character, as it does every one but its Unicode blanks and curly double quotes;
// else 0.
func wordRune(s string, i int) int {
	if i >= len(s) || s[i] < utf8.RuneSelf {
		return 0
	}
	c, n := utf8.DecodeRuneInString(s[i:])
	switch {
	case c == utf8.RuneError && n == 1:
		return 0 // invalid UTF-8 ends the identifier, and the parse fails where it stops
	case c == 0xa0, c == 0x1680, c == 0x180e, c >= 0x2000 && c <= 0x200a, c == 0x2028, c == 0x2029, c == 0x202f, c == 0x205f, c == 0x3000, c == 0x201c, c == 0x201d:
		return 0
	}
	return n
}

// identEnd is where the run of liquidjs word characters starting at s[i] ends.
func identEnd(s string, i int) int {
	for i < len(s) {
		if isIdentChar(s[i]) {
			i++
		} else if n := wordRune(s, i); n > 0 {
			i += n
		} else {
			break
		}
	}
	return i
}

// identByte is 2 for bytes that start an identifier and 1 for the rest of liquidjs's
// ASCII word characters (digits, '-' and '?').
var identByte = func() (t [256]uint8) {
	for c := range 256 {
		switch {
		case c == '_', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
			t[c] = 2
		case c >= '0' && c <= '9', c == '-', c == '?':
			t[c] = 1
		}
	}
	return t
}()

// ident = ( letter | "_" | uword ) { letter | digit | "_" | "-" | "?" | uword }
func (r *renderer) ident() string {
	i := r.p
	if i >= len(r.src) || !isIdentStart(r.src[i]) && wordRune(r.src, i) == 0 {
		return ""
	}
	i = identEnd(r.src, i)
	s := r.src[r.p:i]
	r.p = i
	return s
}

// fcond = value { filter }
// Returns false when not evaluating. Undefined variables are lenient (lenientIf).
func (r *renderer) fcond(eval bool) bool {
	if r.rubyLax() {
		return r.rubyCond(eval)
	}
	v, _, _ := r.value(eval, true, true)
	at := r.pos()
	if r.peek() == '|' {
		if k := v.keyword(); k != "" {
			bail(at, "keyword-outside-equality", "%s is only supported in conditions and output", k)
		}
		v = r.filters(v, eval) // liquidjs filters the expression's value
	}
	r.end()
	return eval && truthy(v, at)
}

// operand is a value on value's stack, with where it starts.
type operand struct {
	v  val
	at int
}

// operator is an operator on value's stack, with where it ends.
type operator struct {
	op string
	at int
}

// precedence is liquidjs's operator precedence.
func precedence(op string) int {
	switch op {
	case "and", "or":
		return 0
	case "not":
		return 1
	}
	return 2
}

// value = { op | expr }, read and evaluated as liquidjs's Tokenizer.readExpression and
// Expression do: operands and operators in any order, applied in postfix order, where an
// operator only pops operators of higher precedence, so equal ones group right to left
// (a and b or c is a and (b or c)). An operator short of operands gets undefined. The
// result is the bottom of the stack, so an operand after a complete expression is
// evaluated and ignored. lone reports a single operand; end is where the first ends.
// Anything outside cond (in a condition) or a lone operand (elsewhere) bails when the
// dialect rejects LooseExpressions.
func (r *renderer) value(eval, lenient, inCond bool) (v val, lone bool, end int) {
	if !inCond && r.rubyLax() {
		return r.rubyValue(eval, lenient, false)
	}
	start := r.pos()
	r.ws()
	if p := r.p; r.op() != "" || !r.valueStart() {
		r.p = p
		return r.operands(eval, lenient, inCond, start, p, nil)
	}
	first := operand{at: r.pos()}
	first.v = r.expr(eval, lenient)
	end = r.p
	if r.ws(); r.p == len(r.src) || r.peek() == '|' {
		return first.v, true, end
	}
	r.p = end
	return r.operands(eval, lenient, inCond, start, end, &first)
}

// operands is value from its first operand, if read.
func (r *renderer) operands(eval, lenient, inCond bool, start, end int, first *operand) (v val, lone bool, _ int) {
	var vb [4]operand
	var ob [4]operator
	vals, ops := vb[:0], ob[:0]
	// cond's grammar: 0 wants an operand, 1 an operator, 2 a compared operand, 3 and/or.
	state, strict, n := 0, true, 0
	lone = true
	if first != nil {
		vals, state, n = append(vals, *first), 1, 1
	}
	for {
		before := r.p
		r.ws()
		if op := r.op(); op != "" {
			if r.p-len(op) == before && n > 0 && precedence(op) == 2 && r.rejects(UnspacedOperators) {
				bail(r.pos(), "dialect-unspaced-operator", "operators without whitespace before them are rejected by the dialect")
			}
			for len(ops) > 0 && precedence(ops[len(ops)-1].op) > precedence(op) {
				vals = r.apply(vals, ops[len(ops)-1], eval)
				ops = ops[:len(ops)-1]
			}
			ops = append(ops, operator{op, r.pos()})
			strict = strict && op != "not"
			lone = false
			switch op {
			case "and", "or":
				strict = strict && (state == 1 || state == 3)
				state = 0
			default:
				strict = strict && state == 1
				state = 2
			}
			continue
		}
		if !r.valueStart() {
			break
		}
		at := r.pos()
		r.afterUndef = n > 0 && (r.undef.set || r.exps > 0 && r.lenientUndef)
		x := r.expr(eval, lenient)
		r.afterUndef = false
		if n == 0 {
			end = r.p
		}
		n++
		vals = append(vals, operand{x, at})
		switch state {
		case 0:
			state = 1
		case 2:
			state = 3
		default:
			strict = false
		}
	}
	if n == 0 && len(ops) == 0 {
		bail(start, "expected-expression", "expected expression")
	}
	for len(ops) > 0 {
		vals = r.apply(vals, ops[len(ops)-1], eval)
		ops = ops[:len(ops)-1]
	}
	lone = lone && n == 1
	if loose := !lone && (!inCond || !strict || state == 0 || state == 2); loose && r.rejects(LooseExpressions) {
		bail(start, "dialect-loose-expression", "an expression outside the dialect's grammar")
	}
	return vals[0].v, lone, end
}

func (r *renderer) rubyLax() bool { return r.dialect != nil && r.dialect.RubyLax }

func (r *renderer) rawStrings() bool { return r.dialect != nil && r.dialect.RawStrings }

// rubyCond is a condition as Ruby's If reads it: segments `operand [op [operand]]`
// joined by and/or, grouped right to left; text after a segment's operands is ignored.
func (r *renderer) rubyCond(eval bool) bool {
	var rb [8]bool
	var ob [8]bool // true for and
	res, ands := rb[:0], ob[:0]
	for {
		r.ws()
		if r.andOr() != "" || r.p == len(r.src) {
			bail(r.pos(), "dialect-ruby-and-or", "and/or where Ruby expects an operand")
		}
		a := r.rubyOperand(eval, true, true)
		r.ws()
		op, at := r.rubyOp(), r.pos()
		seg := false
		if op == "" {
			seg = eval && truthy(a.v, at)
		} else {
			r.ws()
			b := operand{val{x: nil}, at}
			if c := r.peek(); r.p < len(r.src) && c != ',' && c != '|' && r.andOr() == "" {
				b = r.rubyOperand(eval, true, true)
			}
			seg = r.cmp(op, a, b, at, eval)
		}
		res = append(res, seg)
		r.rubyJunk()
		w := r.andOr()
		if w == "" {
			break // the end
		}
		r.p += len(w)
		ands = append(ands, w == "and")
	}
	v := res[len(res)-1]
	for i := len(ands) - 1; i >= 0; i-- {
		if ands[i] {
			v = res[i] && v
		} else {
			v = res[i] || v
		}
	}
	return eval && v
}

// rubyValue is an output's or assign's value as Ruby's Variable reads it: the first
// operand, then filters from the first |. Only an output folds a glued operand without
// a brace.
func (r *renderer) rubyValue(eval, lenient, fold bool) (val, bool, int) {
	r.ws()
	v := r.rubyOperand(eval, lenient, fold)
	end := r.p
	for ; r.p < len(r.src) && r.src[r.p] != '|'; r.p++ {
		if c := r.src[r.p]; c == '"' || c == '\'' {
			bail(r.pos(), "dialect-ruby-skipped-quote", "a quote in text Ruby skips, where it finds | inside strings too")
		}
	}
	return v.v, true, end
}

// rubyOperand is an operand that is exactly one Ruby QuotedFragment: it ends at a
// blank, ',', '|' or the end, and holds no blank. A braced one, or with fold a glued
// one, is rubyGlued's.
func (r *renderer) rubyOperand(eval, lenient, fold bool) operand {
	at := r.pos()
	if v, ok := r.rubyGlued(eval, lenient, fold); ok {
		return operand{v, at}
	}
	if !r.valueStart() {
		bail(at, "dialect-ruby-fragment", "an operand Ruby reads differently")
	}
	start := r.p
	v := r.expr(eval, lenient)
	if c := r.peek(); r.p < len(r.src) && !isBlank(c) && c != ',' && c != '|' || unquotedBlank(r.src[start:r.p]) {
		bail(at, "dialect-ruby-fragment", "an operand Ruby reads differently")
	}
	return operand{v, at}
}

// laxExpr is expr, with a glued operand read as rubyGlued does under RubyLax.
func (r *renderer) laxExpr(eval, lenient bool) val {
	if r.rubyLax() {
		r.ws()
		if v, ok := r.rubyGlued(eval, lenient, true); ok {
			return v
		}
	}
	return r.expr(eval, lenient)
}

// rubyGlued reads a glued operand at r.p (`a==1`, `a:b`, `{{a.b}}`, `&quot;x&quot;`) as
// Ruby's Context#variable does: its [\w-]+\?? runs are a lookup, the first a variable and
// the rest keys, or size, first or last. Its ["k"], [0] and [c.d] subscripts are indexes, and
// one holding a brace needs no glue. ok is false, consuming nothing, for any other operand.
func (r *renderer) rubyGlued(eval, lenient, glue bool) (v val, ok bool) {
	start, s := r.p, r.src[r.p:]
	end := rubyFragmentEnd(s)
	if end < 0 {
		return val{}, false
	}
	f, at := s[:end], r.pos()
	braced := strings.ContainsAny(f, "{}")
	if !braced && (!glue || !glued(f)) {
		return val{}, false
	}
	var pb [8]rubyPart
	parts := pb[:0]
	for i := 0; i < len(f); {
		c := f[i]
		switch {
		case c >= utf8.RuneSelf || strings.IndexByte("]()\\", c) >= 0:
			bail(at, "dialect-ruby-fragment", "an operand Ruby reads differently")
		case c == '[':
			j := strings.IndexByte(f[i:], ']')
			if j < 0 || len(parts) == 0 {
				bail(at, "dialect-ruby-fragment", "an operand Ruby reads differently")
			}
			p := rubySubscript(f[i+1:i+j], at)
			if q := p.path; len(q) == 1 {
				r.read(q[0], "", true)
			} else if q != nil {
				r.read(q[0], q[1], q[1] == "size")
			}
			if r.paths != nil && p.path != nil {
				keys := make([]val, len(p.path))
				for i, k := range p.path {
					keys[i] = strVal(k)
				}
				r.readPath(keys...)
			}
			parts = append(parts, p)
			i += j + 1
		case rubyWord(c):
			j := i + 1
			for j < len(f) && rubyWord(f[j]) {
				j++
			}
			if j < len(f) && f[j] == '?' {
				j++
			}
			k := f[i:j]
			parts = append(parts, rubyPart{k: val{s: k, lit: litStr}, dot: magic(k)})
			i = j
		default:
			i++
		}
	}
	lead := strings.TrimLeft(f, "{")
	if lead == f {
		lead = strings.TrimLeft(f, "&")
	}
	if len(parts) == 0 || lead == "" || !isIdentStart(lead[0]) {
		bail(at, "dialect-ruby-fragment", "an operand Ruby reads differently")
	}
	name := parts[0].k.s
	if name == "forloop" || slices.ContainsFunc(parts[1:], func(p rubyPart) bool { return p.k.lit == litStr && p.k.s == "empty?" }) {
		bail(at, "dialect-ruby-fragment", "an operand Ruby reads differently")
	}
	r.p = start + end
	r.afterUndef = false
	if len(parts) == 1 {
		r.read(name, "", true)
	} else {
		k := parts[1].k
		r.read(name, k.s, k.lit != litStr || k.s == "size")
	}
	if r.paths != nil {
		keys := make([]val, len(parts))
		for i, p := range parts {
			keys[i] = p.k
		}
		r.readPath(keys...)
	}
	if !eval {
		return val{}, true
	}
	x := r.root(name, start)
	falsy := x == nil || x == false
	for i, p := range parts[1:] {
		k := p.k
		if p.path != nil {
			k = r.rubyKey(p.path, start, at, lenient)
		}
		x = segment(x, k, at, true, falsy, i, p.dot)
	}
	if r.strict && x == (Undefined{}) {
		if !lenient {
			bail(at, "dialect-ruby-fragment-undefined", "an undefined variable through a glued operand, under strict")
		}
		x, r.lenientUndef = nil, true
	}
	return val{x: x}, true
}

// rubyPart is one key of a glued operand's lookup; dot marks a size, first or last run,
// and path a [c.d] subscript's variable.
type rubyPart struct {
	k    val
	dot  bool
	path []string
}

// rubySubscript is a glued operand's [k], for a quoted k, a non-negative integer or a
// dotted path to a variable.
func rubySubscript(k string, at int) rubyPart {
	if len(k) >= 2 && (k[0] == '"' || k[0] == '\'') && k[len(k)-1] == k[0] && !strings.ContainsAny(k[1:len(k)-1], "[\"'") {
		return rubyPart{k: val{s: k[1 : len(k)-1], lit: litStr}}
	}
	if path := strings.Split(k, "."); rubyPath(path) {
		return rubyPart{path: path}
	}
	if k == "" || len(k) > 9 || strings.Trim(k, "0123456789") != "" {
		bail(at, "dialect-ruby-fragment", "an operand Ruby reads differently")
	}
	n, _ := strconv.Atoi(k)
	return rubyPart{k: val{x: boxInt(n)}}
}

// rubyPath reports a subscript mist looks up as a variable: word runs joined by single
// dots, led by a name other than forloop or a keyword, which render reads as a variable.
func rubyPath(path []string) bool {
	if path[0] == "" || !isIdentStart(path[0][0]) || slices.Contains([]string{"nil", "null", "true", "false", "empty", "blank", "forloop"}, path[0]) {
		return false
	}
	for _, k := range path {
		if k == "" || strings.IndexFunc(k, func(c rune) bool { return c >= utf8.RuneSelf || !rubyWord(byte(c)) }) >= 0 {
			return false
		}
	}
	return true
}

// rubyKey is a [c.d] subscript's value. An undefined one is nil, as in Ruby, except that
// under strict, outside a condition, it bails rather than name the miss.
func (r *renderer) rubyKey(path []string, start, at int, lenient bool) val {
	x := r.root(path[0], start)
	falsy := x == nil || x == false
	for i, k := range path[1:] {
		x = segment(x, val{s: k, lit: litStr}, at, true, falsy, i, magic(k))
	}
	if x == (Undefined{}) {
		if r.strict && !lenient {
			bail(at, "dialect-ruby-fragment-undefined", "an undefined variable through a glued operand, under strict")
		}
		x = nil
	}
	return val{x: x}
}

// rubyFragmentEnd is the length of the Ruby QuotedFragment s starts with, or -1 where
// it stops at an unclosed quote.
func rubyFragmentEnd(s string) int {
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"' || c == '\'':
			k := strings.IndexByte(s[i+1:], c)
			if k < 0 {
				return -1
			}
			i += k + 1
		case isBlank(c), c == ',', c == '|':
			return i
		}
	}
	return len(s)
}

func rubyWord(c byte) bool {
	return c == '_' || c == '-' || isDigit(c) || c|0x20 >= 'a' && c|0x20 <= 'z'
}

// glued reports a word-led fragment that isn't a plain dotted path, or one led by &
// and a word, as an HTML entity is (&quot;x&quot;). One holding a bracket is glued
// only where a word follows a ], as in a[b]c. One holding a paren, backslash or
// non-ASCII byte, or any other bracket, is left to expr, which reads a bracket path and
// bails on the rest.
func glued(f string) bool {
	if lead := strings.TrimLeft(f, "&"); lead == "" || !isIdentStart(lead[0]) {
		return false
	}
	g := f[0] == '&'
	for i := 1; i < len(f); i++ {
		switch c := f[i]; {
		case c == '[' || c == ']':
		case c >= utf8.RuneSelf || strings.IndexByte("(){}\\", c) >= 0:
			return false
		case c == '.':
			g = g || i == len(f)-1 || f[i+1] == '.'
		case !isIdentChar(c):
			g = true
		}
	}
	if strings.ContainsAny(f, "[]") {
		return wordAfterBracket(f)
	}
	return g
}

// wordAfterBracket reports a ] outside quotes followed by a word character.
func wordAfterBracket(f string) bool {
	for i := 0; i < len(f)-1; i++ {
		switch c := f[i]; {
		case c == '"' || c == '\'':
			i += strings.IndexByte(f[i+1:], c) + 1 // rubyFragmentEnd closed it
		case c == ']' && rubyWord(f[i+1]):
			return true
		}
	}
	return false
}

// unquotedBlank reports a blank in s outside quotes, where a Ruby QuotedFragment ends.
func unquotedBlank(s string) bool {
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"' || c == '\'':
			if k := strings.IndexByte(s[i+1:], c); k >= 0 {
				i += k + 1
			}
		case isBlank(c), c == 0xC2 && i+1 < len(s) && s[i+1] == 0xA0:
			return true
		}
	}
	return false
}

// rubyOp reads Ruby's operator run, [=!<>a-z_]+, as the operator mist compares
// with, or "" for none. An and/or word is no operator, and an unknown one bails.
func (r *renderer) rubyOp() string {
	if r.andOr() != "" {
		return ""
	}
	j := r.p
	for j < len(r.src) {
		if c := r.src[j]; c == '=' || c == '!' || c == '<' || c == '>' || c == '_' || c >= 'a' && c <= 'z' {
			j++
		} else {
			break
		}
	}
	op := r.src[r.p:j]
	switch op {
	case "":
		return ""
	case "<>":
		op = "!="
	case "==", "!=", "<", ">", "<=", ">=", "contains":
	default:
		bail(r.pos(), "dialect-ruby-operator", "unknown operator %q, which Ruby raises on", op)
	}
	r.p = j
	return op
}

// andOr is the and/or at r.p that Ruby splits a condition on, or "". One glued to
// anything but a word character or blank bails.
func (r *renderer) andOr() string {
	rest := r.src[r.p:]
	for _, w := range [...]string{"and", "or"} {
		if !strings.HasPrefix(rest, w) {
			continue
		}
		if len(rest) == len(w) || isBlank(rest[len(w)]) {
			return w
		}
		if c := rest[len(w)]; c == '_' || c >= '0' && c <= '9' || c|0x20 >= 'a' && c|0x20 <= 'z' {
			return "" // a longer word
		}
		bail(r.pos(), "dialect-ruby-and-or", "%s glued to %q, which Ruby splits on", w, rest[len(w)])
	}
	return ""
}

// rubyJunk skips the tokens after a segment, up to an and/or or the end.
func (r *renderer) rubyJunk() {
	for {
		r.ws()
		if r.p == len(r.src) || r.andOr() != "" {
			return
		}
		for ; r.p < len(r.src) && !isBlank(r.src[r.p]); r.p++ {
			if c := r.src[r.p]; c == '"' || c == '\'' {
				// Ruby skips a quoted string whole, splitting on and/or glued after it, so
				// only a blank-free one that ends the token splits alike.
				k := strings.IndexByte(r.src[r.p+1:], c)
				if e := r.p + k + 2; k < 0 || strings.ContainsAny(r.src[r.p+1:e-1], " \t\n\v\f\r") || e < len(r.src) && !isBlank(r.src[e]) {
					bail(r.pos(), "dialect-ruby-skipped-quote", "a quote in text Ruby skips")
				}
				r.p += k + 1
			}
		}
	}
}

// strictLoose bails where a strict undefined met an operator ahead of filters: a leading
// default would make liquidjs read it as null, which compares unlike undefined.
func (r *renderer) strictLoose(lone bool, at int) {
	if !lone && r.undef.set {
		if r.ws(); r.peek() == '|' {
			bail(at, "strict-loose-default", "an undefined variable in an expression with operators, before filters, under strict")
		}
	}
}

// valueStart reports whether expr can start here.
func (r *renderer) valueStart() bool {
	switch c := r.peek(); {
	case c == '"', c == '\'', c == '-', c == '+', c == '(', isDigit(c), isIdentStart(c):
		return true
	}
	return wordRune(r.src, r.p) > 0
}

// apply pops o's operands from vals, an undefined for each missing one, and pushes
// its result.
func (r *renderer) apply(vals []operand, o operator, eval bool) []operand {
	b, vals := pop(vals, o.at)
	if o.op == "not" {
		return append(vals, operand{val{x: eval && !truthy(b.v, o.at)}, b.at})
	}
	a, vals := pop(vals, o.at)
	var res bool
	switch o.op {
	case "and":
		res = eval && truthy(a.v, o.at) && truthy(b.v, o.at)
	case "or":
		res = eval && (truthy(a.v, o.at) || truthy(b.v, o.at))
	default:
		res = r.cmp(o.op, a, b, o.at, eval)
	}
	return append(vals, operand{val{x: res}, a.at})
}

func pop(vals []operand, at int) (operand, []operand) {
	if len(vals) == 0 {
		return operand{val{x: Undefined{}}, at}, vals
	}
	return vals[len(vals)-1], vals[:len(vals)-1]
}

// cmp evaluates a op b.
func (r *renderer) cmp(op string, l, rt operand, at int, eval bool) bool {
	a, b, start := l.v, rt.v, l.at
	if k, other := a.keyword(), b; k != "" || b.keyword() != "" {
		if k == "" {
			k, other = b.keyword(), a
		}
		switch {
		case op == "contains":
			bail(start, "keyword-outside-equality", "%s is only supported with ==, !=, <, >, <= and >=", k)
		case op != "==" && op != "!=":
			if r.dialect == nil || r.dialect.Compare == nil {
				return false // liquidjs's EmptyDrop orders before and after nothing
			}
		case other.keyword() != "" || isNilLit(other):
			bail(start, "keyword-against-keyword", "%s compared with blank, empty or nil", k) // liquidjs is asymmetric here
		}
	}
	if op == "contains" {
		if r.dialect != nil && r.dialect.Contains != nil {
			return eval && r.dialectContains(a, b, at)
		}
		if isNilLit(b) {
			bail(at, "contains-nil", "contains nil") // liquidjs searches for "null"
		}
		if r.dialect != nil && r.dialect.Compare != nil {
			bail(at, "dialect-contains", "contains with a dialect Compare hook but no Contains hook")
		}
		return eval && contains(a, b, at)
	}
	if c, ok := a.x.(Comparer); eval && ok && a.lit == 0 {
		return valueCompare(c, op, b, at)
	}
	if c, ok := b.x.(Comparer); eval && ok && b.lit == 0 {
		return valueCompare(c, mirror[op], a, at)
	}
	if eval && r.dialect != nil && r.dialect.Compare != nil {
		return r.dialectCompare(op, a, b, at)
	}
	return eval && compare(op, a, b, at)
}

// op reads an operator, as liquidjs's readOperator does: a word operator needs a
// non-word character after it.
func (r *renderer) op() string {
	rest := r.src[r.p:]
	if rest == "" {
		return ""
	}
	var op string
	switch rest[0] {
	case '=':
		op = "=="
	case '!':
		op = "!="
	case '<':
		op = "<"
		if len(rest) > 1 && rest[1] == '=' {
			op = "<="
		}
	case '>':
		op = ">"
		if len(rest) > 1 && rest[1] == '=' {
			op = ">="
		}
	case 'c':
		op = "contains"
	case 'a':
		op = "and"
	case 'o':
		op = "or"
	case 'n':
		op = "not"
	default:
		return ""
	}
	if !strings.HasPrefix(rest, op) {
		return ""
	}
	if c := op[0]; c >= 'a' && c <= 'z' && (len(rest) > len(op) && isIdentChar(rest[len(op)]) || wordRune(rest, len(op)) > 0) {
		return "" // a word: containsx is an operand
	}
	r.p += len(op)
	return op
}

// expr = path | string | number | range | "true" | "false" | "nil" | "null" | "blank" | "empty"
func (r *renderer) expr(eval, lenient bool) val {
	r.ws()
	at := r.pos()
	switch c := r.peek(); {
	case c == '"' || c == '\'':
		return val{s: r.str(), lit: litStr}
	case c == '-' || c == '+' || isDigit(c):
		start := r.p
		n := r.number()
		if r.dialect != nil && r.dialect.NumberText {
			return val{n: n, s: r.src[start:r.p], lit: litNum}
		}
		return val{n: n, lit: litNum}
	case c == '(':
		return val{x: r.rangeLit(eval)}
	case isIdentStart(c) || wordRune(r.src, r.p) > 0:
		save := r.p
		var v any
		switch r.ident() {
		case "true":
			v = true
		case "false":
			v = false
		case "nil", "null":
			v = nilLit
		case "blank":
			if r.rejects(BlankKeyword) {
				bail(at, "dialect-blank", "blank is rejected by the dialect")
			}
			v = blankLit
		case "empty":
			if r.rejects(EmptyKeyword) {
				bail(at, "dialect-empty", "empty is rejected by the dialect")
			}
			v = emptyLit
		default:
			r.p = save
			return val{x: r.path(eval, lenient)}
		}
		if c := r.peek(); c == '.' || c == '[' {
			bail(at, "literal-property", "property access on a literal")
		}
		return val{x: v}
	}
	bail(at, "expected-expression", "expected expression")
	return val{}
}

func (r *renderer) str() string {
	at := r.pos()
	end := quotedEnd(r.src, r.p, r.rawStrings())
	if end < 0 {
		bail(at, "unterminated-string", "unterminated string")
	}
	s := r.src[r.p+1 : end-1]
	r.p = end
	if r.rawStrings() || strings.IndexByte(s, '\\') < 0 {
		return s
	}
	return unescape(s, at)
}

// quotedEnd returns the index just past the quote closing the string at s[i], skipping
// backslash escapes as liquidjs's readQuoted does unless raw, or -1.
func quotedEnd(s string, i int, raw bool) int {
	k := strings.IndexByte(s[i+1:], s[i])
	if k < 0 {
		return -1
	}
	if raw || strings.IndexByte(s[i+1:i+1+k], '\\') < 0 {
		return i + k + 2
	}
	for j := i + 1; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case s[i]:
			return j + 1
		}
	}
	return -1
}

// unescape is liquidjs's parseStringLiteral: \b \f \n \r \t \v, \u with up to 4 hex
// digits, up to 3 octal digits, and any other escaped character as itself.
func unescape(s string, at int) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			b.WriteByte(s[i])
			continue
		}
		i++
		if k := strings.IndexByte("bfnrtv", s[i]); k >= 0 {
			b.WriteByte("\b\f\n\r\t\v"[k])
			continue
		}
		base, maxDigits, j := 8, 3, i
		switch {
		case s[i] == 'u':
			base, maxDigits, j = 16, 4, i+1
		case s[i] < '0' || s[i] > '7':
			_, n := utf8.DecodeRuneInString(s[i:])
			b.WriteString(s[i : i+n])
			i += n - 1
			continue
		}
		c, k := rune(0), j
		for ; k < len(s) && k < j+maxDigits; k++ {
			d := strings.IndexByte("0123456789abcdef", s[k]|0x20)
			if d < 0 || d >= base || s[k] < '0' { // |0x20 maps 0x10-0x19 onto the digits
				break
			}
			c = c*rune(base) + rune(d)
		}
		if utf16.IsSurrogate(c) {
			bail(at, "string-escape-surrogate", "string escape of half a surrogate pair")
		}
		b.WriteRune(c)
		i = k - 1
	}
	return b.String()
}

// number = [ "-" | "+" ] digit { digit } [ "." { digit } ]
func (r *renderer) number() float64 {
	at, i := r.p, r.p
	if c := r.src[i]; c == '-' || c == '+' {
		if c == '-' && r.rejects(NegativeLiterals) {
			bail(r.base+at, "dialect-negative-literal", "negative literals are rejected by the dialect")
		}
		i++
	}
	j := i
	for j < len(r.src) && isDigit(r.src[j]) {
		j++
	}
	if j > i && j+1 < len(r.src) && r.src[j] == '.' && r.src[j+1] != '.' || j > i && j+1 == len(r.src) && r.src[j] == '.' {
		j++
		for j < len(r.src) && isDigit(r.src[j]) {
			j++
		}
	}
	rangeDots := strings.HasPrefix(r.src[j:], "..")
	if j == i || j < len(r.src) && !rangeDots && (r.src[j] == '.' || isIdentChar(r.src[j]) || r.src[j] >= utf8.RuneSelf && !r.blankAt(j)) {
		bail(r.base+at, "malformed-number", "malformed number literal")
	}
	f, err := strconv.ParseFloat(r.src[at:j], 64)
	if err != nil {
		bail(r.base+at, "malformed-number", "malformed number literal")
	}
	r.p = j
	return f
}

func (r *renderer) blankAt(i int) bool {
	return strings.HasPrefix(r.src[i:], "\u00a0")
}

// path = ident { "." ws word | "[" ws expr ws "]" }
func (r *renderer) path(eval, lenient bool) any {
	start := r.p
	earlier := r.afterUndef // an earlier operand's undefined
	r.afterUndef = false
	name := r.ident()
	var kb [8]val // the keys so far, for ErrUndefined's Path and ReadPaths
	keys := kb[:0]
	track := eval && r.strict || r.paths != nil
	if track {
		keys = append(keys, strVal(name))
	}
	var v any
	switch {
	case name == "forloop":
		v = r.forloop(eval, start)
		if track {
			keys = append(keys, strVal(r.src[start+len("forloop."):r.p])) // the property forloop read
		}
	case reserved(name):
		bail(r.base+start, "reserved-word-variable", "%q is not supported as a variable", name)
	case eval:
		v = r.root(name, start)
	}
	ruby := eval && r.dialect != nil && r.dialect.RubyLookups
	falsyRoot := ruby && (v == nil || v == false)
	depth := 0
	for {
		if eval && r.strict && v == (Undefined{}) {
			if lenient {
				v = nil // liquidjs catches the strict error and substitutes null
				r.lenientUndef = true
			} else if !r.undef.set {
				// Raised by end(): a trailing filter such as `| default` makes liquidjs lenient.
				r.undef = newPendingUndef(r.base+start, r.src[start:r.p], keys)
			}
		}
		switch r.peek() {
		case '.':
			if strings.HasPrefix(r.src[r.p:], "..") {
				if depth == 0 {
					r.read(name, "", true)
				}
				r.readPath(keys...)
				return v // a range's dots end the path, as in liquidjs
			}
			r.p++
			r.ws() // liquidjs skips blanks before a property name
			at := r.pos()
			src, i := r.src, r.p
			j := identEnd(src, i)
			r.p = j
			seg := src[i:j]
			if seg == "" || j < len(src) && src[j] >= utf8.RuneSelf && !r.blankAt(j) {
				bail(at, "expected-property-name", "expected property name")
			}
			if depth == 0 {
				r.read(name, seg, seg == "size")
			}
			if eval {
				v = segment(v, val{s: seg, lit: litStr}, at, ruby, falsyRoot, depth, true)
			}
			depth++
			if track {
				keys = append(keys, strVal(seg))
			}
		case '[':
			r.p++
			r.ws()
			at := r.pos()
			// Ruby's conditions read an undefined index as nil, even under strict.
			k := r.expr(eval, ruby && lenient && len(r.binds) == 0)
			if k.keyword() != "" {
				bail(at, "keyword-index", "%s as an index", k.keyword())
			}
			if eval && r.strict && isUndef(k) {
				if earlier {
					bail(at, "strict-loose-default", "an undefined index after an earlier undefined operand, under strict") // which liquidjs throws depends on a leading default
				}
				// liquidjs evaluates index keys strictly, even where the path itself is lenient.
				e := &Error{Kind: ErrUndefined, Code: "undefined", Pos: at, Msg: r.src[at-r.base : r.p]}
				if r.undef.set && r.undef.pos == at {
					e.Path = r.undef.names()
				}
				panic(bailout{e})
			}
			r.ws()
			if r.peek() != ']' {
				bail(r.pos(), "expected-bracket", "expected ]")
			}
			if depth == 0 {
				r.read(name, k.s, k.lit != litStr || k.s == "size")
			}
			if eval {
				v = segment(v, k, at, ruby, falsyRoot, depth, false)
			}
			depth++
			if track {
				keys = append(keys, k)
			}
			r.p++
		default:
			if depth == 0 {
				r.read(name, "", true)
			}
			r.readPath(keys...)
			if r.undef.set && r.undef.pos == r.base+start {
				r.undef.path = r.src[start:r.p] // name the whole path, not just the undefined prefix
			}
			return v
		}
	}
}

// segment is the value of a path's next segment: key's, or with ruby (Dialect.RubyLookups)
// Ruby Liquid's, where a nil or false first segment is the whole lookup's value, past it a
// property or index of nil or false is undefined, a bracket index is rubyIndex's and a
// property rubyProp's.
func segment(v any, k val, at int, ruby, falsyRoot bool, depth int, dot bool) any {
	switch {
	case falsyRoot:
		return v
	case ruby && depth > 0 && (v == nil || v == false):
		return Undefined{}
	case ruby && !dot:
		return rubyIndex(v, k, at)
	}
	if s, ok := k.str(); ruby && ok {
		if x, ok := rubyProp(v, s, at); ok {
			return x
		}
	}
	return key(v, k, at)
}

// rubyIndex is v[k] as Ruby Liquid's Context#variable reads it: a Hash by a String key it
// has, an Array by an Integer, and an Integer miss on either is nil, as fetch returns it.
// Every other index of a Hash, Array, String, Integer or true is undefined.
func rubyIndex(v any, k val, at int) any {
	n, isInt := rubyInt(k)
	s, isStr := k.str()
	switch k.x.(type) {
	case nil, Undefined, nilLitT, bool, string, json.Number, int, int64, float64, map[string]any, []any:
	default:
		return key(v, k, at)
	}
	switch m := v.(type) {
	case Undefined:
		return v
	case map[string]any:
		if x, ok := m[s]; ok && isStr {
			return x
		}
		if isInt {
			return nil
		}
	case []any:
		switch {
		case !isInt:
		case n >= float64(len(m)):
			return nil
		case n >= 0:
			return m[int(n)]
		case n >= -float64(len(m)):
			return m[len(m)+int(n)]
		}
	case string, bool, int, int64:
	default:
		if _, ok := rubyInt(val{x: v}); ok {
			break
		}
		if _, ok := num(v, at); ok {
			bail(at, "dialect-ruby-float-index", "index of a Float, which render's Ruby Liquid reads as nil")
		}
		return key(v, k, at)
	}
	return Undefined{}
}

// rubyInt is k as a Ruby Integer index: an integer literal or value.
func rubyInt(k val) (float64, bool) {
	text := k.s
	switch {
	case k.lit == litNum && text == "":
		return k.n, k.n == math.Trunc(k.n)
	case k.lit == litNum:
	case k.lit != 0:
		return 0, false
	default:
		switch x := k.x.(type) {
		case int:
			return float64(x), true
		case int64:
			return float64(x), true
		case float64: // mist's loop indexes and sizes
			return x, x == math.Trunc(x) && math.Abs(x) < maxSafeInt
		case json.Number:
			text = string(x)
		default:
			return 0, false
		}
	}
	if strings.ContainsAny(text, ".eE") {
		return 0, false
	}
	n, err := strconv.ParseFloat(text, 64)
	return n, err == nil
}

// rubyProp is Ruby Liquid's property s of v, where it differs from liquidjs's: strings
// have size, first and last too (in characters), a Hash's first is its first pair, and
// an Array has no other properties.
func rubyProp(v any, s string, at int) (any, bool) {
	switch m := v.(type) {
	case string:
		if !magic(s) {
			return nil, false
		}
		if !utf8.ValidString(m) {
			bail(at, "invalid-utf8", "%s of invalid UTF-8", s)
		}
		switch s {
		case "size":
			return boxInt(utf8.RuneCountInString(m)), true
		case "first":
			_, n := utf8.DecodeRuneInString(m)
			return m[:n], true
		}
		_, n := utf8.DecodeLastRuneInString(m)
		return m[len(m)-n:], true
	case map[string]any:
		if _, ok := m[s]; ok || !magic(s) {
			return nil, false
		}
		if s == "first" {
			bail(at, "dialect-ruby-hash-first", "first of a Hash, which Ruby reads as its first pair")
		}
		if s == "last" {
			return Undefined{}, true
		}
	case []any:
		if !magic(s) {
			return Undefined{}, true
		}
	default:
		if _, ok := num(v, at); ok && s == "size" {
			bail(at, "dialect-ruby-number-size", "size of a number, which Ruby reads as an Integer's byte width")
		}
	}
	return nil, false
}

// read records, for Engine.Reads, that the template reads key of the variable name, or
// with whole, all of it. A nil key list means the whole variable.
func (r *renderer) read(name, key string, whole bool) {
	if r.reads != nil {
		r.record(name, key, whole)
	}
}

func (r *renderer) record(name, key string, whole bool) {
	keys, seen := r.reads[name]
	switch {
	case name == "forloop", seen && keys == nil:
	case whole:
		r.reads[name] = nil
	case !slices.Contains(keys, key):
		r.reads[name] = append(keys, key)
	}
}

// readPath records, for Engine.ReadPaths, a path that starts at the variable keys[0], up
// to the first key that isn't a literal string, or is size.
func (r *renderer) readPath(keys ...val) {
	if r.paths == nil || keys[0].s == "forloop" {
		return
	}
	var path []string
	for i, k := range keys {
		if k.lit != litStr || i > 0 && k.s == "size" {
			break
		}
		path = append(path, k.s)
	}
	r.paths = append(r.paths, path)
}

func (r *renderer) root(name string, at int) any {
	for i := len(r.binds) - 1; i >= 0; i-- {
		if r.binds[i].name == name {
			return r.binds[i].item
		}
	}
	for i := r.depth - 1; i >= 0; i-- {
		if f := r.frame(i); f.looping() && f.active && f.name == name {
			return f.item()
		}
	}
	if v, ok := r.assigns[name]; ok {
		return v
	}
	if v, ok := r.env[name]; ok {
		return v
	}
	if v, ok := r.vars[name]; ok {
		return v
	}
	if magic(name) {
		bail(r.base+at, "builtin-variable-name", "%q resolves to a liquidjs built-in", name)
	}
	return Undefined{}
}

// binding is an expression filter's item, which shadows every other variable of its name.
type binding struct {
	name string
	item any
}

// expValue evaluates exp as liquidjs's Value does for where_exp and the like (a condition's
// value, as in filtered conditions, then its filters) with name bound to item. Under strict,
// undefined variables throw unless the first filter is default.
func (r *renderer) expValue(eval bool, exp, name string, item any, at int) val {
	src, base, p, undef, hit := r.src, r.base, r.p, r.undef, r.lenientUndef
	r.exps++
	r.src, r.base, r.p, r.undef, r.lenientUndef = exp, at, 0, pendingUndef{}, false
	r.binds = append(r.binds, binding{name, item})
	v, _, _ := r.value(eval, true, true)
	if k := v.keyword(); k != "" {
		bail(at, "keyword-outside-equality", "%s is only supported in conditions and output", k)
	}
	lenient := false
	if r.peek() == '|' {
		save := r.p
		r.p++
		r.ws()
		lenient = r.ident() == "default"
		r.p = save
		v = r.filters(v, eval)
	}
	r.end()
	if r.lenientUndef && !lenient {
		panic(bailout{&Error{Kind: ErrUndefined, Code: "undefined", Pos: at, Msg: exp}})
	}
	r.binds = r.binds[:len(r.binds)-1]
	r.src, r.base, r.p, r.undef, r.lenientUndef = src, base, p, undef, hit
	r.exps--
	return v
}

func literal(name string) bool {
	switch name {
	case "true", "false", "nil", "null", "empty", "blank":
		return true
	}
	return false
}

// pendingUndef is a strict undefined variable not yet raised. It's kept unallocated
// because a leading default filter can still make it lenient.
type pendingUndef struct {
	set   bool
	pos   int
	path  string
	keys  [8]val // up to the first undefined one, for Error.Path
	nkeys int    // -1 when there were more than fit
}

func newPendingUndef(pos int, path string, keys []val) pendingUndef {
	u := pendingUndef{set: true, pos: pos, path: path}
	if u.nkeys = copy(u.keys[:], keys); len(keys) > len(u.keys) {
		u.nkeys = -1
	}
	return u
}

// names is the keys as liquidjs joins them into its undefined variable error, or nil when
// mist can't say: too many keys, or one with no JavaScript string mist reproduces.
func (u *pendingUndef) names() (names []string) {
	if !u.set || u.nkeys < 0 {
		return nil
	}
	defer func() {
		if e := recover(); e != nil {
			if _, ok := e.(bailout); !ok {
				panic(e)
			}
			names = nil
		}
	}()
	names = make([]string, u.nkeys)
	for i, k := range u.keys[:u.nkeys] {
		names[i] = jsString(k, u.pos)
	}
	return names
}

// reserved words that liquidjs parses as operators even where a variable is expected.
func reserved(name string) bool {
	return name == "contains" || name == "and" || name == "or" || name == "not"
}

// magic keys that liquidjs computes when the property is absent.
func magic(key string) bool { return key == "size" || key == "first" || key == "last" }

// rangeLit = "(" ws expr ws ".." ws expr ws ")" with integer bounds, liquidjs's range(+lo, +hi + 1).
func (r *renderer) rangeLit(eval bool) any {
	lo, n := r.rangeBounds(eval)
	if !eval {
		return nil
	}
	out := make([]any, n)
	for i := range out {
		out[i] = boxInt(lo + i)
	}
	return out
}

// rangeBounds parses a range literal and charges for its items, returning its first item and count.
func (r *renderer) rangeBounds(eval bool) (first, n int) {
	at := r.pos()
	r.p++
	lo := r.expr(eval, false)
	r.ws()
	if !strings.HasPrefix(r.src[r.p:], "..") {
		bail(r.pos(), "range-syntax", "expected .. in range")
	}
	r.p += 2
	hi := r.expr(eval, false)
	r.ws()
	if r.peek() != ')' {
		bail(r.pos(), "range-syntax", "expected ) after range")
	}
	r.p++
	if !eval {
		return 0, 0
	}
	a, b := rangeBound(lo, at), rangeBound(hi, at)
	if b-a >= maxRange {
		bail(at, "range-too-long", "range of more than %d items", maxRange)
	}
	if b >= a {
		r.charge(b-a+1, at) // liquidjs charges memoryLimit for the items
	}
	return a, max(0, b-a+1)
}

const maxRange = 100000

// rangeBound is an integer range bound; liquidjs's unary + reads other values differently from toNumber.
func rangeBound(v val, at int) int {
	f, ok := v.check(at).num(at)
	if !ok || f != math.Trunc(f) || math.Abs(f) >= maxSafeInt {
		bail(at, "range-bound", "range bound that isn't an integer")
	}
	return int(f)
}

func (f *frame) item() any {
	i := int(f.idx)
	if f.rev {
		i = f.len() - 1 - i
	}
	if f.coll != nil {
		return f.coll[i]
	}
	if f.x == nil {
		f.x = boxInt(int(f.n) + i)
	}
	return f.x
}

// forloop resolves forloop.<prop> against the innermost for, as liquidjs's ForloopDrop.
func (r *renderer) forloop(eval bool, start int) any {
	f := r.loop()
	if f == nil || r.peek() != '.' {
		bail(r.base+start, "forloop-outside-for", "forloop outside a for loop or without a property")
	}
	r.p++
	at := r.pos()
	p := r.ident()
	if p == "" {
		bail(at, "expected-property-name", "expected property name")
	}
	switch p {
	case "next", "valueOf", "toString", "toLocaleString", "constructor", "hasOwnProperty", "isPrototypeOf",
		"propertyIsEnumerable", "liquidMethodMissing", "__proto__", "__defineGetter__", "__defineSetter__",
		"__lookupGetter__", "__lookupSetter__":
		bail(at, "forloop-js-property", "forloop.%s is a JavaScript property of liquidjs's ForloopDrop", p)
	}
	if !eval {
		return nil
	}
	n, i := f.len(), int(f.idx)
	var v any
	switch p {
	case "index":
		v = boxInt(i + 1)
	case "index0", "i":
		v = boxInt(i)
	case "rindex":
		v = boxInt(n - i)
	case "rindex0":
		v = boxInt(n - i - 1)
	case "first":
		v = i == 0
	case "last":
		v = i == n-1
	case "length":
		v = boxInt(n)
	case "name":
		v = f.name + "-" + r.tpl[f.collStart:f.collEnd]
	default:
		v = Undefined{} // liquidjs 10.26 has no parentloop or other properties
	}
	return v
}

// loop is the innermost for frame, or nil.
func (r *renderer) loop() *frame {
	for i := r.depth - 1; i >= 0; i-- {
		if f := r.frame(i); f.looping() {
			return f
		}
	}
	return nil
}
