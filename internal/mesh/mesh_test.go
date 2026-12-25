package mesh

import (
	"testing"
	"time"

	"github.com/thejusdutt/retrystack/internal/model"
)

func TestEnvoyRoutes(t *testing.T) {
	l, err := EnvoyLayer("testdata/envoy.yaml", "10000")
	if err != nil {
		t.Fatal(err)
	}
	if l.Attempts.N != 3 || l.PerTry != 2*time.Second || l.Timeout != 3*time.Second {
		t.Errorf("10000: %+v", l)
	}
	for _, c := range []model.Class{model.ClassConnect, model.Class503, model.Class5xx, model.ClassTimeout} {
		if !l.Retries(c) {
			t.Errorf("5xx with per-try should retry %s", c)
		}
	}
	// retry_policy without retry_on: the router never retries.
	l, _ = EnvoyLayer("testdata/envoy.yaml", "10001")
	if l.Attempts.N != 1 {
		t.Errorf("10001 empty retry_on: attempts %v, want 1", l.Attempts)
	}
	// num_retries unset → 1 retry; connect-failure only.
	l, _ = EnvoyLayer("testdata/envoy.yaml", "10002")
	if l.Attempts.N != 2 || !l.Retries(model.ClassConnect) || l.Retries(model.Class503) {
		t.Errorf("10002: %+v", l)
	}
	if l.Timeout != 15*time.Second {
		t.Errorf("default route timeout %v, want 15s", l.Timeout)
	}
}

func TestIstio(t *testing.T) {
	l, _ := IstioLayer("testdata/vs.yaml", "mid", "1.27")
	if l.Attempts.N != 4 || !l.Retries(model.ClassConnect) || !l.Retries(model.Class503) || l.Retries(model.Class5xx) {
		t.Errorf("mid: %+v", l)
	}
	l, _ = IstioLayer("testdata/vs.yaml", "off", "1.27")
	if l.Attempts.N != 1 {
		t.Errorf("attempts 0 should disable: %+v", l)
	}
	// No retries stanza → default policy, version dependent.
	l, _ = IstioLayer("testdata/vs.yaml", "bare", "1.27")
	if l.Attempts.N != 3 || l.Retries(model.Class503) || !l.Retries(model.ClassConnect) || l.Timeout != 5*time.Second {
		t.Errorf("bare 1.27: %+v", l)
	}
	l, _ = IstioLayer("testdata/vs.yaml", "bare", "1.26")
	if !l.Retries(model.Class503) {
		t.Errorf("bare 1.26 should retry 503: %+v", l)
	}
	// No VirtualService at all → still the default.
	l, _ = IstioLayer("testdata/vs.yaml", "nothing", "1.27")
	if l.Attempts.N != 3 || l.Source == "declared" {
		t.Errorf("no VS: %+v", l)
	}
}

func TestURLCovers(t *testing.T) {
	for _, c := range []struct {
		prefix, host string
		want         bool
	}{
		{"http://svc:80", "http://svc:80", true},
		{"http://svc:80/", "http://svc:80", true},
		{"http://svc:80", "http://svc:8080", false},
		{"http://pay", "http://payments", false},
		{"http://payments", "http://payments-v2", false},
		{"http://payments", "http://payments:8080", true},
		{"http://payments", "http://payments.default.svc", true},
		{"http://", "http://anything", true},
		{"", "http://anything", true},
		{"http://other", "http://svc", false},
	} {
		if got := urlCovers(c.prefix, c.host); got != c.want {
			t.Errorf("urlCovers(%q, %q) = %v, want %v", c.prefix, c.host, got, c.want)
		}
	}
}
