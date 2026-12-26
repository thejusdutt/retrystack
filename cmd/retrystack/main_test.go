package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const loopOf50 = `package m

import (
	"net/http"
	"time"
)

func Fifty() error {
	var err error
	for i := 0; i < 50; i++ {
		if _, err = http.Get("http://svc/x"); err == nil {
			return nil
		}
		time.Sleep(time.Second)
	}
	return err
}
`

func module(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files["go.mod"] = "module m\n\ngo 1.26\n"
	for name, src := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func scan(args ...string) (code int, stdout, stderr string) {
	var o, e bytes.Buffer
	code = run(args, &o, &e)
	return code, o.String(), e.String()
}

// A scan that checked nothing must not pass a CI gate.
func TestNothingLoadedFails(t *testing.T) {
	broken := module(t, map[string]string{"m.go": "package m\n\nfunc F() { nope( }\n"})
	for name, dir := range map[string]string{"broken module": broken, "no module": t.TempDir()} {
		code, _, stderr := scan("-dir", dir, "-max-attempts", "10")
		if code != 2 || !strings.Contains(stderr, "nothing was checked") {
			t.Errorf("%s: exit %d, stderr %q; want exit 2", name, code, stderr)
		}
	}
}

func TestPartialLoad(t *testing.T) {
	dir := module(t, map[string]string{"ok/ok.go": "package ok\n", "bad/bad.go": "package bad\n\nfunc F() { nope( }\n"})
	code, _, stderr := scan("-dir", dir, "-format", "json")
	if code != 0 || !strings.Contains(stderr, "load error") {
		t.Errorf("exit %d, stderr %q; want exit 0 with a warning", code, stderr)
	}
	if code, _, _ := scan("-dir", dir, "-fail-on-load-errors"); code != 2 {
		t.Errorf("-fail-on-load-errors: exit %d, want 2", code)
	}
}

func TestUnknownFormatFails(t *testing.T) {
	if code, _, stderr := scan("-format", "jsno"); code != 2 || !strings.Contains(stderr, "jsno") {
		t.Errorf("exit %d, stderr %q; want exit 2", code, stderr)
	}
}

// One loop of 50 is over -max-attempts 10 even though it isn't a stack, and
// the finding that failed the build is printed.
func TestMaxAttemptsCountsSingleLayers(t *testing.T) {
	dir := module(t, map[string]string{"m.go": loopOf50})
	for limit, want := range map[string]struct{ code, findings int }{"10": {1, 1}, "50": {0, 0}} {
		code, stdout, stderr := scan("-dir", dir, "-format", "json", "-max-attempts", limit)
		var out struct{ Findings []map[string]any }
		if err := json.Unmarshal([]byte(stdout), &out); err != nil {
			t.Fatal(err)
		}
		if code != want.code || len(out.Findings) != want.findings {
			t.Errorf("limit %s: exit %d with %d findings, want %d with %d (stderr %q)",
				limit, code, len(out.Findings), want.code, want.findings, stderr)
		}
	}
}

// 2^32 x 2^32 doesn't fit an int. It used to wrap to 0 and pass the gate.
func TestHugeProductFailsTheGate(t *testing.T) {
	dir := module(t, map[string]string{"m.go": `package m

import "net/http"

func get() error {
	var err error
	for i := 0; i < 1<<32; i++ {
		if _, err = http.Get("http://svc/x"); err == nil {
			return nil
		}
	}
	return err
}

func Outer() {
	for i := 0; i < 1<<32; i++ {
		if err := get(); err == nil {
			break
		}
	}
}
`})
	code, stdout, stderr := scan("-dir", dir, "-max-attempts", "5000000000") // above either loop
	if code != 1 || !strings.Contains(stdout, "nested-retries") {
		t.Errorf("exit %d, want 1\n%s%s", code, stdout, stderr)
	}
}

// Text output ends up in CI logs, where a line starting with "::" is a command.
func TestScannedStringsStayOnOneLine(t *testing.T) {
	src := strings.Replace(loopOf50, `"http://svc/x"`, `"http://svc\n::error::x\x1b[2K"`, 1)
	_, stdout, _ := scan("-dir", module(t, map[string]string{"m.go": src}), "-all")
	if !strings.Contains(stdout, "::error::x") || strings.Contains(stdout, "\n::") || strings.Contains(stdout, "\x1b") {
		t.Errorf("got %q", stdout)
	}
}
