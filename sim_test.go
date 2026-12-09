package main

import (
	"bufio"
	"context"
	"strings"
	"testing"
	"time"
)

// The simulator applies the same command checks as the sketch.
func TestSimRejectsReplayedStaleAndUnsignedCommands(t *testing.T) {
	v, _ := NewVerifier("fnv16", "test-secret")
	sim := NewSimArduino(v)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conn, _ := sim.Dial(ctx)()
	defer conn.Close()
	go func() { // keep telemetry flowing
		sc := bufio.NewScanner(conn)
		for sc.Scan() {
		}
	}()
	time.Sleep(600 * time.Millisecond)

	state := func() (int, string) {
		sim.mu.Lock()
		defer sim.mu.Unlock()
		return sim.relay, sim.trigger
	}
	seq := func() uint32 {
		sim.mu.Lock()
		defer sim.mu.Unlock()
		return sim.seq
	}

	lock := CmdLockdown(true)
	lock.N = seq()
	line := lock.EncodeSigned(v)
	conn.Write(line)
	if _, trig := state(); trig != TriggerLockdown {
		t.Fatalf("signed command not executed: %s", trig)
	}
	conn.Write([]byte(`{"cmd":"LOCKDOWN","val":0}` + "\n"))
	if _, trig := state(); trig != TriggerCmdRejected {
		t.Fatalf("unsigned command: %s", trig)
	}
	time.Sleep(300 * time.Millisecond) // a newer telemetry frame
	release := CmdLockdown(false)
	release.N = seq()
	good := release.EncodeSigned(v)
	conn.Write(good)
	if _, trig := state(); trig != TriggerLockdownClear {
		t.Fatalf("release: %s", trig)
	}
	conn.Write(line) // replay of the earlier LOCKDOWN 1
	if _, trig := state(); trig != TriggerCmdRejected {
		t.Fatalf("replay: %s", trig)
	}
	time.Sleep(300 * time.Millisecond)
	stale := CmdUnlock(1000, "")
	stale.N = seq() - 41
	conn.Write(stale.EncodeSigned(v))
	if relay, trig := state(); relay != 0 || !strings.Contains(trig, "REJECTED") {
		t.Fatalf("stale: relay %d %s", relay, trig)
	}
}
