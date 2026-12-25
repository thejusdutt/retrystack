// Package fix holds loop shapes for retrystack's tests. Each function's name
// says what the test expects.
package fix

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"
)

const url = "http://svc:8080/x"

func get() (*http.Response, error) { return http.Get(url) }

// Retry3Lt: i := 0; i < 3 → 3 attempts.
func Retry3Lt() (*http.Response, error) {
	var last error
	for i := 0; i < 3; i++ {
		resp, err := http.Get(url)
		if err == nil {
			return resp, nil
		}
		last = err
		time.Sleep(10 * time.Millisecond)
	}
	return nil, last
}

// Retry4Le: a := 1; a <= 4 → 4 attempts.
func Retry4Le() error {
	for a := 1; a <= 4; a++ {
		_, err := http.Get(url)
		if err == nil {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return errors.New("x")
}

// RetryAfterCall3: test after the call, a := 0; if a >= 2 return → 3 attempts.
func RetryAfterCall3() error {
	for a := 0; ; a++ {
		_, err := http.Get(url)
		if err == nil {
			return nil
		}
		if a >= 2 {
			return err
		}
		time.Sleep(time.Millisecond)
	}
}

// Nested2x3: two loops in one function → 6. The inner loop breaks on
// success and the outer loop checks the same err.
func Nested2x3() error {
	var err error
	for o := 0; o < 2; o++ {
		for i := 0; i < 3; i++ {
			_, err = http.Get(url)
			if err == nil {
				break
			}
			time.Sleep(time.Millisecond)
		}
		if err == nil {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return err
}

// retryDo is a retry wrapper around a func parameter.
func retryDo(n int, fn func() error) error {
	var err error
	for i := 0; i < n; i++ {
		if err = fn(); err == nil {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return err
}

// inner2 has its own loop of 2.
func inner2() error {
	var err error
	for i := 0; i < 2; i++ {
		_, err = http.Get(url)
		if err == nil {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return err
}

// WrapperCall4x2: wrapper(4) around inner2 → 8, anchored here.
func WrapperCall4x2() error {
	return retryDo(4, func() error { return inner2() })
}

// Config is a retry config passed by value.
type Config struct{ Attempts int }

func retryCfg(cfg Config, fn func() error) error {
	if cfg.Attempts <= 0 {
		cfg.Attempts = 1
	}
	var err error
	for i := 0; i < cfg.Attempts; i++ {
		if err = fn(); err == nil {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return err
}

// WrapperCfg5: wrapper bound from a struct literal at the call site → 5.
func WrapperCfg5() error {
	return retryCfg(Config{Attempts: 5}, func() error { _, err := get(); return err })
}

// Client keeps its attempt count in a field set by the constructor.
type Client struct{ attempts int }

func NewClient() *Client { return &Client{attempts: 3} }

// FieldBound3: bound is c.attempts, set to 3 in NewClient.
func (c *Client) FieldBound3() error {
	var err error
	for i := 0; i < c.attempts; i++ {
		if _, err = get(); err == nil {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return err
}

// Settings comes from a config file.
type Settings struct {
	MaxRetries int `yaml:"max_retries"`
}

func (s *Settings) applyDefaults() {
	if s.MaxRetries <= 0 {
		s.MaxRetries = 2
	}
}

// ConfigBound: bound from a yaml-tagged field → unknown, key max_retries, seen 2.
func ConfigBound(s *Settings) error {
	s.applyDefaults()
	var err error
	for i := 0; i < s.MaxRetries; i++ {
		if _, err = get(); err == nil {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return err
}

// PaginationNotRetry: error leaves the loop; cursor advances.
func PaginationNotRetry() error {
	cursor := "start"
	for cursor != "" {
		resp, err := http.Get(url + "?c=" + cursor)
		if err != nil {
			return err
		}
		cursor = resp.Header.Get("next")
		resp.Body.Close()
	}
	return nil
}

// PerItemNotRetry: one request per item, errors skipped.
func PerItemNotRetry(urls []string) {
	for _, u := range urls {
		resp, err := http.Get(u)
		if err != nil {
			continue
		}
		resp.Body.Close()
	}
}

// PollIgnoresErrKnownMiss: re-polls on status, never looks at err. Known miss.
func PollIgnoresErrKnownMiss() {
	for {
		resp, _ := http.Get(url)
		if resp != nil && resp.StatusCode == 200 {
			return
		}
		time.Sleep(time.Second)
	}
}

// ReconnectUnbounded: re-dials after failure forever. A retry, unbounded.
func ReconnectUnbounded(serve func(net.Conn)) {
	for {
		conn, err := net.Dial("tcp", "svc:9000")
		if err != nil {
			time.Sleep(time.Second)
			continue
		}
		serve(conn)
	}
}

// IgnoresCtx: sleeps between attempts, never checks ctx.
func IgnoresCtx(ctx context.Context) error {
	var err error
	for i := 0; i < 3; i++ {
		req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
		if _, err = http.DefaultClient.Do(req); err == nil {
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return err
}

// TimeBounded2s: loops until a 2s context ends.
func TimeBounded2s(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	for {
		req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
		_, err := http.DefaultClient.Do(req)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// GoStmtNotFollowed: the request runs in a goroutine; its failure does not
// return to the loop, so no stacking through it.
func GoStmtNotFollowed() error {
	var err error
	for i := 0; i < 3; i++ {
		go Retry3Lt()
		if err = ping(); err == nil {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return err
}

func ping() error { return nil }

// BeforeLoopNotCounted: the outbound call before the loop is not inside it.
func BeforeLoopNotCounted() error {
	_, _ = http.Get(url + "/warmup")
	var err error
	for i := 0; i < 2; i++ {
		if err = ping(); err == nil {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return err
}

// Pool mimics loki's index-gateway client.
type Pool struct{ MaxRetries int }

func (p *Pool) send(addr string) error {
	_, err := http.Get("http://" + addr + "/q")
	return err
}

// FailoverLenAddrs walks every replica until one works. The errCount exit is
// guarded by maxRetries >= 0, so the only sure bound is len(addrs).
func (p *Pool) FailoverLenAddrs(addrs []string, maxRetries int) error {
	var errCount int
	var last error
	for _, addr := range addrs {
		err := p.send(addr)
		if err == nil {
			return nil
		}
		last = err
		errCount++
		if maxRetries >= 0 && errCount > maxRetries {
			break
		}
	}
	return last
}

// FailoverCapped3: unguarded cap; errCount > 2 → 3 attempts at most.
func FailoverCapped3(addrs []string) error {
	var errCount int
	var last error
	for _, addr := range addrs {
		_, err := http.Get("http://" + addr)
		if err == nil {
			return nil
		}
		last = err
		errCount++
		if errCount > 2 {
			break
		}
	}
	return last
}

// SelectWorkerNotRetry: a worker that takes jobs from a channel in a select
// and logs failures. Each iteration is a new job, not a retry.
func SelectWorkerNotRetry(ctx context.Context, jobs <-chan string) {
	for {
		select {
		case j := <-jobs:
			if _, err := http.Get(url + "/" + j); err != nil {
				continue
			}
		case <-ctx.Done():
			return
		}
	}
}

func parseLocal() error { return nil }

// CallAfterTestedNotRetried: the loop retries parseLocal; the Post after it
// returns on failure, so the loop is not a retry layer for the Post.
func CallAfterTestedNotRetried() error {
	for {
		if err := parseLocal(); err != nil {
			continue
		}
		if _, err := http.Post(url+"/after", "text/plain", nil); err != nil {
			return err
		}
		return nil
	}
}

// doOp passes its callback straight to the wrapper; the wrapper layer must
// survive (3 attempts).
func doOp(op func() error) error { return retryDo(3, op) }

func WrapperThroughParam3() error {
	return doOp(func() error { _, err := http.Get(url + "/param"); return err })
}

// TwoChecksBothRetried: both failures loop back, so the Get after the first
// check is still re-run by the loop (consul's leaderLoop shape).
func TwoChecksBothRetried() error {
	for i := 0; i < 4; i++ {
		if err := ping(); err != nil {
			continue
		}
		if _, err := http.Get(url + "/second"); err != nil {
			continue
		}
		return nil
	}
	return nil
}

// CountDownConst3: n := 3; n > 0; n-- → 3 attempts.
func CountDownConst3() error {
	var err error
	for n := 3; n > 0; n-- {
		if _, err = get(); err == nil {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return err
}

// countDown starts from a parameter; its callers pass 4 and 6 → 6.
func countDown(tries int) error {
	var err error
	for n := tries; n > 0; n-- {
		if _, err = get(); err == nil {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return err
}

func CountDownCallers() { _, _ = countDown(4), countDown(6) }

// CountDownTwoStarts5: the counter enters the loop with 2 or 5 → 5.
func CountDownTwoStarts5(more bool) error {
	n := 2
	if more {
		n = 5
	}
	var err error
	for ; n > 0; n-- {
		if _, err = get(); err == nil {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return err
}

// CountDownConfig: starts from a yaml-tagged field → unknown, key max_retries.
func CountDownConfig(s *Settings) error {
	var err error
	for n := s.MaxRetries; n >= 0; n-- {
		if _, err = get(); err == nil {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return err
}

// ConfigInclusive: i <= max_retries sends max_retries+1 requests.
func ConfigInclusive(s *Settings) error {
	var err error
	for i := 0; i <= s.MaxRetries; i++ {
		if _, err = get(); err == nil {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return err
}

// ConfigPlusOne: the same count written as i < 1+max_retries.
func ConfigPlusOne(s *Settings) error {
	var err error
	for i := 0; i < 1+s.MaxRetries; i++ {
		if _, err = get(); err == nil {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return err
}

// SelectNoTimer: the select only polls ctx, so the loop has no backoff.
func SelectNoTimer(ctx context.Context) error {
	var err error
	for i := 0; i < 3; i++ {
		if _, err = get(); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
	}
	return err
}

// SelectTickerBackoff: waits on a ticker made before the loop.
func SelectTickerBackoff(ctx context.Context) error {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var err error
	for i := 0; i < 3; i++ {
		if _, err = get(); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
	return err
}

// ReceiveTickerBackoff: the same wait without a select.
func ReceiveTickerBackoff(tick *time.Ticker) error {
	var err error
	for i := 0; i < 3; i++ {
		if _, err = get(); err == nil {
			return nil
		}
		<-tick.C
	}
	return err
}

func fetch(host string) error { _, err := http.Get("http://" + host + "/x"); return err }

// FirstThenFailover1PlusLen: kubevela's installDependency. One attempt, then
// the loop only if it failed → 1 + len(mirrors).
func FirstThenFailover1PlusLen(mirrors []string) error {
	err := fetch("primary")
	if err == nil {
		return nil
	}
	for _, m := range mirrors {
		if err = fetch(m); err == nil {
			return nil
		}
	}
	return err
}

// FirstThenRetry4: the loop sits inside the error branch → 1 + 3.
func FirstThenRetry4() error {
	err := fetch("svc")
	if err != nil {
		for i := 0; i < 3; i++ {
			time.Sleep(time.Millisecond)
			if err = fetch("svc"); err == nil {
				break
			}
		}
	}
	return err
}

// FirstInOuterLoop: each item gets 1 + 3; success moves to the next item.
func FirstInOuterLoop(items []string) error {
	for _, it := range items {
		if err := fetch(it); err == nil {
			continue
		}
		for i := 0; i < 3; i++ {
			if err := fetch(it); err == nil {
				return nil
			}
			time.Sleep(time.Millisecond)
		}
	}
	return nil
}

// firstThenLoop is a wrapper that tries once before its loop → n + 1.
func firstThenLoop(n int, op func() error) error {
	err := op()
	if err == nil {
		return nil
	}
	for i := 0; i < n; i++ {
		if err = op(); err == nil {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return err
}

func WrapperFirst3() error { return firstThenLoop(2, func() error { return fetch("svc") }) }

// SetupBeforeLoop3: the call ahead of the loop must succeed to get there, so
// it isn't a first attempt.
func SetupBeforeLoop3() error {
	if err := fetch("svc"); err != nil {
		return err
	}
	var err error
	for i := 0; i < 3; i++ {
		if err = fetch("svc"); err == nil {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return err
}

// IgnoredBeforeLoop3: the loop runs whether or not the first call worked.
func IgnoredBeforeLoop3() error {
	err := fetch("svc")
	if err != nil {
		println("warm-up failed")
	}
	for i := 0; i < 3; i++ {
		if err = fetch("svc"); err == nil {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return err
}

// OtherCallBeforeLoop3: what failed first is a different operation.
func OtherCallBeforeLoop3() error {
	err := parseLocal()
	if err == nil {
		return nil
	}
	for i := 0; i < 3; i++ {
		if err = fetch("svc"); err == nil {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return err
}
