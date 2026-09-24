package goscan

import (
	"fmt"
	"go/types"
	"sort"
	"strings"
	"time"

	"golang.org/x/tools/go/ssa"

	"github.com/thejusdutt/retrystack/internal/model"
)

// Retry libraries that take the operation as a func value: avast/retry-go
// and cenkalti/backoff. A call to one of them is a wrapper layer around
// whatever the operation reaches, the same way an in-module retry helper is.
// Its Func names the library and its Source says whether the count is the
// library default.
//
// Counts, read from the library sources:
//   - retry-go v4/v5: 10 attempts by default; Attempts(n) is n attempts in
//     total; Attempts(0) and UntilSucceeded() retry until the call succeeds.
//   - backoff v3/v4: stops when the BackOff returns Stop. WithMaxRetries(b, n)
//     is n+1 attempts. ExponentialBackOff stops after MaxElapsedTime (default
//     15m; 0 means never). ConstantBackOff and ZeroBackOff never stop.
//   - backoff v5: WithMaxTries(n) is n attempts in total (0 means no limit);
//     otherwise it stops after MaxElapsedTime (default 15m; 0 means never).

const (
	libRetryGo = "avast/retry-go"
	libBackoff = "cenkalti/backoff"
)

// libFuncID names a function by package path, receiver type name and name.
// Instantiations of generic functions are named by their origin.
func libFuncID(fn *ssa.Function) (pkg, recv, name string) {
	if fn == nil {
		return
	}
	if o := fn.Origin(); o != nil {
		fn = o
	}
	obj, _ := fn.Object().(*types.Func)
	if obj == nil || obj.Pkg() == nil {
		return
	}
	pkg, name = obj.Pkg().Path(), obj.Name()
	if r := obj.Type().(*types.Signature).Recv(); r != nil {
		t := r.Type()
		if p, ok := t.(*types.Pointer); ok {
			t = p.Elem()
		}
		if n, ok := t.(*types.Named); ok {
			recv = n.Obj().Name()
		}
	}
	return
}

func isRetryGo(pkg string) bool {
	return pkg == "github.com/avast/retry-go" || pkg == "github.com/avast/retry-go/v4"
}

func isBackoff(pkg string) bool {
	return pkg == "github.com/cenkalti/backoff" || pkg == "github.com/cenkalti/backoff/v3" || pkg == "github.com/cenkalti/backoff/v4"
}

const backoffV5 = "github.com/cenkalti/backoff/v5"
const retryGoV5 = "github.com/avast/retry-go/v5"

// libraryWrapper reports whether site calls a retry library that runs a func
// value. It returns the layer and the operation argument.
func (an *Analyzer) libraryWrapper(site ssa.CallInstruction) (model.Layer, ssa.Value, bool) {
	c := site.Common()
	pkg, recv, name := libFuncID(c.StaticCallee())
	at := an.pos(site.Pos())
	layer := func(lib string, a model.Attempts, declared, ignoresCtx bool) model.Layer {
		src := "declared" // set in code, or unknown because it comes from elsewhere
		if !declared && a.Kind != model.Unknown {
			src = "library-default unless set"
		}
		// code-wrapper, not library: the layer is anchored at this call site in
		// the caller, like an in-module retry helper called with a func.
		return model.Layer{Kind: model.LayerCodeWrapper, Attempts: a, Backoff: true, IgnoresCtx: ignoresCtx,
			Source: src, Where: at, Func: lib}
	}
	switch {
	case isRetryGo(pkg) && recv == "" && (name == "Do" || name == "DoWithData") && len(c.Args) == 2:
		a, declared, ctx := an.retryGoOptions(c.Args[1])
		return layer(libRetryGo, a, declared, !ctx), c.Args[0], true
	case pkg == retryGoV5 && (recv == "Retrier" || recv == "RetrierWithData") && name == "Do" && len(c.Args) == 2:
		opts := retryGoV5Options(c.Args[0])
		if opts == nil {
			return layer(libRetryGo, unknownAttempts("retry-go Retrier options"), false, false), c.Args[1], true // ctx unknown: no flag
		}
		a, declared, ctx := an.retryGoOptions(opts)
		return layer(libRetryGo, a, declared, !ctx), c.Args[1], true
	case isBackoff(pkg) && recv == "" && strings.HasPrefix(name, "Retry") && len(c.Args) >= 2:
		a, declared, ctx := an.backoffPolicy(c.Args[1], 0)
		return layer(libBackoff, a, declared, !ctx), c.Args[0], true
	case pkg == backoffV5 && recv == "" && name == "Retry" && len(c.Args) == 3:
		a, declared := an.backoffV5Options(c.Args[2])
		return layer(libBackoff, a, declared, false), c.Args[1], true
	}
	return model.Layer{}, nil, false
}

func unknownAttempts(ref string) model.Attempts {
	return model.Attempts{Kind: model.Unknown, Ref: ref}
}

// retryGoOptions reads Attempts / UntilSucceeded / Context from a retry-go
// options slice. declared is true when an Attempts option set the count.
func (an *Analyzer) retryGoOptions(opts ssa.Value) (a model.Attempts, declared, ctx bool) {
	vals, ok := variadicArgs(opts)
	if !ok {
		return unknownAttempts("retry-go options"), false, true
	}
	a = model.N(10)
	for _, v := range vals {
		pkg, _, name, args := optionCall(v)
		if !isRetryGo(pkg) && pkg != retryGoV5 {
			continue
		}
		switch name {
		case "Attempts":
			if len(args) != 1 {
				return unknownAttempts("retry-go Attempts"), false, true
			}
			a, declared = retryGoCount(an.newResolver().intOf(args[0], nil)), true
		case "UntilSucceeded":
			a, declared = retryGoCount(exact(0)), true
		case "Context":
			ctx = true
		}
	}
	return a, declared, ctx
}

// retryGoCount turns an Attempts value into a count; 0 means until success.
func retryGoCount(v ival) model.Attempts {
	if v.consts[0] {
		a := model.Unb()
		a.Note = "Attempts(0): until the call succeeds"
		return a
	}
	return v.toAttempts(func(b int64) int64 { return b })
}

// retryGoV5Options follows a *Retrier receiver back to retry.New(opts...) and
// returns the options slice, or nil.
func retryGoV5Options(recv ssa.Value) ssa.Value {
	call, ok := stripConv(recv).(*ssa.Call)
	if !ok {
		return nil
	}
	pkg, _, name := libFuncID(call.Call.StaticCallee())
	if pkg != retryGoV5 || (name != "New" && name != "NewWithData") || len(call.Call.Args) != 1 {
		return nil
	}
	return call.Call.Args[0]
}

// backoffPolicy computes the attempts allowed by a backoff v3/v4 BackOff
// value. ctx is true when the policy is wrapped with WithContext.
func (an *Analyzer) backoffPolicy(v ssa.Value, depth int) (a model.Attempts, declared, ctx bool) {
	if depth > 6 {
		return unknownAttempts("backoff policy"), false, true
	}
	v = stripConv(v)
	switch x := v.(type) {
	case *ssa.Call:
		pkg, _, name := libFuncID(x.Call.StaticCallee())
		if !isBackoff(pkg) {
			break
		}
		args := x.Call.Args
		switch name {
		case "WithMaxRetries":
			if len(args) != 2 {
				break
			}
			inner, _, ictx := an.backoffPolicy(args[0], depth+1)
			n := an.newResolver().intOf(args[1], nil).toAttempts(func(b int64) int64 { return b + 1 })
			if lessBound(inner, n) {
				return inner, true, ictx
			}
			return n, true, ictx
		case "WithContext":
			if len(args) != 2 {
				break
			}
			a, declared, _ := an.backoffPolicy(args[0], depth+1)
			return a, declared, true
		case "NewExponentialBackOff":
			// Options (v4.3+) and later field stores can both change MaxElapsedTime.
			d := exact(int64(15 * time.Minute))
			declared := false
			if len(args) == 1 {
				vals, ok := variadicArgs(args[0])
				if !ok {
					return unknownAttempts("backoff ExponentialBackOff options"), false, true
				}
				for _, o := range vals {
					if op, _, on, oargs := optionCall(o); isBackoff(op) && on == "WithMaxElapsedTime" && len(oargs) == 1 {
						d, declared = an.newResolver().intOf(oargs[0], nil), true
					}
				}
			}
			if s, ok := an.storesOn(x, "MaxElapsedTime"); ok {
				d, declared = s, true
			}
			return elapsedBound(d), declared, false
		case "NewConstantBackOff":
			return model.Unb(), true, false
		}
	case *ssa.Alloc:
		// &backoff.ExponentialBackOff{...}, &backoff.ZeroBackOff{}, ...
		t := x.Type().(*types.Pointer).Elem()
		n, ok := t.(*types.Named)
		if !ok || n.Obj().Pkg() == nil || !isBackoff(n.Obj().Pkg().Path()) {
			break
		}
		switch n.Obj().Name() {
		case "StopBackOff":
			return model.N(1), true, false
		case "ZeroBackOff", "ConstantBackOff":
			return model.Unb(), true, false
		case "ExponentialBackOff":
			d := exact(0) // zero value: never stops
			if s, ok := an.storesOn(x, "MaxElapsedTime"); ok {
				d = s
			}
			return elapsedBound(d), true, false
		}
	}
	return unknownAttempts("backoff policy"), false, true // policy unknown: no ignores-ctx flag
}

// backoffV5Options reads WithMaxTries / WithMaxElapsedTime from backoff v5
// Retry options.
func (an *Analyzer) backoffV5Options(opts ssa.Value) (model.Attempts, bool) {
	vals, ok := variadicArgs(opts)
	if !ok {
		return unknownAttempts("backoff Retry options"), false
	}
	var tries *ival
	d := exact(int64(15 * time.Minute))
	declared := false
	for _, v := range vals {
		pkg, _, name, args := optionCall(v)
		if pkg != backoffV5 || len(args) != 1 {
			continue
		}
		switch name {
		case "WithMaxTries":
			t := an.newResolver().intOf(args[0], nil)
			tries, declared = &t, true
		case "WithMaxElapsedTime":
			d, declared = an.newResolver().intOf(args[0], nil), true
		}
	}
	elapsed := elapsedBound(d)
	if tries != nil && !tries.consts[0] {
		n := tries.toAttempts(func(b int64) int64 { return b })
		if n.Kind == model.Exact || elapsed.Kind == model.Unbounded {
			return n, declared
		}
	}
	return elapsed, declared
}

// elapsedBound turns a MaxElapsedTime value into Attempts: time-bounded, or
// unbounded when it may be 0 or isn't known.
func elapsedBound(d ival) model.Attempts {
	if d.unknown || len(d.consts) == 0 || d.consts[0] {
		return model.Unb()
	}
	max := int64(0)
	for k := range d.consts {
		if k > max {
			max = k
		}
	}
	return model.TB(time.Duration(max))
}

// variadicArgs returns the values in a variadic slice built at the call site.
// ok is false when the slice came from somewhere else (opts... passed on).
func variadicArgs(v ssa.Value) ([]ssa.Value, bool) {
	if c, ok := v.(*ssa.Const); ok && c.IsNil() {
		return nil, true
	}
	sl, ok := v.(*ssa.Slice)
	if !ok {
		return nil, false
	}
	alloc, ok := sl.X.(*ssa.Alloc)
	if !ok {
		return nil, false
	}
	type elem struct {
		i int64
		v ssa.Value
	}
	var es []elem
	for _, ref := range *alloc.Referrers() {
		ia, ok := ref.(*ssa.IndexAddr)
		if !ok {
			continue
		}
		i, ok := constInt(ia.Index)
		if !ok {
			return nil, false
		}
		for _, r := range *ia.Referrers() {
			if st, ok := r.(*ssa.Store); ok && st.Addr == ia {
				es = append(es, elem{i, st.Val})
			}
		}
	}
	sort.Slice(es, func(a, b int) bool { return es[a].i < es[b].i })
	out := make([]ssa.Value, len(es))
	for i, e := range es {
		out[i] = e.v
	}
	return out, true
}

// optionCall names the library function that built an option value.
func optionCall(v ssa.Value) (pkg, recv, name string, args []ssa.Value) {
	call, ok := stripConv(v).(*ssa.Call)
	if !ok {
		return
	}
	pkg, recv, name = libFuncID(call.Call.StaticCallee())
	return pkg, recv, name, call.Call.Args
}

func stripConv(v ssa.Value) ssa.Value {
	for {
		switch x := v.(type) {
		case *ssa.ChangeType:
			v = x.X
		case *ssa.MakeInterface:
			v = x.X
		case *ssa.ChangeInterface:
			v = x.X
		default:
			return v
		}
	}
}

// opTargets resolves the functions behind an operation argument: a function
// value, or a parameter traced up through its call sites.
func (an *Analyzer) opTargets(op ssa.Value, site ssa.CallInstruction) ([]*ssa.Function, string) {
	if f := funcOf(stripConv(op)); f != nil {
		return []*ssa.Function{f}, ""
	}
	if q, ok := stripConv(op).(*ssa.Parameter); ok {
		if ts := an.paramFuncs(q, 0, map[*ssa.Parameter]bool{}); len(ts) > 0 {
			return ts, fmt.Sprintf("via callback traced through call sites: %d candidates at %s", len(ts), an.pos(site.Pos()))
		}
	}
	return nil, ""
}

// libraryWrapperCall puts the library layer around everything the operation reaches.
func (an *Analyzer) libraryWrapperCall(caller *ssa.Function, site ssa.CallInstruction, layer model.Layer, op ssa.Value, depth int) ([]summary, bool) {
	targets, note := an.opTargets(op, site)
	if len(targets) == 0 {
		return nil, false
	}
	var out []summary
	for _, target := range targets {
		for _, s := range an.summarize(target, depth+1) {
			s.path = append([]string{fnName(caller), layer.Func + " (retry library)"}, s.path...)
			s.layers = append([]model.Layer{layer}, s.layers...)
			if note != "" {
				s.approx = append([]string{note}, s.approx...)
			}
			out = append(out, s)
		}
	}
	return out, true
}
