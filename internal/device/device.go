package device

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const probeTimeout = 3 * time.Second

var (
	formatLinePattern   = regexp.MustCompile(`^\s*\[\d+\]:\s+'([^']+)'\s+\((.+)\)\s*$`)
	discreteSizePattern = regexp.MustCompile(`^\s*Size:\s+Discrete\s+(\d+)x(\d+)\s*$`)
	stepwiseSizePattern = regexp.MustCompile(`^\s*Size:\s+Stepwise\s+(\d+)x(\d+)\s+-\s+(\d+)x(\d+)\s+with step\s+(\d+)/(\d+)\s*$`)
	intervalPattern     = regexp.MustCompile(`^\s*Interval:\s+Discrete\s+[0-9.]+s\s+\(([0-9.]+)\s+fps\)\s*$`)
)

type Info struct {
	ID           string        `json:"id"`
	Path         string        `json:"path"`
	Name         string        `json:"name"`
	Capabilities *Capabilities `json:"capabilities,omitempty"`
	ProbeError   string        `json:"probeError,omitempty"`
}

type Capabilities struct {
	Formats       []FormatCapability `json:"formats"`
	PreferredMode string             `json:"preferredMode"`
	Recommended   RecommendedConfig  `json:"recommended"`
}

type RecommendedConfig struct {
	Mode   string `json:"mode"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	FPS    int    `json:"fps"`
}

type FormatCapability struct {
	PixelFormat string            `json:"pixelFormat"`
	Description string            `json:"description"`
	Mode        string            `json:"mode"`
	Sizes       []FrameSizeOption `json:"sizes,omitempty"`
}

type FrameSizeOption struct {
	Width      int       `json:"width"`
	Height     int       `json:"height"`
	Stepwise   bool      `json:"stepwise,omitempty"`
	MaxWidth   int       `json:"maxWidth,omitempty"`
	MaxHeight  int       `json:"maxHeight,omitempty"`
	StepWidth  int       `json:"stepWidth,omitempty"`
	StepHeight int       `json:"stepHeight,omitempty"`
	FPS        []int     `json:"fps,omitempty"`
	RawFPS     []float64 `json:"rawFps,omitempty"`
}

func List() ([]Info, error) {
	entries := make([]Info, 0)
	seen := map[string]struct{}{}

	symlinks, err := filepath.Glob("/dev/v4l/by-id/*")
	if err == nil {
		for _, path := range symlinks {
			target, resolveErr := filepath.EvalSymlinks(path)
			if resolveErr != nil {
				target = path
			}
			if _, ok := seen[path]; ok {
				continue
			}
			seen[path] = struct{}{}

			info := Info{
				ID:   filepath.Base(path),
				Path: path,
				Name: filepath.Base(target),
			}
			enrichCapabilities(&info)
			entries = append(entries, info)
		}
	}

	fallback, err := filepath.Glob("/dev/video*")
	if err != nil {
		return nil, err
	}
	for _, path := range fallback {
		if _, statErr := os.Stat(path); statErr != nil {
			continue
		}
		if _, ok := seen[path]; ok {
			continue
		}
		seen[path] = struct{}{}

		info := Info{
			ID:   filepath.Base(path),
			Path: path,
			Name: filepath.Base(path),
		}
		enrichCapabilities(&info)
		entries = append(entries, info)
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Path < entries[j].Path
	})

	return entries, nil
}

func Probe(path string) (*Capabilities, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, fmt.Errorf("device path is required")
	}

	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "v4l2-ctl", "-d", path, "--list-formats-ext")
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, fmt.Errorf("probe timeout for %s", path)
		}
		message := strings.TrimSpace(stderr.String())
		if message == "" {
			message = err.Error()
		}
		return nil, fmt.Errorf("probe %s: %s", path, message)
	}

	return parseCapabilities(stdout.String()), nil
}

func enrichCapabilities(info *Info) {
	caps, err := Probe(info.Path)
	if err != nil {
		info.ProbeError = err.Error()
		return
	}
	info.Capabilities = caps
}

func parseCapabilities(raw string) *Capabilities {
	var (
		formats []*FormatCapability
		current *FormatCapability
		size    *FrameSizeOption
	)

	lines := strings.Split(raw, "\n")
	for _, line := range lines {
		if match := formatLinePattern.FindStringSubmatch(line); len(match) == 3 {
			entry := &FormatCapability{
				PixelFormat: strings.TrimSpace(match[1]),
				Description: strings.TrimSpace(match[2]),
				Mode:        modeForPixelFormat(match[1]),
			}
			formats = append(formats, entry)
			current = entry
			size = nil
			continue
		}

		if current == nil {
			continue
		}

		if match := discreteSizePattern.FindStringSubmatch(line); len(match) == 3 {
			width, _ := strconv.Atoi(match[1])
			height, _ := strconv.Atoi(match[2])
			current.Sizes = append(current.Sizes, FrameSizeOption{
				Width:  width,
				Height: height,
			})
			size = &current.Sizes[len(current.Sizes)-1]
			continue
		}

		if match := stepwiseSizePattern.FindStringSubmatch(line); len(match) == 7 {
			minWidth, _ := strconv.Atoi(match[1])
			minHeight, _ := strconv.Atoi(match[2])
			maxWidth, _ := strconv.Atoi(match[3])
			maxHeight, _ := strconv.Atoi(match[4])
			stepWidth, _ := strconv.Atoi(match[5])
			stepHeight, _ := strconv.Atoi(match[6])
			current.Sizes = append(current.Sizes, FrameSizeOption{
				Width:      minWidth,
				Height:     minHeight,
				Stepwise:   true,
				MaxWidth:   maxWidth,
				MaxHeight:  maxHeight,
				StepWidth:  stepWidth,
				StepHeight: stepHeight,
			})
			size = &current.Sizes[len(current.Sizes)-1]
			continue
		}

		if match := intervalPattern.FindStringSubmatch(line); len(match) == 2 && size != nil {
			fpsFloat, err := strconv.ParseFloat(match[1], 64)
			if err != nil {
				continue
			}
			size.RawFPS = append(size.RawFPS, fpsFloat)
			fpsInt := int(fpsFloat + 0.5)
			if fpsInt > 0 && !containsInt(size.FPS, fpsInt) {
				size.FPS = append(size.FPS, fpsInt)
			}
		}
	}

	result := &Capabilities{
		Formats: make([]FormatCapability, 0, len(formats)),
	}
	for _, format := range formats {
		result.Formats = append(result.Formats, *format)
	}
	result.PreferredMode = preferredMode(result.Formats)
	result.Recommended = recommendedConfig(result.Formats, result.PreferredMode)
	return result
}

func modeForPixelFormat(pixelFormat string) string {
	switch strings.ToUpper(strings.TrimSpace(pixelFormat)) {
	case "H264":
		return "h264"
	case "MJPG", "JPEG":
		return "mjpeg"
	default:
		return "raw"
	}
}

func preferredMode(formats []FormatCapability) string {
	// Prefer transcoding paths first so the emitted H264 stays aligned with the
	// fixed WebRTC fmtp profile-level-id advertised by the server.
	for _, mode := range []string{"mjpeg", "raw", "h264"} {
		for _, format := range formats {
			if format.Mode == mode {
				return mode
			}
		}
	}
	return "raw"
}

func recommendedConfig(formats []FormatCapability, mode string) RecommendedConfig {
	config := RecommendedConfig{
		Mode:   mode,
		Width:  1280,
		Height: 720,
		FPS:    30,
	}

	bestScore := -1 << 30
	for _, format := range formats {
		if format.Mode != mode {
			continue
		}
		for _, size := range format.Sizes {
			score := 0
			width := size.Width
			height := size.Height
			if size.Stepwise {
				width = clampDimension(1280, size.Width, size.MaxWidth, size.StepWidth)
				height = clampDimension(720, size.Height, size.MaxHeight, size.StepHeight)
			}

			score -= abs(width-1280) + abs(height-720)
			if width*height >= 1280*720 {
				score += 200
			}

			fps := pickFPS(size.FPS)
			score -= abs(fps - 30)
			if fps >= 30 {
				score += 50
			}

			if score > bestScore {
				bestScore = score
				config.Width = width
				config.Height = height
				config.FPS = fps
			}
		}
	}

	return config
}

func pickFPS(options []int) int {
	if len(options) == 0 {
		return 30
	}

	best := options[0]
	bestScore := abs(best - 30)
	for _, fps := range options[1:] {
		score := abs(fps - 30)
		if score < bestScore || (score == bestScore && fps > best) {
			best = fps
			bestScore = score
		}
	}
	return best
}

func clampDimension(target, minValue, maxValue, step int) int {
	if step <= 0 {
		step = 1
	}
	if target < minValue {
		return minValue
	}
	if target > maxValue {
		target = maxValue
	}
	delta := target - minValue
	return minValue + (delta/step)*step
}

func containsInt(values []int, target int) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
