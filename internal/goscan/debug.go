package goscan

import (
	"fmt"
	"io"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// DebugFunc prints call instructions, call-graph edges and summaries of the
// functions whose name contains sub.
func (an *Analyzer) DebugFunc(w io.Writer, sub string) {
	for fn := range an.cha.Nodes {
		if fn == nil || !strings.Contains(fn.String(), sub) {
			continue
		}
		ss := an.summarize(fn, 0)
		fmt.Fprintf(w, "== %s: %d summaries, wrapper=%v, regions=%d\n", fn, len(ss), an.wrapperRegion(fn) != nil, len(an.regions[fn]))
		for _, b := range fn.Blocks {
			for _, in := range b.Instrs {
				if c, ok := in.(ssa.CallInstruction); ok {
					fmt.Fprintf(w, "   call %T invoke=%v static=%v value=%T %s\n", in, c.Common().IsInvoke(), c.Common().StaticCallee() != nil, c.Common().Value, c.Common())
				}
			}
		}
		for name, g := range map[string]map[*ssa.Function]int{"vta": nil, "cha": nil} {
			_ = g
			graph := an.cg
			if name == "cha" {
				graph = an.cha
			}
			if node := graph.Nodes[fn]; node != nil {
				fmt.Fprintf(w, "   %s: %d out, %d in\n", name, len(node.Out), len(node.In))
				for i, e := range node.Out {
					if i >= 12 {
						break
					}
					fmt.Fprintf(w, "     %s -> %s\n", e.Site.Common(), e.Callee.Func)
				}
			} else {
				fmt.Fprintf(w, "   %s: no node\n", name)
			}
		}
		for _, s := range ss {
			var ls []string
			for _, l := range s.layers {
				ls = append(ls, string(l.Kind)+"x"+l.Attempts.String()+"@"+l.Where)
			}
			fmt.Fprintf(w, "   %s -> %s at %s path=%v\n", strings.Join(ls, " | "), s.outbound, s.at, s.path)
		}
	}
}
