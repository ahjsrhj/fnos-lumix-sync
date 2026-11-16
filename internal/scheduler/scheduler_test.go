package scheduler

import (
	"context"
	"errors"
	"testing"
	"time"
)

type fakePoller struct{ calls chan struct{} }

func (poller *fakePoller) Poll(ctx context.Context) error {
	select {
	case poller.calls <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestSchedulerIsDisabledByDefault(t *testing.T) {
	scheduler := New(Config{}, &fakePoller{}, nil)
	if !errors.Is(scheduler.Run(context.Background()), ErrDisabled) {
		t.Fatal("automatic scheduling must be disabled by default")
	}
}

func TestSchedulerPollsOnlyAfterIntervalAndStops(t *testing.T) {
	poller := &fakePoller{calls: make(chan struct{}, 1)}
	scheduler := New(Config{Enabled: true, Interval: time.Millisecond, MaxInterval: time.Millisecond * 2}, poller, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := scheduler.Run(ctx)
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		t.Fatalf("unexpected scheduler result: %v", err)
	}
	select {
	case <-poller.calls:
	default:
		t.Fatal("scheduler did not poll")
	}
}
