package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
)

// A minimal reader for ONNX model files (protobuf), enough to run small
// convolutional networks such as YOLOX-nano with the pure-Go runner in
// nn.go. No external library: the hub stays a single Go binary.

type onnxModel struct {
	Nodes   []onnxNode
	Inits   map[string]*Tensor
	Inputs  []onnxValue
	Outputs []onnxValue
}

type onnxNode struct {
	Op      string
	Name    string
	In, Out []string
	Attr    map[string]onnxAttr
}

type onnxAttr struct {
	F      float32
	I      int64
	S      string
	T      *Tensor
	Floats []float32
	Ints   []int64
}

type onnxValue struct {
	Name string
	Dims []int64 // -1 where the model leaves a dimension open
}

var errBadProto = errors.New("onnx: malformed protobuf")

// pbField is one protobuf field: wire types 0, 1 and 5 carry V, wire type 2
// (bytes, strings, messages, packed lists) carries B.
type pbField struct {
	Num, Wire int
	V         uint64
	B         []byte
}

func pbEach(b []byte, fn func(f pbField) error) error {
	for len(b) > 0 {
		key, n := binary.Uvarint(b)
		if n <= 0 {
			return errBadProto
		}
		b = b[n:]
		f := pbField{Num: int(key >> 3), Wire: int(key & 7)}
		switch f.Wire {
		case 0:
			v, n := binary.Uvarint(b)
			if n <= 0 {
				return errBadProto
			}
			f.V, b = v, b[n:]
		case 1:
			if len(b) < 8 {
				return errBadProto
			}
			f.V, b = binary.LittleEndian.Uint64(b), b[8:]
		case 2:
			l, n := binary.Uvarint(b)
			if n <= 0 || l > uint64(len(b)-n) {
				return errBadProto
			}
			f.B, b = b[n:n+int(l)], b[n+int(l):]
		case 5:
			if len(b) < 4 {
				return errBadProto
			}
			f.V, b = uint64(binary.LittleEndian.Uint32(b)), b[4:]
		default:
			return errBadProto // groups: not used by ONNX
		}
		if err := fn(f); err != nil {
			return err
		}
	}
	return nil
}

// pbInts appends a repeated integer field, packed or not.
func pbInts(dst []int64, f pbField) ([]int64, error) {
	switch f.Wire {
	case 0:
		return append(dst, int64(f.V)), nil
	case 2:
		for b := f.B; len(b) > 0; {
			v, n := binary.Uvarint(b)
			if n <= 0 {
				return dst, errBadProto
			}
			dst, b = append(dst, int64(v)), b[n:]
		}
		return dst, nil
	}
	return dst, errBadProto
}

// pbFloats appends a repeated float field, packed or not.
func pbFloats(dst []float32, f pbField) ([]float32, error) {
	switch {
	case f.Wire == 5:
		return append(dst, math.Float32frombits(uint32(f.V))), nil
	case f.Wire == 2 && len(f.B)%4 == 0:
		for i := 0; i < len(f.B); i += 4 {
			dst = append(dst, math.Float32frombits(binary.LittleEndian.Uint32(f.B[i:])))
		}
		return dst, nil
	}
	return dst, errBadProto
}

func loadONNX(path string) (*onnxModel, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	m := &onnxModel{Inits: map[string]*Tensor{}}
	err = pbEach(b, func(f pbField) error {
		if f.Num == 7 && f.Wire == 2 { // ModelProto.graph
			return m.parseGraph(f.B)
		}
		return nil
	})
	if err == nil && len(m.Nodes) == 0 {
		err = errors.New("no graph")
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return m, nil
}

func (m *onnxModel) parseGraph(b []byte) error {
	return pbEach(b, func(f pbField) error {
		if f.Wire != 2 {
			return nil
		}
		switch f.Num {
		case 1: // node
			n, err := parseNode(f.B)
			if err != nil {
				return err
			}
			m.Nodes = append(m.Nodes, n)
		case 5: // initializer
			name, t, err := parseTensor(f.B)
			if err != nil {
				return fmt.Errorf("initializer %s: %w", name, err)
			}
			m.Inits[name] = t
		case 11, 12: // input, output
			v, err := parseValueInfo(f.B)
			if err != nil {
				return err
			}
			if f.Num == 11 {
				m.Inputs = append(m.Inputs, v)
			} else {
				m.Outputs = append(m.Outputs, v)
			}
		}
		return nil
	})
}

func parseNode(b []byte) (onnxNode, error) {
	n := onnxNode{Attr: map[string]onnxAttr{}}
	err := pbEach(b, func(f pbField) error {
		if f.Wire != 2 {
			return nil
		}
		switch f.Num {
		case 1:
			n.In = append(n.In, string(f.B))
		case 2:
			n.Out = append(n.Out, string(f.B))
		case 3:
			n.Name = string(f.B)
		case 4:
			n.Op = string(f.B)
		case 7:
			if d := string(f.B); d != "" && d != "ai.onnx" {
				return fmt.Errorf("operator domain %q not supported", d)
			}
		case 5:
			name, a, err := parseAttr(f.B)
			if err != nil {
				return err
			}
			n.Attr[name] = a
		}
		return nil
	})
	return n, err
}

func parseAttr(b []byte) (string, onnxAttr, error) {
	var name string
	var a onnxAttr
	err := pbEach(b, func(f pbField) error {
		var err error
		switch f.Num {
		case 1:
			name = string(f.B)
		case 2:
			a.F = math.Float32frombits(uint32(f.V))
		case 3:
			a.I = int64(f.V)
		case 4:
			a.S = string(f.B)
		case 5:
			_, a.T, err = parseTensor(f.B)
		case 7:
			a.Floats, err = pbFloats(a.Floats, f)
		case 8:
			a.Ints, err = pbInts(a.Ints, f)
		}
		return err
	})
	return name, a, err
}

// ONNX TensorProto data types the runner understands.
const (
	onnxFloat  = 1
	onnxInt32  = 6
	onnxInt64  = 7
	onnxDouble = 11
)

func parseTensor(b []byte) (string, *Tensor, error) {
	var (
		name     string
		dims     []int64
		dtype    int64
		raw      []byte
		hasRaw   bool
		floats   []float32
		ints     []int64
		external bool
	)
	err := pbEach(b, func(f pbField) error {
		var err error
		switch f.Num {
		case 1:
			dims, err = pbInts(dims, f)
		case 2:
			dtype = int64(f.V)
		case 4:
			floats, err = pbFloats(floats, f)
		case 5, 7: // int32_data, int64_data
			ints, err = pbInts(ints, f)
		case 8:
			name = string(f.B)
		case 9:
			raw, hasRaw = f.B, true
		case 13:
			external = true
		}
		return err
	})
	if err != nil {
		return name, nil, err
	}
	if external {
		return name, nil, errors.New("external tensor data not supported")
	}
	shape := make([]int, len(dims))
	size := 1
	for i, d := range dims {
		if d < 0 {
			return name, nil, errors.New("negative dimension")
		}
		shape[i] = int(d)
		size *= int(d)
	}
	t := &Tensor{Shape: shape}
	switch dtype {
	case onnxFloat:
		if hasRaw {
			if len(raw) != 4*size {
				return name, nil, errors.New("raw float data has the wrong size")
			}
			t.F = make([]float32, size)
			for i := range t.F {
				t.F[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[4*i:]))
			}
		} else {
			t.F = floats
		}
		if len(t.F) != size {
			return name, nil, errors.New("float data has the wrong size")
		}
	case onnxDouble:
		if !hasRaw || len(raw) != 8*size {
			return name, nil, errors.New("double tensor without raw data")
		}
		t.F = make([]float32, size)
		for i := range t.F {
			t.F[i] = float32(math.Float64frombits(binary.LittleEndian.Uint64(raw[8*i:])))
		}
	case onnxInt64, onnxInt32:
		t.Int = true
		if hasRaw {
			w := 8
			if dtype == onnxInt32 {
				w = 4
			}
			if len(raw) != w*size {
				return name, nil, errors.New("raw int data has the wrong size")
			}
			t.I = make([]int64, size)
			for i := range t.I {
				if w == 8 {
					t.I[i] = int64(binary.LittleEndian.Uint64(raw[8*i:]))
				} else {
					t.I[i] = int64(int32(binary.LittleEndian.Uint32(raw[4*i:])))
				}
			}
		} else {
			if dtype == onnxInt32 {
				for i, v := range ints {
					ints[i] = int64(int32(v))
				}
			}
			t.I = ints
		}
		if len(t.I) != size {
			return name, nil, errors.New("int data has the wrong size")
		}
	default:
		return name, nil, fmt.Errorf("tensor data type %d not supported", dtype)
	}
	return name, t, nil
}

func parseValueInfo(b []byte) (onnxValue, error) {
	var v onnxValue
	err := pbEach(b, func(f pbField) error {
		switch {
		case f.Num == 1 && f.Wire == 2:
			v.Name = string(f.B)
		case f.Num == 2 && f.Wire == 2: // TypeProto
			return pbEach(f.B, func(f pbField) error {
				if f.Num != 1 || f.Wire != 2 { // tensor_type
					return nil
				}
				return pbEach(f.B, func(f pbField) error {
					if f.Num != 2 || f.Wire != 2 { // shape
						return nil
					}
					return pbEach(f.B, func(f pbField) error {
						if f.Num != 1 || f.Wire != 2 { // dim
							return nil
						}
						d := int64(-1)
						err := pbEach(f.B, func(f pbField) error {
							if f.Num == 1 && f.Wire == 0 {
								d = int64(f.V)
							}
							return nil
						})
						v.Dims = append(v.Dims, d)
						return err
					})
				})
			})
		}
		return nil
	})
	return v, err
}
