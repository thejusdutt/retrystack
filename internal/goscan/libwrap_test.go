package goscan

import (
	"strings"
	"testing"

	"github.com/thejusdutt/retrystack/internal/model"
)

// TestRetryLibraries checks retry-go and backoff calls against the real
// libraries (pinned in testdata/libs/go.mod).
func TestRetryLibraries(t *testing.T) {
	an, err := Load(Options{Dir: "testdata/libs"})
	if err != nil {
		t.Fatal(err)
	}
	if len(an.LoadErrors) > 0 {
		t.Fatalf("load errors: %v", an.LoadErrors)
	}
	type want struct {
		count      string
		lib        string
		ignoresCtx bool
		deflt      bool
	}
	cases := map[string]want{
		"RetryGoDefault10":      {"10", libRetryGo, true, true},
		"RetryGoAttempts3":      {"3", libRetryGo, true, false},
		"RetryGoUntilSucceeded": {"unbounded [Attempts(0): until the call succeeds]", libRetryGo, true, false},
		"RetryGoData4":          {"4", libRetryGo, false, false},
		"RetryGoOptsPassedOn":   {"?retry-go options", libRetryGo, false, false},
		"RetryGoV5Attempts4":    {"4", libRetryGo, true, false},
		"BackoffMaxRetries4":    {"5", libBackoff, true, false},
		"BackoffDefault15m":     {"time-bounded(15m0s)", libBackoff, true, true},
		"BackoffNeverStops":     {"unbounded", libBackoff, true, false},
		"BackoffConstant":       {"unbounded", libBackoff, true, false},
		"BackoffWithContext3":   {"3", libBackoff, false, false},
		"BackoffData2":          {"2", libBackoff, true, false},
		"BackoffV5Tries3":       {"3", libBackoff, false, false},
		"BackoffV5Default15m":   {"time-bounded(15m0s)", libBackoff, false, true},
		"LocalOptionNotRead":    {"10", libRetryGo, true, true},
	}
	got := map[string]model.Layer{}
	for _, f := range an.Findings() {
		if len(f.Layers) != 1 {
			continue
		}
		for name := range cases {
			if strings.HasPrefix(f.Path[0], "libs."+name) {
				got[name] = f.Layers[0]
			}
		}
	}
	for name, w := range cases {
		l, ok := got[name]
		if !ok {
			t.Errorf("%s: no single-layer finding", name)
			continue
		}
		if l.Kind != model.LayerCodeWrapper || l.Func != w.lib {
			t.Errorf("%s: layer %s %s, want code-wrapper %s", name, l.Kind, l.Func, w.lib)
		}
		if s := l.Attempts.String(); s != w.count {
			t.Errorf("%s: %s, want %s", name, s, w.count)
		}
		if l.IgnoresCtx != w.ignoresCtx {
			t.Errorf("%s: ignores ctx %v, want %v", name, l.IgnoresCtx, w.ignoresCtx)
		}
		if (l.Source == "library-default unless set") != w.deflt {
			t.Errorf("%s: source %q", name, l.Source)
		}
	}

	// A loop around a retry-go call multiplies: 3 x 2.
	for _, f := range an.Findings() {
		if strings.HasPrefix(f.Path[0], "libs.LoopAroundRetryGo3x2") && len(f.Layers) == 2 {
			ff := f.Finding
			ff.Compute()
			if ff.TotalN != 6 {
				t.Errorf("LoopAroundRetryGo3x2: %s, want 6", ff.Total)
			}
			return
		}
	}
	t.Errorf("LoopAroundRetryGo3x2: no two-layer finding")
}
