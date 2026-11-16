package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"fnos-lumix-sync/internal/lumixsync"
)

type Config struct {
	CameraAddress   string `json:"cameraAddress"`
	DiscoveryMethod string `json:"discoveryMethod"`
	TargetDirectory string `json:"targetDirectory"`
	SyncType        string `json:"syncType"`
	Concurrency     int    `json:"concurrency"`
}

func DefaultConfig() Config {
	return Config{DiscoveryMethod: "manual", SyncType: "photos", Concurrency: 1}
}

func (config Config) Validate() error {
	if config.DiscoveryMethod != "manual" && config.DiscoveryMethod != "disabled" {
		return errors.New("discoveryMethod must be manual or disabled until discovery is verified")
	}
	if config.SyncType != "photos" && config.SyncType != "photos-and-raw" {
		return errors.New("syncType must be photos or photos-and-raw")
	}
	if config.Concurrency < 1 || config.Concurrency > 8 {
		return errors.New("concurrency must be between 1 and 8")
	}
	if config.CameraAddress != "" {
		if strings.ContainsAny(config.CameraAddress, "/?#") {
			return errors.New("cameraAddress must be a host, IP address, or URL without credentials or a path")
		}
		if strings.Contains(config.CameraAddress, "://") {
			parsed, err := url.Parse(config.CameraAddress)
			if err != nil || parsed.User != nil || parsed.Host == "" || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
				return errors.New("cameraAddress must be a host, IP address, or URL without credentials or a path")
			}
			if parsed.Scheme != "http" && parsed.Scheme != "https" {
				return errors.New("cameraAddress scheme must be http or https")
			}
		} else if net.ParseIP(config.CameraAddress) == nil && strings.TrimSpace(config.CameraAddress) == "" {
			return errors.New("cameraAddress must not be empty when provided")
		}
	}
	if config.TargetDirectory != "" && !filepath.IsAbs(config.TargetDirectory) {
		return errors.New("targetDirectory must be an absolute path")
	}
	return nil
}

type TaskStatus struct {
	State        string    `json:"state"`
	StartedAt    time.Time `json:"startedAt,omitempty"`
	FinishedAt   time.Time `json:"finishedAt,omitempty"`
	Current      string    `json:"current,omitempty"`
	Discovered   int       `json:"discovered"`
	Completed    int       `json:"completed"`
	Skipped      int       `json:"skipped"`
	Failed       int       `json:"failed"`
	LastError    string    `json:"lastError,omitempty"`
	CancelActive bool      `json:"cancelActive"`
}

type Runtime struct {
	mu         sync.RWMutex
	version    string
	configPath string
	config     Config
	task       TaskStatus
	cancel     context.CancelFunc
	pairing    PairingStatus
	pairCancel context.CancelFunc
	pairRun    uint64
	discover   func(context.Context) ([]lumixsync.Device, error)
	camera     *cameraSession
	runTask    taskRunner
}

func NewRuntime(version, configPath string) (*Runtime, error) {
	runtime := &Runtime{version: version, configPath: configPath, config: DefaultConfig(), task: TaskStatus{State: "idle"}, pairing: PairingStatus{State: "idle", Message: "请先让相机进入等待连接状态。"}, discover: lumixsync.Discover, runTask: runCameraTask}
	if configPath == "" {
		return runtime, nil
	}
	data, err := os.ReadFile(configPath)
	if errors.Is(err, os.ErrNotExist) {
		return runtime, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	if err := json.Unmarshal(data, &runtime.config); err != nil {
		return nil, fmt.Errorf("decode config: %w", err)
	}
	if err := runtime.config.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	return runtime, nil
}

func (runtime *Runtime) Config() Config {
	runtime.mu.RLock()
	defer runtime.mu.RUnlock()
	return runtime.config
}

func (runtime *Runtime) UpdateConfig(config Config) error {
	if err := config.Validate(); err != nil {
		return err
	}
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if runtime.task.State == "running" {
		return errors.New("cannot change config while a sync task is running")
	}
	previous := runtime.config
	runtime.config = config
	if err := runtime.saveConfigLocked(); err != nil {
		runtime.config = previous
		return err
	}
	return nil
}

func (runtime *Runtime) saveConfigLocked() error {
	if runtime.configPath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(runtime.configPath), 0o700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	data, err := json.MarshalIndent(runtime.config, "", "  ")
	if err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	temporary, err := os.CreateTemp(filepath.Dir(runtime.configPath), ".lumix-config-*.tmp")
	if err != nil {
		return fmt.Errorf("create config temporary file: %w", err)
	}
	name := temporary.Name()
	defer os.Remove(name)
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(name, runtime.configPath)
}

func (runtime *Runtime) Task() TaskStatus {
	runtime.mu.RLock()
	defer runtime.mu.RUnlock()
	return runtime.task
}

func (runtime *Runtime) CancelTask() bool {
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if runtime.cancel == nil || runtime.task.State != "running" {
		return false
	}
	runtime.cancel()
	runtime.task.CancelActive = true
	return true
}

func (runtime *Runtime) Diagnostics() map[string]any {
	runtime.mu.RLock()
	defer runtime.mu.RUnlock()
	return map[string]any{
		"version": runtime.version,
		"config": map[string]any{
			"cameraConfigured": runtime.config.CameraAddress != "",
			"targetConfigured": runtime.config.TargetDirectory != "",
			"discoveryMethod":  runtime.config.DiscoveryMethod,
			"syncType":         runtime.config.SyncType,
			"concurrency":      runtime.config.Concurrency,
		},
		"task":                  runtime.task,
		"sensitiveDataIncluded": false,
	}
}
