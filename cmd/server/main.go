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
	wsOriginPatterns := wsOriginPatternsFromEnv()
	wsAllowAllOrigins := parseBoolEnvDefault("WS_ALLOW_ALL_ORIGINS", len(wsOriginPatterns) == 0)

	captureManager := capture.NewManager(capture.Config{
		UDPHost: "127.0.0.1",
		UDPPort: 5004,
		Logger:  logger,
	})

	hub, err := webrtcsvc.NewHub(webrtcsvc.Config{
		RTPListenAddress: "127.0.0.1:5004",
		ICEServers:       iceServersFromEnv(),
		WSOriginPatterns: wsOriginPatterns,
		WSAllowAllOrigins: wsAllowAllOrigins,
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

	logger.Printf("websocket origin policy: allow_all=%t patterns=%v", wsAllowAllOrigins, wsOriginPatterns)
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

func wsOriginPatternsFromEnv() []string {
	raw := strings.TrimSpace(os.Getenv("WS_ORIGIN_PATTERNS"))
	if raw == "" {
		return nil
	}

	parts := strings.Split(raw, ",")
	patterns := make([]string, 0, len(parts))
	for _, part := range parts {
		if value := strings.TrimSpace(part); value != "" {
			patterns = append(patterns, value)
		}
	}
	return patterns
}

func parseBoolEnvDefault(key string, fallback bool) bool {
	value := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	if value == "" {
		return fallback
	}
	switch value {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}
