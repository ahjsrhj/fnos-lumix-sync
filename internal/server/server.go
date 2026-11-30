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
	uiDir   = "web/ui/"
	uiShell = "web/ui/index.html"
)

func Handler(version string) http.Handler {
	runtime, _ := NewRuntime(version, "")
	return HandlerWithRuntime(version, runtime)
}

func HandlerWithRuntime(version string, runtime *Runtime) http.Handler {
	if runtime == nil {
		runtime, _ = NewRuntime(version, "")
	}
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		path := strings.TrimPrefix(request.URL.Path, "/app/lumixsync")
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
		case "/api/task":
			handleTask(response, request, runtime)
		case "/api/gallery":
			handleGallery(response, request, runtime)
		case "/api/gallery/thumb":
			handleGalleryThumb(response, request, runtime)
		case "/api/diagnostics":
			if request.Method != http.MethodGet && request.Method != http.MethodHead {
				methodNotAllowed(response, http.MethodGet, http.MethodHead)
				return
			}
			writeJSON(response, http.StatusOK, runtime.Diagnostics())
		case "", "/", "/gallery", "/connection", "/activity", "/settings":
			if request.Method != http.MethodGet && request.Method != http.MethodHead {
				methodNotAllowed(response, http.MethodGet, http.MethodHead)
				return
			}
			serveAsset(response, request, uiShell)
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
		var config Config
		decoder := json.NewDecoder(http.MaxBytesReader(response, request.Body, 16<<10))
		if err := decoder.Decode(&config); err != nil {
			http.Error(response, "invalid JSON", http.StatusBadRequest)
			return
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
			if err := runtime.StartTaskWithOptions(options); err != nil {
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
