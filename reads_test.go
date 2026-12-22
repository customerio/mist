package mist

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"testing"
)

func TestReads(t *testing.T) {
	for _, c := range []struct {
		tpl  string
		want map[string][]string
		all  bool
	}{
		{`{{ customer.first_name }} {{ customer["last_name"] }}`, map[string][]string{"customer": {"first_name", "last_name"}}, false},
		{`{{ customer.address.city }}{{ customer.address.zip }}`, map[string][]string{"customer": {"address"}}, false},
		{`{{ customer[customer.attr_name] }}`, map[string][]string{"customer": nil}, false},
		{`{{ customer.attr_name }}{{ customer[customer.attr_name] }}`, map[string][]string{"customer": nil}, false},
		{`{{ customer.size }}`, map[string][]string{"customer": nil}, false},
		{`{% for a in customer %}{{ a }}{% endfor %}`, map[string][]string{"customer": nil, "a": nil}, false},
		{`{{ customer | json }}`, map[string][]string{"customer": nil}, false},
		{`{% assign c = customer %}{{ c.x }}`, map[string][]string{"customer": nil, "c": {"x"}}, false},
		{`{% if false %}{{ snippets.footer }}{% else %}{{ snippets.header }}{% endif %}`, map[string][]string{"snippets": {"footer", "header"}}, false},
		{`{{ items | where_exp: "i", "i.id == customer.pick" }}`, map[string][]string{"items": nil, "i": {"id"}, "customer": {"pick"}}, false},
		{`{% for i in (1..customer.n) %}{{ forloop.index }}{% endfor %}`, map[string][]string{"customer": {"n"}}, false},
		{`{% increment n %}`, map[string][]string{"n": nil}, false},
		{`{% liquid
echo customer.a
%}`, map[string][]string{"customer": {"a"}}, false},
		{`{% t %}{{ customer.a }}`, map[string][]string{"customer": {"a"}}, true},
		{`{{ event.order.total }}`, map[string][]string{"event": {"order"}}, false},
		{`{{ event["order"]["total"] }}`, map[string][]string{"event": {"order"}}, false},
		{`{{ event["order"].total }}{{ event.order["total"] }}`, map[string][]string{"event": {"order"}}, false},
		{`{{ event.items[i] }}`, map[string][]string{"event": {"items"}, "i": nil}, false},
		{`{{ event.items[i.n].price }}`, map[string][]string{"event": {"items"}, "i": {"n"}}, false},
		{`{{ event.items[0].price }}`, map[string][]string{"event": {"items"}}, false},
		{`{{ event.items.first.price }}`, map[string][]string{"event": {"items"}}, false},
		{`{{ event.items.size }}{{ event.order["size"].x }}`, map[string][]string{"event": {"items", "order"}}, false},
		{`{{ event.order.total | default: 0 }}`, map[string][]string{"event": {"order"}}, false},
		{`{{ customer.name | upcase | append: event.a.b }}`, map[string][]string{"customer": {"name"}, "event": {"a"}}, false},
		{`{% for item in event.items %}{{ item.price }}{% endfor %}`, map[string][]string{"event": {"items"}, "item": {"price"}}, false},
		{`{% for i in (event.a.from..event.a.to) %}{{ forloop.index }}{% endfor %}`, map[string][]string{"event": {"a"}}, false},
		{`{% for i in (n..3) %}{% endfor %}`, map[string][]string{"n": nil}, false},
		{`{% assign o = event.order %}{{ o.total.amount }}`, map[string][]string{"event": {"order"}, "o": {"total"}}, false},
		{`{% capture c %}{{ event.a.b }}{% endcapture %}{{ c }}`, map[string][]string{"event": {"a"}, "c": nil}, false},
		{`{% if event.a.b == "x" and event.a.c %}{% elsif event.d.e %}{% endif %}{% unless customer.a.b contains event.f.g %}{{ event.h.i }}{% endunless %}`, map[string][]string{"event": {"a", "d", "f", "h"}, "customer": {"a"}}, false},
		{`{{ event }}{{ event.order }}{{ event.order.total }}`, map[string][]string{"event": nil}, false},
		{`{{ event.items | where_exp: "i", "i.a.id == customer.a.pick" }}`, map[string][]string{"event": {"items"}, "i": {"a"}, "customer": {"a"}}, false},
		{`{% t %}{{ event.a.b }}`, map[string][]string{"event": {"a"}}, true},
		{`plain`, map[string][]string{}, false},
	} {
		e := Engine{Tags: map[string]TagFunc{"t": func(dst []byte, _ Tag) ([]byte, error) { return dst, nil }}}
		got, all, err := e.Reads(c.tpl)
		if err != nil || all != c.all || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %#v, %v, %v; want %#v, %v", c.tpl, got, all, err, c.want, c.all)
		}
	}
	if keys, _, err := (Engine{}).Reads("{{ x | nope }}"); err == nil || keys != nil {
		t.Errorf("got %v, %v; want Check's error", keys, err)
	}
}

func TestReadPaths(t *testing.T) {
	for _, c := range []struct {
		tpl  string
		want [][]string
		all  bool
	}{
		{`{{ event.order.total }}`, [][]string{{"event", "order", "total"}}, false},
		{`{{ customer.address.city }}{{ customer.address.zip }}{{ customer.address.city }}`, [][]string{{"customer", "address", "city"}, {"customer", "address", "zip"}}, false},
		{`{{ event["order"]["total"] }}`, [][]string{{"event", "order", "total"}}, false},
		{`{{ event["order"].total }}{{ event.order["total"] }}`, [][]string{{"event", "order", "total"}}, false},
		{`{{ event.items[i] }}`, [][]string{{"event", "items"}, {"i"}}, false},
		{`{{ event.items[i.n].price }}`, [][]string{{"event", "items"}, {"i", "n"}}, false},
		{`{{ event.items[0].price }}`, [][]string{{"event", "items"}}, false},
		{`{{ event.items.first.price }}`, [][]string{{"event", "items", "first", "price"}}, false},
		{`{{ event.items.size }}{{ event.order["size"].x }}`, [][]string{{"event", "items"}, {"event", "order"}}, false},
		{`{{ customer.size }}`, [][]string{{"customer"}}, false},
		{`{{ event.order.total | default: 0 }}`, [][]string{{"event", "order", "total"}}, false},
		{`{{ customer.name | upcase | append: event.a.b }}`, [][]string{{"customer", "name"}, {"event", "a", "b"}}, false},
		{`{% for item in event.items %}{{ item.price }}{% endfor %}`, [][]string{{"event", "items"}, {"item", "price"}}, false},
		{`{% for i in (event.a.from..event.a.to) %}{{ forloop.index }}{% endfor %}`, [][]string{{"event", "a", "from"}, {"event", "a", "to"}}, false},
		{`{% for i in (n..3) %}{% endfor %}`, [][]string{{"n"}}, false},
		{`{% assign o = event.order %}{{ o.total.amount }}`, [][]string{{"event", "order"}, {"o", "total", "amount"}}, false},
		{`{% capture c %}{{ event.a.b }}{% endcapture %}{{ c }}`, [][]string{{"c"}, {"event", "a", "b"}}, false},
		{`{% if event.a.b == "x" and event.a.c %}{% elsif event.d.e %}{% endif %}{% unless customer.a.b contains event.f.g %}{{ event.h.i }}{% endunless %}`, [][]string{{"customer", "a", "b"}, {"event", "a", "b"}, {"event", "a", "c"}, {"event", "d", "e"}, {"event", "f", "g"}, {"event", "h", "i"}}, false},
		{`{{ event }}{{ event.order }}{{ event.order.total }}`, [][]string{{"event"}, {"event", "order"}, {"event", "order", "total"}}, false},
		{`{{ event.items | where_exp: "i", "i.a.id == customer.a.pick" }}`, [][]string{{"customer", "a", "pick"}, {"event", "items"}, {"i", "a", "id"}}, false},
		{`{% increment n %}`, [][]string{{"n"}}, false},
		{`{% increment forloop %}{% for i in xs %}{{ forloop.index }}{% endfor %}`, [][]string{{"forloop"}, {"xs"}}, false},
		{`{% t %}{{ event.a.b }}`, [][]string{{"event", "a", "b"}}, true},
		{`plain`, [][]string{}, false},
	} {
		e := Engine{Tags: map[string]TagFunc{"t": func(dst []byte, _ Tag) ([]byte, error) { return dst, nil }}}
		got, all, err := e.ReadPaths(c.tpl)
		if err != nil || all != c.all || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %q, %v, %v; want %q, %v", c.tpl, got, all, err, c.want, c.all)
		}
	}
	if paths, _, err := (Engine{}).ReadPaths("{{ x.y }}{{ x | nope }}"); err == nil || paths != nil {
		t.Errorf("got %v, %v; want Check's error", paths, err)
	}
}

// A registered *_exp filter can return ErrBuiltin, and then the built-in evaluates its expression.
func TestReadPathsRegisteredExp(t *testing.T) {
	builtin := func(Filter) (any, error) { return nil, ErrBuiltin }
	e := Engine{Filters: map[string]FilterFunc{"where_exp": builtin, "find_exp": builtin, "my_exp": builtin, "up": builtin}}
	for _, c := range []struct {
		tpl  string
		want [][]string
		all  bool
	}{
		{`{{ e.items | where_exp: "i", "i.id == customer.a.id" }}`, [][]string{{"customer", "a", "id"}, {"e", "items"}, {"i", "id"}}, false},
		{`{{ xs | where_exp: "i", "i.ys | find_exp: 'y', 'y.a == b.c.d'" }}`, [][]string{{"b", "c", "d"}, {"i", "ys"}, {"xs"}, {"y", "a"}}, false},
		{`{{ xs | where_exp: "i", e.x }}`, [][]string{{"e", "x"}, {"xs"}}, true},
		{`{{ xs | where_exp: "i", "i.id | nope" }}`, [][]string{{"i", "id"}, {"xs"}}, true},
		{`{{ xs | where_exp: "i", "i | find_exp: 'y', z" }}`, [][]string{{"i"}, {"xs"}, {"z"}}, true},
		{`{% for x in xs %}{{ ys | where_exp: "i", "forloop.index == a.b.c" }}{% endfor %}`, [][]string{{"a", "b", "c"}, {"xs"}, {"ys"}}, false},
		{`{{ xs | my_exp: "i", "i.a == b.c" | up }}`, [][]string{{"xs"}}, false},
	} {
		got, all, err := e.ReadPaths(c.tpl)
		if err != nil || all != c.all || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %q, %v, %v; want %q, %v", c.tpl, got, all, err, c.want, c.all)
		}
	}
}

// readExp parses in a shallow copy of the renderer, which must change only what's recorded.
func TestReadExpKeepsState(t *testing.T) {
	state := func() *renderer {
		r := &renderer{
			tpl: "{{ xs | f }}", src: " xs | f ", base: 2, p: 4, check: true, paths: [][]string{{"xs"}},
			out:    append(make([]byte, 0, 64), "out"...),
			binds:  append(make([]binding, 0, 4), binding{"b", 1}),
			undef:  newPendingUndef(3, "u.v", []val{strVal("u"), strVal("v")}),
			shared: shared{assigns: map[string]any{"a": 1}, env: map[string]any{"n": 2}, cycles: map[string]int{"c": 1}, spent: 3, iters: 4},
			exps:   1, lenientUndef: true, afterUndef: true,
		}
		for range inlineDepth + 1 { // the last frame is in deep, which a copy shares
			r.push(frame{kind: kFor, name: "x", coll: []any{1, 2}, active: true})
		}
		return r
	}
	for _, c := range []struct {
		exp   string
		paths [][]string
		all   bool
	}{
		{`forloop.index == a.b | default: u.v | where_exp: "j", "j.k == b.c"`, [][]string{{"xs"}, {"a", "b"}, {"u", "v"}, {"j", "k"}, {"b", "c"}}, false},
		{`a.b | where_exp: "j", "j.k | nope"`, [][]string{{"xs"}, {"a", "b"}, {"j", "k"}}, true},
	} {
		got, want := state(), state()
		got.readExp("where_exp", []val{strVal("i"), strVal(c.exp)})
		want.paths, want.readsAll = c.paths, c.all
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %+v\nwant %+v", c.exp, got, want)
		}
		if g, w := got.out[:cap(got.out)], want.out[:cap(want.out)]; !slices.Equal(g, w) {
			t.Errorf("%s: wrote %q past the output", c.exp, g)
		}
	}
}

// With NoBuiltinFilters, ErrBuiltin bails, so only the filter's input and arguments are read.
func TestReadPathsNoBuiltinExp(t *testing.T) {
	e := Engine{Dialect: &Dialect{NoBuiltinFilters: true}, Filters: map[string]FilterFunc{"where_exp": func(f Filter) (any, error) { return f.Input, nil }}}
	got, all, err := e.ReadPaths(`{{ xs | where_exp: "i", customer.a.predicate }}`)
	if want := [][]string{{"customer", "a", "predicate"}, {"xs"}}; err != nil || all || !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, %v, %v; want %q", got, all, err, want)
	}
}

func TestReadPathsRubyLax(t *testing.T) {
	e := Engine{Dialect: &Dialect{RubyLax: true, StrictAssign: true}}
	for _, c := range []struct {
		tpl  string
		want [][]string
	}{
		{"{{ event.a.b }}{% if event.a.c == 1 %}{% endif %}", [][]string{{"event", "a", "b"}, {"event", "a", "c"}}},
		{"{{ a==1 }}{{ xs==size }}{% if q==x %}{% endif %}", [][]string{{"a", "1"}, {"q", "x"}, {"xs"}}},
		{`{% if {{a.b.c}} %}{% endif %}{% assign v = {{k["k"].l}} %}{% for i in {{o.xs}} %}{% endfor %}`, [][]string{{"a", "b", "c"}, {"k", "k", "l"}, {"o", "xs"}}},
		{"{{a.b[c.d.e]f}}{{arr.x[i]e}}{{n.m[0]e}}", [][]string{{"a", "b"}, {"arr", "x"}, {"c", "d", "e"}, {"i"}, {"n", "m"}}},
	} {
		got, all, err := e.ReadPaths(c.tpl)
		if err != nil || all || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %q, %v, %v; want %q", c.tpl, got, all, err, c.want)
		}
	}
}

// TestReadsSound renders every case and corpus template with its data pruned to what
// Reads, and then ReadPaths, reports, which must give the same result as the full data.
func TestReadsSound(t *testing.T) {
	type tc struct {
		name, tpl string
		data      map[string]any
	}
	var cs []tc
	for _, c := range loadCases(t) {
		cs = append(cs, tc{c.Name, c.Tpl, c.Data})
	}
	path := "testdata/corpus.json"
	if p := os.Getenv("MIST_CORPUS"); p != "" {
		path = p
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var corpus []corpusCase
	if err := json.Unmarshal(b, &corpus); err != nil {
		t.Fatal(err)
	}
	for _, c := range corpus {
		cs = append(cs, tc{c.Name, c.Tpl, c.Data})
	}
	var pruned, deeper int
	for _, c := range cs {
		keys, all, err := corpusEngine.Reads(c.tpl)
		if err != nil || all {
			continue
		}
		paths, _, err := corpusEngine.ReadPaths(c.tpl)
		if err != nil {
			t.Fatalf("%s: ReadPaths: %v", c.name, err)
		}
		if slices.ContainsFunc(paths, func(p []string) bool { return p[0] == "forloop" }) {
			keys["forloop"] = nil // a counter, which Reads omits
		}
		if got := firstKeys(paths); !reflect.DeepEqual(got, sortKeys(keys)) {
			t.Errorf("%s: %q\nReads     %v\nReadPaths %q", c.name, c.tpl, keys, paths)
		}
		data := prune(c.data, keys)
		if !reflect.DeepEqual(data, c.data) {
			pruned++
		}
		// Corpus objects rarely hold a key no template reads, so give every one an extra.
		padded, _ := pad(c.data).(map[string]any)
		deep := prunePaths(padded, paths)
		if !reflect.DeepEqual(deep, prune(padded, keys)) {
			deeper++
		}
		for _, strict := range []bool{false, true} {
			for _, v := range []struct {
				reads        any
				full, pruned map[string]any
			}{{keys, c.data, data}, {paths, c.data, prunePaths(c.data, paths)}, {paths, padded, deep}} {
				want, werr := corpusEngine.Render(c.tpl, v.full, strict)
				got, gerr := corpusEngine.Render(c.tpl, v.pruned, strict)
				if got != want || fmt.Sprint(gerr) != fmt.Sprint(werr) {
					t.Errorf("%s (strict %v): %q\nreads %v\npruned: %q, %v\nfull:   %q, %v", c.name, strict, c.tpl, v.reads, got, gerr, want, werr)
				}
			}
		}
	}
	t.Logf("%d of %d templates had data pruned, %d further by ReadPaths", pruned, len(cs), deeper)
}

// firstKeys is Reads' result, its keys sorted, as ReadPaths' paths give it.
func firstKeys(paths [][]string) map[string][]string {
	out := map[string][]string{}
	for _, p := range paths {
		if keys, seen := out[p[0]]; len(p) == 1 {
			out[p[0]] = nil
		} else if (!seen || keys != nil) && !slices.Contains(keys, p[1]) {
			out[p[0]] = append(keys, p[1])
		}
	}
	return sortKeys(out)
}

func sortKeys(keys map[string][]string) map[string][]string {
	out := map[string][]string{}
	for name, ks := range keys {
		out[name] = slices.Clone(ks)
		slices.Sort(out[name])
	}
	return out
}

// pad is a copy of v with an extra key in every object.
func pad(v any) any {
	switch v := v.(type) {
	case map[string]any:
		if v == nil {
			return v
		}
		out := map[string]any{"unread": "x"}
		for k, x := range v {
			out[k] = pad(x)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = pad(x)
		}
		return out
	}
	return v
}

// prunePaths keeps only what paths reach in data. A value that isn't an object stays whole.
func prunePaths(data map[string]any, paths [][]string) map[string]any {
	if data == nil {
		return nil
	}
	out := map[string]any{}
	under := map[string][][]string{}
	for _, p := range paths {
		under[p[0]] = append(under[p[0]], p[1:])
	}
	for name, rest := range under {
		v, ok := data[name]
		if !ok {
			continue
		}
		m, isMap := v.(map[string]any)
		whole := slices.ContainsFunc(rest, func(p []string) bool { return len(p) == 0 })
		if whole || !isMap {
			out[name] = v
			continue
		}
		out[name] = prunePaths(m, rest)
	}
	return out
}

func prune(data map[string]any, keys map[string][]string) map[string]any {
	if data == nil {
		return nil
	}
	out := map[string]any{}
	for name, ks := range keys {
		v, ok := data[name]
		if !ok {
			continue
		}
		m, isMap := v.(map[string]any)
		if ks == nil || !isMap {
			out[name] = v
			continue
		}
		sub := map[string]any{}
		for _, k := range ks {
			if x, ok := m[k]; ok {
				sub[k] = x
			}
		}
		out[name] = sub
	}
	return out
}
