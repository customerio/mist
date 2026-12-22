package mist

import (
	"errors"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// FilterFunc implements a filter. Returning an error that wraps ErrUnsupported
// hands the template to the full engine, ErrBuiltin applies the built-in filter of
// the same name instead, and ErrUnchanged leaves the input as it was; any other
// error stops rendering.
type FilterFunc func(f Filter) (any, error)

// Filter is one application of a registered filter.
type Filter struct {
	Name   string
	Input  any   // nil for both nil and undefined; inside arrays and objects, undefined is Undefined
	Args   []any // positional arguments
	Strict bool
	Now    func() time.Time // the engine's clock: Engine.Now, or time.Now when that's nil

	undef uint8 // bit 0 for Input, bit i+1 for Args[i]
}

// InputUndefined reports whether a nil Input is JavaScript's undefined, such as a
// missing variable or a built-in filter's undefined result, rather than null.
func (f Filter) InputUndefined() bool { return f.undef&1 != 0 }

// ArgUndefined reports whether a nil Args[i] is JavaScript's undefined rather than null.
func (f Filter) ArgUndefined(i int) bool {
	return i >= 0 && i < len(f.Args) && f.undef&(2<<i) != 0
}

const maxFilterArgs = 4

// filters applies a `| name: arg, …` chain to v.
func (r *renderer) filters(v val, eval bool) val {
	for first := true; ; first = false {
		r.ws()
		if r.peek() != '|' {
			return v
		}
		r.p++
		r.ws()
		at := r.pos()
		name := r.ident()
		if name == "" {
			bail(at, "expected-filter-name", "expected filter name")
		}
		if first && name == "default" && r.undef.set && (r.dialect == nil || !r.dialect.NoDefaultLeniency) {
			// liquidjs makes the input lenient when default is the first filter (lenientIf).
			r.undef, v = pendingUndef{}, val{}
		}

		var buf [maxFilterArgs]val
		args, allowFalse, named := buf[:0], false, false
		r.ws()
		for sep := byte(':'); r.peek() == sep; sep = ',' {
			r.p++
			r.ws()
			if sep == ':' && (r.p == len(r.src) || r.peek() == '|') {
				break // liquidjs takes "| f:" as no arguments
			}
			if key, ok := r.namedArg(); ok {
				r.ws()
				w := r.ident()
				if key != "allow_false" || name != "default" || (w != "true" && w != "false") {
					bail(at, "named-filter-arguments", "named filter arguments other than default's allow_false: true/false are not supported")
				}
				if len(args) == 0 {
					bail(at, "named-filter-arguments", "allow_false needs a default value before it") // liquidjs uses the pair as the default
				}
				allowFalse, named = w == "true", true
			} else {
				if named {
					bail(at, "named-filter-arguments", "positional filter arguments after allow_false are not supported")
				}
				if len(args) == maxFilterArgs {
					bail(at, "too-many-filter-arguments", "more than %d filter arguments", maxFilterArgs)
				}
				if eval && strings.IndexByte(r.src[r.p:], '[') >= 0 {
					// liquidjs reads `x[y]:` as a keyword argument, so look for the ':' before evaluating y.
					save := r.p
					r.expr(false, false)
					r.ws()
					if r.peek() == ':' {
						bail(at, "named-filter-arguments", "named filter arguments other than default's allow_false: true/false are not supported")
					}
					r.p = save
				}
				arg := r.expr(eval, false)
				if k := arg.keyword(); k != "" {
					bail(at, "keyword-outside-equality", "%s is only supported in conditions and output", k)
				}
				args = append(args, arg)
				r.ws()
				if r.peek() == ':' {
					bail(at, "named-filter-arguments", "named filter arguments other than default's allow_false: true/false are not supported")
				}
			}
			r.ws()
		}

		if eval {
			r.raiseUndef() // liquidjs throws evaluating the input or an argument, before the filter runs
			r.spend(name, v, args, at)
		}
		fn, registered := r.filterFns[name]
		if !registered && r.dialect != nil && r.dialect.NoBuiltinFilters {
			if !r.passUnknown || liquidjsFilters[name] {
				bail(at, "filter:"+name, "filter %q isn't registered, and the dialect has no built-ins", name)
			}
			continue // an unknown filter: its arguments were evaluated above
		}
		if registered {
			if !eval {
				r.readExp(name, args)
				continue
			}
			out, builtin := r.callFilter(fn, name, v, args, at)
			if !builtin {
				v = out
				continue
			}
		}
		switch {
		case name == "default" && len(args) <= 1:
			if eval {
				v = defaultFilter(v, args, allowFalse, at)
			}
		default:
			v = r.builtinFilter(name, v, args, eval, at)
		}
	}
}

// readExp records, for Engine.ReadPaths, what a registered *_exp filter's expression reads,
// since ErrBuiltin has the built-in evaluate it. One mist can't parse can read anything.
func (r *renderer) readExp(name string, args []val) {
	if r.paths == nil || !strings.HasSuffix(name, "_exp") || !liquidjsFilters[name] || r.dialect != nil && r.dialect.NoBuiltinFilters {
		return
	}
	var err error
	c := *r // a copy, so a bail leaves r where it was
	func() {
		defer c.recoverBail(&err)
		c.builtinFilter(name, val{}, args, false, 0)
	}()
	r.paths = c.paths
	r.readsAll = c.readsAll || err != nil
}

// spend charges a filter at least what liquidjs's memoryLimit does, before it runs.
// ponytail: charges inputs, as liquidjs does, plus the output of replace and date, the
// filters whose output can dwarf their input; other results aren't charged.
func (r *renderer) spend(name string, v val, args []val, at int) {
	// liquidjs charges these nothing, and the built-ins don't read an array's items or,
	// except size's and last's, a string, so a loop over a big value isn't charged it each time.
	if _, registered := r.filterFns[name]; !registered {
		_, isStr := v.str()
		switch name {
		case "default", "raw", "first":
			r.charge(1, at)
			return
		case "size", "last":
			if !isStr {
				r.charge(1, at)
				return
			}
		}
	}
	in := r.memSize(v)
	cost := in
	for _, a := range args {
		cost += r.memSize(a)
	}
	switch name {
	case "escape_once": // escape(unescape(s)) charges s twice
		cost += in
	case "join":
		sep := 1 // a nil separator joins with ' '
		if len(args) > 0 && !isNil(args[0]) {
			sep = memSize(args[0])
		}
		n := 1 // liquidjs's toArray wraps a value that isn't an array or nil
		if a, ok := v.x.([]any); ok && v.lit == 0 {
			n = len(a)
		} else if isNil(v) {
			n = 0
		}
		cost += n * (1 + sep)
	case "truncate", "truncatewords", "array_to_sentence_string":
		i := 1 // an undefined ellipsis defaults to '...'
		if name == "array_to_sentence_string" {
			i = 0 // and an undefined connector to 'and'
		}
		if len(args) <= i || args[i].lit == 0 && args[i].x == (Undefined{}) {
			cost += 3
		}
	case "slice", "sample": // liquidjs charges slice's length and sample's count
		if i := len(args) - 1; i >= 0 && (name == "sample" || i == 1) {
			if f, ok := args[i].check(at).num(at); ok {
				cost += int(min(math.Abs(f), maxSafeInt))
			}
		}
	case "replace": // liquidjs charges replace's output, of what any input prints as
		if len(args) == 2 {
			p, _ := args[0].str()
			if growth := memSize(args[1]) - len(p); growth > 0 {
				n := memSize(v) // an object prints as [object Object], which p occurs in at most that often
				if _, obj := v.x.(map[string]any); !obj {
					n = strings.Count(toStr(v, at), p)
				}
				cost += (n + 1) * growth
			}
		}
	}
	r.charge(cost, at)
}

func (r *renderer) charge(cost, at int) {
	if r.spent += cost; r.spent > r.limits.Memory {
		bail(at, "memory-limit", "filters over the memory limit of %d", r.limits.Memory)
	}
}

// memSize is memSize(v), remembering the sizes of the last few large arrays so that a
// filter on an array inside a loop over it doesn't walk the array every iteration.
func (r *renderer) memSize(v val) int {
	a, ok := v.x.([]any)
	if !ok || v.lit != 0 || len(a) == 0 {
		return memSize(v)
	}
	p := &a[0]
	c := r.sizes
	if c != nil {
		for _, e := range c.e {
			if e.p == p && e.n == len(a) {
				return e.size
			}
		}
	}
	n := dataSize(a)
	if n >= minCachedSize {
		if c == nil {
			c = new(sizeCache)
			r.sizes = c
		}
		c.e[c.next] = sizeEntry{p, len(a), n}
		c.next = (c.next + 1) % len(c.e)
	}
	return n
}

const minCachedSize = 256

// sizeCache holds a few array sizes; render data and filter results are never mutated, so
// an array's first item and length identify its contents.
type sizeCache struct {
	e    [8]sizeEntry
	next int
}

type sizeEntry struct {
	p       *any
	n, size int
}

// memSize is at least the length liquidjs charges for a value: a string's UTF-16 length
// (no more than its bytes) but 1 for ”, which array filters wrap in a one-item array,
// an array's length plus its items', and a bound on the length a number, boolean or
// object prints as.
func memSize(v val) int {
	switch v.lit {
	case litStr:
		return max(len(v.s), 1)
	case litNum:
		return 24
	}
	return dataSize(v.x)
}

func dataSize(x any) int {
	switch x := x.(type) {
	case string:
		return max(len(x), 1)
	case []any:
		n := len(x)
		for _, e := range x {
			n += dataSize(e)
		}
		return n
	case nil, Undefined, nilLitT:
		return 0
	}
	return 24
}

// namedArg consumes `key:` if the next argument is named.
func (r *renderer) namedArg() (string, bool) {
	save := r.p
	key := r.ident()
	r.ws()
	if key != "" && r.peek() == ':' {
		r.p++
		return key, true
	}
	r.p = save
	return "", false
}

// callFilter applies a registered filter, or reports that it asked for the built-in.
func (r *renderer) callFilter(fn FilterFunc, name string, v val, args []val, at int) (out val, builtin bool) {
	if fn == nil {
		bail(at, "nil-filter-func", "filter %q is registered without a function", name) // e.g. for Check only
	}
	f := Filter{Name: name, Input: v.data(), Args: make([]any, len(args)), Strict: r.strict, Now: r.clock()}
	if isNilLit(v) {
		bail(at, "nil-literal-registered-filter", "the nil literal into a registered filter, which liquidjs passes as a Drop")
	}
	if isUndef(v) {
		f.undef |= 1
	}
	for i, a := range args {
		if isNilLit(a) {
			bail(at, "nil-literal-registered-filter", "the nil literal into a registered filter, which liquidjs passes as a Drop")
		}
		f.Args[i] = a.data()
		if isUndef(a) {
			f.undef |= 2 << i
		}
	}
	x, err := fn(f)
	switch {
	case errors.Is(err, ErrBuiltin):
		if r.dialect != nil && r.dialect.NoBuiltinFilters {
			bail(at, "filter:"+name, "filter %q fell back to a built-in, and the dialect has none", name)
		}
		return val{}, true
	case errors.Is(err, ErrUnchanged):
		return v, false
	}
	if err != nil {
		panic(bailout{hookErr("filter", name, at, err)})
	}
	return val{x: x}, false
}

// data is v as a registered filter sees it: nil stands for undefined too.
func (v val) data() any {
	if isNil(v) {
		return nil
	}
	return v.any()
}

// defaultFilter mirrors liquidjs: empty strings and arrays, nil, undefined and
// false (unless allow_false) are replaced.
func defaultFilter(v val, args []val, allowFalse bool, at int) val {
	d := val{x: Undefined{}} // the JavaScript default parameter
	if len(args) == 1 {
		d = args[0]
	}
	if s, ok := v.str(); ok {
		if s == "" {
			return d
		}
		return v
	}
	if v.lit == litNum || isComparer(v) {
		return v
	}
	switch x := v.check(at).x.(type) {
	case nil, Undefined, nilLitT:
		return d
	case bool:
		if !x && !allowFalse {
			return d
		}
	case []any:
		if len(x) == 0 {
			return d
		}
	}
	return v
}

// stringify appends v as liquidjs's stringify would render it.
func stringify(dst []byte, v val, at int) []byte {
	if s, ok := v.str(); ok {
		return append(dst, s...)
	}
	if s, ok := comparerString(v); ok {
		return append(dst, s...)
	}
	if v.lit == litNum {
		return appendJSNumber(dst, v.n)
	}
	switch x := v.check(at).x.(type) {
	case nil, Undefined, nilLitT:
		return dst
	case bool:
		if x {
			return append(dst, "true"...)
		}
		return append(dst, "false"...)
	case []any:
		for _, e := range x {
			dst = stringify(dst, val{x: e}, at)
		}
		return dst
	case map[string]any:
		bail(at, "stringify-object", "stringify of an object")
	}
	f, _ := v.num(at)
	return appendJSNumber(dst, f)
}

// capitalize mirrors JavaScript's s.charAt(0).toUpperCase() + s.slice(1).toLowerCase(),
// bailing on characters whose JavaScript mapping Go's simple case tables don't match.
// It returns s itself when nothing changes, which is common for names.
func capitalize(s string, at int) string {
	if s == "" {
		return ""
	}
	first, n := utf8.DecodeRuneInString(s)
	up := first
	if first <= 0xFFFF { // above, charAt(0) is half a surrogate pair, which has no case
		if jsUpperDiffers(first) {
			bail(at, "case-mapping", "capitalize of %q, whose JavaScript upper case differs", first)
		}
		up = unicode.ToUpper(first)
	}
	same := up == first
	for _, c := range s[n:] {
		if jsLowerDiffers(c) {
			bail(at, "case-mapping", "capitalize of %q, whose JavaScript lower case differs", c)
		}
		same = same && unicode.ToLower(c) == c
	}
	if same {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + utf8.UTFMax)
	b.WriteRune(up)
	for _, c := range s[n:] {
		b.WriteRune(unicode.ToLower(c))
	}
	return b.String()
}

// jsUpperDiffers covers full-Unicode expansions (ß→SS, ligatures, polytonic Greek) and
// characters whose case mappings Go's and Node's Unicode versions disagree on (Go 1.26
// is behind Node 22, Go 1.27 ahead). TestCaseMapping checks every code point against Node.
func jsUpperDiffers(c rune) bool {
	switch {
	case c == 0xDF, c == 0x149, c == 0x19B, c == 0x1F0, c == 0x264, c == 0x390, c == 0x3B0,
		c == 0x587, c == 0x1C8A:
		return true
	case c >= 0x1E96 && c <= 0x1E9A, c >= 0x1F50 && c <= 0x1FFC, c >= 0xA7CB && c <= 0xA7DC, c >= 0xFB00 && c <= 0xFB17,
		c >= 0x10D70 && c <= 0x10D85, c >= 0x16EBB && c <= 0x16ED3:
		return true
	}
	return false
}

// jsLowerDiffers covers İ→i̇, Σ (whose JavaScript lower case depends on word position),
// and mappings newer than Go's tables.
func jsLowerDiffers(c rune) bool {
	switch {
	case c == 0x130, c == 0x3A3, c == 0x1C89:
		return true
	case c >= 0xA7CB && c <= 0xA7DC, c >= 0x10D50 && c <= 0x10D65, c >= 0x16EA0 && c <= 0x16EB8:
		return true
	}
	return false
}
