package app

import (
	"context"
	"time"
)

const monitorInterval = 15 * time.Second

// runMonitor probes Postgres and Redis and reports whether each is reachable.
func (a *App) runMonitor(ctx context.Context) {
	probes := map[string]func(context.Context) error{
		"postgres": a.dbPool.Ping,
		"redis":    func(ctx context.Context) error { return a.redisClient.Ping(ctx).Err() },
	}

	probe := func() {
		for name, fn := range probes {
			pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			err := fn(pctx)
			cancel()
			if ctx.Err() != nil {
				return
			}
			a.metrics.SetDependencyUp(name, err == nil)
		}
	}

	probe()
	ticker := time.NewTicker(monitorInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			probe()
		}
	}
}
