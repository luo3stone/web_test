package capture

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"web_test/internal/device"
)

const startupGracePeriod = 500 * time.Millisecond

type Config struct {
	UDPHost string
	UDPPort int
	Logger  *log.Logger
}

type StartRequest struct {
	Device      string `json:"device"`
	Mode        string `json:"mode"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	FPS         int    `json:"fps"`
	BitrateKbps int    `json:"bitrateKbps"`
}

type Manager struct {
	mu      sync.Mutex
	cfg     Config
	cmd     *exec.Cmd
	current StartRequest
	encoder string
}

func NewManager(cfg Config) *Manager {
	return &Manager{cfg: cfg}
}

func (m *Manager) Start(req StartRequest) error {
	originalReq := req
	req, err := m.resolveStartRequest(req)
	if err != nil {
		return err
	}
	if strings.TrimSpace(req.Device) == "" {
		return errors.New("device is required")
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.cmd != nil && m.current == req && m.cmd.Process != nil {
		return nil
	}

	if err := m.stopLocked(); err != nil {
		return err
	}

	args, err := m.buildGStreamerArgs(req)
	if err != nil {
		return err
	}
	if m.cfg.Logger != nil {
		m.cfg.Logger.Printf(
			"capture request resolved: requested_mode=%s resolved_mode=%s device=%s size=%dx%d fps=%d bitrateKbps=%d encoder=%s",
			originalReq.Mode, req.Mode, req.Device, req.Width, req.Height, req.FPS, req.BitrateKbps, m.encoder,
		)
		m.cfg.Logger.Printf("gstreamer pipeline: gst-launch-1.0 %s", strings.Join(args, " "))
	}
	cmd := exec.Command("gst-launch-1.0", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start gstreamer: %w", err)
	}

	m.cmd = cmd
	m.current = req

	exitCh := make(chan error, 1)
	go m.waitCapture(req, cmd, exitCh)

	select {
	case err := <-exitCh:
		return fmt.Errorf("capture exited during startup: %w", err)
	case <-time.After(startupGracePeriod):
	}

	if m.cfg.Logger != nil {
		m.cfg.Logger.Printf("capture started: device=%s mode=%s pid=%d", req.Device, req.Mode, cmd.Process.Pid)
	}

	return nil
}

func (m *Manager) Stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stopLocked()
}

func (m *Manager) stopLocked() error {
	if m.cmd == nil || m.cmd.Process == nil {
		return nil
	}

	proc := m.cmd.Process
	if err := proc.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		_ = proc.Kill()
		m.cmd = nil
		return fmt.Errorf("stop gstreamer: %w", err)
	}

	m.cmd = nil
	return nil
}

func (m *Manager) waitCapture(req StartRequest, cmd *exec.Cmd, exitCh chan<- error) {
	err := cmd.Wait()

	m.mu.Lock()
	if m.cmd == cmd {
		m.cmd = nil
	}
	m.mu.Unlock()

	if m.cfg.Logger != nil {
		if err != nil {
			m.cfg.Logger.Printf("capture exited: device=%s mode=%s err=%v", req.Device, req.Mode, err)
		} else {
			m.cfg.Logger.Printf("capture exited: device=%s mode=%s", req.Device, req.Mode)
		}
	}

	if exitCh != nil {
		exitCh <- err
	}
}

func normalize(req StartRequest) StartRequest {
	if req.Mode == "" {
		req.Mode = "auto"
	}
	if req.BitrateKbps == 0 {
		req.BitrateKbps = 2500
	}
	return req
}

func (m *Manager) resolveStartRequest(req StartRequest) (StartRequest, error) {
	req = normalize(req)
	if strings.TrimSpace(req.Device) == "" {
		return req, errors.New("device is required")
	}

	if req.Mode != "auto" && req.Width > 0 && req.Height > 0 && req.FPS > 0 {
		return req, nil
	}

	caps, err := device.Probe(req.Device)
	if err != nil {
		if req.Mode == "auto" {
			req.Mode = "raw"
		}
		if req.Width == 0 {
			req.Width = 1280
		}
		if req.Height == 0 {
			req.Height = 720
		}
		if req.FPS == 0 {
			req.FPS = 30
		}
		if m.cfg.Logger != nil {
			m.cfg.Logger.Printf("probe failed, fallback config: device=%s mode=%s width=%d height=%d fps=%d err=%v", req.Device, req.Mode, req.Width, req.Height, req.FPS, err)
		}
		return req, nil
	}

	if req.Mode == "auto" {
		req.Mode = caps.Recommended.Mode
	}
	if req.Width == 0 {
		req.Width = caps.Recommended.Width
	}
	if req.Height == 0 {
		req.Height = caps.Recommended.Height
	}
	if req.FPS == 0 {
		req.FPS = caps.Recommended.FPS
	}
	if req.Mode == "" {
		req.Mode = "raw"
	}
	if req.Width == 0 {
		req.Width = 1280
	}
	if req.Height == 0 {
		req.Height = 720
	}
	if req.FPS == 0 {
		req.FPS = 30
	}
	if m.cfg.Logger != nil {
		m.cfg.Logger.Printf("probe resolved config: device=%s preferredMode=%s recommendedMode=%s width=%d height=%d fps=%d formats=%d", req.Device, caps.PreferredMode, req.Mode, req.Width, req.Height, req.FPS, len(caps.Formats))
	}
	return req, nil
}

func (m *Manager) buildGStreamerArgs(req StartRequest) ([]string, error) {
	if !hasGStreamerElement("h264parse") {
		return nil, errors.New("missing GStreamer element h264parse; install gstreamer1.0-plugins-bad")
	}
	if !hasGStreamerElement("rtph264pay") {
		return nil, errors.New("missing GStreamer element rtph264pay; install gstreamer1.0-plugins-good")
	}

	videoCaps := fmt.Sprintf("width=%d,height=%d,framerate=%d/1", req.Width, req.Height, req.FPS)

	switch req.Mode {
	case "h264":
		return []string{
			"-e",
			"v4l2src", "device=" + req.Device,
			"!", "video/x-h264," + videoCaps,
			"!", "h264parse",
			"!", "rtph264pay", "pt=96", "config-interval=1",
			"!", "udpsink", "host=" + m.cfg.UDPHost, fmt.Sprintf("port=%d", m.cfg.UDPPort), "sync=false", "async=false",
		}, nil
	case "mjpeg":
		encoder, err := m.resolveH264Encoder()
		if err != nil {
			return nil, err
		}
		args := []string{
			"-e",
			"v4l2src", "device=" + req.Device,
			"!", "image/jpeg," + videoCaps,
			"!", "jpegdec",
			"!", "videoconvert",
			"!", encoder,
		}
		args = append(args, encoderArgs(encoder, req)...)
		args = append(args,
			"!", "video/x-h264,profile=constrained-baseline,stream-format=byte-stream,alignment=au",
			"!", "h264parse",
			"!", "rtph264pay", "pt=96", "config-interval=1",
			"!", "udpsink", "host="+m.cfg.UDPHost, fmt.Sprintf("port=%d", m.cfg.UDPPort), "sync=false", "async=false",
		)
		return args, nil
	default:
		encoder, err := m.resolveH264Encoder()
		if err != nil {
			return nil, err
		}
		args := []string{
			"-e",
			"v4l2src", "device=" + req.Device,
			"!", "video/x-raw," + videoCaps,
			"!", "videoconvert",
			"!", encoder,
		}
		args = append(args, encoderArgs(encoder, req)...)
		args = append(args,
			"!", "video/x-h264,profile=constrained-baseline,stream-format=byte-stream,alignment=au",
			"!", "h264parse",
			"!", "rtph264pay", "pt=96", "config-interval=1",
			"!", "udpsink", "host="+m.cfg.UDPHost, fmt.Sprintf("port=%d", m.cfg.UDPPort), "sync=false", "async=false",
		)
		return args, nil
	}
}

func (m *Manager) resolveH264Encoder() (string, error) {
	if m.encoder != "" {
		return m.encoder, nil
	}

	for _, candidate := range []string{"x264enc", "openh264enc", "v4l2h264enc", "avenc_h264"} {
		if hasGStreamerElement(candidate) {
			m.encoder = candidate
			return candidate, nil
		}
	}

	return "", errors.New("no H.264 encoder available in GStreamer; install x264enc/openh264enc/v4l2h264enc/avenc_h264 or use a camera that outputs H.264")
}

func hasGStreamerElement(name string) bool {
	cmd := exec.Command("gst-inspect-1.0", name)
	return cmd.Run() == nil
}

func encoderArgs(name string, req StartRequest) []string {
	switch name {
	case "x264enc":
		return []string{"tune=zerolatency", "speed-preset=veryfast", "byte-stream=true", fmt.Sprintf("bitrate=%d", req.BitrateKbps), fmt.Sprintf("key-int-max=%d", req.FPS)}
	case "openh264enc":
		return []string{"multi-thread=4", fmt.Sprintf("bitrate=%d", req.BitrateKbps*1000), "rate-control=bitrate"}
	case "avenc_h264":
		return []string{"preset=ultrafast", fmt.Sprintf("bitrate=%d", req.BitrateKbps*1000)}
	default:
		return nil
	}
}
