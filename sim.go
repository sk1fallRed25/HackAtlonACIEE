package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"math/rand/v2"
	"sync"
	"time"
)

// SimArduino behaves like sketch_dec9a.ino: it streams signed telemetry every
// 250 ms (and instantly on events), executes UNLOCK/LOCK/LOCKDOWN and reports
// the physical relay state with the reason for the last event. Like the
// sketch, it never moves the relay on its own for RFID or gas: it only
// reports RFID_DETECTED / GAS_EMERGENCY and the Pi decides.
type SimArduino struct {
	verifier Verifier

	mu       sync.Mutex
	seq      uint32
	relay    int
	trigger  string
	lockdown int
	relockAt time.Time
	rfid     string // sticky, like latestRfid in the sketch
	pirUntil time.Time
	gasLeak  bool
	gas      float64
	gasLow   int
	gasEvent time.Time
	kick     chan struct{}
	inbuf    []byte
	lastCmdN uint32 // freshness state, like the sketch
	haveCmd  bool
}

func NewSimArduino(v Verifier) *SimArduino { return &SimArduino{verifier: v} }

// Dial returns a fresh connection, like opening the serial port (which resets the board).
func (s *SimArduino) Dial(ctx context.Context) Dialer {
	return func() (io.ReadWriteCloser, error) {
		r, w := io.Pipe()
		s.mu.Lock()
		s.seq, s.relay, s.trigger, s.lockdown, s.rfid = 0, 0, TriggerInit, 0, "NONE"
		s.gas, s.gasLow, s.kick = 1017, 0, make(chan struct{}, 1)
		s.haveCmd, s.lastCmdN = false, 0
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
	w.Write([]byte("SIMULATED MEGA (sketch_dec9a behaviour)\n"))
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
	if s.relay == 1 && !s.relockAt.IsZero() && !now.Before(s.relockAt) {
		s.relay, s.relockAt, s.trigger = 0, time.Time{}, TriggerAutoTimeout
	}
	// MQ module on an analog pin: ~1017 in clean air, near 0 with gas.
	target := 1017.0
	if s.gasLeak {
		target = 30
	}
	s.gas += (target - s.gas) * 0.5
	if s.gas < 100 {
		s.gasLow++
	} else {
		s.gasLow = 0
	}
	if s.gasLow >= 3 && (s.gasEvent.IsZero() || now.Sub(s.gasEvent) >= 10*time.Second) {
		s.gasEvent, s.trigger = now, TriggerGasEmergency
	}
	tc := math.Round((22.5+0.6*math.Sin(up.Seconds()/90))*10) / 10
	hm := math.Round((46+2*math.Sin(up.Seconds()/140))*10) / 10
	s.seq++
	t := Telemetry{Seq: s.seq, Temp: &tc, Hum: &hm, Gas: int(s.gas + rand.Float64()), RFID: s.rfid,
		Relay: s.relay, Trigger: s.trigger, Lockdown: s.lockdown}
	if now.Before(s.pirUntil) {
		t.PIR = 1
	}
	return EncodeFrame(t, s.verifier)
}

func (s *SimArduino) poke() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// receive parses command lines written by the Pi like handleCommand() in the
// sketch: only signed, fresh commands are executed. It never blocks.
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
		c, ok := s.accept(line)
		if !ok {
			s.trigger = TriggerCmdRejected
			continue
		}
		switch c.Cmd {
		case "UNLOCK":
			if s.lockdown == 1 {
				s.trigger = TriggerLockdownReject
				continue
			}
			ms := c.Ms
			if ms <= 0 {
				ms = 5000
			}
			ms = min(ms, 60000)
			src := TriggerDashboard
			if c.Src == TriggerRFID || c.Src == TriggerGasEmergency {
				src = c.Src
			}
			s.relay, s.trigger, s.relockAt = 1, src, time.Now().Add(time.Duration(ms)*time.Millisecond)
		case "LOCK":
			s.relay, s.relockAt, s.trigger = 0, time.Time{}, TriggerDashboard
		case "LOCKDOWN":
			if c.Val != nil && *c.Val == 0 {
				s.lockdown, s.trigger = 0, TriggerLockdownClear
			} else {
				s.lockdown, s.relay, s.relockAt, s.trigger = 1, 0, time.Time{}, TriggerLockdown
			}
		}
	}
	s.poke()
}

// accept mirrors authenticCommand() in the sketch: valid signature, n within
// the last 40 telemetry frames and strictly greater than the last accepted n.
func (s *SimArduino) accept(line []byte) (Command, bool) {
	c, ok := VerifyCommand(line, s.verifier)
	if !ok || c.N > s.seq || s.seq-c.N > 40 || (s.haveCmd && c.N <= s.lastCmdN) {
		return c, false
	}
	s.haveCmd, s.lastCmdN = true, c.N
	return c, true
}

// Inject simulates a physical event. kind: rfid (arg = tag), gas (arg on/off), motion.
func (s *SimArduino) Inject(kind, arg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.kick == nil {
		return errors.New("simulator not connected")
	}
	switch kind {
	case "rfid":
		tag := NormalizeTag(arg)
		if tag == "NONE" {
			return errors.New("tag required")
		}
		s.rfid, s.trigger = tag, TriggerRFIDDetected
		if s.lockdown == 1 {
			s.trigger = TriggerRFIDBlocked
		}
	case "gas":
		s.gasLeak = arg == "on"
	case "motion":
		s.pirUntil = time.Now().Add(3 * time.Second)
	default:
		return errors.New("unknown simulation event")
	}
	s.poke()
	return nil
}
