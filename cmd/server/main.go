package main

import (
	"context"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"fnos-lumix-sync/internal/server"
)

var version = "dev"

func main() {
	socket := flag.String("socket", "", "Unix socket path")
	address := flag.String("listen", "127.0.0.1:56680", "local development listen address")
	check := flag.Bool("check", false, "check the Unix socket health endpoint")
	flag.Parse()
	if *check {
		if *socket == "" {
			log.Fatal("-check requires -socket")
		}
		client := &http.Client{Timeout: time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", *socket)
		}}}
		response, err := client.Get("http://unix/health")
		if err != nil {
			log.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			log.Fatalf("health check: %s", response.Status)
		}
		return
	}
	var listener net.Listener
	var err error
	if *socket != "" {
		listener, err = net.Listen("unix", *socket)
	} else {
		listener, err = net.Listen("tcp", *address)
	}
	if err != nil {
		log.Fatal(err)
	}
	defer listener.Close()
	if *socket != "" {
		if err := os.Chmod(*socket, 0666); err != nil {
			log.Fatal(err)
		}
	}
	log.Printf("LUMIX Sync %s listening on %s", version, listener.Addr())
	configPath := ""
	if packageVariable := os.Getenv("TRIM_PKGVAR"); packageVariable != "" {
		configPath = filepath.Join(packageVariable, "config.json")
	} else if configDir, err := os.UserConfigDir(); err == nil {
		configPath = filepath.Join(configDir, "lumixsync", "config.json")
	}
	runtime, err := server.NewRuntime(version, configPath)
	if err != nil {
		log.Fatal(err)
	}
	defer runtime.Close()
	basePath := ""
	if *socket != "" {
		basePath = "/app/lumixsync"
	}
	service := &http.Server{Handler: server.HandlerWithBasePath(version, runtime, basePath), ReadHeaderTimeout: 5 * time.Second}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-signals
		runtime.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = service.Shutdown(ctx)
	}()
	if err := service.Serve(listener); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
