package main

import (
	"image"
	"image/color"
	"testing"
)

func flatImage(v uint8, box bool) image.Image {
	img := image.NewGray(image.Rect(0, 0, 320, 240))
	for y := 0; y < 240; y++ {
		for x := 0; x < 320; x++ {
			c := v
			if box && x >= 100 && x < 180 && y >= 60 && y < 160 { // a "person" entering
				c = 220
			}
			img.SetGray(x, y, color.Gray{c})
		}
	}
	return img
}

func TestMotionDetection(t *testing.T) {
	c := NewCamera(CameraConfig{Threshold: 0.03}, t.TempDir())
	for i := 0; i < 12; i++ { // warm-up on a static scene
		if s, ok := c.compare(lumaGrid(flatImage(60, false))); ok && s != 0 {
			t.Fatalf("static scene scored %v", s)
		}
	}
	s, ok := c.compare(lumaGrid(flatImage(60, true)))
	if !ok || s < 0.03 {
		t.Fatalf("object not detected: score %v", s)
	}
	t.Logf("motion score %.3f", s)
}
