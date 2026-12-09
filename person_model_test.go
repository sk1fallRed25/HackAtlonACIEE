package main

import (
	"cmp"
	"image/jpeg"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestPersonModel runs the real model on photos with people in them. It is
// skipped unless they are given, e.g. after ./setup-ai.sh:
//
//	PERSON_MODEL=ai/yolox_nano.onnx PERSON_IMAGES=a.jpg,b.jpg go test -run TestPersonModel -v .
func TestPersonModel(t *testing.T) {
	model, images := os.Getenv("PERSON_MODEL"), os.Getenv("PERSON_IMAGES")
	if model == "" || images == "" {
		t.Skip("set PERSON_MODEL and PERSON_IMAGES to run the model on real photos")
	}
	threads, _ := strconv.Atoi(cmp.Or(os.Getenv("PERSON_THREADS"), "4"))
	square := os.Getenv("PERSON_SQUARE") == "1" // run at the model's own size
	for _, path := range strings.Split(images, ",") {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		img, err := jpeg.Decode(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		camW, camH := img.Bounds().Dx(), img.Bounds().Dy()
		if square {
			camW, camH = 0, 0
		}
		det, err := NewPersonDetector(model, threads, 0.25, camW, camH)
		if err != nil {
			t.Fatal(err)
		}
		const runs = 3
		start := time.Now()
		var boxes []PersonBox
		for range runs {
			if boxes, err = det.Detect(img); err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("%s (%dx%d): %d person(s), %v per detection with %s on %d threads", filepath.Base(path),
			img.Bounds().Dx(), img.Bounds().Dy(), len(boxes), (time.Since(start) / runs).Round(time.Millisecond), det.Name(), threads)
		best := 0.0
		for _, b := range boxes {
			t.Logf("  %.0f%% at x=%.2f y=%.2f w=%.2f h=%.2f", b.Score*100, b.X, b.Y, b.W, b.H)
			best = max(best, b.Score)
		}
		if best < 0.5 {
			t.Errorf("%s: no person found with confidence >= 50%%", path)
		}
	}
}
