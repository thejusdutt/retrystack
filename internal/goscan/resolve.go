package goscan

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"reflect"
	"sort"
	"strings"

	"golang.org/x/tools/go/ssa"

	"github.com/thejusdutt/retrystack/internal/model"
)

// ival is a resolved integer: a set of constants seen, plus whether some
// value could not be resolved, and why.
type ival struct {
	consts    map[int64]bool
	unknown   bool
	ref       string
	configKey string
	ctxCond   bool // one alternative is chosen by a context value
	// viaKey and viaRef give this value from the value of configKey or ref
	// (cfg.MaxRetries+1 → x+1). nil means they are the same.
	viaKey, viaRef func(int64) int64
}

func exact(n int64) ival { return ival{consts: map[int64]bool{n: true}} }

func unk(ref string) ival { return ival{unknown: true, ref: ref} }

func (v ival) merge(o ival) ival {
	out := ival{consts: map[int64]bool{}, unknown: v.unknown || o.unknown, ctxCond: v.ctxCond || o.ctxCond}
	for k := range v.consts {
		out.consts[k] = true
	}
	for k := range o.consts {
		out.consts[k] = true
	}
	// Pick names independent of merge order: the smaller non-empty one.
	out.ref = pickName(v.ref, o.ref)
	out.configKey = pickName(v.configKey, o.configKey)
	out.viaKey = mergeVia(v.configKey, v.viaKey, o.configKey, o.viaKey)
	out.viaRef = mergeVia(v.ref, v.viaRef, o.ref, o.viaRef)
	return out
}

// mergeVia combines the mappings of two alternatives. When both hang on a
// named value the larger result wins, which keeps the count an upper bound.
func mergeVia(an string, a func(int64) int64, bn string, b func(int64) int64) func(int64) int64 {
	switch {
	case an == "":
		return b
	case bn == "":
		return a
	case a == nil && b == nil:
		return nil
	}
	return func(x int64) int64 { return max(through(a, x), through(b, x)) }
}

func through(f func(int64) int64, x int64) int64 {
	if f == nil {
		return x
	}
	return f(x)
}

// mapped applies g to an unresolved value: to the constants seen so far and to
// whatever is later given for its key or ref.
func (v ival) mapped(g func(int64) int64) ival {
	out := v
	out.consts = map[int64]bool{}
	for k := range v.consts {
		out.consts[g(k)] = true
	}
	viaKey, viaRef := v.viaKey, v.viaRef
	out.viaKey = func(x int64) int64 { return g(through(viaKey, x)) }
	out.viaRef = func(x int64) int64 { return g(through(viaRef, x)) }
	return out
}

func (v ival) sorted() []int64 {
	var xs []int64
	for k := range v.consts {
		xs = append(xs, k)
	}
	sort.Slice(xs, func(i, j int) bool { return xs[i] < xs[j] })
	return xs
}

// single returns the only constant when there is exactly one and nothing unknown.
func (v ival) single() (int64, bool) {
	if v.unknown || len(v.consts) != 1 {
		return 0, false
	}
	for k := range v.consts {
		return k, true
	}
	return 0, false
}

// toAttempts turns an iteration count into Attempts. f maps a bound value to
// a count (e.g. b-init+1). Negative or zero counts are clamped to 1.
func (v ival) toAttempts(f func(int64) int64) model.Attempts {
	clamp := func(n int64) int {
		if n < 1 {
			return 1
		}
		return int(n)
	}
	var note string
	if v.ctxCond {
		note = "conditional-on-context"
	}
	if !v.unknown && len(v.consts) > 0 {
		max := int64(-1 << 62)
		for k := range v.consts {
			if c := f(k); c > max {
				max = c
			}
		}
		a := model.N(clamp(max))
		a.Note = note
		return a
	}
	a := model.Attempts{Kind: model.Unknown, Ref: v.ref, ConfigKey: v.configKey, Note: note}
	best := int64(0)
	for _, k := range v.sorted() {
		c := int64(clamp(f(k)))
		a.Candidates = append(a.Candidates, int(c))
		if c > best {
			best = c
		}
	}
	a.N = int(best)
	a.FromKey = func(x int) int { return clamp(f(through(v.viaKey, int64(x)))) }
	a.FromRef = func(x int) int { return clamp(f(through(v.viaRef, int64(x)))) }
	return a
}

// resolver resolves integer values, following struct fields, parameters and
// call sites a few levels deep.
type resolver struct {
	an      *Analyzer
	visited map[ssa.Value]bool
	depth   int
}

func (an *Analyzer) newResolver() *resolver {
	return &resolver{an: an, visited: map[ssa.Value]bool{}}
}

const maxResolveDepth = 8

// intOf resolves v. bind maps parameters of the function being analysed to
// argument values at a known call site (used for retry wrappers).
func (r *resolver) intOf(v ssa.Value, bind map[*ssa.Parameter]ssa.Value) ival {
	if v == nil {
		return unk("nil")
	}
	if r.visited[v] {
		return ival{consts: map[int64]bool{}} // cycle: contributes nothing new
	}
	if r.depth > maxResolveDepth {
		return unk(short(v))
	}
	r.visited[v] = true
	r.depth++
	defer func() { r.depth--; delete(r.visited, v) }()

	switch x := v.(type) {
	case *ssa.Const:
		if x.Value != nil && x.Value.Kind() == constant.Int {
			if n, ok := constant.Int64Val(x.Value); ok {
				return exact(n)
			}
		}
		if x.IsNil() {
			return exact(0)
		}
		return unk(short(v))
	case *ssa.Convert:
		return r.intOf(x.X, bind)
	case *ssa.ChangeType:
		return r.intOf(x.X, bind)
	case *ssa.BinOp:
		a, b := r.intOf(x.X, bind), r.intOf(x.Y, bind)
		if op := arith(x.Op); op != nil {
			na, aok := a.single()
			nb, bok := b.single()
			switch {
			case aok && bok:
				return exact(op(na, nb))
			case bok && a.unknown: // cfg.MaxRetries + 1
				return a.mapped(func(n int64) int64 { return op(n, nb) })
			case aok && b.unknown: // 1 + cfg.MaxRetries
				return b.mapped(func(n int64) int64 { return op(na, n) })
			}
		}
		// Keep the unknown part's name so the report still says what it hangs on.
		out := unk(short(v))
		if a.unknown {
			out.ref, out.configKey = a.ref, a.configKey
		}
		return out
	case *ssa.Phi:
		out := ival{consts: map[int64]bool{}}
		for i, e := range x.Edges {
			ev := r.intOf(e, bind)
			if i < len(x.Block().Preds) && r.an.guardedByCtx(x.Block().Preds[i]) {
				ev.ctxCond = true
			}
			out = out.merge(ev)
		}
		return out
	case *ssa.Parameter:
		if bind != nil {
			if a, ok := bind[x]; ok {
				return r.intOf(a, nil)
			}
		}
		return r.paramFromCallers(x)
	case *ssa.UnOp:
		if x.Op == token.MUL {
			if fa, ok := x.X.(*ssa.FieldAddr); ok {
				return r.fieldAddrLoad(fa.X, fa.Field, bind)
			}
		}
		return unk(short(v))
	case *ssa.Field:
		return r.fieldOfValue(x.X, x.Field, bind)
	case *ssa.Call:
		// len(x) and other calls are not resolved.
		if b, ok := x.Call.Value.(*ssa.Builtin); ok && b.Name() == "len" {
			return unk("len(" + varName(x.Call.Args[0]) + ")")
		}
		return unk(short(v))
	}
	return unk(short(v))
}

func arith(op token.Token) func(a, b int64) int64 {
	switch op {
	case token.ADD:
		return func(a, b int64) int64 { return a + b }
	case token.SUB:
		return func(a, b int64) int64 { return a - b }
	case token.MUL:
		return func(a, b int64) int64 { return a * b }
	}
	return nil
}

// paramFromCallers resolves a parameter from every static call site.
func (r *resolver) paramFromCallers(p *ssa.Parameter) ival {
	fn := p.Parent()
	idx := -1
	for i, q := range fn.Params {
		if q == p {
			idx = i
		}
	}
	node := r.an.cha.Nodes[fn]
	if node == nil || idx < 0 || len(node.In) == 0 {
		return unk(fn.Name() + "." + p.Name())
	}
	out := ival{consts: map[int64]bool{}}
	n := 0
	for _, e := range node.In {
		c := e.Site.Common()
		if c.StaticCallee() != fn || idx >= len(c.Args) {
			continue
		}
		out = out.merge(r.intOf(c.Args[idx], nil))
		n++
		if n > 32 {
			break
		}
	}
	if n == 0 {
		return unk(fn.Name() + "." + p.Name())
	}
	return out
}

// fieldAddrLoad resolves *(&base.field).
func (r *resolver) fieldAddrLoad(base ssa.Value, field int, bind map[*ssa.Parameter]ssa.Value) ival {
	// A local struct (e.g. a by-value parameter spilled to the stack): look at
	// stores into that local first.
	if isLocalAlloc(base) {
		out := ival{consts: map[int64]bool{}}
		found := false
		for _, ref := range *base.Referrers() {
			switch s := ref.(type) {
			case *ssa.Store:
				if s.Addr == base { // whole struct stored
					out = out.merge(r.fieldOfValue(s.Val, field, bind))
					found = true
				}
			case *ssa.FieldAddr:
				if s.Field != field {
					continue
				}
				for _, rr := range *s.Referrers() {
					if st, ok := rr.(*ssa.Store); ok && st.Addr == s {
						sv := r.intOf(st.Val, bind)
						if r.an.guardedByCtx(st.Block()) {
							sv.ctxCond = true
						}
						out = out.merge(sv)
						found = true
					}
				}
			}
		}
		if found {
			return out
		}
	}
	return r.globalField(structOf(base.Type()), field)
}

func isLocalAlloc(v ssa.Value) bool {
	al, ok := v.(*ssa.Alloc)
	return ok && al.Parent() != nil
}

// fieldOfValue resolves field i of a struct value.
func (r *resolver) fieldOfValue(sv ssa.Value, i int, bind map[*ssa.Parameter]ssa.Value) ival {
	if r.depth > maxResolveDepth || r.visited[sv] {
		return unk(short(sv))
	}
	r.visited[sv] = true
	r.depth++
	defer func() { r.depth--; delete(r.visited, sv) }()
	switch x := sv.(type) {
	case *ssa.UnOp:
		if x.Op == token.MUL {
			switch base := x.X.(type) {
			case *ssa.Alloc:
				return r.fieldAddrLoad(base, i, bind)
			case *ssa.FieldAddr:
				// A struct kept in a field of another struct, e.g. p.retryConfig:
				// look at what gets stored into that outer field first.
				if outer := structOf(base.X.Type()); outer != nil {
					stored := r.an.fieldStores[fieldKey(outer, base.Field)]
					if len(stored) > 0 && len(stored) <= 32 {
						out := ival{consts: map[int64]bool{}}
						for _, v := range stored {
							out = out.merge(r.fieldOfValue(v, i, nil))
						}
						return out
					}
				}
				return r.globalField(structOf(x.Type()), i)
			}
		}
	case *ssa.Parameter:
		if bind != nil {
			if a, ok := bind[x]; ok {
				return r.fieldOfValue(a, i, nil)
			}
		}
		fn := x.Parent()
		idx := -1
		for k, q := range fn.Params {
			if q == x {
				idx = k
			}
		}
		if node := r.an.cha.Nodes[fn]; node != nil && idx >= 0 {
			out := ival{consts: map[int64]bool{}}
			n := 0
			for _, e := range node.In {
				c := e.Site.Common()
				if c.StaticCallee() != fn || idx >= len(c.Args) {
					continue
				}
				out = out.merge(r.fieldOfValue(c.Args[idx], i, nil))
				n++
			}
			if n > 0 {
				return out
			}
		}
	case *ssa.Call:
		if callee := x.Call.StaticCallee(); callee != nil && len(callee.Blocks) > 0 {
			out := ival{consts: map[int64]bool{}}
			n := 0
			for _, b := range callee.Blocks {
				if ret, ok := b.Instrs[len(b.Instrs)-1].(*ssa.Return); ok && len(ret.Results) > 0 {
					out = out.merge(r.fieldOfValue(ret.Results[0], i, nil))
					n++
				}
			}
			if n > 0 {
				return out
			}
		}
	case *ssa.Phi:
		out := ival{consts: map[int64]bool{}}
		for _, e := range x.Edges {
			out = out.merge(r.fieldOfValue(e, i, bind))
		}
		return out
	}
	return r.globalField(structOf(sv.Type()), i)
}

// structOf returns the struct type behind t (through pointers and names).
func structOf(t types.Type) *types.Struct {
	for i := 0; i < 4; i++ {
		switch u := t.(type) {
		case *types.Pointer:
			t = u.Elem()
			continue
		case *types.Named:
			t = u.Underlying()
			continue
		case *types.Alias:
			t = types.Unalias(u)
			continue
		case *types.Struct:
			return u
		}
		break
	}
	return nil
}

// globalField resolves a field by every store to that field anywhere in the
// program. Fields with a config tag are reported as config-driven.
func (r *resolver) globalField(st *types.Struct, i int) ival {
	if st == nil || i >= st.NumFields() {
		return unk("field")
	}
	key := fieldKey(st, i)
	ref := r.an.fieldNames[key]
	if ref == "" {
		ref = st.Field(i).Name()
	}
	if r.an.fieldBusy[key] {
		return unk(ref) // field depends on itself through stores
	}
	r.an.fieldBusy[key] = true
	defer delete(r.an.fieldBusy, key)
	out := ival{consts: map[int64]bool{}}
	for _, v := range r.an.fieldStores[key] {
		// Stores are resolved shallowly: never deeper than the caller already is.
		d := r.depth
		if d < maxResolveDepth-2 {
			d = maxResolveDepth - 2
		}
		sub := &resolver{an: r.an, visited: map[ssa.Value]bool{}, depth: d}
		out = out.merge(sub.intOf(v, nil))
	}
	if tag := configTag(st.Tag(i)); tag != "" {
		out.unknown = true
		out.configKey, out.viaKey = tag, nil
	}
	if len(r.an.fieldStores[key]) == 0 {
		out.unknown = true
	}
	if out.unknown {
		out.ref, out.viaRef = ref, nil
	}
	return out
}

func fieldKey(st *types.Struct, i int) string {
	return fmt.Sprintf("%p#%d", st, i)
}

// configTag returns the key from a json/yaml/toml/mapstructure/env tag.
func configTag(tag string) string {
	st := reflect.StructTag(tag)
	for _, k := range []string{"yaml", "json", "toml", "mapstructure", "env", "envconfig", "koanf"} {
		if v, ok := st.Lookup(k); ok {
			name := strings.Split(v, ",")[0]
			if name != "" && name != "-" {
				return name
			}
		}
	}
	return ""
}

func short(v ssa.Value) string {
	s := v.String()
	if len(s) > 60 {
		s = s[:60] + "…"
	}
	return s
}

// varName gives the source name behind an SSA value where there is one.
func varName(v ssa.Value) string {
	switch x := v.(type) {
	case *ssa.UnOp:
		if al, ok := x.X.(*ssa.Alloc); ok && al.Comment != "" {
			return al.Comment
		}
		if fa, ok := x.X.(*ssa.FieldAddr); ok {
			if st := structOf(fa.X.Type()); st != nil {
				return st.Field(fa.Field).Name()
			}
		}
	case *ssa.Parameter:
		return x.Name()
	case *ssa.Extract:
		if c, ok := x.Tuple.(*ssa.Call); ok {
			if f := c.Call.StaticCallee(); f != nil {
				return f.Name() + "()"
			}
			if c.Call.IsInvoke() {
				return c.Call.Method.Name() + "()"
			}
		}
	case *ssa.Field:
		if st := structOf(x.X.Type()); st != nil {
			return st.Field(x.Field).Name()
		}
	}
	return short(v)
}

func pickName(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" || a < b {
		return a
	}
	return b
}
