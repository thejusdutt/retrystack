package goscan

import (
	"go/token"
	"sort"

	"golang.org/x/tools/go/ssa"
)

// Loop is a natural loop: a header and every block that reaches a back edge
// into it without passing through the header.
type Loop struct {
	Header *ssa.BasicBlock
	Blocks map[*ssa.BasicBlock]bool
}

func (l *Loop) Has(b *ssa.BasicBlock) bool { return l.Blocks[b] }

// findLoops returns the natural loops of fn, outermost (largest) first.
// Loops sharing a header are merged, as usual.
func findLoops(fn *ssa.Function) []*Loop {
	byHeader := map[*ssa.BasicBlock]*Loop{}
	for _, b := range fn.Blocks {
		for _, s := range b.Succs {
			if !s.Dominates(b) {
				continue
			}
			l := byHeader[s]
			if l == nil {
				l = &Loop{Header: s, Blocks: map[*ssa.BasicBlock]bool{s: true}}
				byHeader[s] = l
			}
			// Walk predecessors back from the latch until the header.
			stack := []*ssa.BasicBlock{b}
			for len(stack) > 0 {
				x := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if l.Blocks[x] {
					continue
				}
				l.Blocks[x] = true
				stack = append(stack, x.Preds...)
			}
		}
	}
	out := make([]*Loop, 0, len(byHeader))
	for _, l := range byHeader {
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i].Blocks) != len(out[j].Blocks) {
			return len(out[i].Blocks) > len(out[j].Blocks)
		}
		return out[i].Header.Index < out[j].Header.Index
	})
	return out
}

// reachesHeader reports whether start can get back to the loop header while
// staying inside the loop, i.e. whether this path starts another iteration.
func reachesHeader(start *ssa.BasicBlock, l *Loop) bool {
	if start == l.Header {
		return true
	}
	if !l.Has(start) {
		return false
	}
	seen := map[*ssa.BasicBlock]bool{}
	stack := []*ssa.BasicBlock{start}
	for len(stack) > 0 {
		b := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[b] {
			continue
		}
		seen[b] = true
		for _, s := range b.Succs {
			if s == l.Header {
				return true
			}
			if l.Has(s) {
				stack = append(stack, s)
			}
		}
	}
	return false
}

// loopPos is a readable position for a loop: the first instruction with a
// position in the header, else in any loop block.
func loopPos(l *Loop) token.Pos {
	for _, in := range l.Header.Instrs {
		if _, phi := in.(*ssa.Phi); phi {
			continue // a phi carries the position of the variable, not the loop
		}
		if in.Pos().IsValid() {
			return in.Pos()
		}
	}
	best := token.NoPos
	for b := range l.Blocks {
		for _, in := range b.Instrs {
			if p := in.Pos(); p.IsValid() && (best == token.NoPos || p < best) {
				best = p
			}
		}
	}
	return best
}
