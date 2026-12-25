// Package mesh turns Envoy static route config and Istio VirtualServices into
// retry layers, and attaches them to outbound calls by URL.
package mesh

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/thejusdutt/retrystack/internal/model"
)

// Route says which config governs calls to a URL prefix.
type Route struct {
	URL   string      `yaml:"url"`   // e.g. http://envoy:10000 ; matched as a prefix
	Envoy string      `yaml:"envoy"` // envoy static bootstrap/route config file
	Istio string      `yaml:"istio"` // file with VirtualService(s)
	Host  string      `yaml:"host"`  // Istio destination host, e.g. mid or mid.default.svc.cluster.local
	Layer model.Layer `yaml:"-"`
}

// Routes is the routes file.
type Routes struct {
	IstioVersion string  `yaml:"istio_version"`
	Routes       []Route `yaml:"routes"`
}

// LoadRoutes reads the routes file and parses every referenced config.
func LoadRoutes(path, istioVersion string) (*Routes, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rs Routes
	if err := yaml.Unmarshal(b, &rs); err != nil {
		return nil, err
	}
	if rs.IstioVersion == "" {
		rs.IstioVersion = istioVersion
	}
	base := filepath.Dir(path)
	for i := range rs.Routes {
		r := &rs.Routes[i]
		switch {
		case r.Envoy != "":
			l, err := EnvoyLayer(filepath.Join(base, r.Envoy), portOf(r.URL))
			if err != nil {
				return nil, fmt.Errorf("%s: %w", r.Envoy, err)
			}
			r.Layer = l
		case r.Istio != "":
			l, err := IstioLayer(filepath.Join(base, r.Istio), r.Host, rs.IstioVersion)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", r.Istio, err)
			}
			r.Layer = l
		default:
			// A host in the mesh with no VirtualService still gets the default policy.
			if r.Host != "" {
				r.Layer = IstioDefault(rs.IstioVersion, "no VirtualService for "+r.Host)
			}
		}
	}
	return &rs, nil
}

// Attach adds the mesh layer for the finding's host. With an unresolved host
// it takes the worst route and says so.
func (rs *Routes) Attach(f *model.Finding, hostOK bool) {
	if hostOK && f.Host != "" {
		for _, r := range rs.Routes {
			if r.Layer.Kind != "" && urlCovers(r.URL, f.Host) {
				f.Layers = append(f.Layers, r.Layer)
				return
			}
		}
		return
	}
	// Unresolved: max over routes, per class.
	var worst *model.Layer
	worstN := -1
	for i := range rs.Routes {
		l := rs.Routes[i].Layer
		if l.Kind == "" {
			continue
		}
		if n, _ := l.Attempts.Upper(); n > worstN {
			worstN, worst = n, &rs.Routes[i].Layer
		}
	}
	f.HostUnres = true
	if worst != nil {
		l := *worst
		l.Source += "; host unresolved, worst route taken"
		f.Layers = append(f.Layers, l)
		f.Assume = append(f.Assume, "host not constant: mesh layer is the worst declared route")
	}
}

// urlCovers reports whether a route's URL prefix covers host. A prefix can't
// stop partway through a port or a host label: http://svc:80 does not cover
// http://svc:8080, and http://pay does not cover http://payments.
func urlCovers(prefix, host string) bool {
	prefix = strings.TrimRight(prefix, "/")
	rest, ok := strings.CutPrefix(host, prefix)
	if !ok {
		return false
	}
	if prefix == "" || rest == "" || !isAlnum(prefix[len(prefix)-1]) {
		return true
	}
	return !isAlnum(rest[0]) && rest[0] != '-'
}

func isAlnum(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

func portOf(u string) string {
	pu, err := url.Parse(u)
	if err != nil {
		return ""
	}
	return pu.Port()
}

// ---------- Envoy ----------

// EnvoyLayer reads an Envoy static config and returns the retry layer of the
// first route on the listener bound to port (or the first listener).
func EnvoyLayer(path, port string) (model.Layer, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return model.Layer{}, err
	}
	var doc map[string]any
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return model.Layer{}, err
	}
	sr, _ := doc["static_resources"].(map[string]any)
	listeners, _ := sr["listeners"].([]any)
	for _, li := range listeners {
		lm, _ := li.(map[string]any)
		if port != "" {
			p := fmt.Sprint(dig(lm, "address", "socket_address", "port_value"))
			if p != port {
				continue
			}
		}
		for _, fc := range asList(lm["filter_chains"]) {
			for _, f := range asList(dig(fc, "filters")) {
				rc := dig(f, "typed_config", "route_config")
				for _, vh := range asList(dig(rc, "virtual_hosts")) {
					vhRetry := dig(vh, "retry_policy")
					for _, rt := range asList(dig(vh, "routes")) {
						ra, _ := dig(rt, "route").(map[string]any)
						if ra == nil {
							continue
						}
						rp := ra["retry_policy"]
						if rp == nil {
							rp = vhRetry
						}
						where := fmt.Sprintf("%s listener :%s cluster %v", filepath.Base(path), port, ra["cluster"])
						return envoyRouteLayer(ra, rp, where), nil
					}
				}
			}
		}
	}
	return model.Layer{}, errors.New("no route found for port " + port)
}

func envoyRouteLayer(ra map[string]any, rp any, where string) model.Layer {
	l := model.Layer{Kind: model.LayerEnvoy, Where: where, Func: "envoy route", Source: "declared", Backoff: true, Jitter: true}
	l.Timeout = 15 * time.Second
	if t, ok := ra["timeout"]; ok {
		l.Timeout = dur(t)
	}
	if rp == nil {
		l.Attempts = model.One()
		l.RetryOn = map[model.Class]bool{}
		l.RetryOnStr = "(no retry_policy)"
		return l
	}
	pm, _ := rp.(map[string]any)
	on, _ := pm["retry_on"].(string)
	codes := intList(pm["retriable_status_codes"])
	n := 1 // "optional and defaults to 1" (route_components.proto)
	if v, ok := pm["num_retries"]; ok {
		n = toInt(v)
	}
	if pt, ok := pm["per_try_timeout"]; ok {
		l.PerTry = dur(pt)
	}
	if strings.TrimSpace(on) == "" {
		// Without retry_on the router never retries (cilium #46432 shape).
		l.Attempts = model.One()
		l.RetryOn = map[model.Class]bool{}
		l.RetryOnStr = "(empty retry_on: no retries)"
		return l
	}
	l.Attempts = model.N(n + 1)
	l.RetryOn = classes(on, codes, l.PerTry > 0)
	l.RetryOnStr = on
	if n == 1 && pm["num_retries"] == nil {
		l.Source = "declared; num_retries default 1"
	}
	return l
}

// ---------- Istio ----------

// IstioDefault is the policy pilot applies when a route has no retries stanza.
// From pilot/pkg/networking/core/route/retry/retry.go: 2 retries on
// connect-failure,refused-stream,unavailable,cancelled,retriable-status-codes,
// with RetriableStatusCodes=[503] up to 1.26 and none from 1.27.
func IstioDefault(version, why string) model.Layer {
	codes := []int{}
	if versionLE(version, 1, 26) {
		codes = []int{503}
	}
	on := "connect-failure,refused-stream,unavailable,cancelled,retriable-status-codes"
	return model.Layer{
		Kind: model.LayerMesh, Attempts: model.N(3), RetryOn: classes(on, codes, false),
		RetryOnStr: on + codesSuffix(codes), Backoff: true, Jitter: true,
		Source: fmt.Sprintf("mesh-default (assumed, Istio %s)", version), Where: why, Func: "istio sidecar",
	}
}

// IstioLayer finds the VirtualService for host and turns its first HTTP route
// into a layer.
func IstioLayer(path, host, version string) (model.Layer, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return model.Layer{}, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	for {
		var doc map[string]any
		if err := dec.Decode(&doc); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return model.Layer{}, err
		}
		if doc == nil || doc["kind"] != "VirtualService" {
			continue
		}
		spec, _ := doc["spec"].(map[string]any)
		if !hostMatches(asList(spec["hosts"]), host) {
			continue
		}
		name := fmt.Sprint(dig(doc, "metadata", "name"))
		for _, h := range asList(spec["http"]) {
			hm, _ := h.(map[string]any)
			where := fmt.Sprintf("VirtualService %s (%s)", name, filepath.Base(path))
			return istioRouteLayer(hm, version, where), nil
		}
	}
	return IstioDefault(version, "no VirtualService for "+host), nil
}

func istioRouteLayer(hm map[string]any, version, where string) model.Layer {
	var timeout time.Duration
	if t, ok := hm["timeout"]; ok {
		timeout = dur(t)
	}
	r, ok := hm["retries"].(map[string]any)
	if !ok {
		l := IstioDefault(version, where+" has no retries stanza")
		l.Timeout = timeout
		return l
	}
	attempts := toInt(r["attempts"])
	l := model.Layer{Kind: model.LayerMesh, Where: where, Func: "istio sidecar", Source: "declared", Backoff: true, Jitter: true, Timeout: timeout}
	if attempts <= 0 {
		l.Attempts = model.One()
		l.RetryOn = map[model.Class]bool{}
		l.RetryOnStr = "(attempts 0: retries disabled)"
		return l
	}
	if pt, ok := r["perTryTimeout"]; ok {
		l.PerTry = dur(pt)
	}
	on, _ := r["retryOn"].(string)
	var codes []int
	if on == "" {
		// ConvertPolicy keeps the default RetryOn (and, up to 1.26, the 503 code).
		d := IstioDefault(version, "")
		l.RetryOn, l.RetryOnStr = d.RetryOn, d.RetryOnStr
		if l.PerTry > 0 {
			l.RetryOn[model.ClassTimeout] = false
		}
	} else {
		var parts []string
		for _, p := range strings.Split(on, ",") {
			p = strings.TrimSpace(p)
			if n, err := strconv.Atoi(p); err == nil {
				codes = append(codes, n)
				continue
			}
			parts = append(parts, p)
		}
		s := strings.Join(parts, ",")
		if len(codes) > 0 && !strings.Contains(s, "retriable-status-codes") {
			s += ",retriable-status-codes"
		}
		l.RetryOn = classes(s, codes, l.PerTry > 0)
		l.RetryOnStr = on
	}
	l.Attempts = model.N(attempts + 1)
	return l
}

func hostMatches(hosts []any, host string) bool {
	for _, h := range hosts {
		hs := fmt.Sprint(h)
		if hs == host || strings.HasPrefix(hs, host+".") || strings.HasPrefix(host, hs+".") {
			return true
		}
	}
	return false
}

// ---------- retry_on → failure classes ----------

// classes maps an Envoy retry_on string to the failure classes it retries.
// 5xx: "any 5xx response code, or does not respond at all (disconnect/reset/
// read timeout). (Includes connect-failure and refused-stream)".
// A per-try timeout counts as "timeout" only when per_try_timeout is set;
// otherwise the route timeout ends the request and there is nothing to retry.
func classes(on string, codes []int, perTry bool) map[model.Class]bool {
	m := map[model.Class]bool{}
	for _, p := range strings.Split(on, ",") {
		switch strings.TrimSpace(p) {
		case "5xx":
			m[model.ClassConnect], m[model.Class503], m[model.Class5xx] = true, true, true
			if perTry {
				m[model.ClassTimeout] = true
			}
		case "gateway-error":
			m[model.ClassConnect], m[model.Class503] = true, true
			if perTry {
				m[model.ClassTimeout] = true
			}
		case "connect-failure", "refused-stream":
			m[model.ClassConnect] = true
		case "reset", "reset-before-request":
			m[model.ClassConnect] = true
			if perTry {
				m[model.ClassTimeout] = true
			}
		case "retriable-status-codes":
			for _, c := range codes {
				switch {
				case c == 503:
					m[model.Class503] = true
				case c >= 500:
					m[model.Class5xx] = true
				}
			}
		}
	}
	return m
}

func codesSuffix(codes []int) string {
	if len(codes) == 0 {
		return ""
	}
	return fmt.Sprintf(" codes=%v", codes)
}

func versionLE(v string, major, minor int) bool {
	parts := strings.SplitN(strings.TrimPrefix(v, "v"), ".", 3)
	if len(parts) < 2 {
		return false
	}
	ma, _ := strconv.Atoi(parts[0])
	mi, _ := strconv.Atoi(parts[1])
	return ma < major || (ma == major && mi <= minor)
}

// ---------- small YAML helpers ----------

func dig(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

func toInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case float64:
		return int(x)
	case string:
		n, _ := strconv.Atoi(x)
		return n
	}
	return 0
}

func intList(v any) []int {
	var out []int
	for _, x := range asList(v) {
		out = append(out, toInt(x))
	}
	return out
}

func dur(v any) time.Duration {
	s := fmt.Sprint(v)
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0
	}
	return d
}
