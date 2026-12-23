package server

import (
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"strings"
)

//go:embed web/ui
var assets embed.FS

const (
	uiDir             = "web/ui/"
	uiShell           = "web/ui/index.html"
	authCallbackShell = "web/ui/auth-callback.html"
	gatewayPrefix     = "/app/lumixsync"
)

func Handler(version string) http.Handler {
	runtime, _ := NewRuntime(version, "")
	return HandlerWithRuntime(version, runtime)
}

func HandlerWithRuntime(version string, runtime *Runtime) http.Handler {
	return HandlerWithBasePath(version, runtime, "")
}

func HandlerWithBasePath(version string, runtime *Runtime, defaultBasePath string) http.Handler {
	if runtime == nil {
		runtime, _ = NewRuntime(version, "")
	}
	defaultBasePath = sanitizeBasePath(defaultBasePath)
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		rawPath := request.URL.Path
		hasGatewayPrefix := rawPath == gatewayPrefix || strings.HasPrefix(rawPath, gatewayPrefix+"/")
		path := rawPath
		if hasGatewayPrefix {
			path = strings.TrimPrefix(rawPath, gatewayPrefix)
		}
		if path == "/health" {
			if request.Method != http.MethodGet && request.Method != http.MethodHead {
				response.Header().Set("Allow", "GET, HEAD")
				http.Error(response, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			writeJSON(response, http.StatusOK, map[string]any{"status": "ok", "version": version})
			return
		}
		switch path {
		case "/api/pairing":
			switch request.Method {
			case http.MethodGet, http.MethodHead:
				writeJSON(response, http.StatusOK, runtime.PairingStatus())
			case http.MethodPost:
				if request.Header.Get("X-Requested-With") != "XMLHttpRequest" {
					http.Error(response, "invalid request", http.StatusForbidden)
					return
				}
				switch request.URL.Query().Get("action") {
				case "start":
					if err := runtime.StartPairing(); err != nil {
						http.Error(response, err.Error(), http.StatusConflict)
						return
					}
				case "cancel":
					runtime.CancelPairing()
				case "disconnect":
					if err := runtime.DisconnectCamera(); err != nil {
						http.Error(response, err.Error(), http.StatusConflict)
						return
					}
				default:
					http.Error(response, "unknown pairing action", http.StatusBadRequest)
					return
				}
				writeJSON(response, http.StatusOK, runtime.PairingStatus())
			default:
				methodNotAllowed(response, http.MethodGet, http.MethodHead, http.MethodPost)
			}
		case "/api/config":
			handleConfig(response, request, runtime)
		case "/api/fs/context":
			handleFSContext(response, request, runtime)
		case "/api/fs/list":
			handleFSList(response, request, runtime)
		case "/api/fs/mkdir":
			handleFSMkdir(response, request, runtime)
		case "/api/task":
			handleTask(response, request, runtime)
		case "/api/gallery":
			handleGallery(response, request, runtime)
		case "/api/gallery/thumb":
			handleGalleryThumb(response, request, runtime)
		case "/api/gallery/delete":
			handleGalleryDelete(response, request, runtime)
		case "/api/diagnostics":
			if request.Method != http.MethodGet && request.Method != http.MethodHead {
				methodNotAllowed(response, http.MethodGet, http.MethodHead)
				return
			}
			writeJSON(response, http.StatusOK, runtime.Diagnostics())
		case "/api/logs", "/api/logs/stream":
			handleLogs(response, request, runtime)
		case "/api/connection-test":
			handleConnectionTest(response, request, runtime)
		case "/auth-callback", "/auth-callback/":
			if request.Method != http.MethodGet && request.Method != http.MethodHead {
				methodNotAllowed(response, http.MethodGet, http.MethodHead)
				return
			}
			serveHTML(response, request, authCallbackShell, resolveBasePath(request, hasGatewayPrefix, defaultBasePath))
		case "", "/", "/gallery", "/connection", "/activity", "/settings", "/logs":
			if request.Method != http.MethodGet && request.Method != http.MethodHead {
				methodNotAllowed(response, http.MethodGet, http.MethodHead)
				return
			}
			serveHTML(response, request, uiShell, resolveBasePath(request, hasGatewayPrefix, defaultBasePath))
		default:
			if strings.HasPrefix(path, "/ui/") {
				if request.Method != http.MethodGet && request.Method != http.MethodHead {
					methodNotAllowed(response, http.MethodGet, http.MethodHead)
					return
				}
				serveAsset(response, request, uiDir+strings.TrimPrefix(path, "/ui/"))
				return
			}
			http.NotFound(response, request)
		}
	})
}

func resolveBasePath(request *http.Request, hasGatewayPrefix bool, defaultBasePath string) string {
	forwarded := sanitizeBasePath(request.Header.Get("X-Forwarded-Prefix"))
	if forwarded != "" {
		if hasGatewayPrefix && !strings.HasSuffix(forwarded, gatewayPrefix) {
			return forwarded + gatewayPrefix
		}
		return forwarded
	}
	if hasGatewayPrefix {
		return gatewayPrefix
	}
	return defaultBasePath
}

func sanitizeBasePath(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || value == "/" {
		return ""
	}
	if !strings.HasPrefix(value, "/") || strings.Contains(value, "..") {
		return ""
	}
	for _, r := range value {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '/' || r == '-' || r == '_') {
			return ""
		}
	}
	return strings.TrimRight(value, "/")
}

// serveHTML renders an embedded HTML page with static asset URLs scoped to the active gateway base path.
func serveHTML(response http.ResponseWriter, request *http.Request, filePath, basePath string) {
	data, err := assets.ReadFile(filePath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			http.Error(response, "not found", http.StatusNotFound)
			return
		}
		http.Error(response, "asset unavailable", http.StatusInternalServerError)
		return
	}
	if basePath != "" {
		html := string(data)
		html = strings.ReplaceAll(html, `href="/ui/`, `href="`+basePath+`/ui/`)
		html = strings.ReplaceAll(html, `src="/ui/`, `src="`+basePath+`/ui/`)
		html = strings.ReplaceAll(html, `from '/ui/`, `from '`+basePath+`/ui/`)
		html = strings.ReplaceAll(html, `from "/ui/`, `from "`+basePath+`/ui/`)
		data = []byte(html)
	}
	response.Header().Set("Content-Type", "text/html; charset=utf-8")
	response.Header().Set("X-Content-Type-Options", "nosniff")
	response.Header().Set("Cache-Control", "no-cache")
	response.WriteHeader(http.StatusOK)
	if request.Method != http.MethodHead {
		_, _ = response.Write(data)
	}
}

// serveAsset serves an embedded file with an explicit content type; the shell is never cached.
func serveAsset(response http.ResponseWriter, request *http.Request, name string) {
	data, err := assets.ReadFile(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			http.Error(response, "not found", http.StatusNotFound)
			return
		}
		http.Error(response, "asset unavailable", http.StatusInternalServerError)
		return
	}
	contentType := "text/html; charset=utf-8"
	if strings.HasSuffix(name, ".js") {
		contentType = "text/javascript; charset=utf-8"
	} else if strings.HasSuffix(name, ".css") {
		contentType = "text/css; charset=utf-8"
	}
	response.Header().Set("Content-Type", contentType)
	response.Header().Set("X-Content-Type-Options", "nosniff")
	response.Header().Set("Cache-Control", "no-cache")
	response.WriteHeader(http.StatusOK)
	if request.Method != http.MethodHead {
		_, _ = response.Write(data)
	}
}

func handleConfig(response http.ResponseWriter, request *http.Request, runtime *Runtime) {
	switch request.Method {
	case http.MethodGet, http.MethodHead:
		writeJSON(response, http.StatusOK, runtime.Config())
	case http.MethodPut:
		config := runtime.Config()
		decoder := json.NewDecoder(http.MaxBytesReader(response, request.Body, 16<<10))
		if err := decoder.Decode(&config); err != nil {
			http.Error(response, "invalid JSON", http.StatusBadRequest)
			return
		}
		config.TargetDirectory = strings.TrimSpace(config.TargetDirectory)
		if config.TargetDirectory != "" {
			if err := runtime.validateTargetDirectoryAccess(request.Context(), gatewayUserFromRequest(request), config.TargetDirectory); err != nil {
				http.Error(response, err.Error(), http.StatusBadRequest)
				return
			}
		}
		if err := runtime.UpdateConfig(config); err != nil {
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(response, http.StatusOK, runtime.Config())
	default:
		methodNotAllowed(response, http.MethodGet, http.MethodHead, http.MethodPut)
	}
}

func handleTask(response http.ResponseWriter, request *http.Request, runtime *Runtime) {
	switch request.Method {
	case http.MethodGet, http.MethodHead:
		writeJSON(response, http.StatusOK, runtime.Task())
	case http.MethodPost:
		if request.Header.Get("X-Requested-With") != "XMLHttpRequest" {
			http.Error(response, "invalid request", http.StatusForbidden)
			return
		}
		switch request.URL.Query().Get("action") {
		case "cancel":
			writeJSON(response, http.StatusOK, map[string]any{"cancelled": runtime.CancelTask()})
		case "start":
			var options TaskOptions
			if request.Body != nil {
				decoder := json.NewDecoder(http.MaxBytesReader(response, request.Body, 256<<10))
				if err := decoder.Decode(&options); err != nil && !errors.Is(err, io.EOF) {
					http.Error(response, "invalid JSON", http.StatusBadRequest)
					return
				}
			}
			if err := runtime.StartTaskForUser(request.Context(), gatewayUserFromRequest(request), options); err != nil {
				http.Error(response, err.Error(), http.StatusConflict)
				return
			}
			writeJSON(response, http.StatusAccepted, runtime.Task())
		default:
			http.Error(response, "unknown task action", http.StatusBadRequest)
		}
	default:
		methodNotAllowed(response, http.MethodGet, http.MethodHead, http.MethodPost)
	}
}

func writeJSON(response http.ResponseWriter, status int, value any) {
	response.Header().Set("Content-Type", "application/json; charset=utf-8")
	response.Header().Set("Cache-Control", "no-store")
	response.WriteHeader(status)
	_ = json.NewEncoder(response).Encode(value)
}

func methodNotAllowed(response http.ResponseWriter, methods ...string) {
	response.Header().Set("Allow", strings.Join(methods, ", "))
	http.Error(response, "method not allowed", http.StatusMethodNotAllowed)
}
