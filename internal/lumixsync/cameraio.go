package lumixsync

import (
	"context"
	"errors"
	"sync"
)

// ErrCameraIOBusy reports that another camera request already owns the camera
// I/O coordinator. Callers that can safely skip a keepalive use TryDo to avoid
// waiting behind an active request.
var ErrCameraIOBusy = errors.New("camera request already in progress")

type cameraIOHeldKey struct{}
type quietCameraRequestKey struct{}

// CameraIO serializes every request sent to a camera. LUMIX firmware resets or
// rejects connections when commands, UPnP Browse, and media transfers overlap.
//
// Do waits for exclusive access. Begin holds exclusive access across a media
// stream; the returned context is marked as already holding the lease so the
// synchronous keepalive issued from the media read loop can reuse it without
// deadlocking. TryDo skips instead of waiting when another request is active.
type CameraIO struct {
	once sync.Once
	gate chan struct{}
}

func NewCameraIO() *CameraIO {
	return &CameraIO{gate: make(chan struct{}, 1)}
}

func (io *CameraIO) channel() chan struct{} {
	io.once.Do(func() {
		if io.gate == nil {
			io.gate = make(chan struct{}, 1)
		}
	})
	return io.gate
}

func (io *CameraIO) Do(ctx context.Context, fn func(context.Context) error) error {
	if fn == nil {
		return nil
	}
	if io == nil || cameraIOHeld(ctx, io) {
		return fn(ctx)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	gate := io.channel()
	select {
	case gate <- struct{}{}:
		defer func() { <-gate }()
		return fn(context.WithValue(ctx, cameraIOHeldKey{}, io))
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (io *CameraIO) TryDo(ctx context.Context, fn func(context.Context) error) error {
	if fn == nil {
		return nil
	}
	if io == nil || cameraIOHeld(ctx, io) {
		return fn(ctx)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	gate := io.channel()
	select {
	case gate <- struct{}{}:
		defer func() { <-gate }()
		return fn(context.WithValue(ctx, cameraIOHeldKey{}, io))
	default:
		return ErrCameraIOBusy
	}
}

// Begin acquires the camera I/O lease and returns a context marked with that
// ownership plus an idempotent release callback.
func (io *CameraIO) Begin(ctx context.Context) (context.Context, func(), error) {
	if io == nil || cameraIOHeld(ctx, io) {
		return ctx, func() {}, nil
	}
	if err := ctx.Err(); err != nil {
		return ctx, func() {}, err
	}
	gate := io.channel()
	select {
	case gate <- struct{}{}:
		owned := context.WithValue(ctx, cameraIOHeldKey{}, io)
		var once sync.Once
		release := func() { once.Do(func() { <-gate }) }
		return owned, release, nil
	case <-ctx.Done():
		return ctx, func() {}, ctx.Err()
	}
}

func cameraIOHeld(ctx context.Context, io *CameraIO) bool {
	if ctx == nil || io == nil {
		return false
	}
	held, _ := ctx.Value(cameraIOHeldKey{}).(*CameraIO)
	return held == io
}

func withQuietCameraRequest(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, quietCameraRequestKey{}, true)
}

func isQuietCameraRequest(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	quiet, _ := ctx.Value(quietCameraRequestKey{}).(bool)
	return quiet
}
