package server

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
	defer runtime.mu.Unlock()
	if runtime.pairCancel != nil || runtime.task.State == "running" {
		return errors.New("pairing already in progress")
	}
	if runtime.monitorCancel != nil {
		runtime.monitorCancel()
		runtime.monitorCancel = nil
	}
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
	go runtime.runPairing(ctx, run)
	return nil
}

func (runtime *Runtime) CancelPairing() bool {
	runtime.mu.Lock()
	if runtime.pairCancel == nil {
		runtime.mu.Unlock()
		return false
	}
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
		device, err := runtime.probeAddress(ctx, manualAddr)
		if err != nil {
			return lumixsync.Device{}, "无法连接指定地址的相机，请确认地址正确且相机处于等待连接状态。"
		}
		return device, ""
	}
	devices, err := runtime.discover(ctx)
	if err != nil {
		return lumixsync.Device{}, "发现相机失败或已超时，请检查局域网。"
	}
	if len(devices) == 0 {
		return lumixsync.Device{}, "未发现相机；请确认相机处于连接模式且与 NAS 网络互通，或在设置中填写相机 IP。"
	}
	if len(devices) != 1 {
		return lumixsync.Device{}, "发现多台相机，暂不自动选择，请仅开启一台或在设置中指定相机 IP 后重试。"
	}
	return devices[0], ""
}

func (runtime *Runtime) runPairing(ctx context.Context, run uint64) {
	fail := func(message string) {
		runtime.updatePairing(run, PairingStatus{State: "error", Message: message}, true)
	}
	device, errMsg := runtime.resolvePairingDevice(ctx)
	if errMsg != "" {
		fail(errMsg)
		return
	}
	id, err := runtime.clientID()
	if err != nil {
		fail("无法保存客户端身份，请检查应用数据目录权限。")
		return
	}
	client, err := lumixsync.NewClient(device.ControlOrigin(), nil)
	if err != nil {
		fail("相机地址无效。")
		return
	}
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
	pairing, err := client.BeginForDevice(ctx, id, lumixsync.DefaultClientName, device)
	if err != nil {
		fail("相机认证请求失败，请确认相机仍在等待连接。")
		return
	}
	if !runtime.setActivePairing(run, pairing) {
		return
	}

	pollInterval := runtime.pollInterval
	if pollInterval <= 0 {
		pollInterval = time.Second
	}

	for {
		result, err := pairing.Poll(ctx)
		if err != nil {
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
			if _, err := client.GetState(ctx, result.Session); err != nil {
				fail("相机会话状态读取失败。")
				return
			}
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
				runtime.monitorCancel = monitorCancel
				go runtime.monitorConnection(monitorCtx, run, client, result.Session)
			}
			runtime.mu.Unlock()
			return
		}
		if result.State == "awaiting_confirmation" {
			status.State = "awaiting_confirmation"
			status.Message = "请在相机屏幕上确认连接。"
			runtime.updatePairing(run, status, false)
		} else if status.State != "awaiting_confirmation" {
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
func (runtime *Runtime) monitorConnection(ctx context.Context, run uint64, client *lumixsync.Client, session string) {
	interval := runtime.monitorInterval
	if interval <= 0 {
		interval = 5 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	const maxConsecutiveFailures = 3
	failures := 0
	for {
		select {
		case <-ctx.Done():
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
		_, err := client.GetState(checkCtx, session)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			failures = 0
			runtime.mu.Lock()
			if runtime.pairRun == run && !runtime.pairing.Connected {
				runtime.pairing.Connected = true
				runtime.pairing.Message = "已与相机配对并保持会话在线；进程重启后需重新配对。"
			}
			runtime.mu.Unlock()
			continue
		}
		failures++
		if failures >= maxConsecutiveFailures {
			runtime.mu.Lock()
			if runtime.pairRun == run {
				runtime.pairing.Connected = false
				runtime.pairing.Message = "相机会话已断开，请确认相机在线后重新配对。"
				if runtime.monitorCancel != nil {
					runtime.monitorCancel()
					runtime.monitorCancel = nil
				}
			}
			runtime.mu.Unlock()
			return
		}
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
