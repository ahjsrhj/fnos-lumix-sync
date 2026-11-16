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
	runtime.camera = nil
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	runtime.pairCancel = cancel
	runtime.pairRun++
	run := runtime.pairRun
	runtime.pairing = PairingStatus{State: "discovering", Message: "正在局域网中查找相机。"}
	go runtime.runPairing(ctx, run)
	return nil
}

func (runtime *Runtime) CancelPairing() bool {
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if runtime.pairCancel == nil {
		return false
	}
	runtime.pairCancel()
	runtime.pairCancel = nil
	runtime.pairRun++
	runtime.pairing = PairingStatus{State: "idle", Message: "配对已取消。"}
	return true
}

func (runtime *Runtime) updatePairing(run uint64, status PairingStatus, done bool) {
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if runtime.pairRun != run {
		return
	}
	runtime.pairing = status
	if done && runtime.pairCancel != nil {
		runtime.pairCancel()
		runtime.pairCancel = nil
	}
}

func (runtime *Runtime) runPairing(ctx context.Context, run uint64) {
	fail := func(message string) {
		runtime.updatePairing(run, PairingStatus{State: "error", Message: message}, true)
	}
	devices, err := runtime.discover(ctx)
	if err != nil {
		fail("发现相机失败或已超时，请检查局域网。 ")
		return
	}
	if len(devices) == 0 {
		fail("未发现相机；请确认相机处于连接模式且与 NAS 网络互通。 ")
		return
	}
	if len(devices) != 1 {
		fail("发现多台相机，暂不自动选择，请仅开启一台后重试。 ")
		return
	}
	id, err := runtime.clientID()
	if err != nil {
		fail("无法保存客户端身份，请检查应用数据目录权限。 ")
		return
	}
	client, err := lumixsync.NewClient("http://"+devices[0].Address, nil)
	if err != nil {
		fail("相机地址无效。 ")
		return
	}
	name := devices[0].Model
	if name == "" {
		name = "LUMIX"
	}
	status := PairingStatus{State: "pairing", Message: "正在请求相机确认。", Camera: name}
	runtime.updatePairing(run, status, false)
	var pairing *lumixsync.Pairing
	for {
		if pairing == nil {
			pairing, err = client.Begin(ctx, id, "lumix-autosave", devices[0].Name)
			if err != nil {
				fail("相机认证请求失败，请确认相机仍在等待连接。 ")
				return
			}
		}
		result, err := pairing.Poll(ctx)
		if err != nil {
			fail("相机配对失败，请重新尝试。 ")
			return
		}
		if result.State == "connected" {
			if _, err := client.GetState(ctx, result.Session); err != nil {
				fail("相机会话状态读取失败。 ")
				return
			}
			status.State, status.Message, status.Paired, status.Connected = "paired", "相机已接受配对并返回会话；未持续监测连接，重启后需要重新连接。", true, false
			runtime.mu.Lock()
			if runtime.pairRun == run {
				runtime.camera = &cameraSession{device: devices[0], token: result.Session}
				runtime.pairing = status
				if runtime.pairCancel != nil {
					runtime.pairCancel()
					runtime.pairCancel = nil
				}
			}
			runtime.mu.Unlock()
			return
		}
		if result.State == "pending" {
			pairing = nil
		} else {
			status.State, status.Message = "awaiting_confirmation", "请在相机上确认连接。"
			runtime.updatePairing(run, status, false)
		}
		select {
		case <-ctx.Done():
			fail("配对超时或已取消，请重新尝试。 ")
			return
		case <-time.After(time.Second):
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
	id := string(data)
	const prefix = "4D454930-0100-1000-8001-"
	if !strings.HasPrefix(id, prefix) || len(id) != len(prefix)+12 {
		return "", fmt.Errorf("invalid stored client identity")
	}
	if _, err := hex.DecodeString(id[len(prefix):]); err != nil {
		return "", fmt.Errorf("invalid stored client identity")
	}
	return id, nil
}
