package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"fnos-lumix-sync/internal/lumixsync"
	"fnos-lumix-sync/internal/syncengine"
)

type Config struct {
	CameraAddress           string `json:"cameraAddress"`
	DiscoveryMethod         string `json:"discoveryMethod"`
	TargetDirectory         string `json:"targetDirectory"`
	SyncType                string `json:"syncType"`
	Concurrency             int    `json:"concurrency"`
	AutoDisconnectAfterSync bool   `json:"autoDisconnectAfterSync"`
}

func DefaultConfig() Config {
	return Config{DiscoveryMethod: "manual", SyncType: "photos", Concurrency: 1, AutoDisconnectAfterSync: true}
}

// SyncConcurrency is pinned to 1. Concurrent media downloads made the camera reset
// connections (measured 3/6 failed at concurrency 3 and 3/5 at concurrency 2), while
// serial downloads completed 3/3. The setting is no longer user-configurable.
const SyncConcurrency = 1

func (config Config) Validate() error {
	if config.DiscoveryMethod != "manual" && config.DiscoveryMethod != "disabled" {
		return errors.New("discoveryMethod must be manual or disabled until discovery is verified")
	}
	if config.SyncType != "photos" && config.SyncType != "photos-and-raw" {
		return errors.New("syncType must be photos or photos-and-raw")
	}
	if config.CameraAddress != "" {
		if strings.ContainsAny(config.CameraAddress, " \t\r\n") {
			return errors.New("cameraAddress must not contain whitespace")
		}
		if strings.Contains(config.CameraAddress, "://") {
			parsed, err := url.Parse(config.CameraAddress)
			if err != nil || parsed.User != nil || parsed.Host == "" || (parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
				return errors.New("cameraAddress must be a host, IP address, or URL without credentials or a path")
			}
			if parsed.Scheme != "http" && parsed.Scheme != "https" {
				return errors.New("cameraAddress scheme must be http or https")
			}
		} else if strings.ContainsAny(config.CameraAddress, "/?#@") {
			return errors.New("cameraAddress must be a host, IP address, or URL without credentials or a path")
		} else if host, port, err := net.SplitHostPort(config.CameraAddress); err == nil {
			p, convErr := strconv.Atoi(port)
			if host == "" || convErr != nil || p < 1 || p > 65535 {
				return errors.New("cameraAddress must be a valid host or host:port")
			}
		}
	}
	if config.TargetDirectory != "" && !filepath.IsAbs(config.TargetDirectory) {
		return errors.New("targetDirectory must be an absolute path")
	}
	return nil
}

type TaskStatus struct {
	State            string                    `json:"state"`
	Phase            string                    `json:"phase,omitempty"`
	StartedAt        time.Time                 `json:"startedAt,omitempty"`
	FinishedAt       time.Time                 `json:"finishedAt,omitempty"`
	Current          *syncengine.FileProgress  `json:"current,omitempty"`
	Files            []syncengine.FileProgress `json:"files,omitempty"`
	Discovered       int                       `json:"discovered"`
	Completed        int                       `json:"completed"`
	Skipped          int                       `json:"skipped"`
	Failed           int                       `json:"failed"`
	LastError        string                    `json:"lastError,omitempty"`
	CancelActive     bool                      `json:"cancelActive"`
	AutoDisconnected bool                      `json:"autoDisconnected"`
}

type Runtime struct {
	mu               sync.RWMutex
	version          string
	configPath       string
	config           Config
	logs             *lumixsync.LogHub
	task             TaskStatus
	cancel           context.CancelFunc
	pairing          PairingStatus
	pairCancel       context.CancelFunc
	activePairing    *lumixsync.Pairing
	monitorCancel    context.CancelFunc
	monitorDone      chan struct{}
	monitorStopWait  time.Duration
	pairRun          uint64
	discover         func(context.Context) ([]lumixsync.Device, error)
	probeAddress     func(context.Context, string) (lumixsync.Device, error)
	pollInterval     time.Duration
	monitorInterval  time.Duration
	cameraIO         *lumixsync.CameraIO
	camera           *cameraSession
	runTask          taskRunner
	galleryMu        sync.Mutex
	galleryRun       uint64
	playbackReadyRun uint64
	galleryThumbs    map[string]cachedMediaURLs
	thumbCache       map[string]cachedThumb
	thumbCacheBytes  int
	thumbClient      *http.Client
	thumbSem         chan struct{}
	nasThumbSem      chan struct{}
	fnos             *fnosOpenAPI
}

func NewRuntime(version, configPath string) (*Runtime, error) {
	thumbTransport := http.DefaultTransport.(*http.Transport).Clone()
	thumbTransport.Proxy = nil
	thumbTransport.DisableKeepAlives = true
	thumbTransport.ResponseHeaderTimeout = 10 * time.Second
	runtime := &Runtime{
		version:    version,
		configPath: configPath,
		config:     DefaultConfig(),
		logs:       lumixsync.DefaultLogHub(),
		task:       TaskStatus{State: "idle"},
		pairing:    PairingStatus{State: "idle", Message: "请先让相机进入等待连接状态。"},
		discover:   lumixsync.Discover,
		probeAddress: func(ctx context.Context, addr string) (lumixsync.Device, error) {
			return lumixsync.ProbeAddress(ctx, addr, nil)
		},
		pollInterval:     time.Second,
		monitorInterval:  time.Second,
		monitorStopWait:  2 * time.Second,
		cameraIO:         lumixsync.NewCameraIO(),
		playbackReadyRun: ^uint64(0),
		runTask:          runCameraTask,
		thumbClient:      &http.Client{Transport: thumbTransport, Timeout: 20 * time.Second},
		thumbSem:         make(chan struct{}, 1),
		nasThumbSem:      make(chan struct{}, 2),
		fnos:             newFnosOpenAPI(""),
	}
	runtime.logs.Info("system", "运行时初始化", map[string]string{
		"version":       version,
		"configPath":    configPath,
		"configPresent": fmt.Sprintf("%t", configPath != ""),
		"goVersion":     goruntime.Version(),
	})
	if configPath == "" {
		return runtime, nil
	}
	data, err := os.ReadFile(configPath)
	if errors.Is(err, os.ErrNotExist) {
		runtime.logs.Info("system", "未找到配置文件，使用默认配置", map[string]string{"configPath": configPath})
		return runtime, nil
	}
	if err != nil {
		runtime.logs.Error("system", "读取配置文件失败", map[string]string{"configPath": configPath, "error": err.Error()})
		return nil, fmt.Errorf("read config: %w", err)
	}
	if err := json.Unmarshal(data, &runtime.config); err != nil {
		runtime.logs.Error("system", "解析配置文件失败", map[string]string{"configPath": configPath, "error": err.Error()})
		return nil, fmt.Errorf("decode config: %w", err)
	}
	if err := runtime.config.Validate(); err != nil {
		runtime.logs.Error("system", "配置文件校验失败", map[string]string{"configPath": configPath, "error": err.Error()})
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	runtime.logs.Info("system", "已加载配置", map[string]string{
		"cameraAddress":           runtime.config.CameraAddress,
		"discoveryMethod":         runtime.config.DiscoveryMethod,
		"syncType":                runtime.config.SyncType,
		"concurrency":             strconv.Itoa(runtime.config.Concurrency),
		"targetSet":               fmt.Sprintf("%t", runtime.config.TargetDirectory != ""),
		"autoDisconnectAfterSync": fmt.Sprintf("%t", runtime.config.AutoDisconnectAfterSync),
	})
	return runtime, nil
}

func (runtime *Runtime) Close() {
	runtime.mu.Lock()
	active := runtime.activePairing
	runtime.activePairing = nil
	if runtime.pairCancel != nil {
		runtime.pairCancel()
		runtime.pairCancel = nil
	}
	if runtime.monitorCancel != nil {
		runtime.monitorCancel()
		runtime.monitorCancel = nil
	}
	if runtime.cancel != nil {
		runtime.cancel()
		runtime.cancel = nil
	}
	runtime.pairRun++
	runtime.mu.Unlock()
	if active != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = active.Cancel(ctx)
		cancel()
	}
}

func (runtime *Runtime) Config() Config {
	runtime.mu.RLock()
	defer runtime.mu.RUnlock()
	return runtime.config
}

func (runtime *Runtime) UpdateConfig(config Config) error {
	config.Concurrency = SyncConcurrency
	if err := config.Validate(); err != nil {
		runtime.logs.Warn("config", "配置校验失败", map[string]string{"error": err.Error()})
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
		runtime.logs.Error("config", "保存配置失败", map[string]string{"error": err.Error()})
		return err
	}
	runtime.logs.Info("config", "配置已更新", map[string]string{
		"cameraAddress":           config.CameraAddress,
		"discoveryMethod":         config.DiscoveryMethod,
		"syncType":                config.SyncType,
		"concurrency":             strconv.Itoa(config.Concurrency),
		"targetSet":               fmt.Sprintf("%t", config.TargetDirectory != ""),
		"autoDisconnectAfterSync": fmt.Sprintf("%t", config.AutoDisconnectAfterSync),
	})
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
	status := runtime.task
	if runtime.task.Current != nil {
		current := *runtime.task.Current
		status.Current = &current
	}
	status.Files = append([]syncengine.FileProgress(nil), runtime.task.Files...)
	return status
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
	client := runtime.fnosClient()
	task := runtime.task
	if runtime.task.Current != nil {
		current := *runtime.task.Current
		task.Current = &current
	}
	task.Files = append([]syncengine.FileProgress(nil), runtime.task.Files...)
	return map[string]any{
		"version": runtime.version,
		"config": map[string]any{
			"cameraConfigured": runtime.config.CameraAddress != "",
			"targetConfigured": runtime.config.TargetDirectory != "",
			"discoveryMethod":  runtime.config.DiscoveryMethod,
			"syncType":         runtime.config.SyncType,
			"concurrency":      runtime.config.Concurrency,
		},
		"fnos": map[string]any{
			"inFnos":           client.inFnos(GatewayUser{}),
			"openApiAvailable": client.available(),
			"sysVersion":       strings.TrimSpace(client.getenv("TRIM_SYS_VERSION")),
			"sysArch":          strings.TrimSpace(client.getenv("TRIM_SYS_ARCH")),
		},
		"task":                  task,
		"sensitiveDataIncluded": false,
	}
}
