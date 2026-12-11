package mist

import (
	"encoding/json"
	"math"
	"time"
)

// Dialect changes how values print and compare, and which constructs mist accepts,
// so an application can target a Liquid engine that differs from liquidjs. With a
// dialect set, matching that engine is up to the dialect's author.
type Dialect struct {
	// Output appends a printed non-string value: a number, bool, array, object, or
	// the Blank or Empty keyword. Strings, nil and undefined never reach it.
	Output func(dst []byte, v any) ([]byte, error)

	// Compare evaluates ==, !=, <, >, <=, >= in conditions, and matches when values
	// against the case subject with ==.
	Compare func(op string, a, b any) (bool, error)

	// Contains evaluates a contains b in conditions. With Compare set and Contains
	// nil, contains bails.
	Contains func(a, b any) (bool, error)

	// Reject makes these constructs bail, in both Render and Check.
	Reject Constructs

	// NoDefaultLeniency turns off liquidjs's rule that a leading `| default`
	// makes an undefined input lenient under strict.
	NoDefaultLeniency bool

	// NumberText hands number literals to hooks and registered filters as
	// json.Number holding their text, so an engine that distinguishes 2.0 from 2
	// (Ruby's Float and Integer) sees which was written.
	NumberText bool

	// NoBuiltinFilters makes every filter that isn't in Engine.Filters bail,
	// built-ins included, for an engine whose filters all differ from liquidjs's.
	// A registered filter returning ErrBuiltin bails too. With
	// Engine.PassUnknownFilters, a name liquidjs doesn't define still passes through.
	NoBuiltinFilters bool

	// StrictAssign makes an undefined variable in an assign's value ErrUndefined under
	// strict, as Ruby Liquid's strict_variables does; liquidjs reads it leniently.
	StrictAssign bool

	// RubyLookups looks variables up as Ruby Liquid's Context#variable does: when the
	// first segment is nil or false the whole lookup is that value, and past it a
	// property or index of nil or false is undefined (ErrUndefined under strict). A
	// bracket index reads a Hash by a String key and an Array by an Integer, and an
	// undefined index in a condition is nil. Only a property computes size, first and
	// last, strings' in characters, and a Hash's computed first (its first pair) bails.
	RubyLookups bool

	// RubyLax reads conditions, outputs and assigns as Ruby Liquid 2.5's lax parser
	// does. A condition is and/or-joined segments of `operand [op [operand]]`: a
	// missing right operand is nil, and anything after a segment, filters included,
	// is ignored. An output's or assign's value is its first operand, then its
	// filters from the first `|`. A glued operand such as `x==2` is a lookup of its
	// word runs, `x["2"]`, as Ruby's Context#variable reads it, and so is one holding
	// a brace, such as `{{a.b}}` nested in a tag. An operator Ruby
	// doesn't know (Ruby's "Unknown operator" error), and anything mist can't split
	// exactly as Ruby does, bails.
	RubyLax bool

	// RawStrings reads string literals as Ruby Liquid's QuotedString does: a string
	// ends at the first matching quote and keeps its backslashes.
	RawStrings bool

	// RubyForElse renders a for's else when the collection is empty after offset and
	// limit, as Ruby Liquid does; liquidjs tests it before them.
	RubyForElse bool

	// ZoneOffset is the date filter's offset east of UTC, in seconds, for an IANA zone
	// name at t, in place of Location's, so an engine can pin zones to its target's
	// tz data. False bails.
	ZoneOffset func(name string, t time.Time) (int, bool)
}

// Constructs is a set of template constructs a Dialect can reject.
type Constructs uint32

// The constructs a Dialect can reject.
const (
	TrimMarkers       Constructs = 1 << iota // {{- -}} {%- -%}
	NegativeLiterals                         // -3, including negative indexes
	UnspacedOperators                        // a comparison operator with no whitespace before it: x==2
	RawBlocks                                // {% raw %}…{% endraw %}
	BlankKeyword                             // == blank, != blank
	EmptyKeyword                             // == empty, != empty
	LooseExpressions                         // operands and operators beyond cond's grammar: {{ a and b }}, {% if a b %}, not, a == b == c, a dangling operator
)

// Keyword is how a keyword literal reaches Dialect.Compare and Dialect.Output.
type Keyword string

// Blank and Empty are the blank and empty keywords as the hooks see them.
const (
	Blank Keyword = "blank"
	Empty Keyword = "empty"
)

func (r *renderer) rejects(c Constructs) bool {
	return r.dialect != nil && r.dialect.Reject&c != 0
}

// hookValue is v as dialect hooks see it: nil for nil, undefined and the nil
// literal, int64 for integral number literals and results, float64 for the rest,
// Blank and Empty for those keywords.
func (v val) hookValue() any {
	switch v.lit {
	case litStr:
		return v.s
	case litNum:
		if v.s != "" {
			return json.Number(v.s) // a literal under Dialect.NumberText
		}
		if v.n == math.Trunc(v.n) && math.Abs(v.n) < maxSafeInt {
			return int64(v.n)
		}
		return v.n
	}
	switch v.x.(type) {
	case Undefined, nilLitT:
		return nil
	case blankT:
		return Blank
	case emptyT:
		return Empty
	}
	return v.x
}

func (r *renderer) dialectOutput(v val) {
	out, err := r.dialect.Output(r.out, v.hookValue())
	if err != nil {
		panic(bailout{hookErr("dialect", "output", r.base, err)})
	}
	r.out = out
}

func (r *renderer) dialectCompare(op string, a, b val, at int) bool {
	ok, err := r.dialect.Compare(op, a.hookValue(), b.hookValue())
	if err != nil {
		panic(bailout{hookErr("dialect", "compare", at, err)})
	}
	return ok
}

// when matches a when value against the case subject, with the dialect's == unless
// either is a Comparer, as in conditions.
func (r *renderer) when(subject, v val, at int) bool {
	if r.dialect != nil && r.dialect.Compare != nil && !isComparer(subject) && !isComparer(v) {
		return r.dialectCompare("==", subject, v, at)
	}
	return eq(subject, v, at)
}

func (r *renderer) dialectContains(a, b val, at int) bool {
	ok, err := r.dialect.Contains(a.hookValue(), b.hookValue())
	if err != nil {
		panic(bailout{hookErr("dialect", "contains", at, err)})
	}
	return ok
}
