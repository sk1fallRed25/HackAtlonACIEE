package main

import (
	"encoding/binary"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func randTensor(r *rand.Rand, shape ...int) *Tensor {
	t := &Tensor{Shape: shape, F: make([]float32, shapeSize(shape))}
	for i := range t.F {
		t.F[i] = r.Float32()*4 - 2
	}
	return t
}

func testNet() *Net { return &Net{threads: 3, pool: map[int][][]float32{}} }

func closeTo(t *testing.T, what string, got, want []float32) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d values, want %d", what, len(got), len(want))
	}
	for i := range got {
		if d := math.Abs(float64(got[i] - want[i])); d > 1e-4*(1+math.Abs(float64(want[i]))) {
			t.Fatalf("%s: value %d is %v, want %v", what, i, got[i], want[i])
		}
	}
}

// naiveConv is the textbook convolution, in float64.
func naiveConv(x, w *Tensor, bias []float32, group, stride, pad int, silu bool) []float32 {
	cin, h, wd := x.Shape[1], x.Shape[2], x.Shape[3]
	cout, cpg, kh, kw := w.Shape[0], w.Shape[1], w.Shape[2], w.Shape[3]
	oh, ow := (h+2*pad-kh)/stride+1, (wd+2*pad-kw)/stride+1
	out := make([]float32, cout*oh*ow)
	for co := range cout {
		g := co / (cout / group)
		for oy := range oh {
			for ox := range ow {
				s := float64(bias[co])
				for ci := range cpg {
					c := g*(cin/group) + ci
					for ky := range kh {
						for kx := range kw {
							iy, ix := oy*stride-pad+ky, ox*stride-pad+kx
							if iy >= 0 && iy < h && ix >= 0 && ix < wd {
								s += float64(w.F[((co*cpg+ci)*kh+ky)*kw+kx]) * float64(x.F[(c*h+iy)*wd+ix])
							}
						}
					}
				}
				if silu {
					s /= 1 + math.Exp(-s)
				}
				out[(co*oh+oy)*ow+ox] = float32(s)
			}
		}
	}
	return out
}

func TestConvMatchesNaive(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	cases := []struct {
		name                            string
		cin, cout, group, k, s, p, h, w int
	}{
		{"3x3", 5, 6, 1, 3, 1, 1, 9, 7},
		{"3x3 interior fast path", 2, 4, 1, 3, 1, 1, 12, 16},
		{"3x3 stride 2", 3, 4, 1, 3, 2, 1, 8, 10},
		{"1x1", 7, 5, 1, 1, 1, 0, 6, 6},
		{"1x1 odd pixels", 9, 8, 1, 1, 1, 0, 5, 5},
		{"1x1 many channels", 300, 9, 1, 1, 1, 0, 13, 13},
		{"depthwise 3x3", 6, 6, 6, 3, 1, 1, 7, 9},
		{"depthwise 3x3 stride 2", 4, 4, 4, 3, 2, 1, 8, 8},
		{"depthwise 5x5", 3, 3, 3, 5, 1, 2, 6, 7},
	}
	for _, c := range cases {
		for _, silu := range []bool{false, true} {
			x := randTensor(r, 1, c.cin, c.h, c.w)
			w := randTensor(r, c.cout, c.cin/c.group, c.k, c.k)
			b := randTensor(r, c.cout)
			nd := onnxNode{Op: "Conv", In: []string{"x", "w", "b"}, Out: []string{"y"}, Attr: map[string]onnxAttr{
				"group": {I: int64(c.group)}, "strides": {Ints: []int64{int64(c.s), int64(c.s)}},
				"pads": {Ints: []int64{int64(c.p), int64(c.p), int64(c.p), int64(c.p)}},
			}}
			conv, err := newConvLayer(nd, map[string]*Tensor{"w": w, "b": b})
			if err != nil {
				t.Fatal(c.name, err)
			}
			y, err := testNet().conv(&netNode{onnxNode: nd, conv: conv, silu: silu}, x)
			if err != nil {
				t.Fatal(c.name, err)
			}
			closeTo(t, c.name, y.F, naiveConv(x, w, b.F, c.group, c.s, c.p, silu))
		}
	}
}

func TestExpf(t *testing.T) {
	for x := float32(-80); x <= 80; x += 0.01 {
		want := math.Exp(float64(x))
		if d := math.Abs(float64(expf(x))-want) / want; d > 1e-5 {
			t.Fatalf("expf(%v) = %v, want %v", x, expf(x), want)
		}
	}
	if v := expf(-200); v > 1e-37 {
		t.Fatalf("expf(-200) = %v", v)
	}
	if v := expf(200); math.IsInf(float64(v), 0) || math.IsNaN(float64(v)) || v < 1e38 {
		t.Fatalf("expf(200) = %v", v)
	}
	if s := sigmoid(-200); s != 0 && s > 1e-30 {
		t.Fatalf("sigmoid(-200) = %v", s)
	}
}

func TestMaxPoolResizeSliceConcatTranspose(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	n := testNet()
	x := randTensor(r, 1, 2, 5, 6)
	at := func(c, y, xx int) float32 { return x.F[(c*5+y)*6+xx] }

	mp := &netNode{onnxNode: onnxNode{Attr: map[string]onnxAttr{
		"kernel_shape": {Ints: []int64{3, 3}}, "pads": {Ints: []int64{1, 1, 1, 1}}, "strides": {Ints: []int64{1, 1}}}}}
	y, err := n.maxPool(mp, x)
	if err != nil {
		t.Fatal(err)
	}
	var want []float32
	for c := range 2 {
		for i := range 5 {
			for j := range 6 {
				m := float32(math.Inf(-1))
				for a := max(0, i-1); a < min(5, i+2); a++ {
					for b := max(0, j-1); b < min(6, j+2); b++ {
						m = max(m, at(c, a, b))
					}
				}
				want = append(want, m)
			}
		}
	}
	closeTo(t, "maxpool", y.F, want)

	rs := &netNode{onnxNode: onnxNode{Attr: map[string]onnxAttr{
		"mode": {S: "nearest"}, "coordinate_transformation_mode": {S: "asymmetric"}, "nearest_mode": {S: "floor"}}}}
	y, err = n.resize(rs, []*Tensor{x, nil, {Shape: []int{4}, F: []float32{1, 1, 2, 2}}})
	if err != nil || !equalInts(y.Shape, 1, 2, 10, 12) {
		t.Fatal(err, y.Shape)
	}
	want = want[:0]
	for c := range 2 {
		for i := range 10 {
			for j := range 12 {
				want = append(want, at(c, i/2, j/2))
			}
		}
	}
	closeTo(t, "resize", y.F, want)

	// YOLOX "Focus": every second row and column, starting at 1.
	ints := func(v ...int64) *Tensor { return &Tensor{Shape: []int{len(v)}, I: v, Int: true} }
	y, err = n.slice(nil, []*Tensor{x, ints(1, 1), ints(math.MaxInt64, math.MaxInt64), ints(2, 3), ints(2, 2)})
	if err != nil || !equalInts(y.Shape, 1, 2, 2, 3) {
		t.Fatal(err, y.Shape)
	}
	want = want[:0]
	for c := range 2 {
		for i := 1; i < 5; i += 2 {
			for j := 1; j < 6; j += 2 {
				want = append(want, at(c, i, j))
			}
		}
	}
	closeTo(t, "slice", y.F, want)

	a, b := randTensor(r, 1, 2, 3), randTensor(r, 1, 2, 4)
	y, err = n.concat([]*Tensor{a, b}, 2)
	if err != nil || !equalInts(y.Shape, 1, 2, 7) {
		t.Fatal(err, y.Shape)
	}
	want = append(append(append(append(want[:0], a.F[:3]...), b.F[:4]...), a.F[3:]...), b.F[4:]...)
	closeTo(t, "concat", y.F, want)

	y, err = n.transpose(a, []int64{0, 2, 1})
	if err != nil || !equalInts(y.Shape, 1, 3, 2) {
		t.Fatal(err, y.Shape)
	}
	closeTo(t, "transpose", y.F, []float32{a.F[0], a.F[3], a.F[1], a.F[4], a.F[2], a.F[5]})

	// a constant 1x2x(5*6) still flattens a map of another size
	y, err = n.reshape(x, []*Tensor{x, ints(1, 2, 99)})
	if err != nil || !equalInts(y.Shape, 1, 2, 30) {
		t.Fatal(err, y.Shape)
	}
	closeTo(t, "reshape", y.F, x.F)
}

func equalInts(got []int, want ...int) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// ---- a tiny ONNX file written by hand, to test the reader ----

func pbTag(num, wire int) []byte     { return binary.AppendUvarint(nil, uint64(num<<3|wire)) }
func pbVar(num int, v int64) []byte  { return binary.AppendUvarint(pbTag(num, 0), uint64(v)) }
func pbStr(num int, s string) []byte { return pbMsg(num, []byte(s)) }
func pbMsg(num int, b ...[]byte) []byte {
	var body []byte
	for _, p := range b {
		body = append(body, p...)
	}
	return append(binary.AppendUvarint(pbTag(num, 2), uint64(len(body))), body...)
}

func pbTensor(num int, name string, t *Tensor) []byte {
	var raw []byte
	for _, v := range t.F {
		raw = binary.LittleEndian.AppendUint32(raw, math.Float32bits(v))
	}
	var parts [][]byte
	for _, d := range t.Shape {
		parts = append(parts, pbVar(1, int64(d))) // dims, unpacked
	}
	parts = append(parts, pbVar(2, onnxFloat), pbStr(8, name), pbMsg(9, raw))
	return pbMsg(num, parts...)
}

func pbValue(num int, name string, dims ...int64) []byte {
	var ds [][]byte
	for _, d := range dims {
		ds = append(ds, pbMsg(1, pbVar(1, d)))
	}
	return pbMsg(num, pbStr(1, name), pbMsg(2, pbMsg(1, pbVar(1, onnxFloat), pbMsg(2, ds...))))
}

func pbNode(op string, in, out []string, attrs ...[]byte) []byte {
	var parts [][]byte
	for _, s := range in {
		parts = append(parts, pbStr(1, s))
	}
	for _, s := range out {
		parts = append(parts, pbStr(2, s))
	}
	parts = append(parts, pbStr(4, op))
	for _, a := range attrs {
		parts = append(parts, pbMsg(5, a))
	}
	return pbMsg(1, parts...)
}

func pbIntsAttr(name string, v ...int64) []byte {
	var packed []byte
	for _, x := range v {
		packed = binary.AppendUvarint(packed, uint64(x))
	}
	return append(append(pbStr(1, name), pbVar(20, 7)...), pbMsg(8, packed)...)
}

func TestLoadNetReadsONNXAndFusesSiLU(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	w, b := randTensor(r, 3, 2, 3, 3), randTensor(r, 3)
	graph := pbMsg(7,
		pbNode("Conv", []string{"x", "w", "b"}, []string{"c"}, pbIntsAttr("kernel_shape", 3, 3), pbIntsAttr("pads", 1, 1, 1, 1)),
		pbNode("Sigmoid", []string{"c"}, []string{"s"}),
		pbNode("Mul", []string{"c", "s"}, []string{"y"}),
		pbTensor(5, "w", w), pbTensor(5, "b", b),
		pbValue(11, "x", 1, 2, 5, 5), pbValue(12, "y", 1, 3, 5, 5),
	)
	model := append(pbVar(1, 7), graph...)
	path := filepath.Join(t.TempDir(), "tiny.onnx")
	if err := os.WriteFile(path, model, 0o600); err != nil {
		t.Fatal(err)
	}
	n, err := LoadNet(path, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(n.nodes) != 1 || !n.nodes[0].silu {
		t.Fatalf("Sigmoid + Mul not fused into the Conv: %d nodes", len(n.nodes))
	}
	x := randTensor(r, 1, 2, 5, 5)
	for range 2 { // the second run reuses pooled buffers
		y, shape, err := n.Run(x.F)
		if err != nil || !equalInts(shape, 1, 3, 5, 5) {
			t.Fatal(err, shape)
		}
		closeTo(t, "tiny model", y, naiveConv(x, w, b.F, 1, 1, 1, true))
	}

	bad := append(pbVar(1, 7), pbMsg(7, pbNode("Softmax", []string{"x"}, []string{"y"}),
		pbValue(11, "x", 1, 4), pbValue(12, "y", 1, 4))...)
	if err := os.WriteFile(path, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadNet(path, 1); err == nil || !strings.Contains(err.Error(), "Softmax") {
		t.Fatalf("unsupported operator not reported: %v", err)
	}
	if err := os.WriteFile(path, model[:len(model)-7], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadNet(path, 1); err == nil {
		t.Fatal("truncated model accepted")
	}
}
