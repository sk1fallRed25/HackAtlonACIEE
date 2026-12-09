package main

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sync"
)

// Net runs an ONNX graph on the CPU, in pure Go. It knows the operators a
// small detector such as YOLOX-nano is made of: Conv (normal and depthwise)
// with x*sigmoid(x) (SiLU) fused into it, Sigmoid, Add, Mul, Concat,
// MaxPool, Resize (nearest), Slice, Reshape and Transpose. Loading a model
// that needs anything else fails with an error naming the operator.
//
// Tensors are float32 in NCHW layout with batch size 1.
type Net struct {
	mu      sync.Mutex
	nodes   []*netNode
	consts  map[string]*Tensor
	input   string
	inShape []int
	output  string
	reads   map[string]int // how many nodes read each computed value
	threads int
	pool    map[int][][]float32 // free activation buffers, by length
}

// Tensor is an n-dimensional array: float32, or int64 for the shape and
// index constants ONNX graphs carry.
type Tensor struct {
	Shape []int
	F     []float32
	I     []int64
	Int   bool
}

type netNode struct {
	onnxNode
	conv *convLayer
	silu bool // Conv output goes through x*sigmoid(x) (fused Sigmoid + Mul)
}

func shapeSize(s []int) int {
	n := 1
	for _, d := range s {
		n *= d
	}
	return n
}

// LoadNet reads an ONNX model; threads is how many cores one run may use.
func LoadNet(path string, threads int) (*Net, error) {
	m, err := loadONNX(path)
	if err != nil {
		return nil, err
	}
	n, err := newNet(m, threads)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return n, nil
}

func newNet(m *onnxModel, threads int) (*Net, error) {
	var err error
	n := &Net{consts: m.Inits, threads: max(1, threads), reads: map[string]int{}, pool: map[int][][]float32{}}
	for _, in := range m.Inputs {
		if _, ok := m.Inits[in.Name]; ok {
			continue // old models list their weights as inputs too
		}
		if n.input != "" {
			return nil, errors.New("more than one input")
		}
		n.input = in.Name
		for _, d := range in.Dims {
			if d <= 0 {
				return nil, fmt.Errorf("input %s has an open dimension", in.Name)
			}
			n.inShape = append(n.inShape, int(d))
		}
	}
	if n.input == "" || len(m.Outputs) != 1 {
		return nil, errors.New("want exactly one input and one output")
	}
	n.output = m.Outputs[0].Name

	readers := map[string][]int{}
	for i, nd := range m.Nodes {
		for _, in := range nd.In {
			readers[in] = append(readers[in], i)
		}
	}
	fused := make([]bool, len(m.Nodes))
	for i, nd := range m.Nodes {
		if fused[i] {
			continue
		}
		if len(nd.Out) != 1 || len(nd.In) == 0 && nd.Op != "Constant" {
			return nil, fmt.Errorf("%s node %q has an unexpected number of inputs or outputs", nd.Op, nd.Name)
		}
		node := &netNode{onnxNode: nd}
		switch nd.Op {
		case "Constant":
			if t := nd.Attr["value"].T; t != nil {
				n.consts[nd.Out[0]] = t
				continue
			}
			return nil, fmt.Errorf("Constant %q is not a tensor", nd.Name)
		case "Conv":
			if node.conv, err = newConvLayer(nd, n.consts); err != nil {
				return nil, fmt.Errorf("Conv %q: %w", nd.Name, err)
			}
			if sig, mul, ok := siluAfter(m.Nodes, readers, i, n.output); ok {
				node.silu, node.Out = true, m.Nodes[mul].Out
				fused[sig], fused[mul] = true, true
			}
		case "Sigmoid", "Add", "Mul", "Concat", "MaxPool", "Resize", "Slice", "Reshape", "Transpose":
		default:
			return nil, fmt.Errorf("operator %s is not supported by the Go runner", nd.Op)
		}
		n.nodes = append(n.nodes, node)
	}
	for _, nd := range n.nodes {
		for _, in := range nd.In {
			if _, c := n.consts[in]; !c && in != "" {
				n.reads[in]++
			}
		}
	}
	return n, nil
}

// siluAfter finds x*sigmoid(x) right after node i: its output is read only by
// a Sigmoid and by a Mul of the output with that Sigmoid.
func siluAfter(nodes []onnxNode, readers map[string][]int, i int, graphOut string) (sig, mul int, ok bool) {
	out := nodes[i].Out[0]
	r := readers[out]
	if out == graphOut || len(r) != 2 {
		return 0, 0, false
	}
	sig, mul = r[0], r[1]
	if nodes[sig].Op != "Sigmoid" {
		sig, mul = mul, sig
	}
	if nodes[sig].Op != "Sigmoid" || nodes[mul].Op != "Mul" || len(nodes[sig].Out) != 1 {
		return 0, 0, false
	}
	s, in := nodes[sig].Out[0], nodes[mul].In
	if s == graphOut || len(readers[s]) != 1 || readers[s][0] != mul || len(in) != 2 ||
		!(in[0] == out && in[1] == s || in[0] == s && in[1] == out) {
		return 0, 0, false
	}
	return sig, mul, true
}

func (n *Net) InputShape() []int { return slices.Clone(n.inShape) }

// SetInputSize runs the network at another image size (h x w); fine for a
// fully convolutional detector, sizes a multiple of its largest stride.
func (n *Net) SetInputSize(h, w int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.inShape = []int{n.inShape[0], n.inShape[1], h, w}
}

// Run evaluates the graph on one input laid out like the model input
// (e.g. 1x3xHxW) and returns the output and its shape.
func (n *Net) Run(input []float32) ([]float32, []int, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(input) != shapeSize(n.inShape) {
		return nil, nil, fmt.Errorf("input has %d values, the model wants %v", len(input), n.inShape)
	}
	vals := map[string]*Tensor{n.input: {Shape: n.inShape, F: input}}
	defer func() { // give the buffers back, also after an error
		for name, t := range vals {
			if name != n.input {
				n.free(t)
			}
		}
	}()
	left := maps.Clone(n.reads)
	for _, nd := range n.nodes {
		in := make([]*Tensor, len(nd.In))
		for i, name := range nd.In {
			if name == "" {
				continue
			}
			t, ok := vals[name]
			if !ok {
				if t, ok = n.consts[name]; !ok {
					return nil, nil, fmt.Errorf("%s %q: input %q is missing", nd.Op, nd.Name, name)
				}
			}
			in[i] = t
		}
		out, err := n.exec(nd, in)
		if err != nil {
			return nil, nil, fmt.Errorf("%s %q: %w", nd.Op, nd.Name, err)
		}
		vals[nd.Out[0]] = out
		for _, name := range nd.In {
			if left[name]--; left[name] == 0 && name != n.input && name != n.output {
				if t, ok := vals[name]; ok {
					n.free(t)
					delete(vals, name)
				}
			}
		}
	}
	res, ok := vals[n.output]
	if !ok {
		return nil, nil, errors.New("the graph did not produce its output")
	}
	delete(vals, n.output) // the caller owns it
	return res.F, res.Shape, nil
}

func (n *Net) alloc(shape []int) *Tensor {
	size := shapeSize(shape)
	if free := n.pool[size]; len(free) > 0 {
		b := free[len(free)-1]
		n.pool[size] = free[:len(free)-1]
		return &Tensor{Shape: shape, F: b}
	}
	return &Tensor{Shape: shape, F: make([]float32, size)}
}

func (n *Net) free(t *Tensor) {
	if t != nil && !t.Int && t.F != nil {
		n.pool[len(t.F)] = append(n.pool[len(t.F)], t.F)
	}
}

func (n *Net) exec(nd *netNode, in []*Tensor) (*Tensor, error) {
	x := in[0]
	if x == nil || x.Int {
		return nil, errors.New("the first input must be a float tensor")
	}
	switch nd.Op {
	case "Conv":
		return n.conv(nd, x)
	case "Sigmoid":
		out := n.alloc(slices.Clone(x.Shape))
		parallel(len(x.F), n.threads, func(lo, hi int) {
			for i, v := range x.F[lo:hi] {
				out.F[lo+i] = sigmoid(v)
			}
		})
		return out, nil
	case "Add", "Mul":
		return n.binary(nd.Op == "Add", x, in[1])
	case "Concat":
		return n.concat(in, int(nd.Attr["axis"].I))
	case "MaxPool":
		return n.maxPool(nd, x)
	case "Resize":
		return n.resize(nd, in)
	case "Slice":
		return n.slice(nd, in)
	case "Reshape":
		return n.reshape(x, in)
	case "Transpose":
		return n.transpose(x, nd.Attr["perm"].Ints)
	}
	return nil, errors.New("not supported")
}

// parallel runs fn on [0,n) split into at most `threads` contiguous parts.
func parallel(n, threads int, fn func(lo, hi int)) {
	threads = min(threads, n)
	if threads <= 1 {
		fn(0, n)
		return
	}
	var wg sync.WaitGroup
	for t := range threads {
		lo, hi := n*t/threads, n*(t+1)/threads
		wg.Go(func() { fn(lo, hi) })
	}
	wg.Wait()
}

// expf is a fast, branch-free float32 e^x, small enough to be inlined
// (relative error < 1e-5 for |x| < 88): x = k*ln2 + r with |r| <= ln2/2,
// e^r by its Taylor series, 2^k written straight into the exponent bits.
// Adding 1.5*2^23 rounds x*log2(e) to the integer k, which then sits in the
// low bits of the sum.
func expf(x float32) float32 {
	const round = 12582912 // 1.5 * 2^23
	x = max(-87, min(x, 88))
	t := x*math.Log2E + round
	f := t - round
	r := x - f*math.Ln2
	p := 1 + r*(1+r*(0.5+r*(1.0/6+r*(1.0/24+r*(1.0/120)))))
	// bits(t) = bits(round) + k, so bits(t) - bits(round) + 127 is the biased exponent
	return p * math.Float32frombits((math.Float32bits(t)-(0x4b400000-127))<<23)
}

func sigmoid(x float32) float32 { return 1 / (1 + expf(-x)) }

// siluSlice replaces each value v by v*sigmoid(v) = v / (1 + e^-v).
func siluSlice(v []float32) {
	for i, x := range v {
		v[i] = x / (1 + expf(-x))
	}
}

// ---- Conv ----

type convLayer struct {
	cin, cout      int
	kh, kw, sh, sw int
	pt, pl, pb, pr int
	depthwise      bool
	k              int       // values per output pixel (cin*kh*kw), normal conv
	w              []float32 // normal: panels of 4 output channels, [k][4]; depthwise: [cout][kh*kw]
	bias           []float32
}

func newConvLayer(nd onnxNode, consts map[string]*Tensor) (*convLayer, error) {
	if len(nd.In) < 2 {
		return nil, errors.New("no weights")
	}
	w := consts[nd.In[1]]
	if w == nil || w.Int || len(w.Shape) != 4 {
		return nil, errors.New("the weights must be a constant 4-D float tensor")
	}
	c := &convLayer{cout: w.Shape[0], kh: w.Shape[2], kw: w.Shape[3], sh: 1, sw: 1}
	if ks := nd.Attr["kernel_shape"].Ints; ks != nil && (len(ks) != 2 || int(ks[0]) != c.kh || int(ks[1]) != c.kw) {
		return nil, errors.New("kernel_shape does not match the weights")
	}
	if s := nd.Attr["strides"].Ints; s != nil {
		if len(s) != 2 || s[0] < 1 || s[1] < 1 {
			return nil, errors.New("bad strides")
		}
		c.sh, c.sw = int(s[0]), int(s[1])
	}
	if p := nd.Attr["pads"].Ints; p != nil {
		if len(p) != 4 || slices.Min(p) < 0 {
			return nil, errors.New("bad pads")
		}
		c.pt, c.pl, c.pb, c.pr = int(p[0]), int(p[1]), int(p[2]), int(p[3])
	}
	for _, d := range nd.Attr["dilations"].Ints {
		if d != 1 {
			return nil, errors.New("dilated convolution is not supported")
		}
	}
	if ap := nd.Attr["auto_pad"].S; ap != "" && ap != "NOTSET" {
		return nil, errors.New("auto_pad is not supported")
	}
	c.bias = make([]float32, c.cout)
	if len(nd.In) > 2 && nd.In[2] != "" {
		b := consts[nd.In[2]]
		if b == nil || b.Int || len(b.F) != c.cout {
			return nil, errors.New("the bias must be a constant with one value per output channel")
		}
		copy(c.bias, b.F)
	}
	group := int64(1)
	if a, ok := nd.Attr["group"]; ok {
		group = a.I
	}
	switch {
	case group == 1:
		c.cin = w.Shape[1]
		c.k = c.cin * c.kh * c.kw
		c.w = make([]float32, (c.cout+3)/4*c.k*4)
		for co := range c.cout {
			for kk := range c.k {
				c.w[(co/4*c.k+kk)*4+co%4] = w.F[co*c.k+kk]
			}
		}
	case group == int64(c.cout) && w.Shape[1] == 1:
		c.cin, c.depthwise, c.w = c.cout, true, w.F
	default:
		return nil, fmt.Errorf("grouped convolution (group %d) is not supported", group)
	}
	return c, nil
}

func (n *Net) conv(nd *netNode, x *Tensor) (*Tensor, error) {
	c := nd.conv
	if len(x.Shape) != 4 || x.Shape[0] != 1 || x.Shape[1] != c.cin {
		return nil, fmt.Errorf("input shape %v, want 1x%dxHxW", x.Shape, c.cin)
	}
	h, w := x.Shape[2], x.Shape[3]
	oh, ow := (h+c.pt+c.pb-c.kh)/c.sh+1, (w+c.pl+c.pr-c.kw)/c.sw+1
	if oh < 1 || ow < 1 {
		return nil, errors.New("input smaller than the kernel")
	}
	out := n.alloc([]int{1, c.cout, oh, ow})
	if c.depthwise {
		c.runDepthwise(x.F, out.F, h, w, oh, ow, nd.silu, n.threads)
	} else {
		c.runGEMM(x.F, out.F, h, w, oh, ow, nd.silu, n.threads)
	}
	return out, nil
}

// runGEMM computes the output 4 channels x 4 pixels at a time. A block of
// pixels is first gathered (im2col) into [k][4] panels small enough to stay
// in the L1 cache, then every [k][4] weight panel is multiplied with them.
func (c *convLayer) runGEMM(x, y []float32, h, w, oh, ow int, useSiLU bool, threads int) {
	P, K := oh*ow, c.k
	pointwise := c.kh == 1 && c.kw == 1 && c.sh == 1 && c.sw == 1 && c.pt+c.pl+c.pb+c.pr == 0
	groups := max(1, min(8, 1024/K)) // groups of 4 pixels per block: <= 16 KB of panels
	block := groups * 4
	parallel((P+block-1)/block, threads, func(lo, hi int) {
		xp := make([]float32, groups*K*4)
		for blk := lo; blk < hi; blk++ {
			p0 := blk * block
			np := min(block, P-p0)
			ng := (np + 3) / 4
			if pointwise {
				for ci := range K {
					src := x[ci*P+p0 : ci*P+p0+np]
					for g := range ng {
						d := xp[(g*K+ci)*4 : (g*K+ci)*4+4]
						if s := src[g*4:]; len(s) >= 4 {
							d[0], d[1], d[2], d[3] = s[0], s[1], s[2], s[3]
						} else {
							clear(d)
							copy(d, s)
						}
					}
				}
			} else {
				for g := range ng {
					q0 := p0 + g*4
					c.im2col(x, xp[g*K*4:(g+1)*K*4], h, w, ow, q0, min(4, P-q0))
				}
			}
			for pnl := 0; pnl*4 < c.cout; pnl++ {
				wp := c.w[pnl*K*4 : (pnl+1)*K*4]
				rows := min(4, c.cout-pnl*4)
				for g := range ng {
					acc := gemm4x4(wp, xp[g*K*4:(g+1)*K*4])
					q0 := p0 + g*4
					nq := min(4, P-q0)
					for r := range rows {
						co := pnl*4 + r
						b, dst := c.bias[co], y[co*P+q0:co*P+q0+nq]
						for j := range dst {
							dst[j] = acc[r*4+j] + b
						}
					}
				}
			}
			if useSiLU {
				for co := range c.cout {
					siluSlice(y[co*P+p0 : co*P+p0+np])
				}
			}
		}
	})
}

// im2col gathers, for output pixels p0..p0+np-1, the input value under each
// kernel tap (0 outside the image) into xp as [k][4].
func (c *convLayer) im2col(x, xp []float32, h, w, ow, p0, np int) {
	// Fast path: the 4 pixels are on one output row and every tap they read
	// is inside the image (true for almost all pixels).
	if oy, ox := p0/ow, p0%ow; np == 4 && ox+3 < ow {
		by, bx, span := oy*c.sh-c.pt, ox*c.sw-c.pl, 3*c.sw+c.kw
		if by >= 0 && by+c.kh <= h && bx >= 0 && bx+span <= w {
			kk := 0
			for ci := range c.cin {
				plane := x[ci*h*w : (ci+1)*h*w]
				for ky := range c.kh {
					row := plane[(by+ky)*w+bx : (by+ky)*w+bx+span]
					for kx := range c.kw {
						d := xp[kk*4 : kk*4+4]
						d[0], d[1], d[2], d[3] = row[kx], row[kx+c.sw], row[kx+2*c.sw], row[kx+3*c.sw]
						kk++
					}
				}
			}
			return
		}
	}
	for j := range 4 {
		if j >= np {
			for kk := range c.k {
				xp[kk*4+j] = 0
			}
			continue
		}
		p := p0 + j
		by, bx := p/ow*c.sh-c.pt, p%ow*c.sw-c.pl
		kk := 0
		for ci := range c.cin {
			plane := x[ci*h*w : (ci+1)*h*w]
			for ky := range c.kh {
				iy := by + ky
				for kx := range c.kw {
					ix := bx + kx
					var v float32
					if iy >= 0 && iy < h && ix >= 0 && ix < w {
						v = plane[iy*w+ix]
					}
					xp[kk*4+j] = v
					kk++
				}
			}
		}
	}
}

// gemm4x4 multiplies a weight panel by a pixel panel (both [k][4]) into 16
// sums, row-major by output channel then pixel. The inner loop of the
// whole network: 16 multiply-adds per 8 loads, all sums kept in registers.
func gemm4x4(w, x []float32) [16]float32 {
	var a0, a1, a2, a3, a4, a5, a6, a7, a8, a9, a10, a11, a12, a13, a14, a15 float32
	for len(w) >= 4 && len(x) >= 4 {
		w0, w1, w2, w3 := w[0], w[1], w[2], w[3]
		x0, x1, x2, x3 := x[0], x[1], x[2], x[3]
		a0 += w0 * x0
		a1 += w0 * x1
		a2 += w0 * x2
		a3 += w0 * x3
		a4 += w1 * x0
		a5 += w1 * x1
		a6 += w1 * x2
		a7 += w1 * x3
		a8 += w2 * x0
		a9 += w2 * x1
		a10 += w2 * x2
		a11 += w2 * x3
		a12 += w3 * x0
		a13 += w3 * x1
		a14 += w3 * x2
		a15 += w3 * x3
		w, x = w[4:], x[4:]
	}
	return [16]float32{a0, a1, a2, a3, a4, a5, a6, a7, a8, a9, a10, a11, a12, a13, a14, a15}
}

func (c *convLayer) runDepthwise(x, y []float32, h, w, oh, ow int, useSiLU bool, threads int) {
	taps := c.kh * c.kw
	fast3x3 := c.kh == 3 && c.kw == 3 && c.sh == c.sw && c.pt == 1 && c.pl == 1 && c.pb == 1 && c.pr == 1
	parallel(c.cout, threads, func(lo, hi int) {
		zero := make([]float32, w+2)
		for ch := lo; ch < hi; ch++ {
			in, out := x[ch*h*w:(ch+1)*h*w], y[ch*oh*ow:(ch+1)*oh*ow]
			wt, b := c.w[ch*taps:(ch+1)*taps], c.bias[ch]
			if fast3x3 {
				depthwise3x3(in, out, wt, b, h, w, oh, ow, c.sh, zero, useSiLU)
				continue
			}
			for oy := range oh {
				by := oy*c.sh - c.pt
				for ox := range ow {
					bx := ox*c.sw - c.pl
					s := b
					for ky := range c.kh {
						iy := by + ky
						if iy < 0 || iy >= h {
							continue
						}
						row := in[iy*w : iy*w+w]
						for kx, wv := range wt[ky*c.kw : ky*c.kw+c.kw] {
							if ix := bx + kx; ix >= 0 && ix < w {
								s += wv * row[ix]
							}
						}
					}
					out[oy*ow+ox] = s
				}
			}
			if useSiLU {
				siluSlice(out)
			}
		}
	})
}

// depthwise3x3 is one channel of a 3x3 depthwise convolution with padding 1.
// Rows above and below the image read from `zero`; only the first and last
// columns need a bounds check.
func depthwise3x3(in, out, wt []float32, b float32, h, w, oh, ow, s int, zero []float32, useSiLU bool) {
	w00, w01, w02 := wt[0], wt[1], wt[2]
	w10, w11, w12 := wt[3], wt[4], wt[5]
	w20, w21, w22 := wt[6], wt[7], wt[8]
	row := func(iy int) []float32 {
		if iy < 0 || iy >= h {
			return zero[:w]
		}
		return in[iy*w : iy*w+w]
	}
	at := func(r []float32, ix int) float32 {
		if ix < 0 || ix >= w {
			return 0
		}
		return r[ix]
	}
	for oy := range oh {
		iy := oy*s - 1
		r0, r1, r2 := row(iy), row(iy+1), row(iy+2)
		o := out[oy*ow : oy*ow+ow]
		for ox := range o {
			ix := ox*s - 1
			if ix >= 0 && ix+3 <= w {
				// three independent sums: the CPU works on them in parallel
				a, m, z := r0[ix:ix+3:ix+3], r1[ix:ix+3:ix+3], r2[ix:ix+3:ix+3]
				v0 := b + w00*a[0] + w01*a[1] + w02*a[2]
				v1 := w10*m[0] + w11*m[1] + w12*m[2]
				v2 := w20*z[0] + w21*z[1] + w22*z[2]
				o[ox] = v0 + v1 + v2
			} else {
				o[ox] = b + w00*at(r0, ix) + w01*at(r0, ix+1) + w02*at(r0, ix+2) +
					w10*at(r1, ix) + w11*at(r1, ix+1) + w12*at(r1, ix+2) +
					w20*at(r2, ix) + w21*at(r2, ix+1) + w22*at(r2, ix+2)
			}
		}
		if useSiLU {
			siluSlice(o)
		}
	}
}

// ---- the other operators ----

func (n *Net) binary(add bool, a, b *Tensor) (*Tensor, error) {
	if b == nil || b.Int || !slices.Equal(a.Shape, b.Shape) {
		return nil, errors.New("only same-shape float inputs are supported")
	}
	out := n.alloc(slices.Clone(a.Shape))
	parallel(len(out.F), n.threads, func(lo, hi int) {
		x, y, z := a.F[lo:hi], b.F[lo:hi], out.F[lo:hi]
		if add {
			for i := range z {
				z[i] = x[i] + y[i]
			}
		} else {
			for i := range z {
				z[i] = x[i] * y[i]
			}
		}
	})
	return out, nil
}

func (n *Net) concat(in []*Tensor, axis int) (*Tensor, error) {
	rank := len(in[0].Shape)
	if axis < 0 {
		axis += rank
	}
	if axis < 0 || axis >= rank {
		return nil, errors.New("bad axis")
	}
	shape := slices.Clone(in[0].Shape)
	shape[axis] = 0
	for _, t := range in {
		if t == nil || t.Int || len(t.Shape) != rank {
			return nil, errors.New("inputs must be float tensors of the same rank")
		}
		for d := range rank {
			if d != axis && t.Shape[d] != in[0].Shape[d] {
				return nil, errors.New("input shapes do not match")
			}
		}
		shape[axis] += t.Shape[axis]
	}
	out := n.alloc(shape)
	outer, inner := shapeSize(shape[:axis]), shapeSize(shape[axis+1:])
	off := 0
	for o := range outer {
		for _, t := range in {
			chunk := t.Shape[axis] * inner
			off += copy(out.F[off:off+chunk], t.F[o*chunk:(o+1)*chunk])
		}
	}
	return out, nil
}

// pool2D reads the kernel_shape, strides and pads of a 2-D pooling node.
func pool2D(nd *netNode) (kh, kw, sh, sw, pt, pl, pb, pr int, err error) {
	ks, st, p := nd.Attr["kernel_shape"].Ints, nd.Attr["strides"].Ints, nd.Attr["pads"].Ints
	if len(ks) != 2 || st != nil && len(st) != 2 || p != nil && len(p) != 4 {
		return 0, 0, 0, 0, 0, 0, 0, 0, errors.New("only 2-D pooling is supported")
	}
	if nd.Attr["ceil_mode"].I != 0 || nd.Attr["auto_pad"].S != "" && nd.Attr["auto_pad"].S != "NOTSET" {
		return 0, 0, 0, 0, 0, 0, 0, 0, errors.New("ceil_mode and auto_pad are not supported")
	}
	for _, d := range nd.Attr["dilations"].Ints {
		if d != 1 {
			return 0, 0, 0, 0, 0, 0, 0, 0, errors.New("dilations are not supported")
		}
	}
	kh, kw, sh, sw = int(ks[0]), int(ks[1]), 1, 1
	if st != nil {
		sh, sw = int(st[0]), int(st[1])
	}
	if p != nil {
		pt, pl, pb, pr = int(p[0]), int(p[1]), int(p[2]), int(p[3])
	}
	if kh < 1 || kw < 1 || sh < 1 || sw < 1 || min(pt, pl, pb, pr) < 0 {
		return 0, 0, 0, 0, 0, 0, 0, 0, errors.New("bad pooling parameters")
	}
	return kh, kw, sh, sw, pt, pl, pb, pr, nil
}

func (n *Net) maxPool(nd *netNode, x *Tensor) (*Tensor, error) {
	kh, kw, sh, sw, pt, pl, pb, pr, err := pool2D(nd)
	if err != nil {
		return nil, err
	}
	if len(x.Shape) != 4 || x.Shape[0] != 1 {
		return nil, errors.New("input must be 1xCxHxW")
	}
	ch, h, w := x.Shape[1], x.Shape[2], x.Shape[3]
	oh, ow := (h+pt+pb-kh)/sh+1, (w+pl+pr-kw)/sw+1
	if oh < 1 || ow < 1 {
		return nil, errors.New("input smaller than the kernel")
	}
	out := n.alloc([]int{1, ch, oh, ow})
	parallel(ch, n.threads, func(lo, hi int) {
		for c := lo; c < hi; c++ {
			in, o := x.F[c*h*w:(c+1)*h*w], out.F[c*oh*ow:(c+1)*oh*ow]
			for oy := range oh {
				y0, y1 := max(0, oy*sh-pt), min(h, oy*sh-pt+kh)
				for ox := range ow {
					x0, x1 := max(0, ox*sw-pl), min(w, ox*sw-pl+kw)
					m := float32(math.Inf(-1))
					for iy := y0; iy < y1; iy++ {
						for _, v := range in[iy*w+x0 : iy*w+x1] {
							m = max(m, v)
						}
					}
					o[oy*ow+ox] = m
				}
			}
		}
	})
	return out, nil
}

// resize supports mode "nearest" with the usual ONNX coordinate rules.
func (n *Net) resize(nd *netNode, in []*Tensor) (*Tensor, error) {
	x := in[0]
	if m := nd.Attr["mode"].S; m != "" && m != "nearest" {
		return nil, fmt.Errorf("mode %q is not supported", m)
	}
	if len(x.Shape) != 4 || x.Shape[0] != 1 {
		return nil, errors.New("input must be 1xCxHxW")
	}
	ch, h, w := x.Shape[1], x.Shape[2], x.Shape[3]
	var oh, ow int
	var sy, sx float64
	switch {
	case len(in) > 2 && in[2] != nil && len(in[2].F) == 4:
		s := in[2].F
		if s[0] != 1 || s[1] != 1 {
			return nil, errors.New("only H and W can be scaled")
		}
		sy, sx = float64(s[2]), float64(s[3])
		oh, ow = int(float64(h)*sy), int(float64(w)*sx)
	case len(in) > 3 && in[3] != nil && in[3].Int && len(in[3].I) == 4:
		s := in[3].I
		if int(s[0]) != 1 || int(s[1]) != ch {
			return nil, errors.New("only H and W can be resized")
		}
		oh, ow = int(s[2]), int(s[3])
		sy, sx = float64(oh)/float64(h), float64(ow)/float64(w)
	default:
		return nil, errors.New("needs scales or sizes")
	}
	if oh < 1 || ow < 1 {
		return nil, errors.New("empty output")
	}
	ctm, nm := nd.Attr["coordinate_transformation_mode"].S, nd.Attr["nearest_mode"].S
	rows, cols := make([]int, oh), make([]int, ow)
	for i := range rows {
		rows[i] = nearestIndex(i, h, oh, sy, ctm, nm)
	}
	for i := range cols {
		cols[i] = nearestIndex(i, w, ow, sx, ctm, nm)
	}
	out := n.alloc([]int{1, ch, oh, ow})
	parallel(ch, n.threads, func(lo, hi int) {
		for c := lo; c < hi; c++ {
			src, dst := x.F[c*h*w:(c+1)*h*w], out.F[c*oh*ow:(c+1)*oh*ow]
			for oy, iy := range rows {
				row := src[iy*w : iy*w+w]
				for ox, ix := range cols {
					dst[oy*ow+ox] = row[ix]
				}
			}
		}
	})
	return out, nil
}

// nearestIndex maps an output position back to the input (ONNX Resize).
func nearestIndex(out, inLen, outLen int, scale float64, ctm, nm string) int {
	var f float64
	switch ctm {
	case "asymmetric":
		f = float64(out) / scale
	case "align_corners":
		if outLen > 1 {
			f = float64(out) * float64(inLen-1) / float64(outLen-1)
		}
	case "pytorch_half_pixel":
		if outLen > 1 {
			f = (float64(out)+0.5)/scale - 0.5
		}
	case "tf_half_pixel_for_nn":
		f = (float64(out) + 0.5) / scale
	default: // "half_pixel"
		f = (float64(out)+0.5)/scale - 0.5
	}
	var i int
	switch nm {
	case "floor":
		i = int(math.Floor(f))
	case "ceil":
		i = int(math.Ceil(f))
	case "round_prefer_ceil":
		i = int(math.Floor(f + 0.5))
	default: // "round_prefer_floor"
		i = int(math.Ceil(f - 0.5))
	}
	return max(0, min(inLen-1, i))
}

func constInts(t *Tensor) ([]int64, error) {
	if t == nil || !t.Int {
		return nil, errors.New("expected an integer constant")
	}
	return t.I, nil
}

// slice supports positive steps, with parameters as inputs (opset >= 10)
// or attributes (older models). Tensors up to 4-D.
func (n *Net) slice(nd *netNode, in []*Tensor) (*Tensor, error) {
	x := in[0]
	rank := len(x.Shape)
	if rank > 4 {
		return nil, errors.New("more than 4 dimensions")
	}
	var starts, ends, axes, steps []int64
	var err error
	if len(in) >= 3 {
		if starts, err = constInts(in[1]); err == nil {
			ends, err = constInts(in[2])
		}
		if err == nil && len(in) > 3 && in[3] != nil {
			axes, err = constInts(in[3])
		}
		if err == nil && len(in) > 4 && in[4] != nil {
			steps, err = constInts(in[4])
		}
		if err != nil {
			return nil, err
		}
	} else {
		starts, ends, axes = nd.Attr["starts"].Ints, nd.Attr["ends"].Ints, nd.Attr["axes"].Ints
	}
	if len(ends) != len(starts) || axes != nil && len(axes) != len(starts) || steps != nil && len(steps) != len(starts) {
		return nil, errors.New("starts, ends, axes and steps differ in length")
	}
	begin, step, shape := make([]int, 4), []int{1, 1, 1, 1}, make([]int, 4)
	off := 4 - rank
	for d := range 4 {
		shape[d] = 1
		if d >= off {
			shape[d] = x.Shape[d-off]
		}
	}
	for i := range starts {
		ax := int64(i)
		if axes != nil {
			ax = axes[i]
		}
		if ax < 0 {
			ax += int64(rank)
		}
		if ax < 0 || ax >= int64(rank) {
			return nil, errors.New("bad axis")
		}
		st := int64(1)
		if steps != nil {
			st = steps[i]
		}
		if st < 1 {
			return nil, errors.New("only positive steps are supported")
		}
		dim := int64(x.Shape[ax])
		s, e := starts[i], ends[i]
		if s < 0 {
			s += dim
		}
		if e < 0 {
			e += dim
		}
		s, e = max(0, min(s, dim)), max(0, min(e, dim))
		cnt := int64(0)
		if e > s {
			cnt = (e - s + st - 1) / st
		}
		d := int(ax) + off
		begin[d], step[d], shape[d] = int(s), int(st), int(cnt)
	}
	is := []int{0, 0, 0, 1}
	for d := 2; d >= 0; d-- {
		is[d] = is[d+1] * max(1, dimOr1(x.Shape, d+1-off))
	}
	out := n.alloc(slices.Clone(shape[off:]))
	o := 0
	for a := range shape[0] {
		for b := range shape[1] {
			for c := range shape[2] {
				base := (begin[0]+a*step[0])*is[0] + (begin[1]+b*step[1])*is[1] + (begin[2]+c*step[2])*is[2] + begin[3]
				for d := range shape[3] {
					out.F[o] = x.F[base+d*step[3]]
					o++
				}
			}
		}
	}
	return out, nil
}

func dimOr1(shape []int, d int) int {
	if d < 0 || d >= len(shape) {
		return 1
	}
	return shape[d]
}

func (n *Net) reshape(x *Tensor, in []*Tensor) (*Tensor, error) {
	if len(in) < 2 {
		return nil, errors.New("needs a shape")
	}
	want, err := constInts(in[1])
	if err != nil {
		return nil, err
	}
	shape, infer, known := make([]int, len(want)), -1, 1
	for i, v := range want {
		switch {
		case v == 0 && i < len(x.Shape):
			shape[i] = x.Shape[i]
		case v == -1 && infer < 0:
			infer = i
			continue
		case v > 0:
			shape[i] = int(v)
		default:
			return nil, fmt.Errorf("bad target shape %v", want)
		}
		known *= shape[i]
	}
	if infer >= 0 && known > 0 && len(x.F)%known == 0 {
		shape[infer] = len(x.F) / known
		known = len(x.F)
	}
	// A model exported for one input size flattens its NxCxHxW feature maps
	// to a constant NxCx(H*W); at another input size, flatten the same way.
	if known != len(x.F) && infer < 0 && len(x.Shape) == 4 && len(shape) == 3 &&
		shape[0] == x.Shape[0] && shape[1] == x.Shape[1] {
		shape[2] = x.Shape[2] * x.Shape[3]
		known = len(x.F)
	}
	if known != len(x.F) {
		return nil, fmt.Errorf("cannot reshape %v to %v", x.Shape, want)
	}
	out := n.alloc(shape)
	copy(out.F, x.F)
	return out, nil
}

func (n *Net) transpose(x *Tensor, perm []int64) (*Tensor, error) {
	rank := len(x.Shape)
	if perm == nil {
		for i := rank - 1; i >= 0; i-- {
			perm = append(perm, int64(i))
		}
	}
	if rank > 4 || len(perm) != rank {
		return nil, errors.New("bad perm")
	}
	is := make([]int, rank)
	for d, s := rank-1, 1; d >= 0; d-- {
		is[d], s = s, s*x.Shape[d]
	}
	shape, st := []int{1, 1, 1, 1}, []int{0, 0, 0, 0}
	seen := make([]bool, rank)
	for i, p := range perm {
		if p < 0 || int(p) >= rank || seen[p] {
			return nil, errors.New("bad perm")
		}
		seen[p] = true
		shape[4-rank+i], st[4-rank+i] = x.Shape[p], is[p]
	}
	out := n.alloc(slices.Clone(shape[4-rank:]))
	o := 0
	for a := range shape[0] {
		for b := range shape[1] {
			for c := range shape[2] {
				base := a*st[0] + b*st[1] + c*st[2]
				for d := range shape[3] {
					out.F[o] = x.F[base+d*st[3]]
					o++
				}
			}
		}
	}
	return out, nil
}
