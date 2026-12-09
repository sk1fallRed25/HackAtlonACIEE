package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Camera streams MJPEG from rpicam-vid, keeps the latest frame for the
// dashboard's live view and runs motion detection on the Pi (edge computing,
// no cloud): each frame's luma plane is downsampled to a coarse grid and
// compared to a slowly adapting background model.
type Camera struct {
	cfg     CameraConfig
	onMove  func(score float64)
	snapDir string

	mu       sync.Mutex
	frame    []byte
	frameAt  time.Time
	newFrame chan struct{}
	status   CameraStatus

	// motion detector state (camera goroutine only)
	bg       []float32
	warm     int
	hits     int
	frameNum int
}

type CameraConfig struct {
	Width, Height, FPS int
	Threshold          float64 // fraction of grid cells that must change, e.g. 0.03
}

type CameraStatus struct {
	Enabled bool    `json:"enabled"`
	OK      bool    `json:"ok"`
	Error   string  `json:"error,omitempty"`
	Score   float64 `json:"score"`  // last motion score (fraction of changed cells)
	Motion  bool    `json:"motion"` // score above threshold right now
	FPS     float64 `json:"fps"`
}

const gridW, gridH = 64, 48

func NewCamera(cfg CameraConfig, snapDir string) *Camera {
	return &Camera{cfg: cfg, snapDir: snapDir, newFrame: make(chan struct{}),
		status: CameraStatus{Enabled: true, Error: "starting"}}
}

func (c *Camera) SetMotionHandler(fn func(float64)) { c.onMove = fn }

func (c *Camera) Run(ctx context.Context) {
	for ctx.Err() == nil {
		err := c.runOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		c.mu.Lock()
		c.status.OK = false
		c.status.Error = err.Error()
		c.mu.Unlock()
		log.Printf("camera: %v (retrying in 5 s)", err)
		sleepCtx(ctx, 5*time.Second)
	}
}

func (c *Camera) runOnce(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, "rpicam-vid", "-n", "-t", "0", "--codec", "mjpeg",
		"--width", fmt.Sprint(c.cfg.Width), "--height", fmt.Sprint(c.cfg.Height),
		"--framerate", fmt.Sprint(c.cfg.FPS), "--flush", "-o", "-")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start rpicam-vid: %w", err)
	}
	c.bg, c.warm = nil, 0
	n := 0
	start := time.Now()
	splitErr := splitJPEG(bufio.NewReaderSize(out, 256<<10), func(f []byte) {
		n++
		c.publish(f, float64(n)/time.Since(start).Seconds())
		c.analyse(f)
	})
	_ = cmd.Wait()
	msg := lastLine(stderr.String())
	if msg == "" && splitErr != nil {
		msg = splitErr.Error()
	}
	return fmt.Errorf("rpicam-vid stopped: %s", msg)
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

var (
	jpegSOI = []byte{0xFF, 0xD8}
	jpegEOI = []byte{0xFF, 0xD9}
)

// splitJPEG cuts a concatenated MJPEG stream into individual JPEG images.
// Inside entropy-coded data 0xFF is always byte-stuffed, so FF D9 only
// appears as the end-of-image marker.
func splitJPEG(r io.Reader, emit func([]byte)) error {
	buf := make([]byte, 0, 1<<20)
	chunk := make([]byte, 64<<10)
	for {
		n, err := r.Read(chunk)
		buf = append(buf, chunk[:n]...)
		for {
			s := bytes.Index(buf, jpegSOI)
			if s < 0 {
				if len(buf) > 0 {
					buf = append(buf[:0], buf[len(buf)-1])
				}
				break
			}
			e := bytes.Index(buf[s+2:], jpegEOI)
			if e < 0 {
				buf = buf[:copy(buf, buf[s:])]
				break
			}
			end := s + 2 + e + 2
			emit(append([]byte(nil), buf[s:end]...))
			buf = buf[:copy(buf, buf[end:])]
		}
		if len(buf) > 8<<20 {
			buf = buf[:0]
		}
		if err != nil {
			return err
		}
	}
}

func (c *Camera) publish(f []byte, fps float64) {
	c.mu.Lock()
	c.frame, c.frameAt = f, time.Now()
	c.status.OK, c.status.Error, c.status.FPS = true, "", fps
	close(c.newFrame)
	c.newFrame = make(chan struct{})
	c.mu.Unlock()
}

// analyse runs motion detection on every second frame.
func (c *Camera) analyse(f []byte) {
	c.frameNum++
	if c.frameNum%2 != 0 {
		return
	}
	img, err := jpeg.Decode(bytes.NewReader(f))
	if err != nil {
		return
	}
	grid := lumaGrid(img)
	score, ok := c.compare(grid)
	if !ok {
		return
	}
	moving := score >= c.cfg.Threshold && score < 0.6 // >60%: lighting change, not motion
	if moving {
		c.hits++
	} else {
		c.hits = 0
	}
	c.mu.Lock()
	c.status.Score, c.status.Motion = score, moving
	c.mu.Unlock()
	if c.hits >= 2 && c.onMove != nil { // two consecutive frames: ignore single-frame noise
		c.onMove(score)
	}
}

// lumaGrid averages the image brightness into a gridW x gridH grid.
func lumaGrid(img image.Image) []float32 {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	grid := make([]float32, gridW*gridH)
	count := make([]float32, gridW*gridH)
	ycc, isYCC := img.(*image.YCbCr)
	for y := 0; y < h; y += 2 {
		gy := y * gridH / h
		for x := 0; x < w; x += 2 {
			gx := x * gridW / w
			var l float32
			if isYCC {
				l = float32(ycc.Y[ycc.YOffset(b.Min.X+x, b.Min.Y+y)])
			} else {
				r, g, bb, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
				l = float32(19595*r+38470*g+7471*bb) / (1 << 24)
			}
			grid[gy*gridW+gx] += l
			count[gy*gridW+gx]++
		}
	}
	for i := range grid {
		if count[i] > 0 {
			grid[i] /= count[i]
		}
	}
	return grid
}

// compare updates the background model and returns the fraction of cells
// that differ from it. ok is false while the model is warming up.
func (c *Camera) compare(grid []float32) (float64, bool) {
	if c.bg == nil {
		c.bg = append([]float32(nil), grid...)
		return 0, false
	}
	changed := 0
	for i, v := range grid {
		d := v - c.bg[i]
		if d < 0 {
			d = -d
		}
		if d > 22 {
			changed++
		}
		c.bg[i] += (v - c.bg[i]) * 0.08
	}
	c.warm++
	return float64(changed) / float64(len(grid)), c.warm > 8
}

// Latest returns the most recent JPEG and a channel closed when a newer one arrives.
func (c *Camera) Latest() ([]byte, chan struct{}) {
	if c == nil {
		return nil, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.frameAt) > 3*time.Second {
		return nil, c.newFrame
	}
	return c.frame, c.newFrame
}

func (c *Camera) OK() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status.OK && time.Since(c.frameAt) < 3*time.Second
}

func (c *Camera) Status() CameraStatus {
	if c == nil {
		return CameraStatus{Enabled: false}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.status
	if s.OK && time.Since(c.frameAt) > 3*time.Second {
		s.OK, s.Error = false, "no frames"
	}
	return s
}

// Snapshot saves the latest frame and returns its file name ("" if none).
// Only the newest 200 snapshots are kept.
func (c *Camera) Snapshot(reason string) string {
	f, _ := c.Latest()
	if f == nil {
		return ""
	}
	name := time.Now().Format("20060102-150405.000") + "-" + reason + ".jpg"
	if err := os.WriteFile(filepath.Join(c.snapDir, name), f, 0o600); err != nil {
		log.Printf("camera: snapshot: %v", err)
		return ""
	}
	if old, _ := filepath.Glob(filepath.Join(c.snapDir, "*.jpg")); len(old) > 200 {
		sort.Strings(old)
		for _, p := range old[:len(old)-200] {
			os.Remove(p)
		}
	}
	return name
}
