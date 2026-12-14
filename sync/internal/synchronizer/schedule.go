package synchronizer

import (
	"context"
	"time"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
)

// Daemon starts with an empty catalogue, then schedules one source at a time until
// cancellation. A source's next interval starts when its current run ends.
func (s Service) Daemon(ctx context.Context, cfg config.Config) error {
	if err := s.initialize(ctx); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	defer s.Close()
	schedule(ctx, cfg, wallClock{}, func(ctx context.Context, source config.Source) {
		summary := s.syncSource(ctx, source)
		if s.Logger != nil {
			summary.Log(s.Logger.With("source", source.Name), "Scheduled synchronization completed")
		}
	})
	return nil
}

type scheduleClock interface {
	now() time.Time
	wait(context.Context, time.Time)
}

type wallClock struct{}

func (wallClock) now() time.Time { return time.Now() }

func (wallClock) wait(ctx context.Context, deadline time.Time) {
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
}

func schedule(ctx context.Context, cfg config.Config, clock scheduleClock, run func(context.Context, config.Source)) {
	type scheduledSource struct {
		source   config.Source
		next     time.Time
		interval time.Duration
	}
	var sources []scheduledSource
	start := clock.now()
	for _, source := range cfg.Sources {
		if !source.Enabled {
			continue
		}
		interval := source.Interval
		if interval <= 0 {
			interval = cfg.SyncInterval
		}
		if interval <= 0 {
			interval = time.Hour
		}
		sources = append(sources, scheduledSource{source: source, next: start, interval: interval})
	}
	if len(sources) == 0 {
		<-ctx.Done()
		return
	}
	for ctx.Err() == nil {
		next := &sources[0]
		for i := 1; i < len(sources); i++ {
			if sources[i].next.Before(next.next) {
				next = &sources[i]
			}
		}
		if next.next.After(clock.now()) {
			clock.wait(ctx, next.next)
			continue
		}
		run(ctx, next.source)
		next.next = clock.now().Add(next.interval)
	}
}
