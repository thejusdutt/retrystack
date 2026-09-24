package mesh

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/thejusdutt/retrystack/internal/model"
)

// Every harness scenario with an Istio equivalent must parse to the same
// layer as its Envoy config: same attempts, same failure classes. This is a
// consistency check between the two parsers, not ground truth.
func TestHarnessVSMatchesEnvoy(t *testing.T) {
	dirs, _ := filepath.Glob("../../harness/scenarios/*")
	n := 0
	for _, d := range dirs {
		vs := filepath.Join(d, "vs.yaml")
		if _, err := os.Stat(vs); err != nil {
			continue
		}
		e, err := EnvoyLayer(filepath.Join(d, "envoy.yaml"), "10000")
		if err != nil {
			t.Fatalf("%s: %v", d, err)
		}
		i, err := IstioLayer(vs, "mid", "1.27")
		if err != nil {
			t.Fatalf("%s: %v", d, err)
		}
		n++
		if e.Attempts.N != i.Attempts.N {
			t.Errorf("%s: envoy %v vs istio %v attempts", filepath.Base(d), e.Attempts, i.Attempts)
		}
		for _, c := range model.AllClasses {
			if e.Retries(c) != i.Retries(c) && e.Attempts.N > 1 {
				t.Errorf("%s: class %s envoy=%v istio=%v", filepath.Base(d), c, e.Retries(c), i.Retries(c))
			}
		}
	}
	if n == 0 {
		t.Fatal("no scenarios with vs.yaml found")
	}
	t.Logf("%d scenarios compared", n)
}
