package cachetest

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/credo-go/credo/cache"
)

// Op names an operation of a store.
type Op string

// The operations of a [cache.Store].
const (
	OpGet    Op = "get"
	OpSet    Op = "set"
	OpDelete Op = "delete"
)

// FaultStore is a [cache.Store] over another one that fails and delays its
// operations on demand and counts them. It is safe for concurrent use.
type FaultStore struct {
	inner cache.Store

	mu     sync.Mutex
	errs   map[Op]error
	delays map[Op]time.Duration
	calls  map[Op]int
}

// NewFaultStore returns a store that passes every operation to inner until
// [FaultStore.Fail] or [FaultStore.Delay] says otherwise.
func NewFaultStore(inner cache.Store) *FaultStore {
	if inner == nil {
		panic("cachetest: NewFaultStore: nil store")
	}
	return &FaultStore{inner: inner, errs: map[Op]error{}, delays: map[Op]time.Duration{}, calls: map[Op]int{}}
}

// Fail makes each of ops return err, without reaching the inner store. A nil
// err ends it. With no ops it applies to all.
func (s *FaultStore) Fail(err error, ops ...Op) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, op := range orAll(ops) {
		s.errs[op] = err
	}
}

// Delay makes each of ops wait for d first; an operation whose context ends
// meanwhile returns the context's error. Zero ends it. With no ops it applies
// to all.
func (s *FaultStore) Delay(d time.Duration, ops ...Op) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, op := range orAll(ops) {
		s.delays[op] = d
	}
}

// Calls returns how often op was called, failures included.
func (s *FaultStore) Calls(op Op) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[op]
}

func orAll(ops []Op) []Op {
	if len(ops) == 0 {
		return []Op{OpGet, OpSet, OpDelete}
	}
	for _, op := range ops {
		if op != OpGet && op != OpSet && op != OpDelete {
			panic(fmt.Sprintf("cachetest: FaultStore: no operation %q", op))
		}
	}
	return ops
}

func (s *FaultStore) before(ctx context.Context, op Op) error {
	s.mu.Lock()
	s.calls[op]++
	err, delay := s.errs[op], s.delays[op]
	s.mu.Unlock()
	if delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}

// Get implements [cache.Store].
func (s *FaultStore) Get(ctx context.Context, key string) ([]byte, bool, error) {
	if err := s.before(ctx, OpGet); err != nil {
		return nil, false, err
	}
	return s.inner.Get(ctx, key)
}

// Set implements [cache.Store].
func (s *FaultStore) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if err := s.before(ctx, OpSet); err != nil {
		return err
	}
	return s.inner.Set(ctx, key, value, ttl)
}

// Delete implements [cache.Store].
func (s *FaultStore) Delete(ctx context.Context, key string) error {
	if err := s.before(ctx, OpDelete); err != nil {
		return err
	}
	return s.inner.Delete(ctx, key)
}
