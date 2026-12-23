package ratelimit

import (
	"fmt"
	"net/http"
	"net/netip"
	"strconv"
	"time"

	"github.com/sethvargo/go-limiter"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/middleware"
)

const (
	headerRateLimitLimit     = "X-RateLimit-Limit"
	headerRateLimitRemaining = "X-RateLimit-Remaining"
	headerRateLimitReset     = "X-RateLimit-Reset"
	headerRetryAfter         = "Retry-After"
	maxUnixNano              = uint64(1<<63 - 1)
)

// Config defines configuration for the rate-limiting [Middleware]. A zero
// field selects its default.
type Config struct {
	// Skipper defines a function to skip middleware.
	// Default: no request is skipped.
	Skipper middleware.Skipper

	// Store is the backing limiter store. A store passed in stays its
	// owner's: the middleware never closes it.
	// Default: an in-memory store with Tokens/Interval, created by each
	// Middleware call.
	Store limiter.Store

	// Tokens is the number of allowed requests per interval.
	// Default: 60.
	Tokens uint64

	// Interval is the refill interval.
	// Default: 1 minute.
	Interval time.Duration

	// MaxKeys bounds the keys the default in-memory store holds. When it is
	// full, a new key displaces one of the keys that have spent least of their
	// budget. A Store passed in keeps its own bounds.
	// Default: 100,000.
	MaxKeys int

	// KeyFunc builds a limiter key from the request context. The default
	// in-memory store keeps a key longer than 64 bytes as its SHA-256.
	// Default: the client's address from c.Request().RealIP(), an IPv6 address
	// as its /64 network, which is what one client is given.
	KeyFunc func(ctx *credo.Context) (string, error)

	// InternalErrorHandler handles internal limiter/key errors (key
	// extraction failure, store failure). Over-limit responses go through
	// DeniedHandler instead.
	// Default: 500, with the error attached as the internal error.
	InternalErrorHandler func(ctx *credo.Context, err error) error

	// DeniedHandler handles over-limit responses.
	// Default: 429.
	DeniedHandler func(ctx *credo.Context, limit, remaining uint64, reset time.Time) error
}

// The limits a zero Tokens, Interval and MaxKeys select.
const (
	defaultTokens   = 60
	defaultInterval = time.Minute
	defaultMaxKeys  = 100_000
)

// Middleware returns token-bucket rate-limiting middleware, keyed by client IP
// unless Config.KeyFunc says otherwise. A negative Config.MaxKeys panics.
//
// The returned middleware holds one store, shared by every route and group it
// is attached to: one Middleware value attached to two routes spends one
// budget per key, while two Middleware calls keep two budgets. Without
// Config.Store, the middleware creates an in-memory store that runs no
// goroutine — expired buckets are swept inline during Take — so it holds
// nothing the App must release, and is not a component: its memory goes with
// the middleware. A store passed in through Config.Store stays its owner's to
// close.
func Middleware(cfg ...Config) credo.Middleware {
	var config Config
	if len(cfg) > 0 {
		config = cfg[0]
	}
	config = normalizeConfig(config)
	if config.Store == nil {
		config.Store = newInMemoryRateLimitStore(config.Tokens, config.Interval, config.MaxKeys)
	}
	return buildMiddleware(config)
}

func buildMiddleware(config Config) credo.Middleware {
	return func(next credo.Handler) credo.Handler {
		return func(ctx *credo.Context) error {
			if config.Skipper(ctx) {
				return next(ctx)
			}

			key, err := config.KeyFunc(ctx)
			if err != nil {
				return config.InternalErrorHandler(ctx, fmt.Errorf("rate limit key: %w", err))
			}

			limit, remaining, reset, ok, err := config.Store.Take(ctx.Context(), key)
			if err != nil {
				return config.InternalErrorHandler(ctx, fmt.Errorf("rate limit take: %w", err))
			}

			reset = min(reset, maxUnixNano)
			resetTime := time.Unix(0, int64(reset)).UTC()
			headers := ctx.Response().Header()
			headers.Set(headerRateLimitLimit, strconv.FormatUint(limit, 10))
			headers.Set(headerRateLimitRemaining, strconv.FormatUint(remaining, 10))
			resetStr := resetTime.Format(time.RFC1123)
			headers.Set(headerRateLimitReset, resetStr)

			if !ok {
				headers.Set(headerRetryAfter, resetStr)
				if config.DeniedHandler != nil {
					return config.DeniedHandler(ctx, limit, remaining, resetTime)
				}
				return credo.NewHTTPError(http.StatusTooManyRequests)
			}

			return next(ctx)
		}
	}
}

func normalizeConfig(config Config) Config {
	if config.Skipper == nil {
		config.Skipper = neverSkip
	}
	if config.Tokens == 0 {
		config.Tokens = defaultTokens
	}
	if config.Interval <= 0 {
		config.Interval = defaultInterval
	}
	if config.MaxKeys < 0 {
		panic(fmt.Sprintf("ratelimit: Middleware: Config.MaxKeys is %d; it must be positive, or 0 for the default of %d", config.MaxKeys, defaultMaxKeys))
	}
	if config.MaxKeys == 0 {
		config.MaxKeys = defaultMaxKeys
	}
	if config.KeyFunc == nil {
		config.KeyFunc = keyFromContext
	}
	if config.InternalErrorHandler == nil {
		config.InternalErrorHandler = defaultErrorHandler
	}

	return config
}

// neverSkip is the Skipper a nil Config.Skipper selects.
func neverSkip(*credo.Context) bool {
	return false
}

func defaultErrorHandler(_ *credo.Context, err error) error {
	return credo.ErrInternalServerError.WithInternal(err)
}

// keyFromContext is the KeyFunc a nil Config.KeyFunc selects. A client whose
// address is not known is refused: one shared key would let any of them spend
// the budget of all.
func keyFromContext(ctx *credo.Context) (string, error) {
	value := ctx.Request().RealIP()
	addr, err := netip.ParseAddr(value)
	if err != nil {
		return "", fmt.Errorf("the client address %q is not an IP address; behind a proxy that connects through a Unix socket, "+
			`trust it with credo.WithTrustedProxies("unix"), else set Config.KeyFunc`, value)
	}
	if addr.Is4() {
		return value, nil
	}
	return netip.PrefixFrom(addr, 64).Masked().String(), nil
}
