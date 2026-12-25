package goscan

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thejusdutt/retrystack/internal/model"
)

var (
	fixOnce sync.Once
	fixAn   *Analyzer
	fixErr  error
)

func fixture(t *testing.T) *Analyzer {
	t.Helper()
	fixOnce.Do(func() { fixAn, fixErr = Load(Options{Dir: "testdata/fix"}) })
	if fixErr != nil {
		t.Fatal(fixErr)
	}
	if len(fixAn.LoadErrors) > 0 {
		t.Fatalf("load errors: %v", fixAn.LoadErrors)
	}
	return fixAn
}

// regionsOf returns the retry regions of the named function.
func regionsOf(an *Analyzer, name string) []*Region {
	var out []*Region
	for fn, rs := range an.regions {
		n := fn.Name()
		if fn.Signature.Recv() != nil {
			n = fn.Name()
		}
		if n == name {
			out = append(out, rs...)
		}
	}
	return out
}

func TestBounds(t *testing.T) {
	an := fixture(t)
	cases := map[string]string{
		"Retry3Lt":           "3",
		"Retry4Le":           "4",
		"RetryAfterCall3":    "3",
		"FieldBound3":        "3",
		"TimeBounded2s":      "time-bounded(2s)",
		"ReconnectUnbounded": "unbounded",
		"FailoverCapped3":    "3",
	}
	for name, want := range cases {
		rs := regionsOf(an, name)
		if len(rs) != 1 {
			t.Errorf("%s: want 1 region, got %d", name, len(rs))
			continue
		}
		if got := an.RegionAttempts(rs[0]).String(); got != want {
			t.Errorf("%s: attempts %q, want %q", name, got, want)
		}
	}
}

func TestFailoverGuardedExit(t *testing.T) {
	an := fixture(t)
	rs := regionsOf(an, "FailoverLenAddrs")
	if len(rs) != 1 || !rs[0].Failover {
		t.Fatalf("want 1 failover region, got %d", len(rs))
	}
	a := an.RegionAttempts(rs[0])
	if a.Kind != model.Unknown || !strings.HasPrefix(a.Ref, "len(") {
		t.Errorf("FailoverLenAddrs: %s, want unknown len(addrs)", a)
	}
}

func TestNotRetries(t *testing.T) {
	an := fixture(t)
	for _, name := range []string{"PaginationNotRetry", "PerItemNotRetry", "PollIgnoresErrKnownMiss"} {
		if rs := regionsOf(an, name); len(rs) != 0 {
			t.Errorf("%s: want no retry region, got %d", name, len(rs))
		}
	}
}

func TestNestedLoopsInOneFunction(t *testing.T) {
	an := fixture(t)
	rs := regionsOf(an, "Nested2x3")
	if len(rs) != 2 {
		t.Fatalf("want 2 regions (outer 2, inner 3), got %d", len(rs))
	}
	f := findingAt(t, an, "Nested2x3", "fix.go")
	f.Compute()
	if f.TotalN != 6 {
		t.Errorf("Nested2x3: product %d, want 6 (%s)", f.TotalN, f.Total)
	}
}

func TestWrapperAnchoredAtCallSite(t *testing.T) {
	an := fixture(t)
	f := findingAt(t, an, "WrapperCall4x2", "")
	f.Compute()
	if f.TotalN != 8 {
		t.Errorf("WrapperCall4x2: product %d, want 8 (%s)", f.TotalN, f.Total)
	}
	if f.Layers[0].Kind != model.LayerCodeWrapper || f.Layers[0].Func != "fix.retryDo" {
		t.Errorf("outer layer: %+v", f.Layers[0])
	}
	f = findingAt(t, an, "WrapperCfg5", "")
	f.Compute()
	if f.TotalN != 5 {
		t.Errorf("WrapperCfg5: product %d, want 5 (%s)", f.TotalN, f.Total)
	}
}

func TestConfigTaggedBoundIsUnresolved(t *testing.T) {
	an := fixture(t)
	rs := regionsOf(an, "ConfigBound")
	if len(rs) != 1 {
		t.Fatalf("want 1 region, got %d", len(rs))
	}
	a := an.RegionAttempts(rs[0])
	if a.Kind != model.Unknown || a.ConfigKey != "max_retries" || a.N != 2 {
		t.Errorf("ConfigBound: %+v (%s)", a, a)
	}
	r := a.Resolve(map[string]int{"max_retries": 7})
	if r.Kind != model.Exact || r.N != 7 {
		t.Errorf("resolve: %+v", r)
	}
}

func TestContextAndBackoffTraits(t *testing.T) {
	an := fixture(t)
	r := regionsOf(an, "IgnoresCtx")[0]
	if !r.Backoff || r.ObservesCtx {
		t.Errorf("IgnoresCtx: backoff=%v observesCtx=%v", r.Backoff, r.ObservesCtx)
	}
	r = regionsOf(an, "TimeBounded2s")[0]
	if !r.ObservesCtx || r.Deadline != 2*time.Second {
		t.Errorf("TimeBounded2s: observesCtx=%v deadline=%v", r.ObservesCtx, r.Deadline)
	}
}

func TestGoAndPreLoopCallsNotStacked(t *testing.T) {
	an := fixture(t)
	for _, f := range an.Findings() {
		if len(f.Layers) == 0 {
			continue // a plain outbound call with no retry layer is fine
		}
		if strings.HasPrefix(f.Path[0], "fix.GoStmtNotFollowed") {
			t.Errorf("GoStmtNotFollowed produced a finding through a go statement: %v", f.Path)
		}
		if strings.HasPrefix(f.Path[0], "fix.BeforeLoopNotCounted") {
			t.Errorf("BeforeLoopNotCounted stacked a call made before the loop: %v", f.Path)
		}
	}
}

func TestHostResolved(t *testing.T) {
	an := fixture(t)
	for _, f := range an.Findings() {
		if strings.HasPrefix(f.Path[0], "fix.Retry3Lt") {
			if !f.HostOK || f.Host != "http://svc:8080" {
				t.Errorf("host: %q ok=%v", f.Host, f.HostOK)
			}
			return
		}
	}
	t.Fatal("no Retry3Lt finding")
}

func TestDeterministic(t *testing.T) {
	a, err := Load(Options{Dir: "testdata/fix"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := Load(Options{Dir: "testdata/fix"})
	if err != nil {
		t.Fatal(err)
	}
	sig := func(an *Analyzer) string {
		var parts []string
		for _, f := range an.Findings() {
			f.Compute()
			parts = append(parts, f.Anchor+" "+f.Total+" "+f.OutboundAt)
		}
		return strings.Join(parts, "\n")
	}
	if sa, sb := sig(a), sig(b); sa != sb {
		t.Errorf("two runs differ:\n%s\n---\n%s", sa, sb)
	}
}

// findingAt returns the first finding whose path starts in fn.
func findingAt(t *testing.T, an *Analyzer, fn, _ string) *model.Finding {
	t.Helper()
	for _, f := range an.Findings() {
		if len(f.Path) > 0 && strings.HasPrefix(f.Path[0], "fix."+fn) {
			ff := f.Finding
			return &ff
		}
	}
	t.Fatalf("no finding anchored in %s", fn)
	return nil
}

func TestRound4Fixes(t *testing.T) {
	an := fixture(t)
	if rs := regionsOf(an, "SelectWorkerNotRetry"); len(rs) != 0 {
		t.Errorf("SelectWorkerNotRetry: select receive should vary; got %d regions", len(rs))
	}
	for _, f := range an.Findings() {
		if strings.HasPrefix(f.Path[0], "fix.CallAfterTestedNotRetried") && len(f.Layers) > 0 {
			t.Errorf("CallAfterTestedNotRetried: Post got a layer from the loop: %+v", f.Layers)
		}
	}
	f := findingAt(t, an, "doOp", "")
	f.Compute()
	if f.TotalN != 3 || len(f.Layers) != 1 || f.Layers[0].Kind != model.LayerCodeWrapper {
		t.Errorf("WrapperThroughParam3: %s, layers %+v", f.Total, f.Layers)
	}
	f = findingAt(t, an, "TwoChecksBothRetried", "")
	f.Compute()
	if f.TotalN != 4 {
		t.Errorf("TwoChecksBothRetried: %s, want 4", f.Total)
	}
}

func TestCountDownLoops(t *testing.T) {
	an := fixture(t)
	for name, want := range map[string]string{"CountDownConst3": "3", "countDown": "6", "CountDownTwoStarts5": "5"} {
		rs := regionsOf(an, name)
		if len(rs) != 1 {
			t.Errorf("%s: want 1 region, got %d", name, len(rs))
			continue
		}
		if got := an.RegionAttempts(rs[0]).String(); got != want {
			t.Errorf("%s: attempts %q, want %q", name, got, want)
		}
	}
}

// A value given for a config key goes through the loop's arithmetic, and so do
// the defaults seen in code (max_retries is set to 2 in applyDefaults).
func TestConfigValueBecomesCount(t *testing.T) {
	an := fixture(t)
	for name, want := range map[string]struct{ seen, with7 int }{
		"ConfigBound":     {2, 7},
		"ConfigInclusive": {3, 8},
		"ConfigPlusOne":   {3, 8},
		"CountDownConfig": {3, 8},
	} {
		rs := regionsOf(an, name)
		if len(rs) != 1 {
			t.Errorf("%s: want 1 region, got %d", name, len(rs))
			continue
		}
		a := an.RegionAttempts(rs[0])
		if a.Kind != model.Unknown || a.ConfigKey != "max_retries" || a.N != want.seen {
			t.Errorf("%s: %s with N=%d, want unknown max_retries with N=%d", name, a, a.N, want.seen)
		}
		for _, key := range []string{a.ConfigKey, a.Ref} {
			if r := a.Resolve(map[string]int{key: 7}); r.Kind != model.Exact || r.N != want.with7 {
				t.Errorf("%s: %s=7 gives %s, want %d", name, key, r, want.with7)
			}
		}
	}
}

func TestSelectBackoffNeedsTimer(t *testing.T) {
	an := fixture(t)
	for name, want := range map[string]struct{ backoff, ctx bool }{
		"SelectNoTimer":        {false, true},
		"SelectTickerBackoff":  {true, true},
		"ReceiveTickerBackoff": {true, false},
		"TimeBounded2s":        {true, true},
	} {
		r := regionsOf(an, name)[0]
		if r.Backoff != want.backoff || r.ObservesCtx != want.ctx {
			t.Errorf("%s: backoff=%v observesCtx=%v, want %v %v", name, r.Backoff, r.ObservesCtx, want.backoff, want.ctx)
		}
	}
}

func TestFirstAttemptBeforeLoop(t *testing.T) {
	an := fixture(t)
	for name, want := range map[string]struct {
		count string
		note  bool
	}{
		"FirstThenFailover1PlusLen": {"?(len(mirrors)+1)", true},
		"FirstThenRetry4":           {"4", true},
		"FirstInOuterLoop":          {"4", true},
		"WrapperFirst3":             {"3", true},
		"SetupBeforeLoop3":          {"3", false},
		"IgnoredBeforeLoop3":        {"3", false},
		"OtherCallBeforeLoop3":      {"3", false},
	} {
		var got []*CodeFinding
		for _, f := range an.Findings() {
			if strings.HasPrefix(f.Path[0], "fix."+name) && len(f.Layers) > 0 {
				got = append(got, f)
			}
		}
		if len(got) != 1 || len(got[0].Layers) != 1 {
			t.Errorf("%s: want one single-layer finding, got %d", name, len(got))
			continue
		}
		if s := got[0].Layers[0].Attempts.String(); s != want.count {
			t.Errorf("%s: %s, want %s", name, s, want.count)
		}
		if note := strings.Contains(strings.Join(got[0].Assume, "\n"), "before the loop"); note != want.note {
			t.Errorf("%s: note=%v, want %v (%v)", name, note, want.note, got[0].Assume)
		}
	}
}

// -value 'len(mirrors)=4' still works, and gives 1 + 4.
func TestFirstAttemptWithValue(t *testing.T) {
	an := fixture(t)
	f := findingWithLayer(t, an, "FirstThenFailover1PlusLen")
	if r := f.Layers[0].Attempts.Resolve(map[string]int{"len(mirrors)": 4}); r.Kind != model.Exact || r.N != 5 {
		t.Errorf("len(mirrors)=4 gives %s, want 5", r)
	}
	f.Compute()
	if want := "unknown, depends on (len(mirrors)+1)"; f.Total != want {
		t.Errorf("total %q, want %q", f.Total, want)
	}
}

func findingWithLayer(t *testing.T, an *Analyzer, fn string) *model.Finding {
	t.Helper()
	for _, f := range an.Findings() {
		if strings.HasPrefix(f.Path[0], "fix."+fn) && len(f.Layers) > 0 {
			return &f.Finding
		}
	}
	t.Fatalf("no layered finding in %s", fn)
	return nil
}
