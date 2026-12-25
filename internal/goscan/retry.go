package goscan

import (
	"go/constant"
	"go/token"
	"go/types"
	"strings"
	"time"

	"golang.org/x/tools/go/ssa"

	"github.com/thejusdutt/retrystack/internal/model"
)

// Region is a loop that re-issues the same call after it fails.
type Region struct {
	Fn     *ssa.Function
	Loop   *Loop
	Tested *ssa.Call // the call whose error sends control back to the loop header
	// Retried lists every call in the loop whose error sends control back to
	// the header (Tested is the first). A call site is re-run by this loop
	// when it runs before any of them.
	Retried []*ssa.Call
	// Before lists calls made ahead of the loop whose failure leads into it and
	// whose success doesn't: a first attempt, then the loop as a fallback.
	Before []*ssa.Call
	// Wrapper is set when the retried call is a call of a func-typed parameter
	// (a retry helper like RetryDo(ctx, cfg, fn)).
	Wrapper     *ssa.Parameter
	Failover    bool // each attempt goes to a different target (replicas, providers)
	boundBinds  []boundSpec
	Backoff     bool
	Jitter      bool
	ObservesCtx bool
	PerTry      time.Duration
	Deadline    time.Duration // a context.WithTimeout/Deadline in the same function, if constant
}

// boundSpec is one loop exit test on a counter: count = f(bound value). The
// bound is the limit the counter is tested against or, for a counter that runs
// to a constant (`for n := cfg.Retries; n > 0; n--`), where it starts. A start
// can have several values, one per way into the loop.
type boundSpec struct {
	bounds []ssa.Value
	count  func(b int64) int64
}

// findRegions classifies the loops of fn.
func (an *Analyzer) findRegions(fn *ssa.Function) []*Region {
	var out []*Region
	loops := findLoops(fn)
	for _, l := range loops {
		// Blocks of loops nested inside l belong to those loops: an error
		// check there retries the inner loop, not l.
		inner := map[*ssa.BasicBlock]bool{}
		for _, m := range loops {
			if m != l && len(m.Blocks) < len(l.Blocks) && l.Has(m.Header) {
				for b := range m.Blocks {
					inner[b] = true
				}
			}
		}
		if r := an.classify(fn, l, inner); r != nil {
			r.Before = callsBefore(fn, l, loops)
			out = append(out, r)
		}
	}
	return out
}

// callsBefore finds the calls whose error path leads into l from outside and
// whose success path doesn't.
func callsBefore(fn *ssa.Function, l *Loop, loops []*Loop) []*ssa.Call {
	var out []*ssa.Call
	seen := map[*ssa.Call]bool{}
	for _, b := range fn.Blocks {
		if l.Has(b) || len(b.Instrs) == 0 {
			continue
		}
		iff, ok := b.Instrs[len(b.Instrs)-1].(*ssa.If)
		if !ok {
			continue
		}
		call, errIsTrue := errNilTest(iff.Cond)
		if call == nil || seen[call] || l.Has(call.Block()) || inOtherLoop(call.Block(), l, loops) {
			continue
		}
		errSucc, okSucc := b.Succs[1], b.Succs[0]
		if errIsTrue {
			errSucc, okSucc = okSucc, errSucc
		}
		// Stop at the call itself: coming round an enclosing loop to it again
		// is a new operation, not this one going on.
		if reaches(errSucc, l.Header, call.Block()) && !reaches(okSucc, l.Header, call.Block()) {
			seen[call] = true
			out = append(out, call)
		}
	}
	return out
}

// inOtherLoop reports whether b sits in a loop that ends before l starts. Such
// a call can run many times, so it isn't one attempt.
func inOtherLoop(b *ssa.BasicBlock, l *Loop, loops []*Loop) bool {
	for _, m := range loops {
		if m.Has(b) && !m.Has(l.Header) {
			return true
		}
	}
	return false
}

// reaches reports whether control can go from start to target without passing
// through avoid.
func reaches(start, target, avoid *ssa.BasicBlock) bool {
	seen := map[*ssa.BasicBlock]bool{avoid: true}
	stack := []*ssa.BasicBlock{start}
	for len(stack) > 0 {
		b := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[b] {
			continue
		}
		if b == target {
			return true
		}
		seen[b] = true
		stack = append(stack, b.Succs...)
	}
	return false
}

// sameOperation reports whether two calls run the same function, interface
// method or func value. Their arguments may differ: failover changes them.
func sameOperation(a, b *ssa.CallCommon) bool {
	if a.IsInvoke() || b.IsInvoke() {
		return a.IsInvoke() && b.IsInvoke() && a.Method == b.Method
	}
	if f := a.StaticCallee(); f != nil {
		return f == b.StaticCallee()
	}
	return a.Value == b.Value
}

func (an *Analyzer) classify(fn *ssa.Function, l *Loop, inner map[*ssa.BasicBlock]bool) *Region {
	var r *Region
	for _, b := range fn.Blocks {
		if !l.Has(b) || inner[b] || len(b.Instrs) == 0 {
			continue
		}
		iff, ok := b.Instrs[len(b.Instrs)-1].(*ssa.If)
		if !ok {
			continue
		}
		call, errIsTrue := errNilTest(iff.Cond)
		if call == nil || !l.Has(call.Block()) {
			continue
		}
		errSucc, okSucc := b.Succs[1], b.Succs[0]
		if errIsTrue {
			errSucc, okSucc = b.Succs[0], b.Succs[1]
		}
		if !reachesHeader(errSucc, l) {
			continue // error path leaves the loop: pagination, early return
		}
		// Success leaving the loop means "stop once one attempt works": a
		// retry, or failover across targets (loki's poolDo walks replicas).
		// Otherwise it only counts when the same request is re-sent; a new
		// request per item is iteration, not retry.
		failover := !reachesHeader(okSucc, l)
		if !failover && an.variesPerIteration(call, l) {
			continue
		}
		if r != nil {
			r.Retried = append(r.Retried, call)
			continue
		}
		r = &Region{Fn: fn, Loop: l, Tested: call, Retried: []*ssa.Call{call}, Failover: failover && an.variesPerIteration(call, l)}
		if p, ok := call.Call.Value.(*ssa.Parameter); ok && !call.Call.IsInvoke() {
			if _, isSig := p.Type().Underlying().(*types.Signature); isSig {
				r.Wrapper = p
			}
		}
		r.boundBinds = counterBounds(l, call)
		an.loopTraits(r)
	}
	return r
}

// errNilTest matches `err != nil` / `err == nil` where err is the error result
// of a call. errIsTrue says which branch of the If is the error path.
func errNilTest(cond ssa.Value) (*ssa.Call, bool) {
	bo, ok := cond.(*ssa.BinOp)
	if !ok || (bo.Op != token.NEQ && bo.Op != token.EQL) {
		return nil, false
	}
	x, y := bo.X, bo.Y
	if c, ok := x.(*ssa.Const); ok && c.IsNil() {
		x, y = y, x
	}
	if c, ok := y.(*ssa.Const); !ok || !c.IsNil() {
		return nil, false
	}
	if !isErrorType(x.Type()) {
		return nil, false
	}
	call := callOfErr(x, 0)
	if call == nil {
		return nil, false
	}
	return call, bo.Op == token.NEQ
}

// callOfErr finds the call that produced an error value, looking through phis
// (err assigned in an inner loop and checked after it).
func callOfErr(v ssa.Value, depth int) *ssa.Call {
	if depth > 4 {
		return nil
	}
	switch x := v.(type) {
	case *ssa.Extract:
		c, _ := x.Tuple.(*ssa.Call)
		return c
	case *ssa.Call:
		return x
	case *ssa.Phi:
		for _, e := range x.Edges {
			if c := callOfErr(e, depth+1); c != nil {
				return c
			}
		}
	}
	return nil
}

var errorType = types.Universe.Lookup("error").Type()

func isErrorType(t types.Type) bool {
	return types.Identical(t, errorType)
}

// variesPerIteration reports whether the tested call's inputs change from one
// iteration to the next (range element, channel receive, loop-carried value).
func (an *Analyzer) variesPerIteration(call *ssa.Call, l *Loop) bool {
	seen := map[ssa.Value]bool{}
	var walk func(v ssa.Value, depth int) bool
	walk = func(v ssa.Value, depth int) bool {
		if v == nil || seen[v] || depth > 12 {
			return false
		}
		seen[v] = true
		instr, ok := v.(ssa.Instruction)
		if !ok || !l.Has(instr.Block()) {
			return false // defined outside the loop: invariant
		}
		switch x := v.(type) {
		case *ssa.Phi:
			if x.Block() == l.Header {
				return true
			}
		case *ssa.Next:
			return true
		case *ssa.UnOp:
			if x.Op == token.ARROW {
				return true
			}
		case *ssa.Select:
			// `case v := <-ch:` inside a select is a receive like any other.
			for _, st := range x.States {
				if st.Dir == types.RecvOnly {
					return true
				}
			}
		case *ssa.Alloc:
			// A per-iteration variable (Go 1.22 range var whose address is
			// taken): what is stored into it decides.
			for _, ref := range *x.Referrers() {
				switch s := ref.(type) {
				case *ssa.Store:
					if s.Addr == x && walk(s.Val, depth+1) {
						return true
					}
				case *ssa.FieldAddr:
					for _, rr := range *s.Referrers() {
						if st, ok := rr.(*ssa.Store); ok && st.Addr == s && walk(st.Val, depth+1) {
							return true
						}
					}
				}
			}
		}
		var ops []*ssa.Value
		ops = instr.Operands(ops)
		for _, o := range ops {
			if o != nil && walk(*o, depth+1) {
				return true
			}
		}
		return false
	}
	c := call.Common()
	if c.IsInvoke() && walk(c.Value, 0) {
		return true
	}
	if _, isParam := c.Value.(*ssa.Parameter); !isParam && !c.IsInvoke() {
		if walk(c.Value, 0) {
			return true
		}
	}
	for _, a := range c.Args {
		if walk(a, 0) {
			return true
		}
	}
	return false
}

// counterBounds finds `i < B` style exits on a header counter that steps by 1.
// The test may be on the counter itself or on counter+c (range loops test the
// incremented index; `errCount++; if errCount > max`). Only exits reached on
// every trip round the loop count: a guarded exit (`if max >= 0 && n > max`)
// may never fire, so it cannot bound the loop from above.
func counterBounds(l *Loop, tested *ssa.Call) []boundSpec {
	var specs []boundSpec
	latches := latchesOf(l)
	for _, in := range l.Header.Instrs {
		phi, ok := in.(*ssa.Phi)
		if !ok {
			continue
		}
		inits, step := counterShape(phi, l)
		if step == 0 {
			continue
		}
		initN, initConst := sameConst(inits)
		// the phi itself, and phi+c / phi-c values derived from it
		type expr struct {
			v   ssa.Value
			off int64
		}
		exprs := []expr{{phi, 0}}
		for _, ref := range *phi.Referrers() {
			if bo, ok := ref.(*ssa.BinOp); ok && (bo.X == phi || bo.Y == phi) {
				other := bo.Y
				if bo.Y == phi {
					other = bo.X
				}
				if c, ok := constInt(other); ok {
					switch bo.Op {
					case token.ADD:
						exprs = append(exprs, expr{bo, c})
					case token.SUB:
						if bo.X == phi {
							exprs = append(exprs, expr{bo, -c})
						}
					}
				}
			}
		}
		for _, ex := range exprs {
			for _, ref := range *ex.v.Referrers() {
				bo, ok := ref.(*ssa.BinOp)
				if !ok || !l.Has(bo.Block()) || !isCompare(bo.Op) {
					continue
				}
				op, bound := bo.Op, bo.Y
				if bo.Y == ex.v {
					op, bound = flip(bo.Op), bo.X
				} else if bo.X != ex.v {
					continue
				}
				for _, br := range *bo.Referrers() {
					iff, ok := br.(*ssa.If)
					if !ok {
						continue
					}
					blk := iff.Block()
					if !dominatesAll(blk, latches) {
						continue // guarded exit: may never fire
					}
					exitOnTrue := !l.Has(blk.Succs[0]) || !reachesHeader(blk.Succs[0], l)
					exitOnFalse := !l.Has(blk.Succs[1]) || !reachesHeader(blk.Succs[1], l)
					if exitOnTrue == exitOnFalse {
						continue
					}
					contOp := op
					if exitOnTrue {
						contOp = negate(op)
					}
					bounds := []ssa.Value{bound}
					k := continueCount(contOp, step, initN+ex.off)
					if k == nil {
						continue
					}
					if !initConst {
						limit, ok := constInt(bound)
						if !ok {
							continue // both ends vary: no usable bound
						}
						off := ex.off
						bounds = inits
						k = func(start int64) int64 { return continueCount(contOp, step, start+off)(limit) }
					}
					after := tested.Block() != blk && tested.Block().Dominates(blk)
					f := k
					if after {
						f = func(b int64) int64 { return k(b) + 1 }
					}
					specs = append(specs, boundSpec{bounds: bounds, count: f})
				}
			}
		}
	}
	return specs
}

func isCompare(op token.Token) bool {
	switch op {
	case token.LSS, token.LEQ, token.GTR, token.GEQ, token.EQL, token.NEQ:
		return true
	}
	return false
}

// latchesOf returns the loop blocks with an edge back to the header.
func latchesOf(l *Loop) []*ssa.BasicBlock {
	var out []*ssa.BasicBlock
	for b := range l.Blocks {
		for _, s := range b.Succs {
			if s == l.Header {
				out = append(out, b)
			}
		}
	}
	return out
}

func dominatesAll(b *ssa.BasicBlock, bs []*ssa.BasicBlock) bool {
	for _, x := range bs {
		if !b.Dominates(x) {
			return false
		}
	}
	return len(bs) > 0
}

// sameConst returns the constant that every value in vs equals.
func sameConst(vs []ssa.Value) (int64, bool) {
	var out int64
	for i, v := range vs {
		n, ok := constInt(v)
		if !ok || (i > 0 && n != out) {
			return 0, false
		}
		out = n
	}
	return out, len(vs) > 0
}

// counterShape returns the initial values (one per edge into the loop) and
// step (+1/-1) of a counter phi.
func counterShape(phi *ssa.Phi, l *Loop) ([]ssa.Value, int64) {
	var inits []ssa.Value
	var step int64
	for i, e := range phi.Edges {
		pred := phi.Block().Preds[i]
		if !l.Has(pred) {
			inits = append(inits, e)
			continue
		}
		bo, ok := e.(*ssa.BinOp)
		if !ok || (bo.X != phi && bo.Y != phi) {
			return nil, 0
		}
		other := bo.Y
		if bo.Y == phi {
			other = bo.X
		}
		n, ok := constInt(other)
		if !ok || n != 1 {
			return nil, 0
		}
		switch bo.Op {
		case token.ADD:
			step = 1
		case token.SUB:
			step = -1
		default:
			return nil, 0
		}
	}
	return inits, step
}

// continueCount returns, for a loop that continues while `i contOp B`,
// how many values of i starting at init keep it going.
func continueCount(contOp token.Token, step, init int64) func(int64) int64 {
	switch {
	case step == 1 && contOp == token.LSS:
		return func(b int64) int64 { return b - init }
	case step == 1 && contOp == token.LEQ:
		return func(b int64) int64 { return b - init + 1 }
	case step == 1 && contOp == token.NEQ:
		return func(b int64) int64 { return b - init }
	case step == -1 && contOp == token.GTR:
		return func(b int64) int64 { return init - b }
	case step == -1 && contOp == token.GEQ:
		return func(b int64) int64 { return init - b + 1 }
	case step == -1 && contOp == token.NEQ:
		return func(b int64) int64 { return init - b }
	}
	return nil
}

func flip(op token.Token) token.Token {
	switch op {
	case token.LSS:
		return token.GTR
	case token.GTR:
		return token.LSS
	case token.LEQ:
		return token.GEQ
	case token.GEQ:
		return token.LEQ
	}
	return op
}

func negate(op token.Token) token.Token {
	switch op {
	case token.LSS:
		return token.GEQ
	case token.GEQ:
		return token.LSS
	case token.GTR:
		return token.LEQ
	case token.LEQ:
		return token.GTR
	case token.EQL:
		return token.NEQ
	case token.NEQ:
		return token.EQL
	}
	return op
}

func constInt(v ssa.Value) (int64, bool) {
	c, ok := v.(*ssa.Const)
	if !ok || c.Value == nil || c.Value.Kind() != constant.Int {
		return 0, false
	}
	return constant.Int64Val(c.Value)
}

// loopTraits fills backoff, jitter, context use and timeouts from the loop body
// and the enclosing function.
func (an *Analyzer) loopTraits(r *Region) {
	for b := range r.Loop.Blocks {
		for _, in := range b.Instrs {
			switch x := in.(type) {
			case *ssa.Select:
				selectTraits(x, r)
			case *ssa.UnOp:
				if x.Op == token.ARROW && isTimerChan(x.X) {
					r.Backoff = true
				}
			case ssa.CallInstruction:
				c := x.Common()
				name := calleeName(c)
				switch {
				case name == "time.Sleep", name == "time.After", name == "time.NewTimer", name == "time.Tick", name == "time.NewTicker":
					r.Backoff = true
				case strings.HasPrefix(name, "math/rand"):
					r.Jitter = true
				case c.IsInvoke() && (c.Method.Name() == "Done" || c.Method.Name() == "Err") && isContext(c.Value.Type()):
					r.ObservesCtx = true
				case name == "context.WithTimeout":
					if d, ok := durationConst(c.Args[1]); ok {
						r.PerTry = d
					}
				}
				// one level into helpers like computeDelay / sleepCtx
				if callee := c.StaticCallee(); callee != nil && an.inModule(callee) {
					an.scanHelper(callee, r)
				}
			}
		}
	}
	for _, b := range r.Fn.Blocks {
		if r.Loop.Has(b) {
			continue
		}
		for _, in := range b.Instrs {
			if ci, ok := in.(ssa.CallInstruction); ok {
				n := calleeName(ci.Common())
				if n == "context.WithTimeout" || n == "context.WithDeadline" {
					if d, ok := durationConst(ci.Common().Args[1]); ok {
						r.Deadline = d
					}
				}
			}
		}
	}
}

// selectTraits reads a select: waiting on a timer is backoff, waiting on
// ctx.Done() observes the context. Waiting on any other channel is neither.
func selectTraits(s *ssa.Select, r *Region) {
	for _, st := range s.States {
		if st.Dir != types.RecvOnly {
			continue
		}
		if isTimerChan(st.Chan) {
			r.Backoff = true
		}
		if isCtxDone(st.Chan) {
			r.ObservesCtx = true
		}
	}
}

// isTimerChan reports whether v is a channel of time.Time, which is what
// time.After, Timer.C, Ticker.C and fake clocks all deliver on.
func isTimerChan(v ssa.Value) bool {
	c, ok := v.Type().Underlying().(*types.Chan)
	return ok && types.TypeString(c.Elem(), nil) == "time.Time"
}

func (an *Analyzer) scanHelper(fn *ssa.Function, r *Region) {
	for _, b := range fn.Blocks {
		for _, in := range b.Instrs {
			switch x := in.(type) {
			case *ssa.Select:
				selectTraits(x, r)
			case ssa.CallInstruction:
				n := calleeName(x.Common())
				if strings.HasPrefix(n, "math/rand") {
					r.Jitter = true
				}
				if n == "time.Sleep" || n == "time.After" || n == "time.NewTimer" {
					r.Backoff = true
				}
			}
		}
	}
}

func isCtxDone(v ssa.Value) bool {
	c, ok := v.(*ssa.Call)
	if !ok {
		return false
	}
	return c.Call.IsInvoke() && c.Call.Method.Name() == "Done" && isContext(c.Call.Value.Type())
}

func isContext(t types.Type) bool {
	return types.TypeString(t, nil) == "context.Context"
}

func calleeName(c *ssa.CallCommon) string {
	if f := c.StaticCallee(); f != nil {
		if f.Pkg != nil && f.Signature.Recv() == nil {
			return f.Pkg.Pkg.Path() + "." + f.Name()
		}
		return f.String()
	}
	return ""
}

func durationConst(v ssa.Value) (time.Duration, bool) {
	n, ok := constInt(v)
	if !ok {
		if bo, ok := v.(*ssa.BinOp); ok && bo.Op == token.MUL {
			a, ok1 := constInt(bo.X)
			b, ok2 := constInt(bo.Y)
			if ok1 && ok2 {
				return time.Duration(a * b), true
			}
		}
		return 0, false
	}
	return time.Duration(n), true
}

// Attempts computes the bound, using bind for wrapper call sites.
func (an *Analyzer) regionAttempts(r *Region, bind map[*ssa.Parameter]ssa.Value) model.Attempts {
	var best *model.Attempts
	for _, s := range r.boundBinds {
		v := ival{consts: map[int64]bool{}}
		for _, b := range s.bounds {
			v = v.merge(an.newResolver().intOf(b, bind))
		}
		a := v.toAttempts(s.count)
		// Several exits: the loop stops at the first one, so take the smallest
		// known bound; an unknown only wins when nothing is known.
		if best == nil || lessBound(a, *best) {
			aa := a
			best = &aa
		}
	}
	if best != nil {
		return *best
	}
	if r.Deadline > 0 && r.ObservesCtx {
		return model.TB(r.Deadline)
	}
	a := model.Unb()
	if r.ObservesCtx {
		a.Note = "until the caller's context ends"
	}
	return a
}

func lessBound(a, b model.Attempts) bool {
	if a.Kind == model.Exact && b.Kind != model.Exact {
		return true
	}
	if a.Kind != model.Exact && b.Kind == model.Exact {
		return false
	}
	return a.N < b.N
}
