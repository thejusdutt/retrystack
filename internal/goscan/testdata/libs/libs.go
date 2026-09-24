// Package libs holds calls to retry libraries that take the operation as a
// func. Each function's name says what the test expects.
package libs

import (
	"context"
	"net/http"
	"time"

	retry "github.com/avast/retry-go/v4"
	retry5 "github.com/avast/retry-go/v5"
	"github.com/cenkalti/backoff/v4"
	backoff5 "github.com/cenkalti/backoff/v5"
)

const url = "http://svc:8080/x"

func get() error {
	_, err := http.Get(url)
	return err
}

// RetryGoDefault10: retry-go's default is 10 attempts.
func RetryGoDefault10() error {
	return retry.Do(get)
}

// RetryGoAttempts3: Attempts(3) is 3 attempts in total.
func RetryGoAttempts3() error {
	return retry.Do(func() error {
		_, err := http.Get(url)
		return err
	}, retry.Attempts(3), retry.Delay(10*time.Millisecond))
}

// RetryGoUntilSucceeded: no limit.
func RetryGoUntilSucceeded() error {
	return retry.Do(get, retry.UntilSucceeded())
}

// RetryGoData4: the generic DoWithData with Attempts(4).
func RetryGoData4() (*http.Response, error) {
	return retry.DoWithData(func() (*http.Response, error) {
		return http.Get(url)
	}, retry.Attempts(4), retry.Context(context.Background()))
}

// RetryGoOptsPassedOn: options come from the caller, so the count is unknown.
func RetryGoOptsPassedOn(opts ...retry.Option) error {
	return retry.Do(get, opts...)
}

// LoopAroundRetryGo3x2: a 3-attempt loop around Attempts(2) is 6.
func LoopAroundRetryGo3x2() error {
	var err error
	for i := 0; i < 3; i++ {
		err = retry.Do(get, retry.Attempts(2))
		if err == nil {
			return nil
		}
	}
	return err
}

// RetryGoV5Attempts4: v5 takes options at New.
func RetryGoV5Attempts4() error {
	return retry5.New(retry5.Attempts(4)).Do(get)
}

// BackoffMaxRetries4: WithMaxRetries(b, 4) is 5 attempts.
func BackoffMaxRetries4() error {
	return backoff.Retry(get, backoff.WithMaxRetries(backoff.NewExponentialBackOff(), 4))
}

// BackoffDefault15m: ExponentialBackOff stops after 15 minutes by default.
func BackoffDefault15m() error {
	return backoff.Retry(get, backoff.NewExponentialBackOff())
}

// BackoffNeverStops: MaxElapsedTime = 0 means it never stops.
func BackoffNeverStops() error {
	b := backoff.NewExponentialBackOff()
	b.MaxElapsedTime = 0
	return backoff.RetryNotify(get, b, func(error, time.Duration) {})
}

// BackoffConstant: ConstantBackOff never stops.
func BackoffConstant() error {
	return backoff.Retry(get, backoff.NewConstantBackOff(time.Second))
}

// BackoffWithContext3: WithContext keeps the count and observes the context.
func BackoffWithContext3(ctx context.Context) error {
	return backoff.Retry(get, backoff.WithContext(backoff.WithMaxRetries(backoff.NewConstantBackOff(time.Second), 2), ctx))
}

// BackoffData2: the generic RetryWithData with WithMaxRetries(b, 1).
func BackoffData2() (*http.Response, error) {
	return backoff.RetryWithData(func() (*http.Response, error) {
		return http.Get(url)
	}, backoff.WithMaxRetries(&backoff.ZeroBackOff{}, 1))
}

// BackoffV5Tries3: WithMaxTries(3) is 3 attempts in total.
func BackoffV5Tries3(ctx context.Context) (*http.Response, error) {
	return backoff5.Retry(ctx, func() (*http.Response, error) {
		return http.Get(url)
	}, backoff5.WithMaxTries(3))
}

// BackoffV5Default15m: v5 stops after 15 minutes by default.
func BackoffV5Default15m(ctx context.Context) (*http.Response, error) {
	return backoff5.Retry(ctx, func() (*http.Response, error) {
		return http.Get(url)
	})
}

// Attempts is a local function with the same name as retry-go's option.
func Attempts(n uint) retry.Option { return retry.Attempts(n) }

// LocalOptionNotRead: a local helper isn't read as retry-go's Attempts, so
// the library default stays, flagged as a default.
func LocalOptionNotRead() error {
	return retry.Do(get, Attempts(1))
}
