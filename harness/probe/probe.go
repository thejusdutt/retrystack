// Package probe counts outgoing HTTP round trips so a scenario can report how
// many requests its own code sent. It has no loops of its own.
package probe

import (
	"encoding/json"
	"net/http"
	"os"
	"sync/atomic"
	"time"
)

var sent atomic.Int64

type counting struct{ next http.RoundTripper }

func (c counting) RoundTrip(r *http.Request) (*http.Response, error) {
	sent.Add(1)
	return c.next.RoundTrip(r)
}

// Install wraps http.DefaultTransport.
func Install() {
	http.DefaultTransport = counting{next: http.DefaultTransport}
	http.DefaultClient.Transport = http.DefaultTransport
}

// Wrap returns a counting transport around t (for clients that build their own).
func Wrap(t http.RoundTripper) http.RoundTripper { return counting{next: t} }

// Done prints one JSON line with the client's own count and exit time.
func Done(err error) {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
		"client_sent": sent.Load(), "exit_unix_ms": time.Now().UnixMilli(), "err": msg,
	})
}
