package main

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"testing"
)

// Frames captured from the real Arduino MEGA sketch.
func realFrames(t *testing.T) [][]byte {
	f, err := os.Open("testdata/arduino_frames.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out [][]byte
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		out = append(out, append([]byte(nil), sc.Bytes()...))
	}
	return out
}

// The frames were signed by sketch_dec9a.ino with its default SHARED_SECRET.
func TestRealFramesVerifyWithSketchSignature(t *testing.T) {
	v, _ := NewVerifier("fnv16", "CHANGE_ME_RC522_SECRET")
	valid := 0
	for _, line := range realFrames(t) {
		fr, payload, err := ParseFrame(line)
		if err != nil {
			continue // the capture starts mid-line
		}
		if !v.Verify(payload, fr.Sig) {
			t.Errorf("real frame failed verification: %s", line)
		}
		valid++
	}
	if valid < 10 {
		t.Fatalf("only %d valid frames", valid)
	}
}

func TestTamperedFrameRejected(t *testing.T) {
	v, _ := NewVerifier("fnv16", "CHANGE_ME_RC522_SECRET")
	for _, line := range realFrames(t)[1:] {
		forged := bytes.Replace(line, []byte(`"relay":0`), []byte(`"relay":1`), 1)
		fr, payload, err := ParseFrame(forged)
		if err != nil {
			t.Fatal(err)
		}
		if v.Verify(payload, fr.Sig) {
			t.Errorf("forged frame accepted: %s", forged)
		}
	}
}

func TestParseFrameRejectsTrailingData(t *testing.T) {
	line := []byte(`{"seq":1,"pir":0,"t":null,"h":null,"gas":0,"rfid":"NONE","relay":0,"trigger":"INIT","lockdown":0,"sig":"9d22","relay":1}`)
	if _, _, err := ParseFrame(line); !errors.Is(err, errMalformed) {
		t.Fatalf("want errMalformed, got %v", err)
	}
	if _, _, err := ParseFrame([]byte("RFID VALID: OSOYOO shield")); !errors.Is(err, errNotFrame) {
		t.Fatalf("banner: want errNotFrame, got %v", err)
	}
}

func TestNullSensorValues(t *testing.T) {
	fr, _, err := ParseFrame([]byte(`{"seq":1,"pir":0,"t":null,"h":null,"gas":0,"rfid":"NONE","relay":0,"trigger":"INIT","lockdown":0,"sig":"9d22"}`))
	if err != nil || fr.Temp != nil || fr.Hum != nil {
		t.Fatalf("got %+v, %v", fr, err)
	}
}

func TestCommandEncoding(t *testing.T) {
	cases := map[string]Command{
		`{"cmd":"UNLOCK","ms":5000}`:                       CmdUnlock(5000, ""),
		`{"cmd":"UNLOCK","ms":5000,"src":"RFID_GUARDIAN"}`: CmdUnlock(5000, TriggerRFID),
		`{"cmd":"LOCK"}`:                                   CmdLock(),
		`{"cmd":"LOCKDOWN","val":1}`:                       CmdLockdown(true),
		`{"cmd":"LOCKDOWN","val":0}`:                       CmdLockdown(false),
	}
	for want, c := range cases {
		if got := string(bytes.TrimSpace(c.Encode())); got != want {
			t.Errorf("got %s want %s", got, want)
		}
	}
}

func TestEncodeFrameRoundTrip(t *testing.T) {
	for _, mode := range []string{"fnv16", "hmac"} {
		key := "a-long-shared-secret"
		v, _ := NewVerifier(mode, key)
		tc := 22.5
		line := EncodeFrame(Telemetry{Seq: 7, Temp: &tc, RFID: "NONE", Trigger: "INIT"}, v)
		fr, payload, err := ParseFrame(line)
		if err != nil || !v.Verify(payload, fr.Sig) || *fr.Temp != 22.5 {
			t.Fatalf("%s: round trip failed: %s %v", mode, line, err)
		}
	}
}

func TestNormalizeTag(t *testing.T) {
	for in, want := range map[string]string{"de:ad be-ef": "DEADBEEF", "NONE": "NONE", "": "NONE", " a1b2 ": "A1B2"} {
		if got := NormalizeTag(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

func TestWrongSecretRejected(t *testing.T) {
	v, _ := NewVerifier("fnv16", "another-secret")
	for _, line := range realFrames(t)[1:] {
		fr, body, err := ParseFrame(line)
		if err != nil {
			t.Fatal(err)
		}
		if v.Verify(body, fr.Sig) {
			t.Fatalf("frame verified with the wrong secret: %s", line)
		}
	}
}

// Reference values computed with keyedSignature() from the sketch over the
// bytes before ,"sig":" — what authenticCommand() checks on the Arduino.
func TestCommandSignatureMatchesSketch(t *testing.T) {
	v, _ := NewVerifier("fnv16", "test-secret")
	lockdown := CmdLockdown(true)
	lockdown.N = 42
	unlock := CmdUnlock(5000, TriggerRFID)
	unlock.N = 7
	cases := map[string]Command{
		`{"cmd":"LOCKDOWN","val":1,"n":42,"sig":"3d5d"}`:                      lockdown,
		`{"cmd":"UNLOCK","ms":5000,"src":"RFID_GUARDIAN","n":7,"sig":"7d05"}`: unlock,
	}
	for want, c := range cases {
		got := string(bytes.TrimSpace(c.EncodeSigned(v)))
		if got != want {
			t.Fatalf("got %s want %s", got, want)
		}
		if back, ok := VerifyCommand([]byte(got), v); !ok || back.Cmd != c.Cmd || back.N != c.N {
			t.Fatalf("verify failed for %s", got)
		}
	}
}

func TestCorruptedCommandRejected(t *testing.T) {
	v, _ := NewVerifier("fnv16", "test-secret")
	c := CmdLockdown(true)
	c.N = 42
	line := bytes.TrimSpace(c.EncodeSigned(v))
	// The failure seen on the board: one byte lost inside the line.
	for i := 1; i < len(line)-1; i++ {
		lost := append(append([]byte(nil), line[:i]...), line[i+1:]...)
		if _, ok := VerifyCommand(lost, v); ok {
			t.Fatalf("accepted with byte %d lost: %s", i, lost)
		}
	}
	if _, ok := VerifyCommand([]byte(`{"cmd":"LOCKDOWN","val":0,"n":42,"sig":"3d5d"}`), v); ok {
		t.Fatal("changed value accepted with the old signature")
	}
	if _, ok := VerifyCommand([]byte(`{"cmd":"LOCKDOWN","val":1}`), v); ok {
		t.Fatal("unsigned command accepted")
	}
}
