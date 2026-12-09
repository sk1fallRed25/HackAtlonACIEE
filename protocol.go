package main

// Wire protocol between the Arduino MEGA (sketch_dec9a.ino) and the Pi.
//
// Arduino -> Pi: one JSON object per line, every 250 ms and instantly on
// events. sig is a keyed 16-bit hash (see fnv16Verifier) over the field
// values joined with '|', in this order:
//
//	{"seq":142,"pir":1,"t":22.5,"h":46.0,"gas":155,"rfid":"NONE","relay":0,"trigger":"INIT","lockdown":0,"sig":"9f3a"}
//	signed body: 142|1|22.5|46.0|155|NONE|0|INIT|0
//
// Pi -> Arduino: one signed command per line, only when a decision is made:
//
//	{"cmd":"UNLOCK","ms":5000,"src":"RFID_GUARDIAN","n":1234,"sig":"a3f2"}
//	{"cmd":"LOCK","n":1234,"sig":"…"}
//	{"cmd":"LOCKDOWN","val":1,"n":1234,"sig":"…"}
//
// sig uses the same keyed signature and secret as telemetry, over every byte
// before `,"sig":"`, so a command with a lost or changed byte, or forged
// without the secret, is rejected. n is the last telemetry seq the Pi saw:
// the sketch only accepts recent commands (n within its last 40 frames) and
// never the same command twice, so a recorded command cannot be replayed.
// "src" is reported back by the sketch as the trigger of the unlock.

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Triggers reported by the Arduino in "trigger" (reason of the last event).
const (
	TriggerInit           = "INIT"
	TriggerRFID           = "RFID_GUARDIAN" // unlock requested by the hub after an RFID check
	TriggerDashboard      = "DASHBOARD_UI"  // unlock/lock requested by the hub (current sketch: every command)
	TriggerGasEmergency   = "GAS_EMERGENCY" // sketch saw the gas sensor drop below its alarm level
	TriggerRFIDDetected   = "RFID_DETECTED" // a tag was read; the relay stays under Pi control
	TriggerRFIDBlocked    = "RFID_BLOCKED"  // a tag was read during lockdown
	TriggerRFIDReadFailed = "RFID_READ_FAILED"
	TriggerAutoTimeout    = "AUTO_TIMEOUT"    // unlock period elapsed, relay locked again
	TriggerLockdown       = "LOCKDOWN"        // LOCKDOWN 1 locked the relay
	TriggerLockdownReject = "LOCKDOWN_REJECT" // UNLOCK refused because lockdown is on
	TriggerLockdownClear  = "LOCKDOWN_CLEAR"
	TriggerCmdRejected    = "CMD_REJECTED" // a command failed the signature or freshness check
)

// Telemetry is one frame sent by the Arduino.
type Telemetry struct {
	Seq      uint32
	PIR      int
	Temp     *float64 // nil while the DHT sensor has no reading
	Hum      *float64
	Gas      int
	RFID     string // normalised; "NONE" if no tag
	Relay    int    // physical relay: 0 = locked, 1 = unlocked
	Trigger  string
	Lockdown int
	Sig      string
}

// wireFrame keeps the raw text of every value, because the signature is
// computed over the values exactly as the Arduino printed them.
type wireFrame struct {
	Seq      uint32          `json:"seq"`
	PIR      int             `json:"pir"`
	T        json.RawMessage `json:"t"`
	H        json.RawMessage `json:"h"`
	Gas      int             `json:"gas"`
	RFID     string          `json:"rfid"`
	Relay    int             `json:"relay"`
	Trigger  string          `json:"trigger"`
	Lockdown int             `json:"lockdown"`
	Sig      string          `json:"sig"`
}

var (
	errNotFrame  = errors.New("not a telemetry frame")
	errMalformed = errors.New("malformed telemetry frame")
)

var sigMarker = []byte(`,"sig":"`)

// ParseFrame parses one telemetry line and returns the frame and the body
// covered by the signature. Lines that do not start with '{' (boot banners,
// debug prints such as "RELAY physical state=...") return errNotFrame.
func ParseFrame(line []byte) (Telemetry, []byte, error) {
	var t Telemetry
	var w wireFrame
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return t, nil, errNotFrame
	}
	if err := json.Unmarshal(line, &w); err != nil {
		return t, nil, fmt.Errorf("%w: %v", errMalformed, err)
	}
	// sig must be the last field: nothing may follow it.
	i := bytes.LastIndex(line, sigMarker)
	if i < 0 || !bytes.Equal(line[i+len(sigMarker):], []byte(w.Sig+`"}`)) {
		return t, nil, fmt.Errorf("%w: sig missing or not the last field", errMalformed)
	}
	temp, err1 := rawNumber(w.T)
	hum, err2 := rawNumber(w.H)
	if err1 != nil || err2 != nil || !bin(w.PIR) || !bin(w.Relay) || !bin(w.Lockdown) ||
		w.Gas < 0 || w.Gas > 4095 || len(w.Trigger) == 0 || len(w.Trigger) > 32 ||
		len(w.RFID) > 32 || strings.ContainsRune(w.RFID+w.Trigger, '|') {
		return t, nil, fmt.Errorf("%w: field out of range", errMalformed)
	}
	body := fmt.Sprintf("%d|%d|%s|%s|%d|%s|%d|%s|%d",
		w.Seq, w.PIR, w.T, w.H, w.Gas, w.RFID, w.Relay, w.Trigger, w.Lockdown)
	t = Telemetry{Seq: w.Seq, PIR: w.PIR, Temp: temp, Hum: hum, Gas: w.Gas,
		RFID: NormalizeTag(w.RFID), Relay: w.Relay, Trigger: w.Trigger, Lockdown: w.Lockdown, Sig: w.Sig}
	return t, []byte(body), nil
}

// rawNumber accepts a JSON number or null.
func rawNumber(raw json.RawMessage) (*float64, error) {
	if len(raw) == 0 {
		return nil, errors.New("missing")
	}
	if string(raw) == "null" {
		return nil, nil
	}
	v, err := strconv.ParseFloat(string(raw), 64)
	if err != nil {
		return nil, err
	}
	return &v, nil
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
	Src string `json:"src,omitempty"`
	Val *int   `json:"val,omitempty"`
	N   uint32 `json:"n,omitempty"` // freshness: last telemetry seq seen by the Pi
}

func CmdUnlock(ms int, src string) Command { return Command{Cmd: "UNLOCK", Ms: ms, Src: src} }
func CmdLock() Command                     { return Command{Cmd: "LOCK"} }
func CmdLockdown(on bool) Command {
	v := 0
	if on {
		v = 1
	}
	return Command{Cmd: "LOCKDOWN", Val: &v}
}

// Encode returns the unsigned command as one line, newline included (logs, tests).
func (c Command) Encode() []byte {
	b, _ := json.Marshal(c)
	return append(b, '\n')
}

// EncodeSigned returns the command line with sig appended as the last field.
func (c Command) EncodeSigned(v Verifier) []byte {
	b, _ := json.Marshal(c)
	payload := b[:len(b)-1] // without the closing brace
	return fmt.Appendf(nil, `%s,"sig":"%s"}`+"\n", payload, v.Sign(payload))
}

// VerifyCommand checks a signed command line and returns the command.
func VerifyCommand(line []byte, v Verifier) (Command, bool) {
	var c Command
	line = bytes.TrimSpace(line)
	i := bytes.LastIndex(line, sigMarker)
	if i < 0 || len(line) != i+len(sigMarker)+6 || !bytes.HasSuffix(line, []byte(`"}`)) {
		return c, false
	}
	sig := string(line[i+len(sigMarker) : len(line)-2])
	if !v.Verify(line[:i], sig) || json.Unmarshal(line, &c) != nil {
		return c, false
	}
	return c, true
}

// Verifier checks the frame signature (anti-spoofing).
type Verifier interface {
	Name() string
	Verify(body []byte, sig string) bool
	Sign(body []byte) string // used by the simulator and the self-test
}

// NewVerifier builds a verifier from configuration.
//
//	fnv16: keyedSignature() from sketch_dec9a.ino with the shared secret.
//	hmac:  first 2 bytes of HMAC-SHA256(secret, body), hex (stronger option
//	       if the sketch switches to a real MAC).
//	none:  accept everything (development only).
func NewVerifier(mode, secret string) (Verifier, error) {
	switch mode {
	case "fnv16":
		if secret == "" {
			return nil, errors.New("fnv16 needs the shared secret")
		}
		v := uint16(0x811C)
		for i := 0; i < len(secret); i++ {
			v = fnvStep(v, secret[i])
		}
		return fnv16Verifier{start: fnvStep(v, '|')}, nil
	case "hmac":
		if len(secret) < 8 {
			return nil, errors.New("hmac secret must be at least 8 characters")
		}
		return hmacVerifier{key: []byte(secret)}, nil
	case "none":
		return noneVerifier{}, nil
	}
	return nil, fmt.Errorf("unknown signature mode %q (fnv16, hmac, none)", mode)
}

// fnvStep mirrors fnv16Update() in the sketch.
func fnvStep(v uint16, b byte) uint16 {
	v ^= uint16(b)
	return v * 0x0101
}

type fnv16Verifier struct{ start uint16 } // state after the secret and '|'

func (fnv16Verifier) Name() string { return "fnv16" }

func (f fnv16Verifier) Sign(body []byte) string {
	v := f.start
	for _, b := range body {
		v = fnvStep(v, b)
	}
	return fmt.Sprintf("%04x", v)
}

func (f fnv16Verifier) Verify(body []byte, sig string) bool {
	return subtle.ConstantTimeCompare([]byte(strings.ToLower(sig)), []byte(f.Sign(body))) == 1
}

type hmacVerifier struct{ key []byte }

func (hmacVerifier) Name() string { return "hmac" }

func (v hmacVerifier) Sign(body []byte) string {
	m := hmac.New(sha256.New, v.key)
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil)[:2])
}

func (v hmacVerifier) Verify(body []byte, sig string) bool {
	return hmac.Equal([]byte(strings.ToLower(sig)), []byte(v.Sign(body)))
}

type noneVerifier struct{}

func (noneVerifier) Name() string               { return "none" }
func (noneVerifier) Verify([]byte, string) bool { return true }
func (noneVerifier) Sign([]byte) string         { return "0000" }

// EncodeFrame serialises telemetry exactly like the sketch and signs it.
func EncodeFrame(t Telemetry, v Verifier) []byte {
	num := func(p *float64) string {
		if p == nil {
			return "null"
		}
		return strconv.FormatFloat(*p, 'f', 1, 64)
	}
	tt, hh := num(t.Temp), num(t.Hum)
	body := fmt.Sprintf("%d|%d|%s|%s|%d|%s|%d|%s|%d", t.Seq, t.PIR, tt, hh, t.Gas, t.RFID, t.Relay, t.Trigger, t.Lockdown)
	return fmt.Appendf(nil, `{"seq":%d,"pir":%d,"t":%s,"h":%s,"gas":%d,"rfid":"%s","relay":%d,"trigger":"%s","lockdown":%d,"sig":"%s"}`+"\n",
		t.Seq, t.PIR, tt, hh, t.Gas, t.RFID, t.Relay, t.Trigger, t.Lockdown, v.Sign([]byte(body)))
}
