// Package goscan finds retry layers in Go code and follows them through the
// call graph to the calls that leave the process.
package goscan

import (
	"fmt"
	"go/token"
	"go/types"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/callgraph/cha"
	"golang.org/x/tools/go/callgraph/vta"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"

	"github.com/thejusdutt/retrystack/internal/model"
)

// Options for a scan.
type Options struct {
	Dir      string
	Patterns []string
	MaxDepth int // call-graph hops followed from a loop body; default 6
	Tests    bool
}

// Analyzer holds the program and indexes.
type Analyzer struct {
	opts         Options
	prog         *ssa.Program
	fset         *token.FileSet
	cg           *callgraph.Graph
	cha          *callgraph.Graph // fallback for interface calls VTA left empty
	modPkgs      map[*ssa.Package]bool
	modPaths     map[string]bool
	root         string
	fieldStores  map[string][]ssa.Value
	fieldNames   map[string]string
	globalStores map[*ssa.Global][]ssa.Value
	fieldBusy    map[string]bool
	structs      map[string]*types.Struct
	regions      map[*ssa.Function][]*Region
	memo         map[*ssa.Function][]summary
	memoDepth    map[*ssa.Function]int
	inProgress   map[*ssa.Function]bool
	truncated    map[*ssa.Function]bool // functions that hit maxSummaries
	LoadErrors   []string
	Stats        Stats
}

// Stats are counts for the report header.
type Stats struct {
	Packages     int
	Functions    int
	Loops        int
	Regions      int
	VTAEdges     int
	ReachableFns int
}

// summary is one way a function reaches the network: the retry layers met on
// the way (outermost first) and the outbound call.
type summary struct {
	layers   []model.Layer
	outbound string
	at       string
	host     string
	hostOK   bool
	path     []string
	approx   []string // over-approximated call edges and other assumptions on this path
}

// Load parses, type-checks and builds SSA and the VTA call graph.
func Load(opts Options) (*Analyzer, error) {
	if opts.MaxDepth == 0 {
		opts.MaxDepth = 6
	}
	if len(opts.Patterns) == 0 {
		opts.Patterns = []string{"./..."}
	}
	cfg := &packages.Config{Mode: packages.LoadAllSyntax, Dir: opts.Dir, Tests: opts.Tests}
	pkgs, err := packages.Load(cfg, opts.Patterns...)
	if err != nil {
		return nil, err
	}
	an := &Analyzer{opts: opts, fieldStores: map[string][]ssa.Value{}, fieldNames: map[string]string{}, globalStores: map[*ssa.Global][]ssa.Value{}, fieldBusy: map[string]bool{},
		structs: map[string]*types.Struct{}, regions: map[*ssa.Function][]*Region{},
		memo: map[*ssa.Function][]summary{}, memoDepth: map[*ssa.Function]int{}, inProgress: map[*ssa.Function]bool{}, truncated: map[*ssa.Function]bool{}, modPkgs: map[*ssa.Package]bool{}}
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		for _, e := range p.Errors {
			an.LoadErrors = append(an.LoadErrors, e.Error())
		}
	})
	prog, ssaPkgs := ssautil.AllPackages(pkgs, ssa.InstantiateGenerics|ssa.BuildSerially)
	prog.Build()
	an.prog, an.fset = prog, prog.Fset
	root, _ := filepath.Abs(opts.Dir)
	an.root = root
	for i, p := range ssaPkgs {
		if p != nil && pkgs[i].Module != nil && pkgs[i].Module.Main {
			an.modPkgs[p] = true
		} else if p != nil && pkgs[i].Module == nil {
			an.modPkgs[p] = true // GOPATH-style or ad-hoc: treat roots as ours
		}
	}
	an.modPaths = map[string]bool{}
	for p := range an.modPkgs {
		an.modPaths[p.Pkg.Path()] = true
	}
	an.Stats.Packages = len(an.modPkgs)
	fns := ssautil.AllFunctions(prog)
	an.cha = cha.CallGraph(prog)
	an.cg = vta.CallGraph(fns, an.cha)
	for _, n := range an.cg.Nodes {
		an.Stats.VTAEdges += len(n.Out)
	}
	an.indexFields(fns)
	for _, fn := range sortedFuncs(fns) {
		if !an.inModule(fn) || len(fn.Blocks) == 0 {
			continue
		}
		an.Stats.Functions++
		an.Stats.Loops += len(findLoops(fn))
		if rs := an.findRegions(fn); len(rs) > 0 {
			an.regions[fn] = rs
			an.Stats.Regions += len(rs)
		}
	}
	return an, nil
}

func (an *Analyzer) inModule(fn *ssa.Function) bool {
	if fn == nil {
		return false
	}
	if fn.Pkg != nil {
		return an.modPkgs[fn.Pkg]
	}
	// Synthetic wrappers (promoted methods of embedded fields, bound
	// methods) have no package; use the receiver's.
	if recv := fn.Signature.Recv(); recv != nil && fn.Synthetic != "" {
		t := recv.Type()
		if p, ok := t.(*types.Pointer); ok {
			t = p.Elem()
		}
		if n, ok := types.Unalias(t).(*types.Named); ok && n.Obj().Pkg() != nil {
			return an.modPaths[n.Obj().Pkg().Path()]
		}
	}
	if fn.Parent() != nil {
		return an.inModule(fn.Parent())
	}
	if o := fn.Origin(); o != nil && o != fn {
		return an.inModule(o)
	}
	return false
}

// indexFields records every store to a struct field, program-wide.
func (an *Analyzer) indexFields(fns map[*ssa.Function]bool) {
	for _, fn := range sortedFuncs(fns) {
		for _, b := range fn.Blocks {
			for _, in := range b.Instrs {
				st, ok := in.(*ssa.Store)
				if !ok {
					continue
				}
				if g, ok := st.Addr.(*ssa.Global); ok {
					an.globalStores[g] = append(an.globalStores[g], st.Val)
					continue
				}
				fa, ok := st.Addr.(*ssa.FieldAddr)
				if !ok {
					continue
				}
				s := structOf(fa.X.Type())
				if s == nil {
					continue
				}
				k := fieldKey(s, fa.Field)
				an.fieldStores[k] = append(an.fieldStores[k], st.Val)
				if _, ok := an.fieldNames[k]; !ok {
					an.fieldNames[k] = typeName(fa.X.Type()) + "." + s.Field(fa.Field).Name()
					an.structs[typeName(fa.X.Type())] = s
				}
			}
		}
	}
}

func typeName(t types.Type) string {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	if n, ok := types.Unalias(t).(*types.Named); ok {
		obj := n.Obj()
		if obj.Pkg() != nil {
			return obj.Pkg().Path() + "." + obj.Name()
		}
		return obj.Name()
	}
	return t.String()
}

func (an *Analyzer) structByName(name string) *types.Struct { return an.structs[name] }

func fieldIndex(st *types.Struct, name string) int {
	if st == nil {
		return -1
	}
	for i := 0; i < st.NumFields(); i++ {
		if st.Field(i).Name() == name {
			return i
		}
	}
	return -1
}

// guardedByCtx reports whether block b is only entered under a condition that
// depends on a context value (ctx.Value, directly or one call deep).
func (an *Analyzer) guardedByCtx(b *ssa.BasicBlock) bool {
	for _, p := range b.Preds {
		if len(p.Instrs) == 0 {
			continue
		}
		iff, ok := p.Instrs[len(p.Instrs)-1].(*ssa.If)
		if !ok {
			continue
		}
		if an.dependsOnCtxValue(iff.Cond, 0) {
			return true
		}
	}
	if b.Idom() != nil && len(b.Preds) == 1 && b.Preds[0] != b.Idom() {
		return an.guardedByCtx(b.Preds[0])
	}
	return false
}

func (an *Analyzer) dependsOnCtxValue(v ssa.Value, depth int) bool {
	if depth > 4 {
		return false
	}
	switch x := v.(type) {
	case *ssa.Call:
		c := x.Call
		if c.IsInvoke() && c.Method.Name() == "Value" && isContext(c.Value.Type()) {
			return true
		}
		if f := c.StaticCallee(); f != nil && an.inModule(f) {
			for _, blk := range f.Blocks {
				for _, in := range blk.Instrs {
					if cc, ok := in.(*ssa.Call); ok && cc.Call.IsInvoke() && cc.Call.Method.Name() == "Value" && isContext(cc.Call.Value.Type()) {
						return true
					}
				}
			}
		}
	case *ssa.UnOp:
		return an.dependsOnCtxValue(x.X, depth+1)
	case *ssa.BinOp:
		return an.dependsOnCtxValue(x.X, depth+1) || an.dependsOnCtxValue(x.Y, depth+1)
	case *ssa.Extract:
		return an.dependsOnCtxValue(x.Tuple, depth+1)
	case *ssa.TypeAssert:
		return an.dependsOnCtxValue(x.X, depth+1)
	}
	return false
}

func (an *Analyzer) pos(p token.Pos) string {
	if !p.IsValid() {
		return "?"
	}
	ps := an.fset.Position(p)
	f := ps.Filename
	if rel, err := filepath.Rel(an.root, f); err == nil && !strings.HasPrefix(rel, "..") {
		f = filepath.ToSlash(rel)
	} else {
		f = filepath.ToSlash(f)
	}
	return fmt.Sprintf("%s:%d", f, ps.Line)
}

func fnName(fn *ssa.Function) string {
	s := fn.RelString(nil)
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	s = strings.TrimPrefix(s, "(*")
	return s
}

// layerFor builds the code layer that a region puts around site, given an
// optional wrapper binding. notes name the attempts counted from outside the loop.
func (an *Analyzer) layerFor(r *Region, site ssa.CallInstruction, bind map[*ssa.Parameter]ssa.Value, where string) (l model.Layer, notes []string) {
	kind := model.LayerCodeLoop
	if r.Wrapper != nil {
		kind = model.LayerCodeWrapper
	}
	for _, c := range r.Before {
		if sameOperation(c.Common(), site.Common()) {
			notes = append(notes, "counts 1 attempt made before the loop, at "+an.pos(c.Pos()))
		}
	}
	return model.Layer{
		Kind:       kind,
		Attempts:   an.regionAttempts(r, bind).Add(len(notes)),
		Backoff:    r.Backoff,
		Jitter:     r.Jitter,
		IgnoresCtx: r.Backoff && !r.ObservesCtx,
		PerTry:     r.PerTry,
		Source:     "declared",
		Where:      where,
		Func:       fnName(r.Fn),
	}, notes
}

// loopsAround returns the retry regions of fn whose loop re-runs site,
// outermost first.
func (an *Analyzer) loopsAround(fn *ssa.Function, site ssa.Instruction) []*Region {
	b := site.Block()
	var out []*Region
	for _, r := range an.regions[fn] {
		if r.Loop.Has(b) && r.Wrapper == nil && runsBeforeTested(site, r) {
			out = append(out, r)
		}
	}
	return out
}

// runsBeforeTested reports whether site is one of the region's retried calls
// or runs before one in the same iteration. A call after every retried call is
// not re-run when one of them fails, so the loop is not a retry layer for it.
func runsBeforeTested(site ssa.Instruction, r *Region) bool {
	for _, t := range r.Retried {
		if runsBefore(site, t, r.Loop) {
			return true
		}
	}
	return false
}

func runsBefore(site ssa.Instruction, t *ssa.Call, l *Loop) bool {
	if site == ssa.Instruction(t) {
		return true
	}
	b := site.Block()
	if b == t.Block() {
		for _, in := range b.Instrs {
			if in == site {
				return true
			}
			if in == ssa.Instruction(t) {
				return false
			}
		}
	}
	// Does control go from site to the tested call without passing the header?
	seen := map[*ssa.BasicBlock]bool{}
	stack := append([]*ssa.BasicBlock(nil), b.Succs...)
	for len(stack) > 0 {
		x := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[x] || !l.Has(x) || x == l.Header {
			continue
		}
		seen[x] = true
		if x == t.Block() {
			return true
		}
		stack = append(stack, x.Succs...)
	}
	return false
}

func (an *Analyzer) wrapperRegion(fn *ssa.Function) *Region {
	for _, r := range an.regions[fn] {
		if r.Wrapper != nil {
			return r
		}
	}
	return nil
}

const maxSummaries = 64

// summarize returns every way fn reaches an outbound call.
func (an *Analyzer) summarize(fn *ssa.Function, depth int) []summary {
	// A result computed deeper had less hop budget; only reuse it when it was
	// computed at this depth or shallower.
	if s, ok := an.memo[fn]; ok && an.memoDepth[fn] <= depth {
		return s
	}
	if an.inProgress[fn] || depth > an.opts.MaxDepth {
		return nil
	}
	an.inProgress[fn] = true
	defer delete(an.inProgress, fn)

	var out []summary
	seen := map[string]int{}
	add := func(s summary) {
		k := s.at
		for _, l := range s.layers {
			k += "|" + l.Where + l.Attempts.String()
		}
		if i, ok := seen[k]; ok {
			// Same stack reached another way: keep a canonical witness path
			// (shortest, then smallest) so output does not depend on order.
			if pathLess(s.path, out[i].path) {
				out[i].path, out[i].approx = s.path, s.approx
			}
			return
		}
		if len(out) >= maxSummaries {
			an.truncated[fn] = true
			return
		}
		seen[k] = len(out)
		out = append(out, s)
	}
	// Group VTA edges by call site. A function VTA thinks unreachable has no
	// node; the per-instruction fallbacks below still apply.
	sites := map[ssa.CallInstruction][]*ssa.Function{}
	how := map[ssa.CallInstruction]string{} // how a site's callees were found, when not plain VTA
	var order []ssa.CallInstruction
	var outEdges []*callgraph.Edge
	if node := an.cg.Nodes[fn]; node != nil {
		outEdges = node.Out
	}
	for _, e := range outEdges {
		if _, ok := sites[e.Site]; !ok {
			order = append(order, e.Site)
		}
		sites[e.Site] = append(sites[e.Site], e.Callee.Func)
	}
	// Static calls that VTA dropped (e.g. calls to functions it thinks
	// unreachable), and interface calls where VTA saw no concrete type flow
	// in (a client pulled out of a pool as `any`): fall back to CHA, which
	// lists every implementation of the method.
	var chaOut map[ssa.CallInstruction][]*ssa.Function
	for _, b := range fn.Blocks {
		for _, in := range b.Instrs {
			c, ok := in.(*ssa.Call)
			if !ok {
				continue
			}
			if _, ok := sites[c]; ok {
				continue
			}
			if f := c.Call.StaticCallee(); f != nil {
				sites[c] = []*ssa.Function{f}
				order = append(order, c)
				continue
			}
			// A callback parameter passed through several functions: follow
			// it up the static call sites to the closures actually passed.
			if p, ok := c.Call.Value.(*ssa.Parameter); ok && !c.Call.IsInvoke() {
				if fs := an.paramFuncs(p, 0, map[*ssa.Parameter]bool{}); len(fs) > 0 {
					sites[c] = fs
					how[c] = "callback traced through call sites"
					order = append(order, c)
				}
				continue
			}
			if c.Call.IsInvoke() {
				if chaOut == nil {
					chaOut = map[ssa.CallInstruction][]*ssa.Function{}
					if cn := an.cha.Nodes[fn]; cn != nil {
						for _, e := range cn.Out {
							chaOut[e.Site] = append(chaOut[e.Site], e.Callee.Func)
						}
					}
				}
				if fs := chaOut[c]; len(fs) > 0 && len(fs) <= 16 {
					sites[c] = fs
					how[c] = "CHA fallback (VTA saw no type)"
					order = append(order, c)
				}
			}
		}
	}
	sort.SliceStable(order, func(i, j int) bool {
		if order[i].Pos() != order[j].Pos() {
			return order[i].Pos() < order[j].Pos()
		}
		return order[i].String() < order[j].String()
	})
	for _, site := range order {
		sortFuncs(sites[site])
	}

	for _, site := range order {
		switch site.(type) {
		case *ssa.Go, *ssa.Defer:
			continue // failure there does not come back to a loop here
		}
		around := an.loopsAround(fn, site)
		var outer []model.Layer
		var notes []string
		for _, r := range around {
			l, ns := an.layerFor(r, site, nil, an.pos(loopPos(r.Loop)))
			outer = append(outer, l)
			notes = append(notes, ns...)
		}
		add := func(s summary) {
			if len(notes) > 0 {
				s.approx = append(append([]string(nil), notes...), s.approx...)
			}
			add(prefix(outer, s))
		}
		// A call to a retry wrapper with a concrete function argument.
		if callee := site.Common().StaticCallee(); callee != nil {
			if wr := an.wrapperRegion(callee); wr != nil {
				if ss, ok := an.wrapperCall(fn, site, callee, wr, depth); ok {
					for _, s := range ss {
						add(s)
					}
					continue
				}
			}
		}
		// A call to a retry library (retry-go, backoff) with a func argument.
		if layer, op, ok := an.libraryWrapper(site); ok {
			if ss, ok := an.libraryWrapperCall(fn, site, layer, op, depth); ok {
				for _, s := range ss {
					add(s)
				}
				continue
			}
		}
		for _, g := range sites[site] {
			if g == nil {
				continue
			}
			if label, ok := outboundLabel(g); ok {
				s := summary{outbound: label, at: an.pos(site.Pos()), path: []string{fnName(fn)}}
				s.host, s.hostOK = an.hostOf(site, g)
				if l, ok := an.libraryLayer(site, g, an.pos(site.Pos())); ok {
					s.layers = []model.Layer{l}
				}
				add(s)
				continue
			}
			if !an.inModule(g) {
				continue
			}
			// Calls of the wrapper's own func parameter are handled at the wrapper's call sites.
			if wr := an.wrapperRegion(fn); wr != nil && site.Common().Value == wr.Wrapper {
				continue
			}
			note := ""
			if n := len(sites[site]); how[site] != "" || n > 1 {
				h := how[site]
				if h == "" {
					h = "interface/func value"
				}
				note = fmt.Sprintf("via %s: %d candidates at %s", h, n, an.pos(site.Pos()))
			}
			for _, s := range an.summarize(g, depth+1) {
				s.path = append([]string{fnName(fn)}, s.path...)
				if note != "" {
					s.approx = append([]string{note}, s.approx...)
				}
				add(s)
			}
		}
	}
	an.memo[fn], an.memoDepth[fn] = out, depth
	return out
}

// wrapperCall handles a call to a retry wrapper: the wrapper's loop becomes a
// layer (bound resolved with this call's arguments) around whatever the
// concrete function argument reaches.
func (an *Analyzer) wrapperCall(caller *ssa.Function, site ssa.CallInstruction, w *ssa.Function, wr *Region, depth int) ([]summary, bool) {
	c := site.Common()
	idx := -1
	for i, p := range w.Params {
		if p == wr.Wrapper {
			idx = i
		}
	}
	if idx < 0 || idx >= len(c.Args) {
		return nil, false
	}
	var targets []*ssa.Function
	note := ""
	if f := funcOf(c.Args[idx]); f != nil {
		targets = []*ssa.Function{f}
	} else if q, ok := c.Args[idx].(*ssa.Parameter); ok {
		// The func is passed down from further up (doOp(op) → RetryDo(op)).
		// Dropping the wrapper here would under-count, so trace it.
		targets = an.paramFuncs(q, 0, map[*ssa.Parameter]bool{})
		if len(targets) > 0 {
			note = fmt.Sprintf("via callback traced through call sites: %d candidates at %s", len(targets), an.pos(site.Pos()))
		}
	}
	if len(targets) == 0 {
		return nil, false
	}
	bind := map[*ssa.Parameter]ssa.Value{}
	for i, p := range w.Params {
		if i < len(c.Args) {
			bind[p] = c.Args[i]
		}
	}
	layer, notes := an.layerFor(wr, wr.Tested, bind, an.pos(site.Pos()))
	layer.Func = fnName(w)
	layer.Loop = an.pos(loopPos(wr.Loop))
	var out []summary
	for _, target := range targets {
		for _, s := range an.summarize(target, depth+1) {
			s.path = append([]string{fnName(caller), fnName(w) + " (retry wrapper)"}, s.path...)
			s.layers = append([]model.Layer{layer}, s.layers...)
			if note != "" {
				s.approx = append([]string{note}, s.approx...)
			}
			if len(notes) > 0 {
				s.approx = append(append([]string(nil), notes...), s.approx...)
			}
			out = append(out, s)
		}
	}
	return out, true
}

// funcOf returns the function behind a func value: a named function, a
// closure, or a bound method.
func funcOf(v ssa.Value) *ssa.Function {
	switch x := v.(type) {
	case *ssa.Function:
		return x
	case *ssa.MakeClosure:
		if f, ok := x.Fn.(*ssa.Function); ok {
			return f
		}
	case *ssa.ChangeType:
		return funcOf(x.X)
	}
	return nil
}

func prefix(outer []model.Layer, s summary) summary {
	if len(outer) == 0 {
		return s
	}
	ls := make([]model.Layer, 0, len(outer)+len(s.layers))
	ls = append(ls, outer...)
	ls = append(ls, s.layers...)
	s.layers = ls
	return s
}

// Finding plus the raw host, before mesh layers are added.
type CodeFinding struct {
	model.Finding
	HostOK bool
}

// Findings returns one finding per (outermost code retry layer, outbound call).
func (an *Analyzer) Findings() []*CodeFinding {
	var fns []*ssa.Function
	for fn := range an.regions {
		fns = append(fns, fn)
	}
	// Callers of wrappers are anchors too, and so is any module function
	// that reaches an outbound call through a layer it owns.
	for fn := range an.cg.Nodes {
		if fn != nil && an.inModule(fn) {
			fns = append(fns, fn)
		}
	}
	sortFuncs(fns)
	uniq := map[*ssa.Function]bool{}
	var all []*CodeFinding
	for _, fn := range fns {
		if uniq[fn] {
			continue
		}
		uniq[fn] = true
		ss := an.summarize(fn, 0)
		for _, s := range ss {
			anchor := s.at
			if len(s.layers) == 0 || s.layers[0].Kind == model.LayerLibrary {
				// No code retry layer: anchor at the outbound call itself, and
				// only in the function that makes it. Mesh routes or a retrying
				// library can still stack on it; the CLI hides it unless -all
				// or it ends up with two retrying layers.
				if len(s.path) != 1 {
					continue
				}
			} else {
				// Only anchor at the function that owns the outermost layer.
				first := s.layers[0]
				if !strings.HasPrefix(s.path[0], fnName(fn)) || !an.ownsLayer(fn, first) {
					continue
				}
				anchor = first.Where
			}
			f := &CodeFinding{HostOK: s.hostOK}
			f.Anchor = anchor
			f.Outbound = s.outbound
			f.OutboundAt = s.at
			f.Host = s.host
			f.Layers = append([]model.Layer(nil), s.layers...)
			f.Path = s.path
			f.Assume = append(f.Assume, s.approx...)
			all = append(all, f)
		}
	}
	return dedupe(all)
}

func (an *Analyzer) ownsLayer(fn *ssa.Function, l model.Layer) bool {
	if l.Kind == model.LayerCodeLoop {
		return l.Func == fnName(fn)
	}
	// wrapper layer: anchored at a call site inside fn
	for _, b := range fn.Blocks {
		for _, in := range b.Instrs {
			if in.Pos().IsValid() && an.pos(in.Pos()) == l.Where {
				return true
			}
		}
	}
	return false
}

// dedupe drops findings that are identical (same anchor, layers and outbound).
func dedupe(fs []*CodeFinding) []*CodeFinding {
	seen := map[string]bool{}
	var out []*CodeFinding
	for _, f := range fs {
		k := f.Anchor + "|" + f.OutboundAt
		for _, l := range f.Layers {
			k += "|" + l.Where + l.Attempts.String()
		}
		if !seen[k] {
			seen[k] = true
			out = append(out, f)
		}
	}
	return out
}

// Regions exposes the detected regions (for tests and --debug).
func (an *Analyzer) Regions() map[*ssa.Function][]*Region { return an.regions }

// Truncated lists the functions with more than maxSummaries ways to reach an
// outbound call; the rest were dropped. Call after Findings.
func (an *Analyzer) Truncated() []string {
	var out []string
	for _, fn := range sortedFuncs(an.truncated) {
		out = append(out, fnName(fn))
	}
	return out
}

// Pos formats a position relative to the scanned dir.
func (an *Analyzer) Pos(p token.Pos) string { return an.pos(p) }

// LoopPos is the display position of a region.
func LoopPos(r *Region) token.Pos { return loopPos(r.Loop) }

// RegionAttempts is exported for tests.
func (an *Analyzer) RegionAttempts(r *Region) model.Attempts { return an.regionAttempts(r, nil) }

// paramFuncs returns the functions that reach a func-typed parameter through
// static call sites, following pass-through parameters.
func (an *Analyzer) paramFuncs(p *ssa.Parameter, depth int, seen map[*ssa.Parameter]bool) []*ssa.Function {
	if depth > 6 || seen[p] {
		return nil
	}
	seen[p] = true
	fn := p.Parent()
	idx := -1
	for i, q := range fn.Params {
		if q == p {
			idx = i
		}
	}
	node := an.cha.Nodes[fn]
	if node == nil || idx < 0 {
		return nil
	}
	var out []*ssa.Function
	uniq := map[*ssa.Function]bool{}
	for _, e := range node.In {
		c := e.Site.Common()
		if c.StaticCallee() != fn || idx >= len(c.Args) {
			continue
		}
		var got []*ssa.Function
		if f := funcOf(c.Args[idx]); f != nil {
			got = []*ssa.Function{f}
		} else if q, ok := c.Args[idx].(*ssa.Parameter); ok {
			got = an.paramFuncs(q, depth+1, seen)
		}
		for _, f := range got {
			if !uniq[f] {
				uniq[f] = true
				out = append(out, f)
			}
		}
	}
	sortFuncs(out)
	return out
}

// sortedFuncs returns the functions of a set in a stable order.
func sortedFuncs(m map[*ssa.Function]bool) []*ssa.Function {
	out := make([]*ssa.Function, 0, len(m))
	for f := range m {
		out = append(out, f)
	}
	sortFuncs(out)
	return out
}

// sortFuncs orders functions by position, then by full name. Synthetic
// functions share position 0, so the name decides.
func sortFuncs(fs []*ssa.Function) {
	sort.SliceStable(fs, func(i, j int) bool {
		if fs[i].Pos() != fs[j].Pos() {
			return fs[i].Pos() < fs[j].Pos()
		}
		return fs[i].String() < fs[j].String()
	})
}

func pathLess(a, b []string) bool {
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}
