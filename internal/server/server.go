package server

import (
	"embed"
	"encoding/json"
	"net/http"
	"strings"
)

//go:embed web/index.html
var assets embed.FS

func Handler(version string) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet && request.Method != http.MethodHead {
			response.Header().Set("Allow", "GET, HEAD")
			http.Error(response, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		path := strings.TrimPrefix(request.URL.Path, "/app/lumixsync")
		switch path {
		case "/health":
			response.Header().Set("Content-Type", "application/json; charset=utf-8")
			response.Header().Set("Cache-Control", "no-store")
			_ = json.NewEncoder(response).Encode(map[string]string{"status": "ok", "version": version})
		case "", "/":
			page, err := assets.ReadFile("web/index.html")
			if err != nil {
				http.Error(response, "page unavailable", 500)
				return
			}
			response.Header().Set("Content-Type", "text/html; charset=utf-8")
			response.Header().Set("X-Content-Type-Options", "nosniff")
			_, _ = response.Write(page)
		default:
			http.NotFound(response, request)
		}
	})
}
