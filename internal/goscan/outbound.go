package goscan

import (
	"go/constant"
	"go/token"
	"net/url"
	"strings"

	"golang.org/x/tools/go/ssa"

	"github.com/thejusdutt/retrystack/internal/model"
)

// outboundLabel reports whether fn is a call that leaves the process.
func outboundLabel(fn *ssa.Function) (string, bool) {
	if fn == nil || fn.Pkg == nil {
		return "", false
	}
	pkg := fn.Pkg.Pkg.Path()
	name := fn.Name()
	recv := ""
	if r := fn.Signature.Recv(); r != nil {
		recv = strings.TrimPrefix(r.Type().String(), "*")
		if i := strings.LastIndex(recv, "."); i >= 0 {
			recv = recv[i+1:]
		}
	}
	switch pkg {
	case "net/http":
		if recv == "Client" && (name == "Do" || name == "Get" || name == "Post" || name == "PostForm" || name == "Head") {
			return "net/http (*Client)." + name, true
		}
		if recv == "" && (name == "Get" || name == "Post" || name == "PostForm" || name == "Head") {
			return "net/http." + name, true
		}
	case "github.com/hashicorp/go-retryablehttp":
		if recv == "Client" && (name == "Do" || name == "Get" || name == "Post" || name == "PostForm" || name == "Head") {
			return "go-retryablehttp (*Client)." + name, true
		}
		if recv == "" && (name == "Get" || name == "Post" || name == "PostForm" || name == "Head") {
			return "go-retryablehttp." + name, true
		}
	case "google.golang.org/grpc":
		if recv == "ClientConn" && (name == "Invoke" || name == "NewStream") {
			return "grpc (*ClientConn)." + name, true
		}
	}
	if strings.HasPrefix(pkg, "github.com/aws/aws-sdk-go-v2/service/") && recv == "Client" && fn.Signature.Params().Len() >= 2 {
		if t := fn.Signature.Params().At(0).Type(); isContext(t) {
			svc := strings.TrimPrefix(pkg, "github.com/aws/aws-sdk-go-v2/service/")
			return "aws-sdk-go-v2 " + svc + "." + name, true
		}
	}
	return "", false
}

// libraryLayer is the retry layer a library adds at an outbound call.
func (an *Analyzer) libraryLayer(site ssa.CallInstruction, fn *ssa.Function, at string) (model.Layer, bool) {
	label, _ := outboundLabel(fn)
	switch {
	case strings.HasPrefix(label, "go-retryablehttp"):
		// Attempts = RetryMax + 1. NewClient sets RetryMax = defaultRetryMax (4),
		// RetryWaitMin 1s, RetryWaitMax 30s (client.go, checked 2026-09-24).
		a := an.retryablehttpAttempts(site, fn)
		return model.Layer{Kind: model.LayerLibrary, Attempts: a, Backoff: true, Jitter: false,
			Source: "library-default unless set", Where: at, Func: "go-retryablehttp"}, true
	case strings.HasPrefix(label, "aws-sdk-go-v2"):
		// Standard retryer: 3 attempts unless RetryMaxAttempts is set.
		a := an.awsAttempts()
		return model.Layer{Kind: model.LayerLibrary, Attempts: a, Backoff: true, Jitter: true,
			Source: "library-default unless set", Where: at, Func: "aws-sdk-go-v2 standard retryer"}, true
	}
	return model.Layer{}, false
}

func (an *Analyzer) retryablehttpAttempts(site ssa.CallInstruction, fn *ssa.Function) model.Attempts {
	// Follow the receiver to where the client was built and configured.
	if fn.Signature.Recv() != nil && len(site.Common().Args) > 0 {
		if v, ok := an.clientField(site.Common().Args[0], "RetryMax", 0); ok {
			return v.toAttempts(func(b int64) int64 { return b + 1 })
		}
	}
	st := an.structByName("github.com/hashicorp/go-retryablehttp.Client")
	idx := fieldIndex(st, "RetryMax")
	if st == nil || idx < 0 {
		return model.N(5)
	}
	v := an.newResolver().globalField(st, idx)
	if len(v.consts) == 0 && !v.unknown {
		v = exact(4)
	}
	return v.toAttempts(func(b int64) int64 { return b + 1 })
}

func (an *Analyzer) awsAttempts() model.Attempts {
	best := model.N(3)
	for _, name := range []string{"github.com/aws/aws-sdk-go-v2/aws.Config"} {
		st := an.structByName(name)
		idx := fieldIndex(st, "RetryMaxAttempts")
		if st == nil || idx < 0 {
			continue
		}
		v := an.newResolver().globalField(st, idx)
		delete(v.consts, 0) // 0 means "use the default"
		if len(v.consts) > 0 || v.unknown && len(an.fieldStores[fieldKey(st, idx)]) > 0 {
			best = model.MaxOf(best, v.toAttempts(func(b int64) int64 { return b }))
		}
	}
	return best
}

// hostOf tries to find a constant URL for the request made at an outbound call.
func (an *Analyzer) hostOf(site ssa.CallInstruction, callee *ssa.Function) (string, bool) {
	c := site.Common()
	args := c.Args
	name := callee.Name()
	var urlV ssa.Value
	switch {
	case name == "Do" && len(args) >= 2:
		urlV = requestURL(args[1])
	case (name == "Get" || name == "Post" || name == "Head" || name == "PostForm") && len(args) >= 1:
		urlV = args[0]
		if callee.Signature.Recv() != nil && len(args) >= 2 {
			urlV = args[1]
		}
	}
	if urlV == nil {
		return "", false
	}
	s, ok := an.constString(urlV, 0)
	if !ok {
		return "", false
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return s, true
	}
	return u.Scheme + "://" + u.Host, true
}

// requestURL finds the URL argument of the http.NewRequest* call that built req.
func requestURL(req ssa.Value) ssa.Value {
	for i := 0; i < 4; i++ {
		switch x := req.(type) {
		case *ssa.Extract:
			req = x.Tuple
			continue
		case *ssa.Call:
			fn := x.Call.StaticCallee()
			if fn == nil || fn.Pkg == nil {
				return nil
			}
			switch fn.Name() {
			case "NewRequest":
				return x.Call.Args[1]
			case "NewRequestWithContext":
				return x.Call.Args[2]
			}
			return nil
		}
		return nil
	}
	return nil
}

func (an *Analyzer) constString(v ssa.Value, depth int) (string, bool) {
	if depth > 6 {
		return "", false
	}
	switch x := v.(type) {
	case *ssa.Parameter:
		// every static caller must pass the same constant
		fn := x.Parent()
		idx := -1
		for i, p := range fn.Params {
			if p == x {
				idx = i
			}
		}
		node := an.cha.Nodes[fn]
		if node == nil || idx < 0 {
			return "", false
		}
		out, n := "", 0
		for _, e := range node.In {
			c := e.Site.Common()
			if c.StaticCallee() != fn || idx >= len(c.Args) {
				return "", false
			}
			s, ok := an.constString(c.Args[idx], depth+1)
			if !ok || (n > 0 && s != out) {
				return "", false
			}
			out, n = s, n+1
		}
		return out, n > 0
	case *ssa.Const:
		if x.Value != nil && x.Value.Kind() == constant.String {
			return constant.StringVal(x.Value), true
		}
	case *ssa.BinOp:
		if x.Op == token.ADD {
			a, ok1 := an.constString(x.X, depth+1)
			b, ok2 := an.constString(x.Y, depth+1)
			if ok1 && ok2 {
				return a + b, true
			}
		}
	case *ssa.Phi:
		// all edges must agree
		var out string
		for i, e := range x.Edges {
			s, ok := an.constString(e, depth+1)
			if !ok || (i > 0 && s != out) {
				return "", false
			}
			out = s
		}
		return out, len(x.Edges) > 0
	}
	return "", false
}

// clientField resolves a field of a library client object by following the
// receiver back to its construction: a package var set in init, a constructor
// that returns it, and stores to the field on that same object. It gives up
// (ok=false) on anything else, and the caller falls back to every store.
func (an *Analyzer) clientField(v ssa.Value, field string, depth int) (ival, bool) {
	if depth > 6 {
		return ival{}, false
	}
	switch x := v.(type) {
	case *ssa.UnOp:
		if g, ok := x.X.(*ssa.Global); ok && x.Op == token.MUL {
			vals := an.globalStores[g]
			if len(vals) != 1 {
				return ival{}, false
			}
			return an.clientField(vals[0], field, depth+1)
		}
	case *ssa.Call:
		callee := x.Call.StaticCallee()
		if callee == nil {
			return ival{}, false
		}
		if callee.Pkg != nil && callee.Pkg.Pkg.Path() == "github.com/hashicorp/go-retryablehttp" && callee.Name() == "NewClient" {
			// stores on this exact object in the calling function
			if v, ok := an.storesOn(x, field); ok {
				return v, true
			}
			return exact(4), true // defaultRetryMax
		}
		if !an.inModule(callee) {
			return ival{}, false
		}
		out := ival{consts: map[int64]bool{}}
		n := 0
		for _, b := range callee.Blocks {
			ret, ok := b.Instrs[len(b.Instrs)-1].(*ssa.Return)
			if !ok || len(ret.Results) == 0 {
				continue
			}
			r, ok := an.clientField(ret.Results[0], field, depth+1)
			if !ok {
				return ival{}, false
			}
			out = out.merge(r)
			n++
		}
		return out, n > 0
	}
	return ival{}, false
}

// storesOn collects stores to obj.field made directly on obj.
func (an *Analyzer) storesOn(obj ssa.Value, field string) (ival, bool) {
	out := ival{consts: map[int64]bool{}}
	found := false
	for _, ref := range *obj.Referrers() {
		fa, ok := ref.(*ssa.FieldAddr)
		if !ok {
			continue
		}
		st := structOf(fa.X.Type())
		if st == nil || st.Field(fa.Field).Name() != field {
			continue
		}
		for _, rr := range *fa.Referrers() {
			if s, ok := rr.(*ssa.Store); ok && s.Addr == fa {
				out = out.merge(an.newResolver().intOf(s.Val, nil))
				found = true
			}
		}
	}
	return out, found
}
