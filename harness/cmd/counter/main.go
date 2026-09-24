// Command counter is a fault-injecting HTTP server that counts requests.
//
//	PORT        serving port (default 8080)
//	ADMIN_PORT  /count and /reset (default 9000)
//	FAULT       ok | 503 | 500 | slow | slow503
//	SLOW_MS     delay for FAULT=slow (default 1500)
package main

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"
)

type state struct {
	mu    sync.Mutex
	times []int64
}

func main() {
	port := env("PORT", "8080")
	admin := env("ADMIN_PORT", "9000")
	fault := env("FAULT", "ok")
	slow, _ := strconv.Atoi(env("SLOW_MS", "1500"))
	st := &state{}

	work := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		st.times = append(st.times, time.Now().UnixMilli())
		st.mu.Unlock()
		switch fault {
		case "503":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "500":
			w.WriteHeader(http.StatusInternalServerError)
		case "slow":
			time.Sleep(time.Duration(slow) * time.Millisecond)
			w.WriteHeader(http.StatusOK)
		case "slow503":
			time.Sleep(time.Duration(slow) * time.Millisecond)
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusOK)
		}
	})
	adm := http.NewServeMux()
	adm.HandleFunc("/count", func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		defer st.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"count": len(st.times), "times": st.times})
	})
	go func() { log.Fatal(http.ListenAndServe(":"+admin, adm)) }()
	log.Printf("counter on :%s fault=%s", port, fault)
	log.Fatal(http.ListenAndServe(":"+port, work))
}

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}
