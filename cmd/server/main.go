package main

import (
	"log"
	"net/http"
	"os"
	"strings"

	"web_test/internal/capture"
	"web_test/internal/server"
	"web_test/internal/webrtcsvc"
)

func main() {
	logger := log.New(os.Stdout, "[usb-webrtc] ", log.LstdFlags|log.Lmicroseconds)

	captureManager := capture.NewManager(capture.Config{
		UDPHost: "127.0.0.1",
		UDPPort: 5004,
		Logger:  logger,
	})

	hub, err := webrtcsvc.NewHub(webrtcsvc.Config{
		RTPListenAddress: "127.0.0.1:5004",
		ICEServers:       iceServersFromEnv(),
		Logger:           logger,
		OnPlay:           captureManager.Start,
		OnStop:           captureManager.Stop,
	})
	if err != nil {
		logger.Fatalf("create webrtc hub: %v", err)
	}

	addr := envOrDefault("HTTP_ADDR", ":8080")
	srv := server.New(server.Config{
		Logger:  logger,
		Hub:     hub,
		Capture: captureManager,
	})

	logger.Printf("listening on %s", addr)
	if err := http.ListenAndServe(addr, srv.Handler()); err != nil {
		logger.Fatalf("listen and serve: %v", err)
	}
}

func envOrDefault(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func iceServersFromEnv() []string {
	raw := strings.TrimSpace(os.Getenv("STUN_SERVERS"))
	if raw == "" {
		return []string{"stun:stun.l.google.com:19302"}
	}

	parts := strings.Split(raw, ",")
	servers := make([]string, 0, len(parts))
	for _, part := range parts {
		if value := strings.TrimSpace(part); value != "" {
			servers = append(servers, value)
		}
	}
	return servers
}
