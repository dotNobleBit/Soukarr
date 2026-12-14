package synchronizer

import (
	"context"
	"reflect"
	"testing"
	"time"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/providers"
)

type fakeClock struct {
	at time.Time
}

func (c *fakeClock) now() time.Time                         { return c.at }
func (c *fakeClock) wait(_ context.Context, next time.Time) { c.at = next }

func TestScheduleRunsImmediatelyAndUsesEffectiveIntervals(t *testing.T) {
	start := time.Unix(0, 0)
	clock := &fakeClock{at: start}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a, b, off := source("A"), source("B"), source("Off")
	a.Interval = 10 * time.Second
	off.Enabled = false
	cfg := config.Config{Sources: []config.Source{a, b, off}, SyncInterval: 15 * time.Second}
	type run struct {
		name   string
		second int64
	}
	var actual []run
	schedule(ctx, cfg, clock, func(_ context.Context, s config.Source) {
		actual = append(actual, run{s.Name, clock.at.Unix()})
		if len(actual) == 7 {
			cancel()
		}
	})
	want := []run{{"A", 0}, {"B", 0}, {"A", 10}, {"B", 15}, {"A", 20}, {"A", 30}, {"B", 30}}
	if !reflect.DeepEqual(actual, want) {
		t.Fatalf("schedule = %v, want %v", actual, want)
	}
}

func TestDaemonStartsDiscoveryAndStopsCleanly(t *testing.T) {
	a := source("Daemon")
	started := make(chan struct{})
	p := &fakeProvider{discover: func(ctx context.Context) ([]providers.Artifact, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	svc := setup(t, map[string]*fakeProvider{a.Name: p})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- svc.Daemon(ctx, config.Config{Sources: []config.Source{a}, SyncInterval: time.Hour})
	}()
	<-started
	cancel()
	if err := <-done; err != nil || len(catalogue(t, svc.RuntimeDir)) != 0 {
		t.Fatalf("daemon shutdown = %v", err)
	}
}
