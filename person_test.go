package main

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestDecodeYOLOX(t *testing.T) {
	const inW, inH = 64, 64 // grids 8x8, 4x4 and 2x2
	out := make([]float32, yoloxAnchors(inW, inH)*85)
	cell := func(stride, gx, gy int) []float32 {
		i := 0
		for _, s := range yoloxStrides {
			if s == stride {
				i += gy*(inW/s) + gx
				break
			}
			i += (inW / s) * (inH / s)
		}
		return out[i*85 : (i+1)*85]
	}
	set := func(r []float32, dx, dy, lw, lh, obj, person float32) {
		r[0], r[1], r[2], r[3], r[4], r[5] = dx, dy, lw, lh, obj, person
	}
	ln2 := float32(math.Ln2)
	set(cell(16, 1, 2), 0.5, 0.5, ln2, ln2, 0.9, 0.8) // 32x32 around (24,40): 72%
	set(cell(8, 2, 4), 1, 1, 2*ln2, 2*ln2, 0.9, 0.7)  // the same box again, weaker: NMS drops it
	set(cell(32, 1, 1), 0.5, 0.5, 0, 0, 0.6, 0.9)     // 32x32 around (48,48): 54%, little overlap
	set(cell(32, 0, 0), 0.5, 0.5, 0, 0, 0.9, 0.3)     // 27%: below the threshold
	r := cell(8, 6, 6)                                // a confident non-person
	set(r, 0.5, 0.5, 0, 0, 0.95, 0.01)
	r[6] = 0.95

	// The model input was the frame at half size: ratio 0.5, frame 128x128.
	boxes := decodeYOLOX(out, inW, inH, 0.5, 128, 128, 0.5)
	if len(boxes) != 2 {
		t.Fatalf("got %d boxes, want 2: %+v", len(boxes), boxes)
	}
	want := PersonBox{X: 0.125, Y: 0.375, W: 0.5, H: 0.5, Score: 0.72}
	b := boxes[0]
	if math.Abs(b.X-want.X) > 1e-6 || math.Abs(b.Y-want.Y) > 1e-6 || math.Abs(b.W-want.W) > 1e-6 ||
		math.Abs(b.H-want.H) > 1e-6 || math.Abs(b.Score-want.Score) > 1e-6 {
		t.Fatalf("box %+v, want %+v", b, want)
	}
	if math.Abs(boxes[1].Score-0.54) > 1e-6 {
		t.Fatalf("second box %+v", boxes[1])
	}
	if decodeYOLOX(out[:100], inW, inH, 0.5, 128, 128, 0.5) != nil {
		t.Fatal("short output decoded")
	}
}

func TestLetterbox(t *testing.T) {
	rgba := image.NewRGBA(image.Rect(0, 0, 8, 4))
	for i := range rgba.Pix {
		if i%4 == 0 || i%4 == 3 {
			rgba.Pix[i] = 255 // red, opaque
		}
	}
	dst := make([]float32, 3*8*8)
	if r := letterbox(rgba, 8, 8, dst); r != 1 {
		t.Fatalf("ratio %v", r)
	}
	plane := 64
	if dst[0] != 0 || dst[plane] != 0 || dst[2*plane] != 255 { // BGR
		t.Fatalf("image pixel = %v %v %v", dst[0], dst[plane], dst[2*plane])
	}
	if p := 5*8 + 3; dst[p] != 114 || dst[plane+p] != 114 || dst[2*plane+p] != 114 {
		t.Fatal("padding is not grey 114")
	}

	// What jpeg.Decode returns: YCbCr.
	ycc := image.NewYCbCr(image.Rect(0, 0, 16, 16), image.YCbCrSubsampleRatio420)
	y, cb, cr := color.RGBToYCbCr(200, 100, 50)
	for i := range ycc.Y {
		ycc.Y[i] = y
	}
	for i := range ycc.Cb {
		ycc.Cb[i], ycc.Cr[i] = cb, cr
	}
	dst = make([]float32, 3*8*8)
	letterbox(ycc, 8, 8, dst)
	for i, want := range []float32{50, 100, 200} {
		if v := dst[i*plane+9]; math.Abs(float64(v-want)) > 3 {
			t.Fatalf("channel %d = %v, want about %v", i, v, want)
		}
	}
}

func grayJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = 90
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestMovedInAndBoxedSnapshot(t *testing.T) {
	dir := t.TempDir()
	c := NewCamera(CameraConfig{}, dir)
	now := time.Now()
	for y := 10; y < 13; y++ {
		for x := 20; x < 23; x++ {
			c.movedAt[y*gridW+x] = now.Add(-time.Second)
		}
	}
	over := PersonBox{X: 19.0 / gridW, Y: 9.0 / gridH, W: 5.0 / gridW, H: 5.0 / gridH}
	if !c.MovedIn(over, 3*time.Second, now) {
		t.Fatal("motion inside the box not seen")
	}
	if c.MovedIn(over, 500*time.Millisecond, now) {
		t.Fatal("old motion counted")
	}
	if c.MovedIn(PersonBox{X: 0.6, Y: 0.6, W: 0.3, H: 0.3}, 3*time.Second, now) {
		t.Fatal("motion elsewhere counted")
	}

	name := c.SnapshotBoxes("intruder", grayJPEG(t, 64, 48), []PersonBox{{X: 0.25, Y: 0.25, W: 0.5, H: 0.5}})
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := jpeg.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	if r, g, _, _ := img.At(17, 24).RGBA(); r>>8 < 170 || g>>8 > 110 {
		t.Fatalf("no red box edge: r=%d g=%d", r>>8, g>>8)
	}
	if r, g, _, _ := img.At(32, 24).RGBA(); r>>8 > 120 || g>>8 < 60 {
		t.Fatalf("box drawn inside: r=%d g=%d", r>>8, g>>8)
	}
}

type fakeDetector struct{ boxes []PersonBox }

func (f fakeDetector) Detect(image.Image) ([]PersonBox, error) {
	return append([]PersonBox{}, f.boxes...), nil
}
func (f fakeDetector) Name() string { return "fake" }

func TestPersonWatchRunsOnlyWhenWanted(t *testing.T) {
	c := NewCamera(CameraConfig{}, t.TempDir())
	c.publish(grayJPEG(t, 64, 48), 10)
	p := NewPersonWatch(c, 20*time.Millisecond, func() (Detector, error) {
		return fakeDetector{[]PersonBox{{X: 0.1, Y: 0.1, W: 0.2, H: 0.5, Score: 0.9}}}, nil
	})
	var wanted atomic.Bool
	got := make(chan PersonResult, 10)
	p.SetWanted(wanted.Load)
	p.SetHandler(func(r PersonResult) { got <- r })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go p.Run(ctx)

	select {
	case <-got:
		t.Fatal("detected while not wanted")
	case <-time.After(150 * time.Millisecond):
	}
	if s := p.Status(); !s.Ready || s.Active || s.Model != "fake" || p.OK() {
		t.Fatalf("idle status %+v", s)
	}
	wanted.Store(true)
	p.Poke()
	select {
	case r := <-got:
		if len(r.Boxes) != 1 || r.Frame == nil || r.Boxes[0].Moving {
			t.Fatalf("result %+v", r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no detection while wanted")
	}
	if s := p.Status(); !s.Active || !p.OK() || len(s.Persons) != 1 {
		t.Fatalf("active status %+v", s)
	}
	// The same frame is not analysed twice.
	select {
	case <-got:
		t.Fatal("same frame analysed again")
	case <-time.After(150 * time.Millisecond):
	}
}

func TestPersonWatchReportsLoadError(t *testing.T) {
	p := NewPersonWatch(nil, time.Second, func() (Detector, error) {
		return NewPersonDetector(filepath.Join(t.TempDir(), "missing.onnx"), 1, 0.5, 640, 480)
	})
	p.Run(context.Background()) // returns at once
	if s := p.Status(); !s.Enabled || s.Ready || s.Error == "" {
		t.Fatalf("status %+v", s)
	}
	var none *PersonWatch
	none.Poke()
	if none.OK() || none.Status().Enabled {
		t.Fatal("nil PersonWatch")
	}
}
