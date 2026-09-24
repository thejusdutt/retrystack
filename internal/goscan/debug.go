package goscan

import (
	"fmt"
	"io"
	"strings"
)

// DebugFunc prints the summaries of functions whose name contains sub.
func (an *Analyzer) DebugFunc(w io.Writer, sub string) {
	for fn := range an.cg.Nodes {
		if fn == nil || !strings.Contains(fn.String(), sub) {
			continue
		}
		ss := an.summarize(fn, 0)
		fmt.Fprintf(w, "== %s: %d summaries, wrapper=%v\n", fn, len(ss), an.wrapperRegion(fn) != nil)
		for _, s := range ss {
			var ls []string
			for _, l := range s.layers {
				ls = append(ls, string(l.Kind)+"x"+l.Attempts.String()+"@"+l.Where)
			}
			fmt.Fprintf(w, "   %s -> %s at %s path=%v\n", strings.Join(ls, " | "), s.outbound, s.at, s.path)
		}
	}
}
