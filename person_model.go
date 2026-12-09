package main

import (
	"fmt"
	"image"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// yoloxDetector finds people with a YOLOX model (COCO classes, exported to
// ONNX), run on the CPU by the pure-Go runner in nn.go.
type yoloxDetector struct {
	mu       sync.Mutex
	net      *Net
	name     string
	inW, inH int
	thresh   float64
	input    []float32
}

// NewPersonDetector loads a YOLOX model with input 1x3xNxN and output
// 1 x anchors x 85. It runs the model at the camera's aspect ratio: for a
// 4:3 camera a 416x416 model runs at 416x320, the same image scale with a
// quarter less work. threads: CPU cores one detection may use.
func NewPersonDetector(modelPath string, threads int, thresh float64, camW, camH int) (Detector, error) {
	if _, err := os.Stat(modelPath); err != nil {
		return nil, fmt.Errorf("model %s not found (run ./setup-ai.sh)", modelPath)
	}
	net, err := LoadNet(modelPath, threads)
	if err != nil {
		return nil, err
	}
	in := net.InputShape()
	if len(in) != 4 || in[0] != 1 || in[1] != 3 || in[2] != in[3] || in[2]%32 != 0 {
		return nil, fmt.Errorf("%s: input %v is not 1x3xNxN", modelPath, in)
	}
	d := &yoloxDetector{net: net, name: strings.TrimSuffix(filepath.Base(modelPath), ".onnx"), inW: in[3], inH: in[2], thresh: thresh}
	roundUp32 := func(v int) int { return (v + 31) / 32 * 32 }
	switch {
	case camW > camH && camH > 0:
		d.inH = min(d.inH, roundUp32(d.inW*camH/camW))
	case camH > camW && camW > 0:
		d.inW = min(d.inW, roundUp32(d.inH*camW/camH))
	}
	net.SetInputSize(d.inH, d.inW)
	d.input = make([]float32, 3*d.inW*d.inH)
	_, shape, err := net.Run(d.input) // checks the output layout and warms up the buffers
	if err != nil {
		return nil, fmt.Errorf("%s: %w", modelPath, err)
	}
	if len(shape) != 3 || shape[1] != yoloxAnchors(d.inW, d.inH) || shape[2] != 85 {
		return nil, fmt.Errorf("%s: output %v is not a YOLOX COCO model", modelPath, shape)
	}
	return d, nil
}

func (d *yoloxDetector) Detect(img image.Image) ([]PersonBox, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	ratio := letterbox(img, d.inW, d.inH, d.input)
	out, _, err := d.net.Run(d.input)
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	return decodeYOLOX(out, d.inW, d.inH, ratio, b.Dx(), b.Dy(), d.thresh), nil
}

func (d *yoloxDetector) Name() string { return fmt.Sprintf("%s %dx%d", d.name, d.inW, d.inH) }
