package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"fnos-lumix-sync/internal/lumixsync"
	"fnos-lumix-sync/internal/syncengine"
	"fnos-lumix-sync/internal/syncsource"
)

type TaskOptions struct {
	Mode    string   `json:"mode,omitempty"`
	ItemIDs []string `json:"itemIds,omitempty"`
}

type cameraSession struct {
	device         lumixsync.Device
	token          string
	sessionless    bool
	io             *lumixsync.CameraIO
	syncMode       string
	selectedIDs    map[string]bool
	preloadedItems []lumixsync.GalleryItem
}
type taskRunner func(context.Context, Config, cameraSession, string, func(syncengine.Progress)) (syncengine.Progress, error)

func (runtime *Runtime) StartTask() error {
	return runtime.StartTaskWithOptions(TaskOptions{})
}

func (runtime *Runtime) StartTaskWithOptions(options TaskOptions) error {
	return runtime.StartTaskForUser(context.Background(), GatewayUser{}, options)
}

func (runtime *Runtime) StartTaskForUser(reqCtx context.Context, user GatewayUser, options TaskOptions) error {
	mode := strings.TrimSpace(options.Mode)
	if mode == "" {
		mode = "incremental"
	}
	if mode != "incremental" && mode != "full" && mode != "selected" {
		return errors.New("sync mode must be incremental, full, or selected")
	}
	var selected map[string]bool
	if mode == "selected" {
		selected = make(map[string]bool, len(options.ItemIDs))
		for _, id := range options.ItemIDs {
			trimmed := strings.TrimSpace(id)
			if trimmed != "" {
				selected[trimmed] = true
			}
		}
		if len(selected) == 0 {
			return errors.New("please select at least one media item to sync")
		}
	}
	if targetDir := runtime.Config().TargetDirectory; targetDir != "" {
		if err := runtime.validateTargetDirectoryAccess(reqCtx, user, targetDir); err != nil {
			return err
		}
	}
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if runtime.task.State == "running" {
		return errors.New("a sync task is already running")
	}
	if runtime.pairCancel != nil {
		return errors.New("pairing is in progress")
	}
	if !runtime.pairing.Paired || !runtime.pairing.Connected {
		return errors.New("camera session is disconnected; pair the camera again")
	}
	if runtime.camera == nil || (!runtime.camera.sessionless && runtime.camera.token == "") || runtime.camera.device.UDN == "" {
		return errors.New("a camera session is required")
	}
	if runtime.config.TargetDirectory == "" || runtime.configPath == "" {
		return errors.New("target directory and persistent state directory are required")
	}
	ctx, cancel := context.WithCancel(context.Background())
	runtime.cancel = cancel
	runtime.task = TaskStatus{
		State:     "running",
		Phase:     "正在切换相机到回放模式并等待媒体库就绪…",
		StartedAt: time.Now().UTC(),
	}
	config, camera := runtime.config, *runtime.camera
	camera.io = runtime.cameraIO
	camera.syncMode = mode
	camera.selectedIDs = selected
	if mode == "selected" {
		if preloaded, ok := runtime.lookupCachedGalleryItems(runtime.pairRun, selected); ok {
			camera.preloadedItems = preloaded
		}
	}
	statePath := filepath.Join(filepath.Dir(runtime.configPath), "sync-state.json")
	runtime.logs.Info("sync", "同步任务已启动", map[string]string{
		"mode":        mode,
		"concurrency": strconv.Itoa(config.Concurrency),
		"syncType":    config.SyncType,
		"targetSet":   fmt.Sprintf("%t", config.TargetDirectory != ""),
		"camera":      camera.device.Address,
		"udn":         camera.device.UDN,
		"selected":    strconv.Itoa(len(selected)),
	})
	go runtime.executeTask(ctx, config, camera, statePath)
	return nil
}

func (runtime *Runtime) executeTask(ctx context.Context, config Config, camera cameraSession, statePath string) {
	update := func(progress syncengine.Progress) {
		var event *syncengine.FileProgress
		runtime.mu.Lock()
		runtime.task.Phase = ""
		runtime.task.Discovered, runtime.task.Completed, runtime.task.Skipped, runtime.task.Failed = progress.Discovered, progress.Completed, progress.Skipped, progress.Failed
		if progress.Current != nil {
			current := *progress.Current
			runtime.task.Current = &current
		} else {
			runtime.task.Current = nil
		}
		if progress.Event != nil {
			completed := *progress.Event
			runtime.task.Files = append(runtime.task.Files, completed)
			if len(runtime.task.Files) > 1000 {
				runtime.task.Files = append([]syncengine.FileProgress(nil), runtime.task.Files[len(runtime.task.Files)-1000:]...)
			}
			event = &completed
		}
		runtime.mu.Unlock()
		if event != nil {
			fields := map[string]string{
				"file":        event.FileName,
				"state":       event.State,
				"index":       strconv.Itoa(event.Index),
				"total":       strconv.Itoa(event.Total),
				"size":        strconv.FormatInt(event.Size, 10),
				"transferred": strconv.FormatInt(event.Transferred, 10),
				"speed":       strconv.FormatInt(event.Speed, 10),
			}
			switch event.State {
			case syncengine.FileStateFailed:
				runtime.logs.Warn("sync", "文件同步失败，任务停止", fields)
			case syncengine.FileStateSkipped:
				runtime.logs.Info("sync", "文件已存在，跳过", fields)
			default:
				runtime.logs.Info("sync", "文件同步完成", fields)
			}
		}
	}
	progress, err := runtime.runTask(ctx, config, camera, statePath, update)
	wasCancelled := ctx.Err() != nil
	runtime.logs.Info("sync", "同步任务执行结束", map[string]string{
		"mode":       camera.syncMode,
		"cancelled":  fmt.Sprintf("%t", wasCancelled),
		"discovered": strconv.Itoa(progress.Discovered),
		"completed":  strconv.Itoa(progress.Completed),
		"skipped":    strconv.Itoa(progress.Skipped),
		"failed":     strconv.Itoa(progress.Failed),
		"error":      lumixsync.DescribeError(err),
	})
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	runtime.task.Discovered, runtime.task.Completed, runtime.task.Skipped, runtime.task.Failed = progress.Discovered, progress.Completed, progress.Skipped, progress.Failed
	runtime.task.Current = nil
	runtime.task.Phase = ""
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
		if err != nil {
			log.Printf("sync task failed (mode=%s discovered=%d completed=%d failed=%d): %s", camera.syncMode, progress.Discovered, progress.Completed, progress.Failed, sanitizeLogError(err, camera.token))
			runtime.logs.Error("sync", "同步任务失败", map[string]string{
				"mode":  camera.syncMode,
				"error": sanitizeLogError(err, camera.token),
			})
		}
		runtime.task.LastError = friendlyTaskError(err)
	default:
		runtime.task.State = "completed"
	}
	if runtime.task.State == "failed" && err != nil && isCameraSessionFailure(err) {
		runtime.logs.Error("sync", "相机会话失效，已清除断线会话", map[string]string{
			"error":  sanitizeLogError(err, camera.token),
			"result": lumixsync.CameraResult(err),
		})
		runtime.markCameraDisconnectedLocked("同步期间相机会话失效，请确认相机在线后重新配对。")
	}
	// Releasing the session stops the keep-alive monitor so the camera's Wi-Fi
	// session can time out after a successful transfer. Non-session failures
	// keep the live session so the user can retry directly.
	if runtime.task.State == "completed" && config.AutoDisconnectAfterSync {
		runtime.logs.Info("sync", "同步完成，已自动断开相机会话", nil)
		_ = runtime.releaseCameraLocked("同步完成，已自动断开相机连接，可在设置中调整。")
		runtime.task.AutoDisconnected = true
	}
}

func friendlyTaskError(err error) string {
	if err == nil {
		return "同步失败；请检查相机状态、网络与目标目录。"
	}
	var itemFailure *syncengine.ItemFailure
	if errors.As(err, &itemFailure) {
		if errors.Is(itemFailure.Cause, lumixsync.ErrMediaStalled) {
			return fmt.Sprintf("同步已停止：相机在传输文件「%s」时长时间没有响应，后续文件未继续处理。已完成的文件会保留，请给相机充电、重启相机并重新配对后再试。", itemFailure.FileName)
		}
		if isCameraConnectionReset(itemFailure.Cause) {
			return fmt.Sprintf("同步已停止：文件「%s」下载时相机连接被重置或会话异常，后续文件未继续处理。已完成的文件会保留，请给相机充电、重启相机并重新配对后再试。", itemFailure.FileName)
		}
		if itemFailure.Attempts > 0 {
			return fmt.Sprintf("同步已停止：文件「%s」在 %d 次尝试后仍失败，后续文件未继续处理。已完成的文件会保留，请检查相机与目标目录后重试。", itemFailure.FileName, itemFailure.Attempts)
		}
		return fmt.Sprintf("同步已停止：文件「%s」无法处理，后续文件未继续处理。已完成的文件会保留，请检查相机与目标目录后重试。", itemFailure.FileName)
	}
	msg := err.Error()
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(msg, "HTTP 403"):
		return "同步失败：相机会话已过期或被拒绝（HTTP 403），请重新配对后再试。"
	case isCameraConnectionReset(err):
		return "同步失败：相机连接被重置或会话异常（err_critical），请给相机充电、重启相机并重新配对后再试。"
	case strings.Contains(msg, "playback mode"):
		return "同步失败：无法切换相机到回放模式，请确认相机在线且未处于拍摄中。"
	case strings.Contains(msg, "media database"):
		return "同步失败：相机媒体库尚未就绪，请稍后重试。"
	case strings.Contains(msg, "UPnP 701"):
		return "同步失败：相机尚未发布图库目录，请确认相机处于回放模式且未在拍摄中，然后重试。"
	case strings.Contains(msg, "combined RAW/JPEG"):
		return "同步失败：检测到组合 RAW+JPEG 资源，当前版本尚在适配中。"
	case errors.Is(err, os.ErrPermission) || strings.Contains(lower, "permission denied") || strings.Contains(lower, "read-only file system"):
		return "同步失败：目标目录无写入权限或授权已失效，请在设置中通过文件系统重新选择可写目录。"
	case errors.Is(err, os.ErrNotExist) || strings.Contains(lower, "no such file or directory"):
		return "同步失败：保存目录不存在或不可访问，请在设置中重新选择保存目录。"
	case strings.Contains(lower, "no space left on device"):
		return "同步失败：NAS 目标存储空间不足，请清理空间或更换保存目录。"
	default:
		return "同步失败；请检查相机状态、网络与目标目录。"
	}
}

func isCameraConnectionReset(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(lumixsync.DescribeError(err))
	return strings.Contains(lower, "connection reset") ||
		strings.Contains(lower, "err_critical")
}

func isCameraSessionFailure(err error) bool {
	if isCameraConnectionReset(err) {
		return true
	}
	if err == nil {
		return false
	}
	lower := strings.ToLower(lumixsync.DescribeError(err))
	return strings.Contains(lower, "http 403") ||
		strings.Contains(lower, "invalid session") ||
		strings.Contains(lower, "session expired") ||
		strings.Contains(lower, "err_session") ||
		strings.Contains(lower, "camera rejected state request")
}

func runCameraTask(ctx context.Context, config Config, camera cameraSession, statePath string, update func(syncengine.Progress)) (syncengine.Progress, error) {
	ip, err := resolveCameraIP(ctx, camera.device.Host())
	if err != nil {
		return syncengine.Progress{}, err
	}
	cameraClient, err := lumixsync.NewClient(camera.device.ControlOrigin(), nil)
	if err != nil {
		return syncengine.Progress{}, err
	}
	cameraIO := camera.io
	if cameraIO == nil {
		cameraIO = lumixsync.NewCameraIO()
	}
	cameraClient.SetCameraIO(cameraIO)
	// Always issue mode=camcmd&value=playmode and wait for media DB readiness, even when the
	// camera already reports cammode=play: the DLNA ContentDirectory tree is only published
	// after that command, so skipping it makes Browse fail with UPnP 701 "No such object".
	if err := cameraClient.EnsurePlaybackReady(ctx, camera.token); err != nil {
		return syncengine.Progress{}, err
	}
	gallery, err := lumixsync.NewGalleryClientWithPath(camera.device.DLNAOrigin(), camera.device.ContentDirectory, nil)
	if err != nil {
		return syncengine.Progress{}, err
	}
	gallery.SetCameraIO(cameraIO)
	if err := waitGalleryPublished(ctx, cameraClient, gallery, camera.token); err != nil {
		return syncengine.Progress{}, err
	}
	media, err := lumixsync.NewMediaClient(ip.String(), camera.token, nil)
	if err != nil {
		return syncengine.Progress{}, err
	}
	media.SetCameraIO(cameraIO)
	// LUMIX Sync keeps the camera session alive during a transfer from the media
	// read loop itself (C5/a's progress callback issues getstate once per second
	// and reads pause while it runs). The shared CameraIO lease blocks the global
	// monitor for the duration of the stream, while the monitor remains available
	// to fill keepalive gaps during playmode waits, Browse, scans, and backoff.
	media.SetKeepalive(func(keepCtx context.Context) {
		stateCtx, cancel := context.WithTimeout(keepCtx, 4*time.Second)
		defer cancel()
		started := time.Now()
		if _, err := cameraClient.GetStateQuiet(stateCtx, camera.token); err != nil {
			// A busy or failed keepalive must not abort the transfer: LUMIX
			// Sync's callback simply returns and retries on the next second.
			if keepCtx.Err() == nil {
				fields := map[string]string{
					"elapsed": time.Since(started).Round(time.Millisecond).String(),
					"error":   lumixsync.DescribeError(err),
				}
				if result := lumixsync.CameraResult(err); result != "" {
					fields["result"] = result
				}
				lumixsync.DefaultLogHub().Warn("sync", "传输期心跳失败", fields)
			}
		}
	})
	store, err := syncengine.OpenStore(statePath)
	if err != nil {
		return syncengine.Progress{}, err
	}
	source := &syncsource.Source{
		Gallery:        gallery,
		Media:          media,
		ObjectID:       "0",
		IncludeRAW:     config.SyncType == "photos-and-raw",
		SelectedIDs:    camera.selectedIDs,
		PreloadedItems: camera.preloadedItems,
	}
	engineMode := syncengine.ModeIncremental
	switch camera.syncMode {
	case "full":
		engineMode = syncengine.ModeFull
	case "selected":
		engineMode = syncengine.ModeSelected
	}
	engine, err := syncengine.New(source, store, syncengine.Config{
		CameraID:  camera.device.UDN,
		TargetDir: config.TargetDirectory,
		PageSize:  24,
		// Pinned to 1: the camera media service resets connections under concurrent
		// downloads (measured 50% failure at 2-3), while serial transfers succeeded 3/3.
		Concurrency: 1,
		// Retry the same file once; stop the task instead of skipping to the next
		// file if it still fails.
		MaxAttempts: 2,
		// Give the camera a moment to recover from a reset before retrying the
		// same file; a short 250ms retry is too fast for the media service.
		RetryBackoff: 2 * time.Second,
		Mode:         engineMode,
		OnProgress:   update,
	})
	if err != nil {
		return syncengine.Progress{}, err
	}
	return engine.Sync(ctx)
}

// waitGalleryPublished probes the root container until the camera publishes its
// ContentDirectory tree. The tree can appear shortly after the media DB reports
// ready, so UPnP 701 "No such object" is retried after re-issuing playmode.
func waitGalleryPublished(ctx context.Context, cameraClient *lumixsync.Client, gallery *lumixsync.GalleryClient, token string) error {
	const maxAttempts = 5
	delay := time.Second
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		_, err := gallery.Browse(ctx, "0", 0, 1)
		if err == nil {
			return nil
		}
		lastErr = err
		var upnpErr *lumixsync.UPnPError
		if !errors.As(err, &upnpErr) || upnpErr.Code != 701 {
			return err
		}
		if attempt+1 >= maxAttempts {
			break
		}
		if prepErr := cameraClient.EnsurePlaybackReady(ctx, token); prepErr != nil {
			return prepErr
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
	return lastErr
}
