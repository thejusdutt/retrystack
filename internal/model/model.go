// Package model holds the attempt arithmetic and the report types.
package model

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// Kind of an attempt count.
type Kind int

const (
	Exact       Kind = iota // a known number of attempts
	Unbounded               // no bound found
	TimeBounded             // bounded only by a deadline
	Unknown                 // depends on a value we could not resolve
)

// Attempts is how many times one layer sends a request, including the first try.
type Attempts struct {
	Kind       Kind
	N          int           // Exact, or the largest known candidate for Unknown
	Deadline   time.Duration // TimeBounded
	Ref        string        // Unknown: what it depends on, e.g. "tools.MediaProviderEntry.MaxRetries"
	ConfigKey  string        // Unknown: struct tag key when the field is loaded from config, e.g. "max_retries"
	Candidates []int         // Unknown: constants we did see stored
	Note       string        // e.g. "conditional-on-context"
	// Unknown: turn a value given for ConfigKey or Ref into an attempt count.
	// `i <= cfg.MaxRetries` sends MaxRetries+1 requests, so the value itself is
	// not the count. nil means it is.
	FromKey, FromRef func(int) int
	Extra            int // Unknown: attempts added by Add, shown as "ref+1"
}

func One() Attempts               { return Attempts{Kind: Exact, N: 1} }
func N(n int) Attempts            { return Attempts{Kind: Exact, N: n} }
func Unb() Attempts               { return Attempts{Kind: Unbounded} }
func TB(d time.Duration) Attempts { return Attempts{Kind: TimeBounded, Deadline: d} }

// Upper returns the number used for thresholds. Unknown counts as its largest
// known candidate (or 1), so the CI gate needs --fail-on-unresolved for those.
// ok is false for Unbounded and TimeBounded.
func (a Attempts) Upper() (n int, ok bool) {
	switch a.Kind {
	case Exact:
		return a.N, true
	case Unknown:
		if a.N > 0 {
			return a.N, true
		}
		return 1, true
	}
	return 0, false
}

// Add returns a with n more attempts, e.g. a first try made before the loop.
// Unbounded and TimeBounded stay as they are.
func (a Attempts) Add(n int) Attempts {
	switch {
	case n == 0:
		return a
	case a.Kind == Exact:
		a.N += n
	case a.Kind == Unknown:
		if a.N > 0 {
			a.N += n
		}
		cs := make([]int, len(a.Candidates))
		for i, c := range a.Candidates {
			cs[i] = c + n
		}
		a.Candidates = cs
		plus := func(f func(int) int) func(int) int {
			return func(v int) int {
				if f != nil {
					v = f(v)
				}
				return v + n
			}
		}
		a.FromKey, a.FromRef = plus(a.FromKey), plus(a.FromRef)
		a.Extra += n
	}
	return a
}

// refExpr is Ref with the attempts added by Add.
func (a Attempts) refExpr() string {
	if a.Extra == 0 {
		return a.Ref
	}
	return fmt.Sprintf("(%s+%d)", a.Ref, a.Extra)
}

// Resolve replaces an Unknown with the count for a value given with -value,
// looked up by config key first and then by Ref.
func (a Attempts) Resolve(values map[string]int) Attempts {
	if a.Kind != Unknown {
		return a
	}
	for _, k := range []struct {
		name  string
		count func(int) int
	}{{a.ConfigKey, a.FromKey}, {a.Ref, a.FromRef}} {
		if k.name == "" {
			continue
		}
		if v, ok := values[k.name]; ok {
			if k.count != nil {
				v = k.count(v)
			}
			out := N(v)
			out.Note = a.Note
			return out
		}
	}
	return a
}

func (a Attempts) String() string {
	var s string
	switch a.Kind {
	case Exact:
		s = fmt.Sprint(a.N)
	case Unbounded:
		s = "unbounded"
	case TimeBounded:
		s = fmt.Sprintf("time-bounded(%s)", a.Deadline)
	case Unknown:
		var parts []string
		if a.ConfigKey != "" {
			parts = append(parts, "config "+a.ConfigKey)
		}
		if len(a.Candidates) > 0 {
			cs := make([]string, len(a.Candidates))
			for i, c := range a.Candidates {
				cs[i] = fmt.Sprint(c)
			}
			parts = append(parts, "seen "+strings.Join(cs, ","))
		}
		s = "?" + a.refExpr()
		if len(parts) > 0 {
			s += "(" + strings.Join(parts, "; ") + ")"
		}
	}
	if a.Note != "" {
		s += " [" + a.Note + "]"
	}
	return s
}

// Mul multiplies two layers. Unbounded or TimeBounded anywhere makes the
// product Unbounded. Unknown stays Unknown and carries the known part.
func Mul(a, b Attempts) Attempts {
	if a.Kind == Unbounded || a.Kind == TimeBounded || b.Kind == Unbounded || b.Kind == TimeBounded {
		return Unb()
	}
	na, _ := a.Upper()
	nb, _ := b.Upper()
	if a.Kind == Exact && b.Kind == Exact {
		return N(times(na, nb))
	}
	refs, keys := []string{}, []string{}
	for _, x := range []Attempts{a, b} {
		if x.Kind == Unknown {
			refs = append(refs, x.refExpr())
			if x.ConfigKey != "" {
				keys = append(keys, x.ConfigKey)
			}
		}
	}
	return Attempts{Kind: Unknown, N: times(na, nb), Ref: strings.Join(refs, "*"), ConfigKey: strings.Join(keys, ",")}
}

// times multiplies two counts and stops at the largest int. A product that
// wrapped around would look small and get past -max-attempts.
func times(a, b int) int {
	if a > 0 && b > math.MaxInt/a {
		return math.MaxInt
	}
	return a * b
}

// MaxOf picks the larger of two alternatives (e.g. two possible call targets).
func MaxOf(a, b Attempts) Attempts {
	rank := func(x Attempts) int {
		switch x.Kind {
		case Unbounded:
			return 3
		case TimeBounded:
			return 2
		}
		return 0
	}
	if rank(a) != rank(b) {
		if rank(a) > rank(b) {
			return a
		}
		return b
	}
	na, _ := a.Upper()
	nb, _ := b.Upper()
	if nb > na || (nb == na && b.Kind == Unknown && a.Kind == Exact) {
		return b
	}
	return a
}

// Failure classes a fault can fall into. Code layers retry on any of them.
type Class string

const (
	ClassConnect Class = "connect"   // connection refused / reset before response
	Class503     Class = "5xx-503"   // upstream answered 503
	Class5xx     Class = "5xx-other" // upstream answered another 5xx
	ClassTimeout Class = "timeout"   // upstream too slow
)

var AllClasses = []Class{ClassConnect, Class503, Class5xx, ClassTimeout}

// LayerKind says where a retry layer lives.
type LayerKind string

const (
	LayerCodeLoop    LayerKind = "code-loop"    // hand-rolled loop in a function
	LayerCodeWrapper LayerKind = "code-wrapper" // a retry helper called with a func argument
	LayerLibrary     LayerKind = "library"      // e.g. go-retryablehttp, aws-sdk-go-v2
	LayerMesh        LayerKind = "istio"        // caller sidecar, from a VirtualService or the mesh default
	LayerEnvoy       LayerKind = "envoy"        // envoy static route retry_policy
)

// Layer is one retrying component on the way from a caller to the wire.
type Layer struct {
	Kind     LayerKind `json:"kind"`
	Attempts Attempts  `json:"-"`
	Count    string    `json:"attempts"`
	// RetryOn nil means "any error" (code layers).
	RetryOn    map[Class]bool `json:"-"`
	RetryOnStr string         `json:"retry_on,omitempty"`
	PerTry     time.Duration  `json:"per_try_timeout,omitempty"`
	Timeout    time.Duration  `json:"timeout,omitempty"`
	Backoff    bool           `json:"backoff"`
	Jitter     bool           `json:"jitter"`
	IgnoresCtx bool           `json:"ignores_context,omitempty"`
	Source     string         `json:"source"`         // declared | library-default | mesh-default (assumed)
	Where      string         `json:"where"`          // file:line or config resource
	Loop       string         `json:"loop,omitempty"` // wrapper layer: where its retry loop is
	Func       string         `json:"func,omitempty"`
}

// Retries reports whether this layer retries the class.
func (l Layer) Retries(c Class) bool {
	if l.RetryOn == nil {
		return true
	}
	return l.RetryOn[c]
}

// Finding is one outermost retry region paired with one outbound call site.
type Finding struct {
	Anchor     string           `json:"anchor"`   // where the outermost layer is
	Outbound   string           `json:"outbound"` // the call that hits the network
	OutboundAt string           `json:"outbound_at"`
	Host       string           `json:"host,omitempty"`
	HostUnres  bool             `json:"host_unresolved,omitempty"`
	Layers     []Layer          `json:"layers"` // outermost first
	Product    map[Class]string `json:"attempts_by_class,omitempty"`
	Total      string           `json:"attempts"` // max over classes
	TotalN     int              `json:"attempts_n"`
	Bounded    bool             `json:"bounded"`
	Unresolved bool             `json:"unresolved,omitempty"`
	Path       []string         `json:"path"`
	Flags      []string         `json:"flags,omitempty"`
	Assume     []string         `json:"assumptions,omitempty"`
	product    map[Class]Attempts
}

// Compute fills Product/Total from Layers.
func (f *Finding) Compute() {
	f.product = map[Class]Attempts{}
	hasTyped := false
	for _, l := range f.Layers {
		if l.RetryOn != nil {
			hasTyped = true
		}
	}
	for _, c := range AllClasses {
		p := One()
		for _, l := range f.Layers {
			if l.Retries(c) {
				p = Mul(p, l.Attempts)
			}
		}
		f.product[c] = p
	}
	var top Attempts = One()
	for _, c := range AllClasses {
		top = MaxOf(top, f.product[c])
	}
	if hasTyped {
		f.Product = map[Class]string{}
		for c, p := range f.product {
			f.Product[c] = p.String()
		}
	}
	f.Total = top.String()
	if top.Kind == Unknown {
		dep := top.ConfigKey
		if dep == "" {
			dep = top.Ref
		}
		if top.N > 1 {
			f.Total = fmt.Sprintf("%d with seen defaults, depends on %s", top.N, dep)
		} else {
			f.Total = "unknown, depends on " + dep
		}
	}
	n, ok := top.Upper()
	f.TotalN, f.Bounded = n, ok
	f.Unresolved = top.Kind == Unknown || f.HostUnres
	for i := range f.Layers {
		f.Layers[i].Count = f.Layers[i].Attempts.String()
		if f.Layers[i].Attempts.Kind == Unknown {
			f.Unresolved = true
		}
	}
}

// ProductFor returns the computed product for one class.
func (f *Finding) ProductFor(c Class) Attempts { return f.product[c] }

// SortFindings orders by attempts (unbounded first), then anchor.
func SortFindings(fs []*Finding) {
	sort.SliceStable(fs, func(i, j int) bool {
		if fs[i].Bounded != fs[j].Bounded {
			return !fs[i].Bounded
		}
		if fs[i].TotalN != fs[j].TotalN {
			return fs[i].TotalN > fs[j].TotalN
		}
		if fs[i].Anchor != fs[j].Anchor {
			return fs[i].Anchor < fs[j].Anchor
		}
		return fs[i].OutboundAt < fs[j].OutboundAt
	})
}
