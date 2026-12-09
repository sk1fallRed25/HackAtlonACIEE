package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// recPort records when each command line is written.
type recPort struct {
	r     *io.PipeReader
	mu    sync.Mutex
	lines []string
	times []time.Time
}

func (p *recPort) Read(b []byte) (int, error) { return p.r.Read(b) }
func (p *recPort) Close() error               { return p.r.Close() }
func (p *recPort) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lines = append(p.lines, string(bytes.TrimSpace(b)))
	p.times = append(p.times, time.Now())
	return len(b), nil
}

func TestLinkSpacesCommands(t *testing.T) {
	r, w := io.Pipe()
	defer w.Close()
	port := &recPort{r: r}
	connected := make(chan struct{}, 1)
	l := NewLink(func() (io.ReadWriteCloser, error) { return port, nil }, nil, nil, func([]byte) {},
		func(ok bool, _ error) {
			if ok {
				connected <- struct{}{}
			}
		})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go l.Run(ctx)
	<-connected

	// Two commands back to back: lockdown released from the dashboard, then a
	// resident's tag.
	if err := l.Send(CmdLockdown(false)); err != nil {
		t.Fatal(err)
	}
	if err := l.Send(CmdUnlock(5000, TriggerRFID)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * CommandGap)

	port.mu.Lock()
	defer port.mu.Unlock()
	if len(port.lines) != 2 || !strings.Contains(port.lines[0], "LOCKDOWN") || !strings.Contains(port.lines[1], "UNLOCK") {
		t.Fatalf("lines %q", port.lines)
	}
	if gap := port.times[1].Sub(port.times[0]); gap < CommandGap-5*time.Millisecond {
		t.Fatalf("commands only %v apart", gap)
	}
}

// Each command gets n = the newest telemetry seq, strictly increasing: a
// second command waits for a newer frame instead of reusing the same n.
func TestLinkCommandsGetIncreasingN(t *testing.T) {
	r, w := io.Pipe()
	defer w.Close()
	port := &recPort{r: r}
	var mu sync.Mutex
	seq := uint32(10)
	go func() { // telemetry: a new frame every 250 ms
		for range 8 {
			time.Sleep(250 * time.Millisecond)
			mu.Lock()
			seq++
			mu.Unlock()
		}
	}()
	connected := make(chan struct{}, 1)
	v, _ := NewVerifier("fnv16", "test-secret")
	l := NewLink(func() (io.ReadWriteCloser, error) { return port, nil }, v,
		func() uint32 { mu.Lock(); defer mu.Unlock(); return seq },
		func([]byte) {}, func(ok bool, _ error) {
			if ok {
				connected <- struct{}{}
			}
		})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go l.Run(ctx)
	<-connected
	l.Send(CmdLockdown(false))
	l.Send(CmdUnlock(60000, TriggerGasEmergency))
	time.Sleep(700 * time.Millisecond)

	port.mu.Lock()
	defer port.mu.Unlock()
	if len(port.lines) != 2 {
		t.Fatalf("lines %q", port.lines)
	}
	a, ok1 := VerifyCommand([]byte(port.lines[0]), v)
	b, ok2 := VerifyCommand([]byte(port.lines[1]), v)
	if !ok1 || !ok2 || a.N != 10 || b.N <= a.N {
		t.Fatalf("n not strictly increasing: %q", port.lines)
	}
}
