package main

// Wire protocol between the Arduino MEGA and the Raspberry Pi.
//
// Arduino -> Pi: one JSON object per line, every 250 ms and instantly on
// critical events. The signature covers every byte before `,"sig":"`:
//
//	{"seq":142,"pir":1,"t":22.5,"h":46.0,"gas":155,"rfid":"NONE","relay":0,"trigger":"INIT","lockdown":0,"sig":"9f3a"}
//	 \_____________________________ signed payload ______________________________________________/
//
// Pi -> Arduino: one command per line, only when a decision is made:
//
//	{"cmd":"UNLOCK","ms":5000}
//	{"cmd":"LOCK"}
//	{"cmd":"LOCKDOWN","val":1}

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Relay triggers reported by the Arduino.
const (
	TriggerInit         = "INIT"
	TriggerRFID         = "RFID_GUARDIAN"
	TriggerDashboard    = "DASHBOARD_UI"
	TriggerGasEmergency = "GAS_EMERGENCY"
)

// Telemetry is one frame sent by the Arduino.
type Telemetry struct {
	Seq      uint32   `json:"seq"`
	PIR      int      `json:"pir"`
	Temp     *float64 `json:"t"` // null while the DHT sensor has no reading
	Hum      *float64 `json:"h"`
	Gas      int      `json:"gas"`
	RFID     string   `json:"rfid"`
	Relay    int      `json:"relay"` // physical relay: 0 = locked, 1 = unlocked
	Trigger  string   `json:"trigger"`
	Lockdown int      `json:"lockdown"`
	Sig      string   `json:"sig"`
}

var (
	errNotFrame  = errors.New("not a telemetry frame")
	errMalformed = errors.New("malformed telemetry frame")
)

var sigMarker = []byte(`,"sig":"`)

// ParseFrame parses one telemetry line. It returns the frame and the exact
// bytes covered by the signature. Lines that do not start with '{' (boot
// banners, debug prints) return errNotFrame.
func ParseFrame(line []byte) (Telemetry, []byte, error) {
	var t Telemetry
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return t, nil, errNotFrame
	}
	if err := json.Unmarshal(line, &t); err != nil {
		return t, nil, fmt.Errorf("%w: %v", errMalformed, err)
	}
	// The signature must be the last field so that nothing unsigned can be
	// appended after it.
	i := bytes.LastIndex(line, sigMarker)
	if i < 0 {
		return t, nil, fmt.Errorf("%w: missing sig", errMalformed)
	}
	if !bytes.Equal(line[i+len(sigMarker):], []byte(t.Sig+`"}`)) {
		return t, nil, fmt.Errorf("%w: sig is not the last field", errMalformed)
	}
	if !bin(t.PIR) || !bin(t.Relay) || !bin(t.Lockdown) || t.Gas < 0 || t.Gas > 4095 ||
		len(t.Trigger) == 0 || len(t.Trigger) > 32 || len(t.RFID) > 32 {
		return t, nil, fmt.Errorf("%w: field out of range", errMalformed)
	}
	t.RFID = NormalizeTag(t.RFID)
	return t, line[:i], nil
}

func bin(v int) bool { return v == 0 || v == 1 }

// NormalizeTag turns "de:ad be-ef" into "DEADBEEF". Empty and "NONE" mean no tag.
func NormalizeTag(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	if s == "" || s == "NONE" {
		return "NONE"
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= '0' && r <= '9') || (r >= 'A' && r <= 'Z') {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "NONE"
	}
	return b.String()
}

// Command is a decision sent from the Pi to the Arduino.
type Command struct {
	Cmd string `json:"cmd"`
	Ms  int    `json:"ms,omitempty"`
	Val *int   `json:"val,omitempty"`
}

func CmdUnlock(ms int) Command { return Command{Cmd: "UNLOCK", Ms: ms} }
func CmdLock() Command         { return Command{Cmd: "LOCK"} }
func CmdLockdown(on bool) Command {
	v := 0
	if on {
		v = 1
	}
	return Command{Cmd: "LOCKDOWN", Val: &v}
}

// Encode returns the command as one line, newline included.
func (c Command) Encode() []byte {
	b, _ := json.Marshal(c)
	return append(b, '\n')
}

// Verifier checks the short frame signature (anti-spoofing).
type Verifier interface {
	Name() string
	Verify(payload []byte, sig string) bool
	Sign(payload []byte) string // used by the simulator and the self-test
}

// NewVerifier builds a verifier from configuration.
//
//	xor8: the low byte of sig equals XOR(payload) ^ key. This is what the
//	      current Arduino sketch was measured to produce (key 0x3c); the high
//	      byte is not checked because its algorithm is unknown on the Pi side.
//	hmac: sig is the first 2 bytes of HMAC-SHA256(key, payload), hex encoded.
//	none: accept everything (development only).
func NewVerifier(mode, key string) (Verifier, error) {
	switch mode {
	case "xor8":
		k, err := hex.DecodeString(strings.TrimPrefix(key, "0x"))
		if err != nil || len(k) != 1 {
			return nil, fmt.Errorf("xor8 key must be one hex byte, e.g. 3c")
		}
		return xor8Verifier{k: k[0]}, nil
	case "hmac":
		if len(key) < 8 {
			return nil, fmt.Errorf("hmac key must be at least 8 characters")
		}
		return hmacVerifier{key: []byte(key)}, nil
	case "none":
		return noneVerifier{}, nil
	}
	return nil, fmt.Errorf("unknown signature mode %q (xor8, hmac, none)", mode)
}

type xor8Verifier struct{ k byte }

func (v xor8Verifier) Name() string { return "xor8" }

func (v xor8Verifier) sum(p []byte) byte {
	x := v.k
	for _, c := range p {
		x ^= c
	}
	return x
}

func (v xor8Verifier) Verify(p []byte, sig string) bool {
	b, err := hex.DecodeString(sig)
	return err == nil && len(b) == 2 && b[1] == v.sum(p)
}

func (v xor8Verifier) Sign(p []byte) string {
	var hi [1]byte
	_, _ = rand.Read(hi[:])
	return hex.EncodeToString([]byte{hi[0], v.sum(p)})
}

type hmacVerifier struct{ key []byte }

func (v hmacVerifier) Name() string { return "hmac" }

func (v hmacVerifier) Sign(p []byte) string {
	m := hmac.New(sha256.New, v.key)
	m.Write(p)
	return hex.EncodeToString(m.Sum(nil)[:2])
}

func (v hmacVerifier) Verify(p []byte, sig string) bool {
	return hmac.Equal([]byte(strings.ToLower(sig)), []byte(v.Sign(p)))
}

type noneVerifier struct{}

func (noneVerifier) Name() string               { return "none" }
func (noneVerifier) Verify([]byte, string) bool { return true }
func (noneVerifier) Sign([]byte) string         { return "0000" }

// EncodeFrame serialises telemetry in the Arduino's field order and signs it.
func EncodeFrame(t Telemetry, v Verifier) []byte {
	num := func(p *float64) string {
		if p == nil {
			return "null"
		}
		return fmt.Sprintf("%.1f", *p)
	}
	payload := fmt.Sprintf(`{"seq":%d,"pir":%d,"t":%s,"h":%s,"gas":%d,"rfid":%q,"relay":%d,"trigger":%q,"lockdown":%d`,
		t.Seq, t.PIR, num(t.Temp), num(t.Hum), t.Gas, t.RFID, t.Relay, t.Trigger, t.Lockdown)
	return []byte(payload + `,"sig":"` + v.Sign([]byte(payload)) + `"}` + "\n")
}
