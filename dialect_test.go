package mist

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

var errToy = errors.New("toy")

type call struct {
	op   string
	a, b any
}

// toyDialect prints values with type prefixes and compares by their printed form,
// deliberately unlike liquidjs, so the tests prove the hooks are used.
func toyDialect(calls *[]call) *Dialect {
	return &Dialect{
		Output: func(dst []byte, v any) ([]byte, error) {
			switch x := v.(type) {
			case bool:
				if x {
					return append(dst, "yes"...), nil
				}
				return append(dst, "no"...), nil
			case int64:
				return fmt.Appendf(dst, "int:%d", x), nil
			case float64:
				return fmt.Appendf(dst, "float:%g", x), nil
			case json.Number:
				return fmt.Appendf(dst, "num:%s", x), nil
			case []any:
				return fmt.Appendf(dst, "list:%d", len(x)), nil
			case map[string]any:
				return nil, ErrUnsupported
			case Keyword:
				return fmt.Appendf(dst, "kw:%s", x), nil
			}
			return nil, errToy
		},
		Compare: func(op string, a, b any) (bool, error) {
			*calls = append(*calls, call{op, a, b})
			switch op {
			case "==":
				return fmt.Sprint(a) == fmt.Sprint(b), nil
			case "!=":
				return fmt.Sprint(a) != fmt.Sprint(b), nil
			}
			return false, ErrUnsupported
		},
	}
}

func TestDialectOutput(t *testing.T) {
	e := Engine{Dialect: toyDialect(new([]call))}
	vars := map[string]any{"t": true, "f": false, "n": 2.5, "j": json.Number("2.0"), "xs": []any{1, 2}, "s": "str", "m": map[string]any{}, "odd": int32(1)}
	out, err := e.Render("{{ t }}{{ f }}{{ 3 }}{{ n }}{{ j }}{{ xs }}{{ empty }}|{{ s }}{{ missing }}{{ 'lit' }}", vars, false)
	if want := "yesnoint:3float:2.5num:2.0list:2kw:empty|strlit"; err != nil || out != want {
		t.Fatalf("got %q, %v; want %q", out, err, want)
	}
	if _, err := e.Render("{{ m }}", vars, false); !errors.Is(err, ErrUnsupported) {
		t.Errorf("map: got %v; want ErrUnsupported", err)
	}
	if _, err := e.Render("{{ odd }}", vars, false); !errors.Is(err, errToy) {
		t.Errorf("odd type: got %v; want the dialect's error", err)
	}
	// echo and raw skip liquidjs's outputEscape, which the Output hook stands in for.
	for _, tpl := range []string{"{% echo t %}", "{% echo empty %}", "{{ t | raw }}"} {
		if _, err := e.Render(tpl, vars, false); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: got %v; want ErrUnsupported", tpl, err)
		}
	}
}

func TestDialectCompare(t *testing.T) {
	var calls []call
	e := Engine{Dialect: toyDialect(&calls)}
	vars := map[string]any{"n": 2.5, "s": "", "z": nil}
	for tpl, want := range map[string]string{
		"{% if n == '2.5' %}Y{% else %}N{% endif %}":            "Y", // liquidjs: different types, never equal
		"{% if n != 2 and s == blank %}Y{% else %}N{% endif %}": "N",
		"{% if n %}Y{% endif %}":                                "Y", // truthiness isn't a comparison
	} {
		if out, err := e.Render(tpl, vars, false); err != nil || out != want {
			t.Errorf("%s: got %q, %v; want %q", tpl, out, err, want)
		}
	}

	calls = nil
	if _, err := e.Render("{% if missing == z %}{% endif %}{% if 3 == s %}{% endif %}{% if s == blank %}{% endif %}{% if z == nil %}{% endif %}{% if s != empty %}{% endif %}", vars, true); err != nil {
		t.Fatal(err)
	}
	want := []call{{"==", nil, nil}, {"==", int64(3), ""}, {"==", "", Blank}, {"==", nil, nil}, {"!=", "", Empty}}
	if !reflect.DeepEqual(calls, want) {
		t.Errorf("hook arguments: got %#v; want %#v", calls, want)
	}
	for _, tpl := range []string{"{% if 3 < 4 %}{% endif %}", "{% if s contains 'a' %}{% endif %}"} {
		if _, err := e.Render(tpl, vars, false); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: got %v; want ErrUnsupported", tpl, err)
		}
	}
	// Ordering against a keyword goes to the hook too.
	calls = nil
	if _, err := e.Render("{% if s < blank %}{% endif %}", vars, false); !errors.Is(err, ErrUnsupported) || !reflect.DeepEqual(calls, []call{{"<", "", Blank}}) {
		t.Errorf("s < blank: got %v, %#v; want ErrUnsupported from the hook", err, calls)
	}
}

func TestDialectReject(t *testing.T) {
	for c, tpls := range map[Constructs][]string{
		TrimMarkers:       {"a {{- x }}", "{{ x -}} b", "{%- if true %}{% endif %}", "{% comment %}x{%- endcomment %}"},
		NegativeLiterals:  {"{{ -3 }}", "{{ xs[-1] }}", "{% if false %}{{ -1 }}{% endif %}"},
		UnspacedOperators: {"{% if x==2 %}{% endif %}", "{% if x== 2 %}{% endif %}", "{% if false %}{% if a<b %}{% endif %}{% endif %}"},
		RawBlocks:         {"{% raw %}{{ x }}{% endraw %}"},
		BlankKeyword:      {"{% if x == blank %}{% endif %}"},
		EmptyKeyword:      {"{% if x == empty %}{% endif %}"},
		LooseExpressions:  {"{% if a b %}{% endif %}", "{% if not a %}{% endif %}", "{% if a == %}{% endif %}", "{% if a == b == c %}{% endif %}", "{% if a and %}{% endif %}", "{% if a and b c %}{% endif %}", "{{ a and b }}", "{{ a b }}", "{% assign x = a == 1 %}", "{% echo a or b %}", "{% if false %}{{ and }}{% endif %}"},
	} {
		strict := Engine{Dialect: &Dialect{Reject: c}}
		for _, tpl := range tpls {
			if err := strict.Check(tpl); !errors.Is(err, ErrUnsupported) {
				t.Errorf("%s with Reject %b: Check got %v; want ErrUnsupported", tpl, c, err)
			}
			if _, err := strict.Render(tpl, map[string]any{"xs": []any{1}}, false); !errors.Is(err, ErrUnsupported) {
				t.Errorf("%s with Reject %b: Render got %v; want ErrUnsupported", tpl, c, err)
			}
			if err := Check(tpl); err != nil {
				t.Errorf("%s without a dialect: %v", tpl, err)
			}
		}
	}
	if err := (Engine{Dialect: &Dialect{Reject: UnspacedOperators}}).Check("{% if x ==2 %}{% endif %}"); err != nil {
		t.Errorf("whitespace before the operator is enough: %v", err)
	}
	if err := (Engine{Dialect: &Dialect{Reject: LooseExpressions}}).Check("{% if a == 1 and b or c contains 'x' | default: true %}{% endif %}{{ a | upcase }}{% assign x = a %}{% echo a %}"); err != nil {
		t.Errorf("cond's grammar and lone operands: %v", err)
	}
}

func TestDialectZoneOffset(t *testing.T) {
	var asked []string
	e := Engine{Dialect: &Dialect{ZoneOffset: func(name string, at time.Time) (int, bool) {
		asked = append(asked, name)
		return 90 * 60, name == "Pinned/Zone" && at.Equal(time.Unix(0, 0))
	}}}
	if out, err := e.Render("{{ 0 | date: '%H:%M %Z', 'Pinned/Zone' }}", nil, false); err != nil || out != "01:30 Pinned/Zone" {
		t.Errorf("pinned zone = %q, %v", out, err)
	}
	for _, tpl := range []string{"{{ 0 | date: '%H', 'America/New_York' }}", "{{ 1 | date: '%H', 'Pinned/Zone' }}", "{{ 0 | date: '%H', 'Local' }}"} {
		if _, err := e.Render(tpl, nil, false); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s = %v", tpl, err)
		}
	}
	if !reflect.DeepEqual(asked, []string{"Pinned/Zone", "America/New_York", "Pinned/Zone"}) {
		t.Errorf("ZoneOffset asked for %q", asked)
	}
}

func TestDialectNoDefaultLeniency(t *testing.T) {
	e := Engine{Dialect: &Dialect{NoDefaultLeniency: true}}
	if _, err := e.Render("{{ x | default: 'd' }}", nil, true); !errors.Is(err, ErrUndefined) {
		t.Errorf("strict leading default: got %v; want ErrUndefined", err)
	}
	if out, err := e.Render("{{ x | default: 'd' }}", nil, false); err != nil || out != "d" {
		t.Errorf("lax: got %q, %v; want d", out, err)
	}
}

func TestDialectSeesFractionalNumbers(t *testing.T) {
	e := Engine{Dialect: toyDialect(new([]call))}
	out, err := e.Render("{{ 1.5 }} {{ -2.5 | abs }} {{ 2 | times: 1 }} {{ 7 | divided_by: 2 }}", nil, false)
	if want := "float:1.5 float:2.5 int:2 float:3.5"; err != nil || out != want {
		t.Fatalf("got %q, %v; want %q", out, err, want)
	}
}

// NumberText keeps a literal's text, so a dialect can tell 2.0 from 2.
func TestDialectNumberText(t *testing.T) {
	var seen []any
	e := Engine{
		Dialect: &Dialect{NumberText: true, Output: func(dst []byte, v any) ([]byte, error) {
			seen = append(seen, v)
			return fmt.Appendf(dst, "%v", v), nil
		}},
		Filters: map[string]FilterFunc{"arg": func(f Filter) (any, error) { seen = append(seen, f.Args[0]); return f.Input, nil }},
	}
	out, err := e.Render("{{ 2.0 }}|{{ -3 }}|{{ 'x' | arg: 1.50 }}|{% assign n = 2.0 %}{{ n }}|{{ 1 | plus: 1 }}", nil, false)
	if want := "2.0|-3|x|2.0|2"; err != nil || out != want {
		t.Fatalf("got %q, %v; want %q", out, err, want)
	}
	if want := []any{json.Number("2.0"), json.Number("-3"), json.Number("1.50"), json.Number("2.0"), int64(2)}; !reflect.DeepEqual(seen, want) {
		t.Errorf("hooks saw %#v; want %#v", seen, want)
	}
}

// NoBuiltinFilters leaves only registered filters.
func TestDialectNoBuiltinFilters(t *testing.T) {
	e := Engine{
		Dialect: &Dialect{NoBuiltinFilters: true},
		Filters: map[string]FilterFunc{
			"mine": func(Filter) (any, error) { return "m", nil },
			"back": func(Filter) (any, error) { return nil, ErrBuiltin },
		},
	}
	if out, err := e.Render("{{ x | mine }}", nil, false); err != nil || out != "m" {
		t.Errorf("registered: got %q, %v", out, err)
	}
	for _, tpl := range []string{"{{ x | upcase }}", "{{ x | default: 1 }}", "{{ x | back }}", "{% if x %}{{ y | size }}{% endif %}"} {
		var me *Error
		_, err := e.Render(tpl, nil, false)
		if tpl[len(tpl)-1] == '}' && strings.Contains(tpl, "if x") {
			err = e.Check(tpl) // dead at render time, so only Check sees it
		}
		if !errors.As(err, &me) || !strings.HasPrefix(me.Code, "filter:") {
			t.Errorf("%s: got %v; want a filter: bail", tpl, err)
		}
	}
}

// With PassUnknownFilters, NoBuiltinFilters still passes through names liquidjs doesn't define.
func TestDialectNoBuiltinFiltersPassUnknown(t *testing.T) {
	e := Engine{
		Dialect:            &Dialect{NoBuiltinFilters: true},
		PassUnknownFilters: true,
		Filters: map[string]FilterFunc{
			"back": func(Filter) (any, error) { return nil, ErrBuiltin },
			"cat":  func(f Filter) (any, error) { return f.Input.(string) + "c", nil },
		},
	}
	vars := map[string]any{"x": "a"}
	for _, tc := range []struct{ tpl, want string }{
		{"{{ x | nope: 1, 'b' | cat }}", "ac"},
		{"{% assign y = x | Upcase %}{{ y }}", "a"},
		{"{{ missing | nope }}", ""},
	} {
		if out, err := e.Render(tc.tpl, vars, false); err != nil || out != tc.want {
			t.Errorf("%s: got %q, %v; want %q", tc.tpl, out, err, tc.want)
		}
	}
	if _, err := e.Render("{{ x | nope: missing }}", vars, true); !errors.Is(err, ErrUndefined) {
		t.Errorf("strict undefined argument: got %v; want ErrUndefined", err)
	}
	for tpl, code := range map[string]string{"{{ x | upcase }}": "filter:upcase", "{{ x | back }}": "filter:back", "{{ x | default: 1 }}": "filter:default"} {
		var me *Error
		if _, err := e.Render(tpl, vars, false); !errors.As(err, &me) || me.Code != code {
			t.Errorf("%s: got %v; want %s", tpl, err, code)
		}
	}
	if err := e.Check("{{ x | upcase }}"); err == nil {
		t.Error("Check upcase: got nil; want a bail")
	}
	if err := e.Check("{{ x | nope }}"); err != nil {
		t.Errorf("Check: got %v", err)
	}
}

// StrictAssign raises an undefined assign value under strict.
func TestDialectStrictAssign(t *testing.T) {
	tpl := "{% assign x = missing %}[{{ x }}]"
	if out, err := (Engine{}).Render(tpl, nil, true); err != nil || out != "[]" {
		t.Errorf("liquidjs: got %q, %v; want [] (lenient)", out, err)
	}
	e := Engine{Dialect: &Dialect{StrictAssign: true}}
	if _, err := e.Render(tpl, nil, true); !errors.Is(err, ErrUndefined) {
		t.Errorf("StrictAssign: got %v; want ErrUndefined", err)
	}
	if out, err := e.Render(tpl, nil, false); err != nil || out != "[]" {
		t.Errorf("StrictAssign, lax: got %q, %v; want []", out, err)
	}
}

// RubyLookups follows Ruby Liquid's Context#variable; want is Ruby Liquid 2.5's strict
// result, "undefined" for VariableNotFound.
func TestDialectRubyLookups(t *testing.T) {
	e := Engine{Dialect: &Dialect{RubyLookups: true}}
	for _, c := range []struct {
		tpl  string
		vars map[string]any
		want string
	}{
		{"[{{ c.x }}]", map[string]any{"c": nil}, "[]"},
		{"[{{ c.x.y }}]", map[string]any{"c": nil}, "[]"},
		{"[{{ c.x }}]", map[string]any{"c": false}, "[false]"},
		{"[{{ c.p.x }}]", map[string]any{"c": map[string]any{"p": nil}}, "undefined"},
		{"[{{ c.p.x.y }}]", map[string]any{"c": map[string]any{"p": nil}}, "undefined"},
		{"[{{ c.p.q.x }}]", map[string]any{"c": map[string]any{"p": map[string]any{"q": nil}}}, "undefined"},
		{"[{{ c.p[0] }}]", map[string]any{"c": map[string]any{"p": nil}}, "undefined"},
		{"[{{ c.p.x }}]", map[string]any{"c": map[string]any{"p": false}}, "undefined"},
		{"[{{ c.p }}]", map[string]any{"c": map[string]any{"p": nil}}, "[]"},
		{"{% if c.p.x %}y{% else %}n{% endif %}", map[string]any{"c": map[string]any{"p": nil}}, "n"},
		{"[{{ c[0] }}]", map[string]any{"c": []any{}}, "[]"},
		{"[{{ c[3] }}]", map[string]any{"c": []any{1}}, "[]"},
		{"[{{ c[0] }}]", map[string]any{"c": []any{1}}, "[1]"},
		{"[{{ c[i] }}]", map[string]any{"c": []any{}, "i": json.Number("2")}, "[]"},
		{"[{{ c[i] }}]", map[string]any{"c": []any{1}, "i": int64(-1)}, "[1]"},
		{"[{{ c[i] }}]", map[string]any{"c": []any{1}, "i": int64(-2)}, "undefined"},
		{"[{{ c[i] }}]", map[string]any{"c": []any{}, "i": json.Number("0.0")}, "undefined"},
		{"[{{ c[0].x }}]", map[string]any{"c": []any{}}, "undefined"},
		{"[{{ c[0] }}]", map[string]any{"c": map[string]any{"0": "z"}}, "[]"},
		{"[{{ c[i] }}]", map[string]any{"c": map[string]any{}, "i": 1}, "[]"},
		{"[{{ c['0'] }}]", map[string]any{"c": map[string]any{"0": "z"}}, "[z]"},
		{"[{{ c[1.5] }}]", map[string]any{"c": map[string]any{}}, "undefined"},
		{"[{{ c[i] }}]", map[string]any{"c": map[string]any{"0": "z"}, "i": "0"}, "[z]"},
		// strings' size, first and last count characters, as render's legacy engine does
		{"[{{ s.first }}{{ s.last }}{{ s.size }}][{{ e.first }}{{ e.last }}{{ e.size }}][{{ s.first.last }}]", map[string]any{"s": "é😀x", "e": ""}, "[éx3][0][é]"},
		{"{% if e.first == '' %}y{% endif %}", map[string]any{"e": ""}, "y"},
		{"[{{ h.size }}{{ h.first }}{{ xs.first }}{{ xs.last }}{{ xs.size }}]", map[string]any{"h": map[string]any{"first": "F", "k": 1}, "xs": []any{1, 2}}, "[2F122]"},
		// only a property computes them, and an Array has no string keys
		{"[{{ xs['first'] }}]", map[string]any{"xs": []any{1}}, "undefined"},
		{"[{{ xs['0'] }}]", map[string]any{"xs": []any{1}}, "undefined"},
		{"[{{ xs.n }}]", map[string]any{"xs": []any{1}}, "undefined"},
		{"[{{ h['size'] }}]", map[string]any{"h": map[string]any{}}, "undefined"},
		{"[{{ h.last }}]", map[string]any{"h": map[string]any{"k": 1}}, "undefined"},
		{"[{{ s[k] }}]", map[string]any{"s": "ab", "k": "size"}, "undefined"},
		{"[{{ s.x }}]", map[string]any{"s": "ab"}, "undefined"},
		{"[{{ h['k'] }}]", map[string]any{"h": map[string]any{"k": 1}}, "[1]"},
		{"[{{ c[i] }}]", map[string]any{"c": []any{1, 2}, "i": "1"}, "undefined"},
		{"[{{ c['size'] }}]", map[string]any{"c": []any{1}}, "undefined"},
		{"[{{ c['size'] }}]", map[string]any{"c": map[string]any{}}, "undefined"},
		{"[{{ c['size'] }}]", map[string]any{"c": map[string]any{"size": "s"}}, "[s]"},
		{"[{{ c['size'] }}]", map[string]any{"c": "abc"}, "undefined"},
		{"[{{ c[0] }}]", map[string]any{"c": "abc"}, "undefined"},
		{"[{{ c[0] }}]", map[string]any{"c": int64(5)}, "undefined"},
		{"[{{ c[0] }}]", map[string]any{"c": true}, "undefined"},
		{"[{{ c.x }}]", map[string]any{"c": 5}, "undefined"},
		{"[{{ c.first }}]", map[string]any{"c": int64(5)}, "undefined"},
		{"[{{ c.size }}]", map[string]any{"c": true}, "undefined"},
		{"{% if c.x == nil %}y{% endif %}", map[string]any{"c": 1.5}, "y"},
		{"[{{ c[i] }}]", map[string]any{"c": []any{1}, "i": json.Number("1.5")}, "undefined"},
		{"[{{ c[i] }}]", map[string]any{"c": map[string]any{"1.5": 1}, "i": json.Number("1.5")}, "undefined"},
		{"[{{ c[i] }}]", map[string]any{"c": map[string]any{"true": 1}, "i": true}, "undefined"},
		{"[{{ c[i] }}]", map[string]any{"c": []any{1}, "i": nil}, "undefined"},
		{"[{{ c[i] }}]", map[string]any{"c": map[string]any{"": 1}, "i": []any{}}, "undefined"},
		{"[{{ c[(1..2)] }}]", map[string]any{"c": []any{1, 2, 3}}, "undefined"},
		{"{% for x in c %}{{ c[forloop.index0] }}{% endfor %}", map[string]any{"c": []any{1, 2}}, "12"},
		{"{% if c[m] %}y{% else %}n{% endif %}", map[string]any{"c": []any{1}}, "n"},
		{"{% if c[m.x] == nil %}y{% endif %}", map[string]any{"c": map[string]any{}}, "y"},
		{"[{{ c[m] }}]", map[string]any{"c": []any{1}}, "undefined"},
	} {
		out, err := e.Render(c.tpl, c.vars, true)
		if errors.Is(err, ErrUndefined) {
			out = "undefined"
		}
		if out != c.want {
			t.Errorf("%s with %v: got %q, %v; want %q", c.tpl, c.vars, out, err, c.want)
		}
	}
	var me *Error
	if _, err := e.Render("{{ h.first }}", map[string]any{"h": map[string]any{"k": 1}}, false); !errors.As(err, &me) || me.Code != "dialect-ruby-hash-first" {
		t.Errorf("Hash first: got %v; want dialect-ruby-hash-first", err)
	}
	if _, err := e.Render("{{ n.size }}", map[string]any{"n": 5}, false); !errors.As(err, &me) || me.Code != "dialect-ruby-number-size" {
		t.Errorf("Integer size: got %v; want dialect-ruby-number-size", err)
	}
	if _, err := e.Render("{{ s.size }}", map[string]any{"s": "a\xff"}, false); !errors.As(err, &me) || me.Code != "invalid-utf8" {
		t.Errorf("invalid UTF-8: got %v; want invalid-utf8", err)
	}
	if out, err := e.Render("[{{ c.p.x }}]", map[string]any{"c": map[string]any{"p": nil}}, false); err != nil || out != "[]" {
		t.Errorf("lax: got %q, %v; want []", out, err)
	}
	if out, err := (Engine{}).Render("[{{ c.p.x }}]", map[string]any{"c": map[string]any{"p": nil}}, true); err != nil || out != "[]" {
		t.Errorf("liquidjs: got %q, %v; want [], a property of null being null", out, err)
	}
	if out, err := e.Render("[{{ c[m] }}]", map[string]any{"c": []any{1}}, false); err != nil || out != "[]" {
		t.Errorf("lax undefined index: got %q, %v; want []", out, err)
	}
	if out, err := e.Render("[{{ m[0] }}]", nil, false); err != nil || out != "[]" {
		t.Errorf("lax index of undefined: got %q, %v; want []", out, err)
	}
	if _, err := e.Render("[{{ c[i] }}]", map[string]any{"c": []any{1}, "i": struct{}{}}, false); !errors.Is(err, ErrUnsupported) {
		t.Errorf("index of an unknown type: got %v; want ErrUnsupported", err)
	}
	if _, err := e.Render("[{{ c[0] }}]", map[string]any{"c": json.Number("1.5")}, false); !errors.As(err, &me) || me.Code != "dialect-ruby-float-index" {
		t.Errorf("index of a Float: got %v; want dialect-ruby-float-index", err)
	}
	e.Dialect.NumberText = true
	if _, err := e.Render("[{{ c[1.0] }}]", map[string]any{"c": map[string]any{}}, true); !errors.Is(err, ErrUndefined) {
		t.Errorf("Float index: got %v; want ErrUndefined", err)
	}
	if _, err := e.Render("[{{ c[1.0] }}]", map[string]any{"c": []any{1, 2}}, true); !errors.Is(err, ErrUndefined) {
		t.Errorf("Float index of an Array: got %v; want ErrUndefined", err)
	}
}

// when matches with the dialect's ==, stopping at each when's first match.
func TestDialectCase(t *testing.T) {
	var calls []call
	e := Engine{Dialect: toyDialect(&calls), Filters: map[string]FilterFunc{
		"dec": func(f Filter) (any, error) { return &toyDecimal{fmt.Sprint(f.Input)}, nil },
	}}
	vars := map[string]any{"n": 2.5}
	for _, c := range []struct {
		tpl, want string
		hooked    bool
	}{
		{"{% case n %}{% when '2.5' %}Y{% else %}N{% endcase %}", "Y", true}, // liquidjs: N
		{"{% assign d = 1 | dec %}{% case d %}{% when 1 %}one{% when d %}self{% endcase %}", "self", false},
		{"{% if false %}{% case n %}{% when 1 %}{% endcase %}{% endif %}", "", false},
	} {
		calls = nil
		if out, err := e.Render(c.tpl, vars, false); err != nil || out != c.want || (calls != nil) != c.hooked {
			t.Errorf("%s: got %q, %v, hook calls %#v; want %q", c.tpl, out, err, calls, c.want)
		}
	}

	calls = nil
	if _, err := e.Render("{% case missing %}{% when nil, 3 %}{% when 3 or 'x' %}{% endcase %}", vars, false); err != nil {
		t.Fatal(err)
	}
	want := []call{{"==", nil, nil}, {"==", nil, int64(3)}, {"==", nil, "x"}}
	if !reflect.DeepEqual(calls, want) {
		t.Errorf("hook arguments: got %#v; want %#v", calls, want)
	}

	bad := Engine{Dialect: &Dialect{Compare: func(string, any, any) (bool, error) { return false, errToy }}}
	var me *Error
	if _, err := bad.Render("{% case 1 %}{% when 1 %}{% endcase %}", nil, false); !errors.Is(err, errToy) || !errors.As(err, &me) || me.Code != "hook:dialect:compare" {
		t.Errorf("hook error: got %v; want hook:dialect:compare wrapping it", err)
	}
}

// Contains takes over contains, including the cases liquidjs bails on.
func TestDialectContains(t *testing.T) {
	var calls []call
	e := Engine{Dialect: &Dialect{Contains: func(a, b any) (bool, error) {
		calls = append(calls, call{"contains", a, b})
		xs, ok := a.([]any)
		if !ok {
			return false, errToy
		}
		for _, x := range xs {
			if fmt.Sprint(x) == fmt.Sprint(b) {
				return true, nil
			}
		}
		return false, nil
	}}}
	vars := map[string]any{"xs": []any{1, nil}, "s": "abc"}
	out, err := e.Render("{% if xs contains '1' %}a{% endif %}{% if xs contains nil %}b{% endif %}{% if xs contains 3 %}c{% endif %}{% if false %}{% if xs contains 1 %}{% endif %}{% endif %}", vars, false)
	if err != nil || out != "ab" {
		t.Errorf("got %q, %v; want ab", out, err) // liquidjs: b, after bailing on contains nil
	}
	want := []call{{"contains", vars["xs"], "1"}, {"contains", vars["xs"], nil}, {"contains", vars["xs"], int64(3)}}
	if !reflect.DeepEqual(calls, want) {
		t.Errorf("hook arguments: got %#v; want %#v", calls, want)
	}

	var me *Error
	if _, err := e.Render("{% if s contains 'a' %}{% endif %}", vars, false); !errors.Is(err, errToy) || !errors.As(err, &me) || me.Code != "hook:dialect:contains" {
		t.Errorf("hook error: got %v; want hook:dialect:contains wrapping it", err)
	}
	if _, err := e.Render("{% if xs contains blank %}{% endif %}", vars, false); !errors.As(err, &me) || me.Code != "keyword-outside-equality" {
		t.Errorf("keyword: got %v; want keyword-outside-equality", err)
	}
}

// Outputs are render's legacy (Ruby Liquid 2.5 emulation) engine's.
func TestDialectRubyLax(t *testing.T) {
	e := Engine{Dialect: &Dialect{RubyLax: true}}
	data := map[string]any{"a": 1, "b": 0, "f": false, "t": true, "n": nil, "s": "x"}
	cond := func(c string) string { return "{% if " + c + " %}Y{% else %}N{% endif %}" }
	for tpl, want := range map[string]string{
		cond("a == 1 t"):          "Y",
		cond("a == 2 t"):          "N",
		cond("a == 1, t"):         "Y",
		cond("a == 1 T or f"):     "Y",
		cond("f | default: true"): "N",
		cond("b | plus: 1 > 5"):   "Y",
		cond("a =="):              "N",
		cond("n =="):              "Y",
		cond("n == and t"):        "Y",
		cond("a 1"):               "Y",
		cond("t and f or t"):      "Y",
		cond("f or t and f"):      "N",
		cond("a <> 1"):            "N",
		cond("a == 1 and_x"):      "Y",
		"{% unless a == 1 t %}Y{% endunless %}{% if f %}{% elsif t 1 %}E{% endif %}": "E",
		"{{ a b }}|{{ a, b }}|{{ a == 1 }}|{{ s junk | upcase }}":                    "1|1|1|X",
		"{% assign x = a b %}{{ x }}{% assign y = s | upcase %}{{ y }}":              "1X",
		// Block delimiters drop their markup.
		"{% if t %}x{% endif; %}y{% if t %}x{% endif foo bar %}y{% if t %}x{% endif;%}y":                "xyxyxy",
		`{% if t %}x{% endif "q %}y{% if t %}x{% endif 5% %}y`:                                          "xyxy",
		"{% if f %}x{% else; %}z{% endif %}{% if f %}x{% else if t %}z{% endif %}":                      "zz",
		"{% unless f %}x{% endunless; %}{% unless t %}x{% else; %}z{% endunless junk %}":                "xz",
		"{% for i in (1..2) %}{{ i }}{% endfor; %}{% for i in n %}{% else junk %}none{% endfor junk %}": "12none",
		"{% case a %}{% when 2 %}two{% else; %}other{% endcase; %}":                                     "other",
		"{% capture c %}x{% endcapture; %}{{ c }}":                                                      "x",
	} {
		if out, err := e.Render(tpl, data, false); err != nil || out != want {
			t.Errorf("%s: got %q, %v; want %q", tpl, out, err, want)
		}
	}
	for tpl, code := range map[string]string{
		cond("a b"):            "dialect-ruby-operator",
		cond("a = 1"):          "dialect-ruby-operator",
		cond("not a"):          "reserved-word-variable",
		cond(`a == "x"y`):      "dialect-ruby-fragment",
		cond(`a == 1 "x y"`):   "dialect-ruby-skipped-quote",
		cond(`a == 1 "x"or b`): "dialect-ruby-skipped-quote",
		cond(`a == 1 "x`):      "dialect-ruby-skipped-quote",
		cond("and a"):          "dialect-ruby-and-or",
		cond("a and"):          "dialect-ruby-and-or",
		cond("a or, b"):        "dialect-ruby-and-or",
		`{{ s "q" | upcase }}`: "dialect-ruby-skipped-quote",
	} {
		_, err := e.Render(tpl, data, false)
		var me *Error
		if !errors.As(err, &me) || me.Code != code {
			t.Errorf("%s: got %v; want %s", tpl, err, code)
		}
		if err := e.Check(tpl); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: Check got %v; want ErrUnsupported", tpl, err)
		}
	}
}

// Outputs are render's legacy (Ruby Liquid 2.5 emulation) engine's.
func TestDialectRubyGlued(t *testing.T) {
	e := Engine{Dialect: &Dialect{RubyLax: true}}
	data := map[string]any{
		"a": map[string]any{"1": "A1", "b": map[string]any{"c": "ABC"}, "x y": 1}, "c": map[string]any{"plan": map[string]any{"pro": "P"}},
		"s": "héllo", "xs": []any{4, 5}, "h": map[string]any{"size": "hs", "k": "v"}, "i": 5, "n": nil, "f": false,
		"true": map[string]any{"1": "T"}, "contains": map[string]any{"1": "C"}, "w": "A1", "ys": map[string]any{"1": []any{1, 2}},
	}
	cond := func(c string) string { return "{% if " + c + " %}Y{% else %}N{% endif %}" }
	for _, c := range []struct {
		tpl    string
		strict bool
		want   string
	}{
		{cond("a==1"), false, "Y"},
		{cond("a==2"), false, "N"},
		{cond("a==1 == 'A1'"), false, "Y"},
		{cond("a== 1"), false, "Y"},
		{cond("a==1 and xs==0"), false, "N"},
		{cond("q==1"), true, "N"},
		{"{% unless a==1 %}U{% endunless %}{% if false %}{% elsif a==1 %}E{% endif %}", false, "E"},
		{`{{ a==1 }}|{{ c.plan=="pro" }}|{{ a:1 }}|{{ a+b==c }}|{{ a.b..c }}|{{ a..b.c. }}`, false, "A1|P|A1|ABC|ABC|ABC"},
		{`{{ a=='1' | downcase }}|{{ a==1, x }}|{{ a==1 junk }}|{{ a=="x y" }}`, false, "a1|A1|A1|"},
		{"{{ xs==size }}|{{ xs==first }}|{{ xs==last }}|{{ s==size }}|{{ s==first }}|{{ h==size }}", false, "2|4|5|5|h|hs"},
		{"{{ xs==0 }}|{{ i==x }}|{{ n==x }}|{{ f==x }}|{{ q==x }}|{{ true==1 }}|{{ contains==1 }}", false, "|||false||T|C"},
		{"{{ n==x }}|{{ f==x }}", true, "|false"},
		{"{% case a==1 %}{% when 'A1' %}W{% else %}E{% endcase %}", false, "W"},
		{"{% case w %}{% when x, a==1 %}W{% else %}E{% endcase %}", false, "W"},
		{"{% case w %}{% when q==1 %}W{% else %}E{% endcase %}", true, "E"},
		{"{% case q==1 %}{% when nil %}W{% else %}E{% endcase %}", true, "W"},
		{"{% for y in ys==1 %}{{ y }}{% endfor %}{% for y in q==1 %}{{ y }}{% else %}E{% endfor %}", false, "12E"},
		{"{% if false %}{{ a==1 }}{% endif %}", false, ""},
		{"{{a==1}}|{%if a==1%}Y{%endif%}", false, "A1|Y"},
		{`{{ a["1"] }}|{{ xs[1] }}|{{ a['b'].c }}|{% if xs[0] == 4 %}Y{% endif %}|{% for y in ys["1"] %}{{ y }}{% endfor %}`, false, "A1|5|ABC|Y|12"},
		{`{{ q["k"] }}`, false, ""},
	} {
		if out, err := e.Render(c.tpl, data, c.strict); err != nil || out != c.want {
			t.Errorf("%s (strict %v): got %q, %v; want %q", c.tpl, c.strict, out, err, c.want)
		}
	}
	for _, c := range []struct {
		tpl    string
		strict bool
		code   string
	}{
		{"{{ q==1 }}", true, "dialect-ruby-fragment-undefined"},
		{"{{ i==x }}", true, "dialect-ruby-fragment-undefined"}, // Ruby names it i.x, render ["i"]["x"]
		{"{% for y in q==1 %}{% endfor %}", true, "dialect-ruby-fragment-undefined"},
		{cond("xs==empty?"), false, "dialect-ruby-fragment"},
		{cond("a[0]==1"), false, "dialect-ruby-fragment"},
		{cond("a==(1)"), false, "dialect-ruby-fragment"},
		{cond(`a=='\\'`), false, "dialect-ruby-fragment"},
		{cond("café==1"), false, "dialect-ruby-fragment"},
		{cond("2+3"), false, "dialect-ruby-fragment"},
		{cond(`a=="b`), false, "dialect-ruby-fragment"},
		{"{% for x in xs %}{{ forloop==index }}{% endfor %}", false, "dialect-ruby-fragment"},
		{"{% assign v = a==1 %}", false, "dialect-ruby-fragment"},
	} {
		_, err := e.Render(c.tpl, data, c.strict)
		var me *Error
		if !errors.As(err, &me) || me.Code != c.code {
			t.Errorf("%s (strict %v): got %v; want %s", c.tpl, c.strict, err, c.code)
		}
	}
	reads, all, err := e.Reads("{{ a==1 }}{{ xs==size }}{% if q==x %}{% endif %}")
	if want := map[string][]string{"a": {"1"}, "xs": nil, "q": {"x"}}; err != nil || all || !reflect.DeepEqual(reads, want) {
		t.Errorf("Reads: got %v, %v; want %v", reads, err, want)
	}
}

// Outputs are Ruby Liquid 2.5 lax mode's.
func TestDialectRubyNested(t *testing.T) {
	e := Engine{Dialect: &Dialect{RubyLax: true, StrictAssign: true}}
	data := map[string]any{
		"a": map[string]any{"b": "x", "l": []any{1, 2, 3}, "t": true, "e": ""}, "k": map[string]any{"k": "v", "0": "z"},
		"xs": []any{4, 5}, "c": "x", "s": "héllo",
	}
	for _, c := range []struct {
		tpl    string
		strict bool
		want   string
	}{
		{"{% if {{a.b}} %}Y{% else %}N{% endif %}", false, "Y"},
		{"{% if {{a.q}} %}Y{% else %}N{% endif %}", true, "N"},
		{`{% if {{a.b}} == "x" and {{c}} != blank %}Y{% else %}N{% endif %}`, false, "Y"},
		{"{% unless {{a.e}} == empty %}U{% endunless %}{% if false %}{% elsif {{a.t}} %}E{% endif %}", false, "E"},
		{`{% if {{a.b | split: "," | first}} == "y" %}Y{% else %}N{% endif %}`, false, "Y"},
		{`{% if {{k["k"]}} == "v" and {{a.l[1]}} == 2 %}Y{% else %}N{% endif %}`, false, "Y"},
		{"{% if {{a.b}}x %}Y{% else %}N{% endif %}|{% if {a.t} %}Y{% endif %}|{% if a.t}} %}Y{% endif %}|{% if {{a.b %}Y{% endif %}", false, "N|Y|Y|Y"},
		{"{% if {{xs.first}} == 4 and {{s.size}} == 5 %}Y{% endif %}", false, "Y"},
		{"{% assign v = {{a.b}} %}{{ v }}|{% assign w = {{a.l.size}} | plus: 1 %}{{ w }}|{% assign u = {{k['0']}} %}{{ u }}", false, "x|4|z"},
		{"{% assign v = {{q}} %}[{{ v }}]", false, "[]"},
		{"{% case {{a.b}} %}{% when \"x\" %}X{% endcase %}|{% case c %}{% when {{q}}, {{a.b}} %}W{% endcase %}", false, "X|W"},
		{"{% case {{q}} %}{% when nil %}W{% endcase %}|{% case c %}{% when {{q}} %}W{% else %}E{% endcase %}", true, "W|E"},
		{"{% for i in {{a.l}} limit: 2 %}{{ i }}{% endfor %}|{% for i in {{q}} %}{% else %}E{% endfor %}", false, "12|E"},
		{"{{ {{a.b}} }}", false, "x }}"},
		{`{% if a.b == "x" "y" or false %}Y{% else %}N{% endif %}`, false, "Y"},
	} {
		if out, err := e.Render(c.tpl, data, c.strict); err != nil || out != c.want {
			t.Errorf("%s (strict %v): got %q, %v; want %q", c.tpl, c.strict, out, err, c.want)
		}
	}
	cond := func(c string) string { return "{% if " + c + " %}Y{% endif %}" }
	for _, c := range []struct {
		tpl    string
		strict bool
		code   string
	}{
		{"{% assign v = {{q}} %}", true, "dialect-ruby-fragment-undefined"},
		{"{% for i in {{q}} %}{% endfor %}", true, "dialect-ruby-fragment-undefined"},
		{cond("{{ a.b }}"), false, "dialect-ruby-fragment"},
		{cond("{{1}}"), false, "dialect-ruby-fragment"},
		{cond("{{-a}}"), false, "dialect-ruby-fragment"},
		{cond(`a.b == "x"}y`), false, "dialect-ruby-fragment"},
		{cond(`'x'{{a.b}} == a.b`), false, "dialect-ruby-fragment"},
		{`{% if a.b == "y" %}A{% elsif a.b == "x"}B{% else %}C{% endif %}`, false, "dialect-ruby-fragment"},
		{cond("{{a.l[-1]}}"), false, "dialect-ruby-fragment"},
		{cond(`{{k["k]"]}}`), false, "dialect-ruby-fragment"},
		{cond(`{{["a"]}}`), false, "dialect-ruby-fragment"},
		{cond("{{a.l(1)}}"), false, "dialect-ruby-fragment"},
		{cond("{{a.l[0}}"), false, "dialect-ruby-fragment"},
		{cond("{{a.l[1234567890]}}"), false, "dialect-ruby-fragment"},
		{cond("{{a.l.empty?}}"), false, "dialect-ruby-fragment"},
		{"{% for x in xs %}{% if {{forloop.index}} %}Y{% endif %}{% endfor %}", false, "dialect-ruby-fragment"},
	} {
		_, err := e.Render(c.tpl, data, c.strict)
		var me *Error
		if !errors.As(err, &me) || me.Code != c.code {
			t.Errorf("%s (strict %v): got %v; want %s", c.tpl, c.strict, err, c.code)
		}
	}
	reads, all, err := e.Reads(`{% if {{a.b}} %}{% endif %}{% assign v = {{k["k"]}} %}{% for i in {{xs}} %}{% endfor %}`)
	if want := map[string][]string{"a": {"b"}, "k": {"k"}, "xs": nil}; err != nil || all || !reflect.DeepEqual(reads, want) {
		t.Errorf("Reads: got %v, %v; want %v", reads, err, want)
	}
}

// Outputs are render's legacy (Ruby Liquid 2.5 emulation) engine's.
func TestDialectRawStrings(t *testing.T) {
	e := Engine{Dialect: &Dialect{RawStrings: true, RubyLax: true}}
	data := map[string]any{"s": `a\b`}
	for tpl, want := range map[string]string{
		`{{ "a\nb" }}`:                                          `a\nb`,
		`{{ "c:\temp" | append: "\x" }}`:                        `c:\temp\x`,
		`{% assign x = "\u00e9" %}{{ x }}`:                      `\u00e9`,
		`{{ "\101" }}|{{ "\\" }}|{{ "\'" }}`:                    `\101|\\|\'`,
		`{{ "a\" | append: "b" }}|{{ "a\" }}{{ "b" }}`:          `a\b|a\b`,
		`{% if s == "a\b" %}Y{% else %}N{% endif %}`:            "Y",
		`{% case s %}{% when "a\b" %}W{% else %}E{% endcase %}`: "W",
		`{{ s | replace: "\", "/" }}`:                           "a/b",
	} {
		if out, err := e.Render(tpl, data, false); err != nil || out != want {
			t.Errorf("%s: got %q, %v; want %q", tpl, out, err, want)
		}
	}
}

// Outputs are render's legacy (Ruby Liquid 2.5 emulation) engine's.
// Outputs are render's legacy engine's.
func TestDialectRubyNestedSubscript(t *testing.T) {
	e := Engine{Dialect: &Dialect{RubyLax: true, StrictAssign: true}}
	data := map[string]any{
		"a":   map[string]any{"x": map[string]any{"e": "E", "f": map[string]any{"g": "G"}, "e-f": "F", "n": nil, "l": []any{1, 2}}},
		"arr": []any{map[string]any{"e": "E0"}, map[string]any{"e": "E1"}, map[string]any{"e": "E2"}},
		"c":   map[string]any{"d": "x"}, "i": 1, "xs": []any{1, 2}, "h": map[string]any{"k": 1}, "z": nil,
	}
	for _, c := range []struct {
		tpl    string
		strict bool
		want   string
	}{
		{`[{{a[c.d]e}}]|[{{arr[i]e}}]|[{{arr[xs.size]e}}]|[{{a[c.d]f.g}}]|[{{a[c.d]f["g"]}}]|[{{a[c.d]e-f}}]|[{{ a[c.d]e | downcase }}]|[{{a[c.d]n}}]`, true, "[E]|[E1]|[E2]|[G]|[G]|[F]|[e]|[]"},
		{"[{{a[q]e}}]|[{{a[z]e}}]|[{{a[h]e}}]|[{{a[c.q]e}}]", false, "[]|[]|[]|[]"},
		{"{% if a[c.d]e == 'E' %}Y{% else %}N{% endif %}|{% if a[q.d]e %}Y{% else %}N{% endif %}|{% if {{a[c.d]e}} %}Y{% else %}N{% endif %}", true, "Y|N|Y"},
		{"{% assign k = 'x' %}[{{a[k]e}}]|{% for i in (1..1) %}[{{arr[i]e}}]{% endfor %}", true, "[E]|[E1]"},
		{"{% case a[c.d]e %}{% when 'E' %}W{% endcase %}|{% for v in a[c.d]l %}{{v}}{% endfor %}", true, "W|12"},
	} {
		if out, err := e.Render(c.tpl, data, c.strict); err != nil || out != c.want {
			t.Errorf("%s (strict %v): got %q, %v; want %q", c.tpl, c.strict, out, err, c.want)
		}
	}
	for _, c := range []struct {
		tpl    string
		strict bool
		code   string
	}{
		{"{{a[q]e}}", true, "dialect-ruby-fragment-undefined"}, // render names q
		{"{{a[z]e}}", true, "dialect-ruby-fragment-undefined"},
		{"{{a[nil]e}}", false, "dialect-ruby-fragment"}, // render reads nil as a variable
		{"{% for v in xs %}{{a[forloop.index]e}}{% endfor %}", false, "dialect-ruby-fragment"},
		{"{{a[c.d?]e}}", false, "dialect-ruby-fragment"},
		{"{{a[c..d]e}}", false, "dialect-ruby-fragment"},
		{"{{a[]e}}|{{a[.c]e}}", false, "dialect-ruby-fragment"},
		{`{{a["x]e"]}}`, true, "undefined"},
	} {
		_, err := e.Render(c.tpl, data, c.strict)
		var me *Error
		if !errors.As(err, &me) || me.Code != c.code {
			t.Errorf("%s (strict %v): got %v; want %s", c.tpl, c.strict, err, c.code)
		}
	}
	reads, all, err := e.Reads("{{a[c.d]e}}{{arr[i]e}}")
	if want := map[string][]string{"a": nil, "c": {"d"}, "arr": nil, "i": nil}; err != nil || all || !reflect.DeepEqual(reads, want) {
		t.Errorf("Reads: got %v, %v; want %v", reads, err, want)
	}
}

func TestDialectRubyEntityOperand(t *testing.T) {
	e := Engine{Dialect: &Dialect{RubyLax: true, StrictAssign: true}}
	q := map[string]any{"u": "a?b", "quot": map[string]any{"quot": "?", "x": map[string]any{"quot": "?"}}}
	none := map[string]any{"u": "a?b"}
	cond := func(op string) string { return "{% if u contains " + op + " %}Y{% else %}N{% endif %}" }
	for _, c := range []struct {
		tpl  string
		data map[string]any
		want string
	}{
		{cond("&quot;?&quot;") + cond("&quot;x&quot;") + cond("&&quot;x&quot;") + cond("&quot;?&quot;,") + cond("&QUOT;?&QUOT;") + cond("&amp;"), q, "YYYYNN"},
		{cond("&quot;?&quot;") + cond("&quot;x?&quot;"), none, "NN"},
		{"{% if &quot;?&quot; == u %}Y{% else %}N{% endif %}{% if u == &quot;&quot; %}Y{% else %}N{% endif %}", q, "NN"},
		{"[{{ &quot;?&quot; }}][{{ &quot;x&quot; }}][{{ &quot;?&quot;}} }}]", q, "[?][?][? }}]"},
	} {
		for _, strict := range []bool{false, true} {
			if out, err := e.Render(c.tpl, c.data, strict); err != nil || out != c.want {
				t.Errorf("%s (strict %v): got %q, %v; want %q", c.tpl, strict, out, err, c.want)
			}
		}
	}
	if out, err := e.Render("[{{ &quot;x?&quot; }}][{{ &amp; }}]", q, false); err != nil || out != "[][]" {
		t.Errorf("lax miss: got %q, %v", out, err)
	}
	for _, c := range []struct {
		tpl    string
		strict bool
		code   string
	}{
		{"{{ &quot;x?&quot; }}", true, "dialect-ruby-fragment-undefined"},
		{cond("&#39;?&#39;"), false, "dialect-ruby-fragment"}, // render names 39
		{cond("&-x;") + cond("&1x;"), false, "dialect-ruby-fragment"},
		{cond("&quot;[0]&quot;"), false, "dialect-ruby-fragment"},
		{"{{ &{{u}} }}", false, "dialect-ruby-fragment"},
		{"{% assign z = &quot;?&quot; %}", false, "dialect-ruby-fragment"},
	} {
		_, err := e.Render(c.tpl, q, c.strict)
		var me *Error
		if !errors.As(err, &me) || me.Code != c.code {
			t.Errorf("%s (strict %v): got %v; want %s", c.tpl, c.strict, err, c.code)
		}
	}
	reads, all, err := e.Reads(cond("&quot;x&quot;"))
	if want := map[string][]string{"u": nil, "quot": {"x"}}; err != nil || all || !reflect.DeepEqual(reads, want) {
		t.Errorf("Reads: got %v, %v; want %v", reads, err, want)
	}
}

func TestDialectRubyForElse(t *testing.T) {
	e := Engine{Dialect: &Dialect{RubyForElse: true}}
	data := map[string]any{"xs": []any{1, 2, 3}, "em": []any{}, "n": nil, "i": 3, "z": 0}
	loop := func(head string) string { return "{% for x in " + head + " %}{{ x }}{% else %}E{% endfor %}" }
	for tpl, want := range map[string]string{
		loop("xs offset: 3"):          "E",
		loop("xs limit: 0"):           "E",
		loop("xs reversed offset: 3"): "E",
		loop("xs offset: 1 limit: 1"): "2",
		loop("(1..3) offset: 3"):      "E",
		loop("(i..z) limit: 1"):       "E",
		loop("em limit: 2"):           "E",
		loop("n offset: 1"):           "E",
		loop("missing"):               "E",
		// in a dead branch
		"{% if false %}" + loop("xs limit: 0") + "{% endif %}": "",
		// nested
		"{% for x in xs limit: 1 %}{% for y in em %}{% else %}I{% endfor %}{% endfor %}{% for x in xs offset: 9 %}{% else %}E{% endfor %}": "IE",
	} {
		if out, err := e.Render(tpl, data, false); err != nil || out != want {
			t.Errorf("%s: got %q, %v; want %q", tpl, out, err, want)
		}
	}
}
