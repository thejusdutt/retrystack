// Command runner drives the Docker harness: for each scenario it starts the
// callee (and leaf, and Envoy), runs the client once, and records what each
// component saw. It runs on the host and shells out to docker.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	image = "rs-harness"
	envoy = "envoyproxy/envoy:v1.35-latest"
	netw  = "rs-net"
)

type scenario struct {
	ID         string            `json:"id"`
	Mid        []any             `json:"mid"`
	Leaf       string            `json:"leaf"`
	LeafSlowMS int               `json:"leaf_slow_ms"`
	MidSlowMS  int               `json:"mid_slow_ms"`
	HasEnvoy   bool              `json:"has_envoy"`
	Docker     *bool             `json:"docker"`
	SettleS    int               `json:"settle_s"`
	ClientEnv  map[string]string `json:"client_env"`
}

func main() {
	only := flag.String("only", "", "comma-separated scenario ids")
	runs := flag.Int("runs", 2, "runs per scenario")
	build := flag.Bool("build", true, "docker build first")
	flag.Parse()
	root, _ := filepath.Abs(".")
	if *build {
		must(run("docker", "build", "-q", "-t", image, root))
	}
	_ = exec.Command("docker", "network", "create", netw).Run()
	dirs, _ := filepath.Glob(filepath.Join(root, "scenarios", "*", "scenario.json"))
	sort.Strings(dirs)
	want := map[string]bool{}
	for _, s := range strings.Split(*only, ",") {
		if s != "" {
			want[s] = true
		}
	}
	os.MkdirAll(filepath.Join(root, "results"), 0o755)
	for _, sj := range dirs {
		var s scenario
		b, _ := os.ReadFile(sj)
		must(json.Unmarshal(b, &s))
		if (len(want) > 0 && !want[s.ID]) || (s.Docker != nil && !*s.Docker) {
			continue
		}
		for r := 1; r <= *runs; r++ {
			res := runScenario(filepath.Dir(sj), s)
			res["run"] = r
			out, _ := json.MarshalIndent(res, "", "  ")
			path := filepath.Join(root, "results", fmt.Sprintf("%s.run%d.json", s.ID, r))
			must(os.WriteFile(path, append(out, '\n'), 0o644))
			fmt.Printf("%s run %d: %s\n", s.ID, r, brief(res))
		}
	}
}

func runScenario(dir string, s scenario) map[string]any {
	cleanup()
	defer cleanup()
	res := map[string]any{"id": s.ID}
	if s.Leaf != "" {
		must(run("docker", "run", "-d", "--name", "rs-leaf", "--network", netw, "--network-alias", "leaf",
			"-e", "FAULT="+s.Leaf, "-e", "SLOW_MS="+strconv.Itoa(orDefault(s.LeafSlowMS, 1500)), image, "/out/cmd_counter"))
	}
	midKind, _ := s.Mid[0].(string)
	switch midKind {
	case "counter":
		fault, _ := s.Mid[1].(string)
		must(run("docker", "run", "-d", "--name", "rs-mid", "--network", netw, "--network-alias", "mid",
			"-e", "FAULT="+fault, "-e", "SLOW_MS="+strconv.Itoa(orDefault(s.MidSlowMS, 1500)), image, "/out/cmd_counter"))
	case "refuse":
		// Serves on 8081, so connections to mid:8080 are refused; the host resolves.
		must(run("docker", "run", "-d", "--name", "rs-mid", "--network", netw, "--network-alias", "mid",
			"-e", "PORT=8081", image, "/out/cmd_counter"))
	case "code":
		must(run("docker", "run", "-d", "--name", "rs-mid", "--network", netw, "--network-alias", "mid",
			image, "/out/scenarios_"+s.ID+"_mid"))
	}
	if s.HasEnvoy {
		cfg := filepath.Join(dir, "envoy.yaml")
		must(run("docker", "run", "-d", "--name", "rs-envoy", "--network", netw, "--network-alias", "envoy",
			"--mount", "type=bind,source="+cfg+",target=/etc/envoy/envoy.yaml,readonly",
			envoy, "-c", "/etc/envoy/envoy.yaml", "--log-level", "warn"))
		fetch("http://envoy:9901/ready", "20s")
	}
	if s.Leaf != "" {
		fetch("http://leaf:9000/count", "20s")
	}
	if midKind == "counter" || midKind == "refuse" {
		fetch("http://mid:9000/count", "20s")
	} else {
		time.Sleep(1500 * time.Millisecond)
	}
	args := []string{"run", "--rm", "--network", netw}
	for k, v := range s.ClientEnv {
		args = append(args, "-e", k+"="+v)
	}
	args = append(args, image, "/out/scenarios_"+s.ID+"_client")
	start := time.Now()
	out, err := run("docker", args...)
	res["client_wall_s"] = time.Since(start).Seconds()
	var client map[string]any
	if err == nil {
		_ = json.Unmarshal([]byte(lastLine(out)), &client)
	}
	res["client"] = client
	time.Sleep(time.Duration(orDefault(s.SettleS, 1)) * time.Second)
	if midKind == "counter" || midKind == "refuse" {
		res["mid"] = countOf(fetch("http://mid:9000/count", "5s"))
	}
	if s.Leaf != "" {
		res["leaf"] = countOf(fetch("http://leaf:9000/count", "5s"))
	}
	if s.HasEnvoy {
		res["envoy"] = envoyStats(fetch("http://envoy:9901/stats?filter=cluster.mid.upstream_(rq_total|rq_retry|cx_connect_fail|cx_total|rq_timeout|rq_per_try_timeout|rq_retry_limit_exceeded|rq_retry_success)$", "5s"))
	}
	return res
}

func fetch(url, wait string) string {
	out, err := run("docker", "run", "--rm", "--network", netw, image, "/out/cmd_fetch", "-wait", wait, url)
	if err != nil {
		return ""
	}
	return out
}

func countOf(body string) map[string]any {
	var m map[string]any
	_ = json.Unmarshal([]byte(body), &m)
	return m
}

var statRe = regexp.MustCompile(`(?m)^cluster\.mid\.(\S+): (\d+)$`)

func envoyStats(body string) map[string]int {
	out := map[string]int{}
	for _, m := range statRe.FindAllStringSubmatch(body, -1) {
		n, _ := strconv.Atoi(m[2])
		out[m[1]] = n
	}
	return out
}

func cleanup() {
	_ = exec.Command("docker", "rm", "-f", "rs-mid", "rs-leaf", "rs-envoy").Run()
}

func run(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	if err != nil {
		return so.String(), fmt.Errorf("%s %v: %v: %s", name, args, err, se.String())
	}
	return so.String(), nil
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}

func brief(res map[string]any) string {
	b, _ := json.Marshal(map[string]any{"mid": pick(res["mid"], "count"), "leaf": pick(res["leaf"], "count"), "envoy": res["envoy"], "client": pick(res["client"], "client_sent")})
	return string(b)
}

func pick(v any, k string) any {
	if m, ok := v.(map[string]any); ok {
		return m[k]
	}
	return nil
}

func orDefault(n, d int) int {
	if n == 0 {
		return d
	}
	return n
}

func must[T any](v T, errs ...error) T {
	for _, e := range errs {
		if e != nil {
			fmt.Fprintln(os.Stderr, e)
			os.Exit(1)
		}
	}
	return v
}
