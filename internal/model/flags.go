package model

import "time"

// Flag adds the named problems to a finding. Call after Compute.
func Flag(f *Finding) {
	add := func(s string) {
		for _, x := range f.Flags {
			if x == s {
				return
			}
		}
		f.Flags = append(f.Flags, s)
	}
	multi := 0
	for _, l := range f.Layers {
		if n, ok := l.Attempts.Upper(); !ok || n > 1 || l.Attempts.Kind == Unknown {
			multi++
		}
	}
	if multi >= 2 {
		add("nested-retries")
	}
	if !f.Bounded {
		add("unbounded")
	}
	hasCode := false
	for i, l := range f.Layers {
		code := l.Kind == LayerCodeLoop || l.Kind == LayerCodeWrapper
		if code {
			hasCode = true
		}
		if code && l.IgnoresCtx {
			add("retry-ignores-context")
		}
		if code && !l.Backoff {
			if n, ok := l.Attempts.Upper(); !ok || n > 1 {
				add("no-backoff")
			}
		}
		if (l.Kind == LayerMesh || l.Kind == LayerEnvoy) && l.PerTry > 0 && l.Timeout > 0 {
			if n, ok := l.Attempts.Upper(); ok && time.Duration(n)*l.PerTry > l.Timeout {
				add("mesh-retries-exceed-route-timeout")
			}
		}
		// A code layer with a per-try timeout wrapping a retrying library whose
		// own backoff alone takes longer than that timeout.
		if code && l.PerTry > 0 {
			for _, in := range f.Layers[i+1:] {
				if in.Kind == LayerLibrary && in.Func == "go-retryablehttp" {
					if n, ok := in.Attempts.Upper(); ok && retryablehttpWait(n) >= l.PerTry {
						add("inner-retries-exceed-outer-timeout")
					}
				}
			}
		}
	}
	if hasCode {
		f.Assume = append(f.Assume, "code layers are counted as retrying every error")
	}
}

// retryablehttpWait is the least total backoff go-retryablehttp's DefaultBackoff
// sleeps across n attempts with default RetryWaitMin 1s / RetryWaitMax 30s.
func retryablehttpWait(n int) time.Duration {
	var total time.Duration
	for k := 0; k < n-1; k++ {
		d := time.Duration(1<<k) * time.Second
		if d > 30*time.Second {
			d = 30 * time.Second
		}
		total += d
	}
	return total
}
