package server

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"fnos-lumix-sync/internal/lumixsync"
)

type PairingStatus struct {
	State     string `json:"state"`
	Message   string `json:"message"`
	Paired    bool   `json:"paired"`
	Connected bool   `json:"connected"`
	Camera    string `json:"camera,omitempty"`
	Mode      string `json:"mode,omitempty"`
}

func (runtime *Runtime) PairingStatus() PairingStatus {
	runtime.mu.RLock()
	defer runtime.mu.RUnlock()
	return runtime.pairing
}

func (runtime *Runtime) StartPairing() error {
	runtime.mu.Lock()
	if runtime.pairCancel != nil || runtime.task.State == "running" {
		runtime.logs.Warn("pairing", "启动配对被拒绝", map[string]string{
			"pairingInProgress": fmt.Sprintf("%t", runtime.pairCancel != nil),
			"taskState":         runtime.task.State,
		})
		runtime.mu.Unlock()
		return errors.New("pairing already in progress")
	}
	oldMonitorDone := runtime.monitorDone
	if runtime.monitorCancel != nil {
		runtime.monitorCancel()
		runtime.monitorCancel = nil
	}
	runtime.monitorDone = nil
	runtime.camera = nil
	runtime.activePairing = nil
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	runtime.pairCancel = cancel
	runtime.pairRun++
	run := runtime.pairRun
	message := "正在局域网中查找相机。"
	if strings.TrimSpace(runtime.config.CameraAddress) != "" {
		message = "正在连接指定地址的相机。"
	}
	runtime.pairing = PairingStatus{State: "discovering", Message: message}
	runtime.logs.Info("pairing", "启动配对流程", map[string]string{
		"run":           strconv.FormatUint(run, 10),
		"cameraAddress": lumixsync.SanitizeLogValue(runtime.config.CameraAddress),
		"mode":          map[bool]string{true: "manual", false: "ssdp"}[strings.TrimSpace(runtime.config.CameraAddress) != ""],
		"timeout":       "2m",
	})
	runtime.mu.Unlock()

	runtime.waitForMonitorStop(oldMonitorDone)
	go runtime.runPairing(ctx, run)
	return nil
}

func (runtime *Runtime) waitForMonitorStop(done <-chan struct{}) {
	if done == nil {
		return
	}
	wait := runtime.monitorStopWait
	if wait <= 0 {
		wait = 2 * time.Second
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		runtime.logs.Warn("pairing", "等待旧心跳停止超时，继续串行发起新配对", map[string]string{
			"timeout": wait.String(),
		})
	}
}

func (runtime *Runtime) CancelPairing() bool {
	runtime.mu.Lock()
	if runtime.pairCancel == nil {
		runtime.mu.Unlock()
		return false
	}
	runtime.logs.Info("pairing", "用户取消配对", map[string]string{"run": strconv.FormatUint(runtime.pairRun, 10)})
	active := runtime.activePairing
	runtime.activePairing = nil
	runtime.pairCancel()
	runtime.pairCancel = nil
	if runtime.monitorCancel != nil {
		runtime.monitorCancel()
		runtime.monitorCancel = nil
	}
	runtime.pairRun++
	runtime.pairing = PairingStatus{State: "idle", Message: "配对已取消。"}
	runtime.mu.Unlock()

	if active != nil {
		go func(p *lumixsync.Pairing) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = p.Cancel(ctx)
		}(active)
	}
	return true
}

// DisconnectCamera drops the in-memory camera session and stops the keep-alive monitor.
// The camera has no read-only "goodbye" endpoint, so the session is released locally only.
func (runtime *Runtime) DisconnectCamera() error {
	runtime.mu.Lock()
	if runtime.task.State == "running" {
		runtime.mu.Unlock()
		runtime.logs.Warn("pairing", "断开连接被拒绝", map[string]string{"taskState": runtime.task.State})
		return errors.New("cannot disconnect while a sync task is running")
	}
	if runtime.camera == nil && runtime.activePairing == nil && runtime.pairCancel == nil && !runtime.pairing.Paired && !runtime.pairing.Connected {
		runtime.mu.Unlock()
		return errors.New("no camera connection to disconnect")
	}
	runtime.logs.Info("pairing", "用户断开相机连接", map[string]string{"run": strconv.FormatUint(runtime.pairRun, 10)})
	active := runtime.releaseCameraLocked("已断开与相机的连接，可随时重新配对。")
	runtime.mu.Unlock()

	if active != nil {
		go func(p *lumixsync.Pairing) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = p.Cancel(ctx)
		}(active)
	}
	return nil
}

// releaseCameraLocked drops the session and stops pairing/monitor work. The caller
// must hold runtime.mu and must not be running a sync task: the camera session is
// shared with the transfer path.
func (runtime *Runtime) releaseCameraLocked(message string) *lumixsync.Pairing {
	active := runtime.activePairing
	runtime.activePairing = nil
	runtime.camera = nil
	if runtime.pairCancel != nil {
		runtime.pairCancel()
		runtime.pairCancel = nil
	}
	if runtime.monitorCancel != nil {
		runtime.monitorCancel()
		runtime.monitorCancel = nil
	}
	runtime.pairRun++
	runtime.pairing = PairingStatus{State: "idle", Message: message}
	return active
}

func (runtime *Runtime) updatePairing(run uint64, status PairingStatus, done bool) {
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if runtime.pairRun != run {
		return
	}
	runtime.pairing = status
	if done {
		runtime.activePairing = nil
		if runtime.pairCancel != nil {
			runtime.pairCancel()
			runtime.pairCancel = nil
		}
	}
}

func (runtime *Runtime) setActivePairing(run uint64, pairing *lumixsync.Pairing) bool {
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if runtime.pairRun != run {
		return false
	}
	runtime.activePairing = pairing
	return true
}

func (runtime *Runtime) resolvePairingDevice(ctx context.Context) (lumixsync.Device, string) {
	manualAddr := strings.TrimSpace(runtime.Config().CameraAddress)
	if manualAddr != "" {
		runtime.logs.Info("pairing", "使用手动地址探测相机", map[string]string{"address": lumixsync.SanitizeLogValue(manualAddr)})
		device, err := runtime.probeAddress(ctx, manualAddr)
		if err != nil {
			runtime.logs.Error("pairing", "手动地址探测失败", map[string]string{
				"address": lumixsync.SanitizeLogValue(manualAddr),
				"error":   lumixsync.DescribeError(err),
			})
			return lumixsync.Device{}, "无法连接指定地址的相机，请确认地址正确且相机处于等待连接状态。"
		}
		runtime.logs.Info("pairing", "手动地址探测成功", map[string]string{
			"address":       device.Address,
			"model":         device.Model,
			"udn":           device.UDN,
			"controlOrigin": device.ControlOrigin(),
			"dlnaOrigin":    device.DLNAOrigin(),
			"capability":    device.Capability,
		})
		return device, ""
	}
	runtime.logs.Info("pairing", "开始 SSDP 自动发现相机", nil)
	devices, err := runtime.discover(ctx)
	if err != nil {
		runtime.logs.Error("pairing", "SSDP 发现失败", map[string]string{"error": lumixsync.DescribeError(err)})
		return lumixsync.Device{}, "发现相机失败或已超时，请检查局域网。"
	}
	runtime.logs.Info("pairing", "SSDP 发现完成", map[string]string{"devices": strconv.Itoa(len(devices))})
	if len(devices) == 0 {
		return lumixsync.Device{}, "未发现相机；请确认相机处于连接模式且与 NAS 网络互通，或在设置中填写相机 IP。"
	}
	if len(devices) != 1 {
		names := make([]string, 0, len(devices))
		for _, device := range devices {
			names = append(names, device.Address+" "+device.Model)
		}
		runtime.logs.Warn("pairing", "发现多台相机，无法自动选择", map[string]string{"devices": strings.Join(names, " | ")})
		return lumixsync.Device{}, "发现多台相机，暂不自动选择，请仅开启一台或在设置中指定相机 IP 后重试。"
	}
	runtime.logs.Info("pairing", "已选定相机", map[string]string{
		"address":       devices[0].Address,
		"model":         devices[0].Model,
		"udn":           devices[0].UDN,
		"controlOrigin": devices[0].ControlOrigin(),
		"capability":    devices[0].Capability,
	})
	return devices[0], ""
}

func (runtime *Runtime) runPairing(ctx context.Context, run uint64) {
	fail := func(message string) {
		runtime.logs.Error("pairing", "配对失败", map[string]string{
			"run":     strconv.FormatUint(run, 10),
			"message": message,
		})
		runtime.updatePairing(run, PairingStatus{State: "error", Message: message}, true)
	}
	device, errMsg := runtime.resolvePairingDevice(ctx)
	if errMsg != "" {
		fail(errMsg)
		return
	}
	id, err := runtime.clientID()
	if err != nil {
		runtime.logs.Error("pairing", "读取客户端身份失败", map[string]string{"error": lumixsync.DescribeError(err)})
		fail("无法保存客户端身份，请检查应用数据目录权限。")
		return
	}
	runtime.logs.Info("pairing", "客户端身份就绪", map[string]string{"clientId": id})
	client, err := lumixsync.NewClient(device.ControlOrigin(), nil)
	if err != nil {
		runtime.logs.Error("pairing", "相机控制地址无效", map[string]string{
			"controlOrigin": lumixsync.SanitizeLogValue(device.ControlOrigin()),
			"error":         lumixsync.DescribeError(err),
		})
		fail("相机地址无效。")
		return
	}
	client.SetCameraIO(runtime.cameraIO)
	name := device.Model
	if name == "" {
		name = device.Name
	}
	if name == "" {
		name = "LUMIX"
	}
	status := PairingStatus{State: "pairing", Message: "正在请求相机确认。", Camera: name}
	runtime.updatePairing(run, status, false)

	// LUMIX Sync calls req_acc_g once before entering the req_acc_e poll loop,
	// reusing the same encrypted client ID and name across ok_under_research and ok_under_research_no_msg.
	runtime.logs.Info("pairing", "协商配对密钥 (req_acc_g)", map[string]string{
		"controlOrigin": device.ControlOrigin(),
		"clientName":    lumixsync.DefaultClientName,
		"capability":    device.Capability,
		"encrypted":     fmt.Sprintf("%t", device.SupportsEncryptedPairing()),
	})
	pairing, err := client.BeginForDevice(ctx, id, lumixsync.DefaultClientName, device)
	if err != nil {
		runtime.logs.Error("pairing", "配对密钥协商失败", map[string]string{
			"error": lumixsync.DescribeError(err),
			"ctx":   lumixsync.DescribeError(ctx.Err()),
		})
		fail("相机认证请求失败，请确认相机仍在等待连接。")
		return
	}
	runtime.logs.Info("pairing", "配对密钥协商成功，开始轮询相机确认", map[string]string{"interval": runtime.pollInterval.String()})
	if !runtime.setActivePairing(run, pairing) {
		runtime.logs.Warn("pairing", "配对轮次已过期，放弃本次配对", map[string]string{"run": strconv.FormatUint(run, 10)})
		return
	}

	pollInterval := runtime.pollInterval
	if pollInterval <= 0 {
		pollInterval = time.Second
	}

	pollCount := 0
	for {
		result, err := pairing.Poll(ctx)
		pollCount++
		if err != nil {
			runtime.logs.Error("pairing", "配对轮询返回错误", map[string]string{
				"poll":  strconv.Itoa(pollCount),
				"error": lumixsync.DescribeError(err),
				"ctx":   lumixsync.DescribeError(ctx.Err()),
			})
			switch {
			case ctx.Err() != nil:
				cancelCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				_ = pairing.Cancel(cancelCtx)
				cancel()
				fail("配对超时或已取消，请重新尝试。")
			case errors.Is(err, lumixsync.ErrUserRefused):
				fail("相机端已拒绝本次连接请求。")
			case errors.Is(err, lumixsync.ErrOthersRequesting):
				fail("相机正被其他设备请求连接，请稍后重试。")
			case errors.Is(err, lumixsync.ErrPairingRejected):
				fail("相机拒绝了配对请求，请确认相机仍在等待连接后重试。")
			default:
				fail("相机配对失败，请重新尝试。")
			}
			return
		}
		if result.State == "connected" {
			// Never let the session token reach the diagnostic log.
			lumixsync.RegisterSecret(result.Session)
			runtime.logs.Info("pairing", "相机已确认配对", map[string]string{
				"poll":        strconv.Itoa(pollCount),
				"cameraName":  lumixsync.SanitizeLogValue(result.CameraName),
				"cameraMode":  lumixsync.SanitizeLogValue(result.Mode),
				"hasSession":  fmt.Sprintf("%t", result.Session != ""),
				"sessionSize": strconv.Itoa(len(result.Session)),
			})
			// LUMIX Sync's B5/a.F() only accepts a real state reply; err_busy
			// retries and then returns null, so busy must not complete pairing.
			if err := client.WaitForState(ctx, result.Session); err != nil {
				runtime.logs.Error("pairing", "读取相机会话状态失败", map[string]string{"error": lumixsync.DescribeError(err)})
				fail("相机会话状态读取失败。")
				return
			}
			runtime.logs.Info("pairing", "相机会话状态正常", map[string]string{"camera": name})
			if device.Name == "" && result.CameraName != "" {
				device.Name = result.CameraName
			}
			status.State = "paired"
			status.Message = "已与相机配对并保持会话在线；进程重启后需重新配对。"
			status.Paired = true
			status.Connected = true
			status.Mode = result.Mode

			runtime.mu.Lock()
			if runtime.pairRun == run {
				runtime.activePairing = nil
				runtime.camera = &cameraSession{
					device:      device,
					token:       result.Session,
					sessionless: result.Session == "",
					io:          runtime.cameraIO,
				}
				runtime.pairing = status
				if runtime.pairCancel != nil {
					runtime.pairCancel()
					runtime.pairCancel = nil
				}
				if runtime.monitorCancel != nil {
					runtime.monitorCancel()
				}
				monitorCtx, monitorCancel := context.WithCancel(context.Background())
				monitorDone := make(chan struct{})
				runtime.monitorCancel = monitorCancel
				runtime.monitorDone = monitorDone
				go func() {
					defer close(monitorDone)
					runtime.monitorConnection(monitorCtx, run, client, result.Session)
				}()
			}
			runtime.mu.Unlock()
			runtime.logs.Info("pairing", "配对完成，已启动心跳监测", map[string]string{
				"camera":   name,
				"mode":     result.Mode,
				"interval": runtime.monitorInterval.String(),
			})
			return
		}
		if result.State == "awaiting_confirmation" {
			runtime.logs.Info("pairing", "相机要求屏幕确认", map[string]string{
				"poll":    strconv.Itoa(pollCount),
				"message": lumixsync.SanitizeLogValue(result.Message),
			})
			status.State = "awaiting_confirmation"
			status.Message = "请在相机屏幕上确认连接。"
			runtime.updatePairing(run, status, false)
		} else if status.State != "awaiting_confirmation" {
			runtime.logs.Debug("pairing", "等待相机响应", map[string]string{
				"poll":  strconv.Itoa(pollCount),
				"state": result.State,
			})
			status.State = "pairing"
			status.Message = "正在等待相机响应连接请求。"
			runtime.updatePairing(run, status, false)
		}
		select {
		case <-ctx.Done():
			cancelCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = pairing.Cancel(cancelCtx)
			cancel()
			fail("配对超时或已取消，请重新尝试。")
			return
		case <-time.After(pollInterval):
		}
	}
}

// monitorConnection mirrors LUMIX Sync's CameraWatchLoop (service/c.v()),
// periodically polling read-only mode=getstate to keep the camera Wi-Fi session alive and detect disconnects.
//
// The keepalive remains active during non-stream task phases (playmode waits,
// Browse discovery, local scans, and retry backoff), but every request goes
// through the shared CameraIO lease. While a media stream owns that lease this
// loop skips instead of overlapping, and the media read loop issues its own
// synchronous quiet getstate once per second.
func (runtime *Runtime) monitorConnection(ctx context.Context, run uint64, client *lumixsync.Client, session string) {
	client.SetCameraIO(runtime.cameraIO)
	interval := runtime.monitorInterval
	if interval <= 0 {
		interval = time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	const maxConsecutiveFailures = 3
	failures := 0
	successLogged := false
	runtime.logs.Info("monitor", "心跳监测已启动", map[string]string{"interval": interval.String(), "sessionPresent": fmt.Sprintf("%t", session != "")})
	for {
		select {
		case <-ctx.Done():
			runtime.logs.Info("monitor", "心跳监测已停止", nil)
			return
		case <-ticker.C:
		}
		runtime.mu.RLock()
		stale := runtime.pairRun != run
		runtime.mu.RUnlock()
		if stale {
			return
		}
		checkCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		started := time.Now()
		_, err := client.TryGetStateQuiet(checkCtx, session)
		cancel()
		if ctx.Err() != nil {
			runtime.logs.Info("monitor", "心跳监测被取消", nil)
			return
		}
		if errors.Is(err, lumixsync.ErrCameraIOBusy) {
			failures = 0
			continue
		}
		elapsed := time.Since(started).Round(time.Millisecond).String()
		if err == nil {
			previousFailures := failures
			failures = 0
			if previousFailures > 0 {
				runtime.logs.Info("monitor", "心跳已恢复", map[string]string{
					"elapsed": elapsed,
					"after":   strconv.Itoa(previousFailures),
				})
				successLogged = true
			} else if !successLogged {
				runtime.logs.Info("monitor", "心跳连接正常", map[string]string{"elapsed": elapsed})
				successLogged = true
			}
			runtime.mu.Lock()
			if runtime.pairRun == run && !runtime.pairing.Connected {
				runtime.pairing.Connected = true
				runtime.pairing.Message = "已与相机配对并保持会话在线；进程重启后需重新配对。"
			}
			runtime.mu.Unlock()
			continue
		}
		// LUMIX Sync's B5/a.F() treats err_busy as a failed attempt: it sleeps,
		// retries, and finally returns null, which service/c.v() then reads as a
		// disconnect. Busy is not a valid session state.
		failures++
		fields := map[string]string{
			"failure": strconv.Itoa(failures),
			"max":     strconv.Itoa(maxConsecutiveFailures),
			"elapsed": elapsed,
			"error":   lumixsync.DescribeError(err),
		}
		if result := lumixsync.CameraResult(err); result != "" {
			fields["result"] = result
		}
		runtime.logs.Warn("monitor", "心跳失败", fields)
		if failures >= maxConsecutiveFailures {
			runtime.mu.Lock()
			if runtime.pairRun == run {
				disconnectFields := map[string]string{
					"failures": strconv.Itoa(failures),
					"elapsed":  elapsed,
					"error":    lumixsync.DescribeError(err),
				}
				if result := lumixsync.CameraResult(err); result != "" {
					disconnectFields["result"] = result
				}
				runtime.logs.Error("monitor", "相机会话已断开（连续心跳失败）", disconnectFields)
				runtime.markCameraDisconnectedLocked("相机会话已断开，请确认相机在线后重新配对。")
			}
			runtime.mu.Unlock()
			return
		}
	}
}

// markCameraDisconnectedLocked invalidates the dead session so tasks and
// gallery requests cannot reuse it, stops the monitor, and leaves Paired=true
// with Connected=false so the UI starts a fresh pairing flow on the next sync.
func (runtime *Runtime) markCameraDisconnectedLocked(message string) {
	hadSession := runtime.camera != nil || runtime.pairing.Connected || runtime.monitorCancel != nil
	runtime.camera = nil
	runtime.pairing.Paired = true
	runtime.pairing.Connected = false
	if runtime.pairing.State == "" || runtime.pairing.State == "paired" {
		runtime.pairing.State = "paired"
	}
	runtime.pairing.Message = message
	if runtime.monitorCancel != nil {
		runtime.monitorCancel()
		runtime.monitorCancel = nil
	}
	if hadSession {
		runtime.pairRun++
	}
}

func (runtime *Runtime) clientID() (string, error) {
	if runtime.configPath == "" {
		return lumixsync.NewClientID()
	}
	path := filepath.Join(filepath.Dir(runtime.configPath), "client-id")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		id, err := lumixsync.NewClientID()
		if err != nil {
			return "", err
		}
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if errors.Is(err, os.ErrExist) {
			data, err = os.ReadFile(path)
		} else if err == nil {
			_, err = file.WriteString(id)
			if err == nil {
				err = file.Sync()
			}
			closeErr := file.Close()
			if err == nil {
				err = closeErr
			}
			if err != nil {
				_ = os.Remove(path)
				return "", err
			}
			return id, nil
		}
	}
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(data))
	const prefix = "4D454930-0100-1000-8001-"
	if !strings.HasPrefix(id, prefix) || len(id) != len(prefix)+12 {
		return "", fmt.Errorf("invalid stored client identity")
	}
	if _, err := hex.DecodeString(id[len(prefix):]); err != nil {
		return "", fmt.Errorf("invalid stored client identity")
	}
	return id, nil
}
