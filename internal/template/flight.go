package template

import (
	"context"
	"time"

	"golang.org/x/sync/singleflight"
)

// loadTimeout bounds a shared load. It is detached from any one caller, so it
// needs its own limit.
const loadTimeout = 5 * time.Second

// shared runs load once for all concurrent callers with the same key.
//
// The load runs on a context detached from the caller that started it: if that
// caller gives up, the others waiting on the same load must not fail with its
// cancellation. Each caller still stops waiting when its own ctx ends.
func shared[T any](ctx context.Context, g *singleflight.Group, key string, load func(context.Context) (T, error)) (T, error) {
	ch := g.DoChan(key, func() (any, error) {
		lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), loadTimeout)
		defer cancel()
		return load(lctx)
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			var zero T
			return zero, res.Err
		}
		return res.Val.(T), nil
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
}
