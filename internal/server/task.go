package server

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"time"

	"fnos-lumix-sync/internal/lumixsync"
	"fnos-lumix-sync/internal/syncengine"
	"fnos-lumix-sync/internal/syncsource"
)

type cameraSession struct {
	device lumixsync.Device
	token  string
}
type taskRunner func(context.Context, Config, cameraSession, string, func(syncengine.Progress)) (syncengine.Progress, error)

func (runtime *Runtime) StartTask() error {
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if runtime.task.State == "running" {
		return errors.New("a sync task is already running")
	}
	if runtime.pairCancel != nil {
		return errors.New("pairing is in progress")
	}
	if runtime.camera == nil || runtime.camera.token == "" || runtime.camera.device.UDN == "" {
		return errors.New("a camera session is required")
	}
	if runtime.config.TargetDirectory == "" || runtime.configPath == "" {
		return errors.New("target directory and persistent state directory are required")
	}
	ctx, cancel := context.WithCancel(context.Background())
	runtime.cancel = cancel
	runtime.task = TaskStatus{State: "running", StartedAt: time.Now().UTC()}
	config, camera := runtime.config, *runtime.camera
	statePath := filepath.Join(filepath.Dir(runtime.configPath), "sync-state.json")
	go runtime.executeTask(ctx, config, camera, statePath)
	return nil
}

func (runtime *Runtime) executeTask(ctx context.Context, config Config, camera cameraSession, statePath string) {
	update := func(progress syncengine.Progress) {
		runtime.mu.Lock()
		runtime.task.Discovered, runtime.task.Completed, runtime.task.Skipped, runtime.task.Failed = progress.Discovered, progress.Completed, progress.Skipped, progress.Failed
		runtime.mu.Unlock()
	}
	progress, err := runtime.runTask(ctx, config, camera, statePath, update)
	wasCancelled := ctx.Err() != nil
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	runtime.task.Discovered, runtime.task.Completed, runtime.task.Skipped, runtime.task.Failed = progress.Discovered, progress.Completed, progress.Skipped, progress.Failed
	runtime.task.FinishedAt = time.Now().UTC()
	runtime.task.CancelActive = false
	if runtime.cancel != nil {
		runtime.cancel()
		runtime.cancel = nil
	}
	switch {
	case wasCancelled:
		runtime.task.State = "cancelled"
	case err != nil || progress.Failed > 0:
		runtime.task.State = "failed"
		runtime.task.LastError = "同步失败；请检查相机状态、网络与目标目录。"
	default:
		runtime.task.State = "completed"
	}
}

func runCameraTask(ctx context.Context, config Config, camera cameraSession, statePath string, update func(syncengine.Progress)) (syncengine.Progress, error) {
	ip := net.ParseIP(camera.device.Address)
	if ip == nil {
		return syncengine.Progress{}, errors.New("invalid camera IP")
	}
	cameraClient, err := lumixsync.NewClient("http://"+net.JoinHostPort(ip.String(), "80"), nil)
	if err != nil {
		return syncengine.Progress{}, err
	}
	if _, err := cameraClient.GetState(ctx, camera.token); err != nil {
		return syncengine.Progress{}, err
	}
	gallery, err := lumixsync.NewGalleryClient("http://"+net.JoinHostPort(ip.String(), "60606"), nil)
	if err != nil {
		return syncengine.Progress{}, err
	}
	media, err := lumixsync.NewMediaClient(ip.String(), camera.token, nil)
	if err != nil {
		return syncengine.Progress{}, err
	}
	store, err := syncengine.OpenStore(statePath)
	if err != nil {
		return syncengine.Progress{}, err
	}
	source := &syncsource.Source{Gallery: gallery, Media: media, ObjectID: "0", IncludeRAW: config.SyncType == "photos-and-raw"}
	engine, err := syncengine.New(source, store, syncengine.Config{CameraID: camera.device.UDN, TargetDir: config.TargetDirectory, Concurrency: config.Concurrency, OnProgress: update})
	if err != nil {
		return syncengine.Progress{}, err
	}
	return engine.Sync(ctx)
}
