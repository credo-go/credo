package httpclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// RetryConfig configures the retry transport (see [WithRetry] and
// [NewRetryTransport]). A zero field selects its default, so passing no
// config is the same as passing the zero value.
type RetryConfig struct {
	// MaxAttempts is the total number of attempts including the first.
	// Default 3 (one initial attempt plus two retries).
	MaxAttempts int

	// MinDelay is the backoff ceiling for the first retry. Default 100ms.
	MinDelay time.Duration

	// MaxDelay caps the backoff ceiling, and bounds the wait a Retry-After
	// may ask for. Default 2s.
	MaxDelay time.Duration

	// RetryIf reports whether a request should be retried after the given
	// response or transport error (exactly one of resp/err is non-nil).
	// It receives the caller's original request — implementations must not
	// read its Body, which has already been consumed by the first attempt.
	// Default [DefaultRetryIf].
	RetryIf func(req *http.Request, resp *http.Response, err error) bool
}

// The values the zero fields of a [RetryConfig] select.
const (
	defaultRetryMaxAttempts = 3
	defaultRetryMinDelay    = 100 * time.Millisecond
	defaultRetryMaxDelay    = 2 * time.Second
)

// DefaultRetryIf reports whether a request should be retried:
// idempotent method AND (transport error OR 5xx response), never after
// context cancellation or deadline expiry.
//
// Idempotent methods are GET, HEAD, OPTIONS, TRACE, PUT, DELETE, and QUERY.
// Anything else — POST in particular — is never retried by default:
// retrying a non-idempotent request can duplicate side effects (double
// payments). Callers with idempotency keys can opt in via
// [RetryConfig.RetryIf]. A 429 response is not retried either; override
// RetryIf to change that.
func DefaultRetryIf(req *http.Request, resp *http.Response, err error) bool {
	if err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return false
	}
	switch req.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions,
		http.MethodTrace, http.MethodPut, http.MethodDelete, methodQuery:
	default:
		return false
	}
	if err != nil {
		return true
	}
	return resp != nil && resp.StatusCode >= 500
}

// NewRetryTransport wraps base with retry-with-backoff behavior. A zero
// field of the config selects its default, and no config is the zero value:
// three attempts, a first backoff ceiling of 100ms capped at 2s, and
// [DefaultRetryIf].
//
// Backoff between attempts is full-jitter exponential: a uniformly random
// duration in [0, min(MaxDelay, MinDelay·2^(attempt-1))). Waits abort
// immediately when the request context is done, returning the context's
// error.
//
// A retried 503 or 429 that carries Retry-After (delay seconds or an HTTP
// date) waits as long as it asks instead, when that fits within MaxDelay and
// ends before the request context's deadline. A longer one is not waited
// for: the response is returned as the last one, as an exhausted retry
// returns it. An unparsable value falls back to the backoff.
//
// A request with a body is retried only when req.GetBody is set (the stdlib
// sets it automatically for *bytes.Buffer, *bytes.Reader, and
// *strings.Reader bodies). Without GetBody, the first response or error is
// returned as-is — a request is never silently re-sent with a half-consumed
// body.
//
// When attempts are exhausted, the last response (or error) is returned
// unchanged: a final 503 arrives as (resp, nil), exactly like the stdlib.
// The response body of a discarded attempt is drained (up to a small cap)
// and closed so the underlying connection can be reused.
//
// A nil base defaults to [http.DefaultTransport].
func NewRetryTransport(base http.RoundTripper, cfg ...RetryConfig) http.RoundTripper {
	var config RetryConfig
	if len(cfg) > 0 {
		config = cfg[0]
	}
	config = normalizeRetryConfig(config)
	if base == nil {
		base = http.DefaultTransport
	}
	return &retryTransport{base: base, cfg: config}
}

func normalizeRetryConfig(config RetryConfig) RetryConfig {
	if config.MaxAttempts <= 0 {
		config.MaxAttempts = defaultRetryMaxAttempts
	}
	if config.MinDelay <= 0 {
		config.MinDelay = defaultRetryMinDelay
	}
	if config.MaxDelay <= 0 {
		config.MaxDelay = defaultRetryMaxDelay
	}
	if config.RetryIf == nil {
		config.RetryIf = DefaultRetryIf
	}
	return config
}

type retryTransport struct {
	base http.RoundTripper
	cfg  RetryConfig
}

// attemptKey is the context key under which the retry transport records the
// current attempt, so the logging transport can report it without coupling
// the two.
type attemptKey struct{}

// attempt is what the retry transport records for one attempt: its number
// (1-based) and the wait that preceded it (zero for the first).
type attempt struct {
	n    int
	wait time.Duration
}

func withAttempt(ctx context.Context, a attempt) context.Context {
	return context.WithValue(ctx, attemptKey{}, a)
}

// attemptFromContext returns the attempt recorded by the retry transport,
// reporting whether one is present.
func attemptFromContext(ctx context.Context) (attempt, bool) {
	a, ok := ctx.Value(attemptKey{}).(attempt)
	return a, ok
}

func (t *retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	// A body without GetBody cannot be replayed — single shot, returned
	// as-is.
	replayable := req.Body == nil || req.Body == http.NoBody || req.GetBody != nil

	var wait time.Duration
	for n := 1; ; n++ {
		attemptReq := req.Clone(withAttempt(ctx, attempt{n: n, wait: wait}))
		if n > 1 && req.GetBody != nil {
			body, err := req.GetBody()
			if err != nil {
				// The previous attempt's response is already discarded;
				// the body error is all we have.
				return nil, fmt.Errorf("httpclient: replay request body: %w", err)
			}
			attemptReq.Body = body
		}

		resp, err := t.base.RoundTrip(attemptReq)
		if !replayable || n >= t.cfg.MaxAttempts || !t.cfg.RetryIf(req, resp, err) {
			return resp, err
		}

		wait = backoffDelay(t.cfg, n)
		if asked, ok := retryAfter(resp); ok {
			if !t.fits(ctx, asked) {
				// The server is not back within the bound: the response is
				// the last one, as an exhausted retry returns it.
				return resp, nil
			}
			wait = asked
		}

		// This attempt is discarded — drain and close its body so the
		// connection can be reused, then wait.
		drainAndClose(resp)
		if werr := sleepBackoff(ctx, wait); werr != nil {
			return nil, werr
		}
	}
}

// fits reports whether a Retry-After wait is within MaxDelay and ends before
// the context's deadline, if it has one.
func (t *retryTransport) fits(ctx context.Context, wait time.Duration) bool {
	if wait > t.cfg.MaxDelay {
		return false
	}
	deadline, ok := ctx.Deadline()
	return !ok || time.Until(deadline) > wait
}

// retryAfter returns the wait the Retry-After of a 503 or 429 response asks
// for (RFC 9110 §10.2.3, RFC 6585 §4), reporting whether it has a valid one.
func retryAfter(resp *http.Response) (time.Duration, bool) {
	if resp == nil || (resp.StatusCode != http.StatusServiceUnavailable &&
		resp.StatusCode != http.StatusTooManyRequests) {
		return 0, false
	}
	return parseRetryAfter(resp.Header, time.Now())
}

// parseRetryAfter reads a Retry-After header as delay seconds or an HTTP
// date, relative to now; a date in the past is no wait. A missing, negative
// or malformed value reports false.
func parseRetryAfter(h http.Header, now time.Time) (time.Duration, bool) {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0, false
	}
	if secs, err := strconv.ParseInt(v, 10, 64); err == nil {
		if secs < 0 || secs > maxRetryAfterSeconds {
			return 0, false
		}
		return time.Duration(secs) * time.Second, true
	}
	if when, err := http.ParseTime(v); err == nil {
		return max(when.Sub(now), 0), true
	}
	return 0, false
}

// maxRetryAfterSeconds keeps a delay-seconds value from overflowing a
// time.Duration; any value near it is beyond every MaxDelay anyway.
const maxRetryAfterSeconds = int64(time.Duration(1<<63-1) / time.Second)

// backoffCeiling returns the exclusive upper bound of the full-jitter window
// for the given failed attempt (1-based): min(MaxDelay, MinDelay·2^(attempt-1)).
func backoffCeiling(cfg RetryConfig, attempt int) time.Duration {
	ceiling := cfg.MinDelay
	for i := 1; i < attempt; i++ {
		ceiling *= 2
		// The overflow check (<= 0) guards very high attempt counts from
		// wrapping the shift negative.
		if ceiling >= cfg.MaxDelay || ceiling <= 0 {
			ceiling = cfg.MaxDelay
			break
		}
	}
	// Cap the first attempt too: the doubling loop never runs for attempt 1, so
	// without this a MinDelay above MaxDelay would leak an uncapped ceiling,
	// contradicting the documented min(MaxDelay, …).
	ceiling = min(ceiling, cfg.MaxDelay)
	return ceiling
}

// backoffDelay returns the full-jitter backoff after the given failed attempt
// (1-based): a uniformly random duration in [0, backoffCeiling(cfg, attempt)).
func backoffDelay(cfg RetryConfig, attempt int) time.Duration {
	return rand.N(backoffCeiling(cfg, attempt)) //nolint:gosec // Retry jitter is not security-sensitive randomness.
}

// sleepBackoff waits for the given delay, aborting immediately with the
// context's error when ctx is done.
func sleepBackoff(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// drainLimit caps how much of a discarded response body is read before
// closing. Beyond the cap the connection is dropped instead of reused —
// cheaper than slurping an arbitrarily large body.
const drainLimit = 4 << 10

func drainAndClose(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, drainLimit))
	_ = resp.Body.Close()
}
