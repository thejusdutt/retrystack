// Command retrystack lists stacked retry layers per outbound call and
// multiplies them into a worst-case attempt count.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/thejusdutt/retrystack/internal/goscan"
	"github.com/thejusdutt/retrystack/internal/mesh"
	"github.com/thejusdutt/retrystack/internal/model"
)

type valuesFlag map[string]int

func (v valuesFlag) String() string { return fmt.Sprint(map[string]int(v)) }
func (v valuesFlag) Set(s string) error {
	k, val, ok := strings.Cut(s, "=")
	if !ok {
		return fmt.Errorf("want key=N, got %q", s)
	}
	n, err := strconv.Atoi(val)
	if err != nil {
		return err
	}
	v[k] = n
	return nil
}

func main() {
	// Parallel loading and SSA building make the call graph, and so the
	// findings, vary slightly between runs. One P keeps output identical run
	// to run; set GOMAXPROCS yourself to trade that for speed.
	if os.Getenv("GOMAXPROCS") == "" {
		runtime.GOMAXPROCS(1)
	}
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("retrystack", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", ".", "Go module to scan")
	format := fs.String("format", "text", "text or json")
	topo := fs.String("routes", "", "routes file: which mesh/envoy config applies to which outbound URL")
	maxAttempts := fs.Int("max-attempts", 0, "exit 1 when any finding's worst case is above this (0 = report only)")
	failUnres := fs.Bool("fail-on-unresolved", false, "exit 1 when a finding depends on an unresolved count or host")
	failUnbounded := fs.Bool("fail-on-unbounded", false, "exit 1 on unbounded retry stacks")
	failLoad := fs.Bool("fail-on-load-errors", false, "exit 2 when any package failed to load, since its calls were not checked")
	depth := fs.Int("depth", 6, "call-graph hops followed from a loop body")
	istioVersion := fs.String("istio-version", "1.27", "Istio version for default retry policy (<=1.26 also retries 503)")
	all := fs.Bool("all", false, "also list single-layer findings")
	dumpRegions := fs.Bool("regions", false, "list every retry region found, then exit")
	debugFn := fs.String("debug-func", "", "print call summaries for functions whose name contains this, then exit")
	showVersion := fs.Bool("version", false, "print the version and exit")
	values := valuesFlag{}
	fs.Var(values, "value", "config value for an unresolved count, key=N (repeatable), e.g. max_retries=2")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *showVersion {
		fmt.Fprintln(stdout, "retrystack", version())
		return 0
	}
	if *format != "text" && *format != "json" {
		fmt.Fprintf(stderr, "unknown -format %q: want text or json\n", *format)
		return 2
	}
	patterns := fs.Args()
	start := time.Now()
	an, err := goscan.Load(goscan.Options{Dir: *dir, Patterns: patterns, MaxDepth: *depth})
	if err != nil {
		fmt.Fprintln(stderr, "load:", err)
		return 2
	}
	if n := len(an.LoadErrors); n > 0 {
		fmt.Fprintf(stderr, "warning: %d load error(s), so some code was not checked (first: %s)\n", n, an.LoadErrors[0])
	}
	if an.Stats.Packages == 0 {
		fmt.Fprintf(stderr, "no packages loaded from %s: nothing was checked\n", *dir)
		return 2
	}
	if *debugFn != "" {
		an.DebugFunc(stdout, *debugFn)
		return 0
	}
	if *dumpRegions {
		printRegions(stdout, an)
		return 0
	}
	var routes *mesh.Routes
	if *topo != "" {
		routes, err = mesh.LoadRoutes(*topo, *istioVersion)
		if err != nil {
			fmt.Fprintln(stderr, "routes:", err)
			return 2
		}
	}
	var out []*model.Finding
	for _, cf := range an.Findings() {
		f := cf.Finding
		for i := range f.Layers {
			f.Layers[i].Attempts = f.Layers[i].Attempts.Resolve(values)
		}
		if routes != nil {
			routes.Attach(&f, cf.HostOK)
		}
		f.Compute()
		model.Flag(&f)
		if !*all && codeOrMeshLayers(&f) < 2 && !hasFlag(&f, "unbounded") && !overLimit(&f, *maxAttempts) {
			continue
		}
		out = append(out, &f)
	}
	model.SortFindings(out)
	truncated := an.Truncated()
	if len(truncated) > 0 {
		fmt.Fprintf(stderr, "warning: %d function(s) reach too many outbound calls to list them all, so some findings may be missing (first: %s)\n", len(truncated), truncated[0])
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	meta := map[string]any{
		"packages": an.Stats.Packages, "functions": an.Stats.Functions, "loops": an.Stats.Loops,
		"retry_regions": an.Stats.Regions, "load_errors": len(an.LoadErrors),
		"truncated_functions": len(truncated),
		"vta_edges":           an.Stats.VTAEdges,
		"elapsed_s":           time.Since(start).Seconds(), "sys_mem_mb": ms.Sys >> 20,
	}
	switch *format {
	case "json":
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{"meta": meta, "findings": out})
	default:
		printText(stdout, out, meta, an.LoadErrors)
	}
	if *failLoad && len(an.LoadErrors) > 0 {
		fmt.Fprintln(stderr, "failed: load errors with -fail-on-load-errors")
		return 2
	}
	return gate(stderr, out, *maxAttempts, *failUnres, *failUnbounded)
}

// gate returns 1 when a finding breaks one of the limits, and says which.
func gate(stderr io.Writer, fs []*model.Finding, maxAttempts int, failUnres, failUnbounded bool) int {
	var over, unres, unbounded int
	for _, f := range fs {
		if overLimit(f, maxAttempts) {
			over++
		}
		if failUnres && f.Unresolved {
			unres++
		}
		if failUnbounded && !f.Bounded {
			unbounded++
		}
	}
	if over > 0 {
		fmt.Fprintf(stderr, "failed: %d finding(s) above -max-attempts %d\n", over, maxAttempts)
	}
	if unres > 0 {
		fmt.Fprintf(stderr, "failed: %d finding(s) with an unresolved count or host\n", unres)
	}
	if unbounded > 0 {
		fmt.Fprintf(stderr, "failed: %d unbounded finding(s)\n", unbounded)
	}
	if over+unres+unbounded > 0 {
		return 1
	}
	return 0
}

// overLimit reports whether a bounded finding is above -max-attempts. One layer
// is enough: 50 attempts from a single loop is still 50 requests.
func overLimit(f *model.Finding, maxAttempts int) bool {
	return maxAttempts > 0 && f.Bounded && f.TotalN > maxAttempts
}

func codeOrMeshLayers(f *model.Finding) int {
	n := 0
	for _, l := range f.Layers {
		if u, ok := l.Attempts.Upper(); !ok || u > 1 || l.Attempts.Kind == model.Unknown {
			n++
		}
	}
	return n
}

func hasFlag(f *model.Finding, s string) bool {
	for _, x := range f.Flags {
		if x == s {
			return true
		}
	}
	return false
}

// oneLine makes a string from the scanned code safe to print: a URL constant or
// struct tag can hold line breaks and escapes, and GitHub Actions runs log
// lines that start with "::" as commands.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return unicode.ReplacementChar
	}, s)
	return strings.ReplaceAll(s, "##[", "## [")
}

func printText(w io.Writer, fs []*model.Finding, meta map[string]any, loadErrs []string) {
	for _, f := range fs {
		fmt.Fprintf(w, "%s  worst case %s attempt(s) per call", f.Anchor, oneLine(f.Total))
		if f.Unresolved {
			fmt.Fprint(w, "  [unresolved]")
		}
		fmt.Fprintln(w)
		for i, l := range f.Layers {
			extra := []string{}
			if l.RetryOnStr != "" {
				extra = append(extra, "on "+l.RetryOnStr)
			}
			if l.PerTry > 0 {
				extra = append(extra, "per-try "+l.PerTry.String())
			}
			if l.Timeout > 0 {
				extra = append(extra, "timeout "+l.Timeout.String())
			}
			if l.Kind == model.LayerCodeLoop || l.Kind == model.LayerCodeWrapper {
				if !l.Backoff {
					extra = append(extra, "no backoff")
				}
				if l.IgnoresCtx {
					extra = append(extra, "ignores ctx")
				}
			}
			where := l.Where
			if l.Loop != "" && l.Loop != l.Where {
				where += " (loop " + l.Loop + ")"
			}
			fmt.Fprintf(w, "  %d. %-12s x %-28s %s  %s", i+1, l.Kind, oneLine(l.Count), l.Func, where)
			if len(extra) > 0 {
				fmt.Fprintf(w, "  (%s)", strings.Join(extra, ", "))
			}
			if l.Source != "declared" && l.Source != "" {
				fmt.Fprintf(w, "  [%s]", l.Source)
			}
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "  -> %s at %s", f.Outbound, f.OutboundAt)
		if f.Host != "" {
			fmt.Fprintf(w, " (%s)", oneLine(f.Host))
		} else if f.HostUnres {
			fmt.Fprint(w, " (host unresolved)")
		}
		fmt.Fprintln(w)
		if len(f.Product) > 0 {
			var parts []string
			for _, c := range model.AllClasses {
				parts = append(parts, fmt.Sprintf("%s=%s", c, f.Product[c]))
			}
			fmt.Fprintf(w, "  by failure: %s\n", strings.Join(parts, "  "))
		}
		if len(f.Flags) > 0 {
			fmt.Fprintf(w, "  flags: %s\n", strings.Join(f.Flags, ", "))
		}
		for _, a := range f.Assume {
			fmt.Fprintf(w, "  assumes: %s\n", oneLine(a))
		}
		fmt.Fprintf(w, "  path: %s\n\n", strings.Join(f.Path, " -> "))
	}
	fmt.Fprintf(w, "%d finding(s). %v packages, %v functions, %v loops, %v retry regions, %.1fs, %v MB",
		len(fs), meta["packages"], meta["functions"], meta["loops"], meta["retry_regions"], meta["elapsed_s"], meta["sys_mem_mb"])
	if len(loadErrs) > 0 {
		fmt.Fprintf(w, ", %d load errors (first: %s)", len(loadErrs), loadErrs[0])
	}
	fmt.Fprintln(w)
}

func printRegions(w io.Writer, an *goscan.Analyzer) {
	type row struct{ pos, fn, bound, kind string }
	var rows []row
	for fn, rs := range an.Regions() {
		for _, r := range rs {
			kind := "loop"
			if r.Wrapper != nil {
				kind = "wrapper(" + r.Wrapper.Name() + ")"
			}
			rows = append(rows, row{an.Pos(goscan.LoopPos(r)), fn.String(), an.RegionAttempts(r).String(), kind})
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].pos < rows[j].pos })
	for _, r := range rows {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.pos, r.kind, r.bound, r.fn)
	}
	fmt.Fprintf(w, "%d regions\n", len(rows))
}

// version is set at release build time with -ldflags "-X main.buildVersion=...";
// otherwise it comes from the module version (go install ...@vX) or the VCS revision.
var buildVersion string

func version() string {
	if buildVersion != "" {
		return buildVersion
	}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	if v := bi.Main.Version; v != "" && v != "(devel)" {
		return v
	}
	for _, s := range bi.Settings {
		if s.Key == "vcs.revision" && len(s.Value) >= 7 {
			return "devel " + s.Value[:7]
		}
	}
	return "devel"
}
