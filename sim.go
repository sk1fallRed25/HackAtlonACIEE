package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"math/rand/v2"
	"sync"
	"time"
)

// SimArduino behaves like the MEGA sketch: it streams signed telemetry every
// 250 ms (and instantly on events), executes UNLOCK/LOCK/LOCKDOWN and reports
// the physical relay state with the reason for the last activation. It lets
// the whole system run and be demoed without the hardware.
type SimArduino struct {
	verifier Verifier
	tagOK    func(tag string) bool // the sketch's own RFID whitelist

	mu        sync.Mutex
	out       *io.PipeWriter
	seq       uint32
	relay     int
	trigger   string
	lockdown  int
	relockAt  time.Time
	rfid      string
	rfidUntil time.Time
	pirUntil  time.Time
	gasLeak   bool
	gas       float64
	kick      chan struct{}
	inbuf     []byte
}

func NewSimArduino(v Verifier, tagOK func(string) bool) *SimArduino {
	return &SimArduino{verifier: v, tagOK: tagOK}
}

// Dial returns a fresh connection, like opening the serial port (which resets the board).
func (s *SimArduino) Dial(ctx context.Context) Dialer {
	return func() (io.ReadWriteCloser, error) {
		r, w := io.Pipe()
		s.mu.Lock()
		s.out, s.seq, s.relay, s.trigger, s.lockdown = w, 0, 0, TriggerInit, 0
		s.gas, s.kick = 140, make(chan struct{}, 1)
		s.mu.Unlock()
		go s.loop(ctx, w)
		return &simConn{r: r, s: s}, nil
	}
}

type simConn struct {
	r *io.PipeReader
	s *SimArduino
}

func (c *simConn) Read(p []byte) (int, error)  { return c.r.Read(p) }
func (c *simConn) Write(p []byte) (int, error) { c.s.receive(p); return len(p), nil }
func (c *simConn) Close() error                { return c.r.Close() }

func (s *SimArduino) loop(ctx context.Context, w *io.PipeWriter) {
	defer w.Close()
	w.Write([]byte("SIMULATED MEGA: telemetry on USB serial at 115200 baud\n"))
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	start := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.kick:
		}
		if _, err := w.Write(s.frame(time.Since(start))); err != nil {
			return
		}
	}
}

func (s *SimArduino) frame(up time.Duration) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.seq++
	if s.relay == 1 && !s.relockAt.IsZero() && now.After(s.relockAt) && !s.gasLeak {
		s.relay, s.relockAt = 0, time.Time{}
	}
	target := 140.0
	if s.gasLeak {
		target = 720
	}
	s.gas += (target-s.gas)*0.15 + rand.NormFloat64()*2
	if s.gasLeak && s.gas > 400 && (s.relay == 0 || s.trigger != TriggerGasEmergency) {
		s.relay, s.trigger, s.relockAt = 1, TriggerGasEmergency, time.Time{}
	}
	if !s.gasLeak && s.trigger == TriggerGasEmergency && s.relay == 1 && s.gas < 300 {
		s.relay = 0
	}
	tc := 22.5 + 0.6*math.Sin(up.Seconds()/90)
	hm := 46 + 2*math.Sin(up.Seconds()/140)
	tc, hm = math.Round(tc*10)/10, math.Round(hm*10)/10
	t := Telemetry{Seq: s.seq, Temp: &tc, Hum: &hm, Gas: int(s.gas), RFID: "NONE",
		Relay: s.relay, Trigger: s.trigger, Lockdown: s.lockdown}
	if now.Before(s.pirUntil) {
		t.PIR = 1
	}
	if now.Before(s.rfidUntil) {
		t.RFID = s.rfid
	}
	return EncodeFrame(t, s.verifier)
}

func (s *SimArduino) poke() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// receive parses command lines written by the Pi. It never blocks.
func (s *SimArduino) receive(p []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inbuf = append(s.inbuf, p...)
	for {
		i := bytes.IndexByte(s.inbuf, '\n')
		if i < 0 {
			break
		}
		line := s.inbuf[:i]
		s.inbuf = s.inbuf[i+1:]
		var c Command
		if json.Unmarshal(line, &c) != nil {
			continue
		}
		switch c.Cmd {
		case "UNLOCK":
			if s.lockdown == 1 {
				continue
			}
			ms := c.Ms
			if ms <= 0 {
				ms = 5000
			}
			s.relay, s.trigger, s.relockAt = 1, TriggerDashboard, time.Now().Add(time.Duration(ms)*time.Millisecond)
		case "LOCK":
			if s.trigger != TriggerGasEmergency || !s.gasLeak {
				s.relay, s.relockAt = 0, time.Time{}
			}
		case "LOCKDOWN":
			if c.Val != nil {
				s.lockdown = *c.Val
				if s.lockdown == 1 && !s.gasLeak {
					s.relay = 0
				}
			}
		}
	}
	s.poke()
}

// Inject simulates a physical event. kind: rfid (arg = tag), gas (arg on/off), motion.
func (s *SimArduino) Inject(kind, arg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.kick == nil {
		return errors.New("simulator not connected")
	}
	now := time.Now()
	switch kind {
	case "rfid":
		tag := NormalizeTag(arg)
		if tag == "NONE" {
			return errors.New("tag required")
		}
		s.rfid, s.rfidUntil = tag, now.Add(time.Second)
		// Like the real sketch: whitelisted tags unlock locally (RFID_GUARDIAN).
		if s.lockdown == 0 && s.tagOK != nil && s.tagOK(tag) {
			s.relay, s.trigger, s.relockAt = 1, TriggerRFID, now.Add(5*time.Second)
		}
	case "gas":
		s.gasLeak = arg == "on"
	case "motion":
		s.pirUntil = now.Add(3 * time.Second)
	default:
		return errors.New("unknown simulation event")
	}
	s.poke()
	return nil
}
