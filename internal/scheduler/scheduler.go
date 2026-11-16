package scheduler

import (
	"context"
	"errors"
	"time"
)

var ErrDisabled = errors.New("automatic scheduling is disabled")

type Config struct {
	Enabled     bool
	Interval    time.Duration
	MaxInterval time.Duration
}

type Poller interface {
	Poll(context.Context) error
}

type Scheduler struct {
	config  Config
	poller  Poller
	onError func(error)
}

func New(config Config, poller Poller, onError func(error)) *Scheduler {
	if config.Interval <= 0 {
		config.Interval = 15 * time.Minute
	}
	if config.MaxInterval < config.Interval {
		config.MaxInterval = 4 * time.Hour
	}
	return &Scheduler{config: config, poller: poller, onError: onError}
}

func (scheduler *Scheduler) Run(ctx context.Context) error {
	if !scheduler.config.Enabled {
		return ErrDisabled
	}
	if scheduler.poller == nil {
		return errors.New("automatic scheduler poller is not configured")
	}
	interval := scheduler.config.Interval
	for {
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return ctx.Err()
		case <-timer.C:
		}
		if err := scheduler.poller.Poll(ctx); err != nil {
			if scheduler.onError != nil {
				scheduler.onError(err)
			}
			interval *= 2
			if interval > scheduler.config.MaxInterval {
				interval = scheduler.config.MaxInterval
			}
			continue
		}
		interval = scheduler.config.Interval
	}
}
