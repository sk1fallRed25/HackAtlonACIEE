package main

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"log"
	"math"
	"sort"
	"sync"
	"time"
)

// AI person detection, the filter in front of the intruder alarm.
//
// A small neural network, YOLOX-nano (trained on COCO, Apache-2.0, 0.9 M
// parameters), finds people in the camera image. It runs on the Pi's CPU
// with a pure-Go runner (nn.go): no extra library, no cloud, no image ever
// leaves the Pi. While the house is armed, the intruder alarm needs the PIR
// and a person the camera saw moving, so pets, shadows, curtains and light
// changes no longer set it off.

// PersonBox is one detected person, in fractions of the camera frame.
type PersonBox struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	W      float64 `json:"w"`
	H      float64 `json:"h"`
	Score  float64 `json:"score"`
	Moving bool    `json:"moving"` // the camera saw motion inside the box
}

// Detector finds people in one image (person_model.go).
type Detector interface {
	Detect(img image.Image) ([]PersonBox, error)
	Name() string
}

// PersonResult is one finished detection.
type PersonResult struct {
	Boxes []PersonBox
	Frame []byte // the JPEG the boxes were found in
	At    time.Time
}

// AIStatus is what the dashboard shows about person detection.
type AIStatus struct {
	Enabled bool        `json:"enabled"`
	Ready   bool        `json:"ready"`  // model loaded
	Active  bool        `json:"active"` // looking now: armed, or the live view is open
	OK      bool        `json:"ok"`     // recent result
	Model   string      `json:"model,omitempty"`
	Error   string      `json:"error,omitempty"`
	InferMs int64       `json:"infer_ms"`
	Persons []PersonBox `json:"persons"`
	AgeMs   int64       `json:"age_ms"` // age of Persons, -1 = no result yet
}

const (
	minDetectGap = 250 * time.Millisecond // at most ~4 detections per second
	movedWindow  = 3 * time.Second        // "moving" = motion inside the box this recently
	aiFresh      = 5 * time.Second        // results older than this mean the AI is not looking
)

// PersonWatch runs the detector on the latest camera frame while it is
// wanted (house armed, or someone watching the live view): every `every`,
// and right away when the PIR or the camera reports motion (Poke).
type PersonWatch struct {
	cam    *Camera
	load   func() (Detector, error)
	every  time.Duration
	onSeen func(PersonResult)
	wanted func() bool
	poke   chan struct{}

	mu     sync.Mutex
	status AIStatus
	at     time.Time // time of the last successful detection
	errLog time.Time
}

// NewPersonWatch prepares person detection; load runs in Run, so a slow or
// missing model never delays the hub.
func NewPersonWatch(cam *Camera, every time.Duration, load func() (Detector, error)) *PersonWatch {
	return &PersonWatch{cam: cam, load: load, every: every, poke: make(chan struct{}, 1),
		status: AIStatus{Enabled: true, Error: "loading the model", AgeMs: -1}}
}

// SetHandler receives every detection (not under any PersonWatch lock).
func (p *PersonWatch) SetHandler(fn func(PersonResult)) { p.onSeen = fn }

// SetWanted decides when detection runs; nil means always.
func (p *PersonWatch) SetWanted(fn func() bool) { p.wanted = fn }

// Poke asks for a detection as soon as possible. It never blocks.
func (p *PersonWatch) Poke() {
	if p == nil {
		return
	}
	select {
	case p.poke <- struct{}{}:
	default:
	}
}

func (p *PersonWatch) Run(ctx context.Context) {
	det, err := p.load()
	p.mu.Lock()
	if err != nil {
		p.status.Error = err.Error()
	} else {
		p.status.Ready, p.status.Model, p.status.Error = true, det.Name(), ""
	}
	p.mu.Unlock()
	if err != nil {
		log.Printf("AI person detection off: %v", err)
		return
	}
	log.Printf("AI person detection ready: %s", det.Name())
	var last []byte
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.poke:
		case <-time.After(p.every):
		}
		active := p.wanted == nil || p.wanted()
		p.mu.Lock()
		p.status.Active = active
		p.mu.Unlock()
		if !active {
			continue
		}
		frame, _ := p.cam.Latest()
		if len(frame) == 0 || (len(last) > 0 && &frame[0] == &last[0]) {
			continue // no camera, or no new frame since the last detection
		}
		last = frame
		img, err := jpeg.Decode(bytes.NewReader(frame))
		if err != nil {
			continue
		}
		t0 := time.Now()
		boxes, err := det.Detect(img)
		took := time.Since(t0)
		now := time.Now()
		for i := range boxes {
			boxes[i].Moving = p.cam.MovedIn(boxes[i], movedWindow, now)
		}
		p.mu.Lock()
		p.status.InferMs = took.Milliseconds()
		if err != nil {
			p.status.OK, p.status.Error = false, err.Error()
		} else {
			p.status.OK, p.status.Error, p.status.Persons, p.at = true, "", boxes, now
		}
		logErr := err != nil && now.Sub(p.errLog) > time.Minute
		if logErr {
			p.errLog = now
		}
		p.mu.Unlock()
		if logErr {
			log.Printf("AI person detection: %v", err)
		}
		if err == nil && p.onSeen != nil {
			p.onSeen(PersonResult{Boxes: boxes, Frame: frame, At: now})
		}
		// Leave the CPU to the rest of the hub (and the kiosk) between runs.
		select {
		case <-ctx.Done():
			return
		case <-time.After(max(minDetectGap, took)):
		}
	}
}

// OK reports whether person detection works and has looked at a recent
// camera frame, i.e. whether the intruder rule can rely on it.
func (p *PersonWatch) OK() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status.OK && time.Since(p.at) < aiFresh
}

func (p *PersonWatch) Status() AIStatus {
	if p == nil {
		return AIStatus{AgeMs: -1}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.status
	s.Persons = append([]PersonBox{}, s.Persons...)
	if !p.at.IsZero() {
		s.AgeMs = time.Since(p.at).Milliseconds()
	}
	if s.OK && time.Since(p.at) > aiFresh {
		s.OK, s.Persons = false, []PersonBox{}
	}
	return s
}

// ---- YOLOX pre- and post-processing (see person_test.go) ----

var yoloxStrides = []int{8, 16, 32}

// yoloxAnchors is the number of predictions YOLOX makes for a w x h input.
func yoloxAnchors(w, h int) int {
	n := 0
	for _, s := range yoloxStrides {
		n += (w / s) * (h / s)
	}
	return n
}

// letterbox writes img into dst as a 3 x inH x inW tensor the way YOLOX was
// trained: aspect ratio kept, image in the top-left corner, the rest grey
// 114, bilinear scaling, planar BGR 0-255. It returns the scale factor.
func letterbox(img image.Image, inW, inH int, dst []float32) float64 {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	r := math.Min(float64(inW)/float64(w), float64(inH)/float64(h))
	nw, nh := min(inW, int(float64(w)*r)), min(inH, int(float64(h)*r))
	plane := inW * inH
	for i := range 3 * plane {
		dst[i] = 114
	}
	xs, ys := taps(nw, w, r), taps(nh, h, r)
	ycc, isYCC := img.(*image.YCbCr)
	for y, ty := range ys {
		for x, tx := range xs {
			var rr, gg, bb float32
			if isYCC {
				yv := bilerp(tx, ty, func(sx, sy int) float32 { return float32(ycc.Y[ycc.YOffset(b.Min.X+sx, b.Min.Y+sy)]) })
				cb := bilerp(tx, ty, func(sx, sy int) float32 { return float32(ycc.Cb[ycc.COffset(b.Min.X+sx, b.Min.Y+sy)]) }) - 128
				cr := bilerp(tx, ty, func(sx, sy int) float32 { return float32(ycc.Cr[ycc.COffset(b.Min.X+sx, b.Min.Y+sy)]) }) - 128
				rr, gg, bb = yv+1.402*cr, yv-0.344136*cb-0.714136*cr, yv+1.772*cb
			} else {
				c0, c1, c2, _ := img.At(b.Min.X+tx.a, b.Min.Y+ty.a).RGBA()
				rr, gg, bb = float32(c0>>8), float32(c1>>8), float32(c2>>8)
			}
			i := y*inW + x
			dst[i], dst[plane+i], dst[2*plane+i] = clamp255(bb), clamp255(gg), clamp255(rr)
		}
	}
	return r
}

// tap: a source position between pixels a and b, f of the way to b.
type tap struct {
	a, b int
	f    float32
}

// taps maps n output pixels back onto src source pixels at scale r.
func taps(n, src int, r float64) []tap {
	t := make([]tap, n)
	for i := range t {
		s := math.Max(0, math.Min((float64(i)+0.5)/r-0.5, float64(src-1)))
		a := int(s)
		t[i] = tap{a, min(a+1, src-1), float32(s - float64(a))}
	}
	return t
}

func bilerp(x, y tap, at func(x, y int) float32) float32 {
	top := at(x.a, y.a)*(1-x.f) + at(x.b, y.a)*x.f
	bot := at(x.a, y.b)*(1-x.f) + at(x.b, y.b)*x.f
	return top*(1-y.f) + bot*y.f
}

func clamp255(v float32) float32 { return max(0, min(255, v)) }

// decodeYOLOX turns the raw YOLOX output (one row of 85 numbers per grid
// cell: box offsets, objectness, 80 COCO class scores) into person boxes in
// fractions of a fw x fh frame, for an inW x inH model input. Objectness
// and class scores are already sigmoid outputs; person is COCO class 0.
func decodeYOLOX(out []float32, inW, inH int, ratio float64, fw, fh int, thresh float64) []PersonBox {
	const cols = 85
	if len(out) < yoloxAnchors(inW, inH)*cols {
		return nil
	}
	clamp := func(v float64) float64 { return math.Max(0, math.Min(1, v)) }
	var boxes []PersonBox
	i := 0
	for _, s := range yoloxStrides {
		st := float64(s)
		for gy := range inH / s {
			for gx := range inW / s {
				row := out[i*cols : (i+1)*cols]
				i++
				score := float64(row[4]) * float64(row[5])
				if score < thresh {
					continue
				}
				cx := (float64(row[0]) + float64(gx)) * st
				cy := (float64(row[1]) + float64(gy)) * st
				bw := math.Exp(float64(row[2])) * st
				bh := math.Exp(float64(row[3])) * st
				x0 := clamp((cx - bw/2) / ratio / float64(fw))
				x1 := clamp((cx + bw/2) / ratio / float64(fw))
				y0 := clamp((cy - bh/2) / ratio / float64(fh))
				y1 := clamp((cy + bh/2) / ratio / float64(fh))
				if x1 > x0 && y1 > y0 {
					boxes = append(boxes, PersonBox{X: x0, Y: y0, W: x1 - x0, H: y1 - y0, Score: score})
				}
			}
		}
	}
	return nms(boxes, 0.45, 10)
}

// nms keeps the best box of each group of overlapping boxes.
func nms(boxes []PersonBox, iou float64, limit int) []PersonBox {
	sort.Slice(boxes, func(i, j int) bool { return boxes[i].Score > boxes[j].Score })
	var keep []PersonBox
	for _, c := range boxes {
		ok := true
		for _, k := range keep {
			if boxIoU(c, k) > iou {
				ok = false
				break
			}
		}
		if ok {
			keep = append(keep, c)
			if len(keep) == limit {
				break
			}
		}
	}
	return keep
}

func boxIoU(a, b PersonBox) float64 {
	ix := math.Min(a.X+a.W, b.X+b.W) - math.Max(a.X, b.X)
	iy := math.Min(a.Y+a.H, b.Y+b.H) - math.Max(a.Y, b.Y)
	if ix <= 0 || iy <= 0 {
		return 0
	}
	inter := ix * iy
	return inter / (a.W*a.H + b.W*b.H - inter)
}
