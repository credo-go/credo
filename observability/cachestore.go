package observability

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/credo-go/credo/cache"
)

// cacheStore opens a span around each operation of a cache.Store.
type cacheStore struct {
	store  cache.Store
	tracer trace.Tracer
	system attribute.KeyValue
}

// NewCacheStore returns s with a client span around each operation, for a
// store that is reached over the network: a call of a [cache.MemoryStore]
// takes less time than its span. system names the backend, such as valkey or
// redis.
//
// The span is named GET, SET or DELETE. It carries whether a read found its
// key and the kind of a failure, and never the key, which can hold what a
// client sent.
//
// It panics for a nil store, a nil provider and an empty system.
func NewCacheStore(s cache.Store, tp trace.TracerProvider, system string) cache.Store {
	switch {
	case s == nil:
		panic("observability: NewCacheStore: nil cache.Store")
	case tp == nil:
		panic("observability: NewCacheStore: nil trace.TracerProvider")
	case system == "":
		panic("observability: NewCacheStore: the system is empty; name the backend, such as valkey")
	}
	return &cacheStore{store: s, tracer: tp.Tracer(scopeName), system: attribute.String("db.system.name", system)}
}

func (c *cacheStore) start(ctx context.Context, op string) (context.Context, trace.Span) {
	return c.tracer.Start(ctx, op, trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(c.system, attribute.String("db.operation.name", op)))
}

// Get implements cache.Store.
func (c *cacheStore) Get(ctx context.Context, key string) (value []byte, found bool, err error) {
	ctx, span := c.start(ctx, "GET")
	defer func() { endCallSpan(span, err) }()
	value, found, err = c.store.Get(ctx, key)
	if err == nil {
		span.SetAttributes(attribute.Bool("credo.cache.hit", found))
	}
	return value, found, err
}

// Set implements cache.Store.
func (c *cacheStore) Set(ctx context.Context, key string, value []byte, ttl time.Duration) (err error) {
	ctx, span := c.start(ctx, "SET")
	defer func() { endCallSpan(span, err) }()
	return c.store.Set(ctx, key, value, ttl)
}

// Delete implements cache.Store.
func (c *cacheStore) Delete(ctx context.Context, key string) (err error) {
	ctx, span := c.start(ctx, "DELETE")
	defer func() { endCallSpan(span, err) }()
	return c.store.Delete(ctx, key)
}
