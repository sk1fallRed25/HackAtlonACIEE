package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type rig struct {
	t    *testing.T
	h    *Home
	v    Verifier
	ev   *EventLog
	mu   sync.Mutex
	sent []string
	seq  uint32
	tele Telemetry
}

func newRig(t *testing.T) *rig {
	dir := t.TempDir()
	ev, err := OpenEventLog(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ev.Close)
	users, _ := OpenUserStore(filepath.Join(dir, "users.json"))
	if _, err := users.Add("Ana", "A1B2C3D4"); err != nil {
		t.Fatal(err)
	}
	v, _ := NewVerifier("fnv16", "test-secret")
	r := &rig{t: t, v: v, ev: ev}
	tc, hm := 21.0, 40.0
	r.tele = Telemetry{Temp: &tc, Hum: &hm, Gas: 1017, RFID: "NONE", Trigger: TriggerInit}
	r.h = NewHome(HomeConfig{UnlockMs: 5000, ExitDelay: 0, GasAlarmBelow: 100, RFIDAuthority: "pi", PINHash: HashPIN("4321")},
		v, users, ev, NewAppliances(), nil, func(c Command) error {
			r.mu.Lock()
			r.sent = append(r.sent, strings.TrimSpace(string(c.Encode())))
			r.mu.Unlock()
			return nil
		}, func() {})
	r.h.OnConnect(true, nil)
	return r
}

// frame sends the next telemetry frame after applying fn.
func (r *rig) frame(fn func(*Telemetry)) string {
	r.seq++
	if fn != nil {
		fn(&r.tele)
	}
	r.tele.Seq = r.seq
	return r.h.handle(EncodeFrame(r.tele, r.v), "test")
}

func (r *rig) commands() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := strings.Join(r.sent, " ")
	r.sent = nil
	return s
}

func (r *rig) lastEvent() Event {
	return r.ev.Query(0, 1, "", false)[0]
}

func TestReplayAndSpoofRejected(t *testing.T) {
	r := newRig(t)
	r.frame(nil)
	good := EncodeFrame(r.tele, r.v)
	if got := r.frame(nil); got != "accepted" {
		t.Fatal(got)
	}
	if got := r.h.handle(good, "attacker"); !strings.Contains(got, "replay") {
		t.Fatalf("replay: %s", got)
	}
	forged := bytes.Replace(EncodeFrame(Telemetry{Seq: 99, RFID: "NONE", Trigger: "INIT"}, r.v), []byte(`"relay":0`), []byte(`"relay":1`), 1)
	if got := r.h.handle(forged, "attacker"); !strings.Contains(got, "signature") {
		t.Fatalf("spoof: %s", got)
	}
	for _, kind := range []string{"replay", "spoof"} {
		if v, err := r.h.SecurityTest(kind); err != nil || !strings.HasPrefix(v, "rejected") {
			t.Fatalf("self-test %s: %s %v", kind, v, err)
		}
	}
	st := r.h.State().Link.Stats
	if st.Replays != 2 || st.BadSig != 2 {
		t.Fatalf("stats %+v", st)
	}
}

func TestDashboardUnlockWaitsForArduino(t *testing.T) {
	r := newRig(t)
	r.frame(nil)
	if err := r.h.UnlockDoor("dashboard", 0); err != nil {
		t.Fatal(err)
	}
	if got := r.commands(); got != `{"cmd":"UNLOCK","ms":5000,"src":"DASHBOARD_UI"}` {
		t.Fatalf("sent %s", got)
	}
	if s := r.h.State(); s.Door.Relay != 0 || s.Door.Pending == nil {
		t.Fatal("dashboard must not assume the door opened")
	}
	r.frame(func(t *Telemetry) { t.Relay, t.Trigger = 1, TriggerDashboard })
	e := r.lastEvent()
	if e.Kind != "door" || e.Data["trigger"] != TriggerDashboard || e.Data["requested_by"] != TriggerDashboard {
		t.Fatalf("event %+v", e)
	}
	if r.h.State().Door.Pending != nil {
		t.Fatal("pending not cleared")
	}
}

func TestUnconfirmedCommandIsReported(t *testing.T) {
	r := newRig(t)
	r.frame(nil)
	_ = r.h.UnlockDoor("dashboard", 0)
	r.h.mu.Lock()
	r.h.pending.At = time.Now().Add(-4 * time.Second)
	r.h.teleAt = time.Now()
	r.h.mu.Unlock()
	r.h.Tick(time.Now())
	if e := r.lastEvent(); !strings.Contains(e.Msg, "not confirmed") {
		t.Fatalf("event %q", e.Msg)
	}
}

func TestRFIDKnownTagOpensAndIsAttributed(t *testing.T) {
	r := newRig(t)
	r.frame(nil)
	// Sketch: tag read -> rfid=<uid>, trigger RFID_DETECTED, relay untouched.
	r.frame(func(t *Telemetry) { t.RFID, t.Trigger = "A1B2C3D4", TriggerRFIDDetected })
	if got := r.commands(); got != `{"cmd":"UNLOCK","ms":5000,"src":"RFID_GUARDIAN"}` {
		t.Fatalf("sent %q", got)
	}
	r.frame(func(t *Telemetry) { t.Relay, t.Trigger = 1, TriggerDashboard })
	e := r.lastEvent()
	if e.Data["user"] != "Ana" || e.Data["requested_by"] != TriggerRFID || !strings.Contains(e.Msg, "Arduino trigger DASHBOARD_UI") {
		t.Fatalf("unlock not attributed: %+v", e)
	}
	// Relock by timeout, then the same (sticky) tag again: still a new scan.
	r.frame(func(t *Telemetry) { t.Relay, t.Trigger = 0, TriggerAutoTimeout })
	r.h.mu.Lock()
	r.h.tagSeenAt["A1B2C3D4"] = time.Now().Add(-5 * time.Second)
	r.h.mu.Unlock()
	r.frame(func(t *Telemetry) { t.Trigger = TriggerRFIDDetected })
	if got := r.commands(); got != `{"cmd":"UNLOCK","ms":5000,"src":"RFID_GUARDIAN"}` {
		t.Fatalf("second scan: sent %q", got)
	}
}

func TestRFIDGuardianRelocksUnknownTag(t *testing.T) {
	r := newRig(t)
	r.frame(nil)
	r.frame(func(t *Telemetry) { t.RFID = "FFFF0000" })
	r.commands() // re-arm LOCK after the denied scan
	r.frame(func(t *Telemetry) { t.Relay, t.Trigger = 1, TriggerRFID })
	if got := r.commands(); got != `{"cmd":"LOCK"}` {
		t.Fatalf("sent %q", got)
	}
	if r.h.State().Banner == nil {
		t.Fatal("expected alert banner")
	}
}

func TestThreeUnknownTagsTriggerLockdown(t *testing.T) {
	r := newRig(t)
	r.frame(nil)
	for _, tag := range []string{"11111111", "22222222", "33333333"} {
		r.frame(func(t *Telemetry) { t.RFID = tag })
		r.frame(func(t *Telemetry) { t.RFID = "NONE" })
	}
	if got := r.commands(); !strings.HasSuffix(got, `{"cmd":"LOCKDOWN","val":1}`) {
		t.Fatalf("sent %q", got)
	}
	// Even a valid user is refused during lockdown.
	r.frame(func(t *Telemetry) { t.RFID = "A1B2C3D4" })
	if s := r.h.State(); s.Door.LastScan.Granted {
		t.Fatal("access granted during lockdown")
	}
	if err := r.h.UnlockDoor("dashboard", 0); err == nil {
		t.Fatal("dashboard unlock allowed during lockdown")
	}
	if err := r.h.SetLockdown(false, "0000", "dashboard"); err == nil {
		t.Fatal("wrong PIN accepted")
	}
	if err := r.h.SetLockdown(false, "4321", "dashboard"); err != nil {
		t.Fatal(err)
	}
}

// Gas never opens the house: a gas sensor anyone can blow gas at from outside
// must not be a way in. Heating off, ventilation at maximum; the door, the
// lockdown and its guard stay as they are.
func TestGasEmergencyNeverOpensTheDoor(t *testing.T) {
	r := newRig(t)
	r.frame(nil)
	_ = r.h.SetLockdown(true, "", "dashboard")
	r.frame(func(t *Telemetry) { t.Lockdown, t.Trigger = 1, TriggerLockdown })
	r.commands()
	// Sketch: gas sensor drops below 100 -> trigger GAS_EMERGENCY, relay untouched.
	r.frame(func(t *Telemetry) { t.Gas, t.Trigger = 40, TriggerGasEmergency })
	if got := r.commands(); got != "" {
		t.Fatalf("sent %q", got)
	}
	s := r.h.State()
	if !s.Security.GasEmergency || s.Banner == nil || s.Banner.Kind != "gas" || !s.Door.WantLockdown {
		t.Fatal("gas emergency not raised, or the lockdown was lifted")
	}
	for _, a := range s.Appliances {
		if a.Kind == "heater" && (a.On || a.Inhibit == "") {
			t.Fatal("heater not cut and blocked")
		}
		if a.Kind == "fan" && (!a.On || a.Level != 3) {
			t.Fatal("ventilation not at max")
		}
	}
	// The relay opening during the gas emergency and the lockdown is still re-locked.
	r.frame(func(t *Telemetry) { t.Relay, t.Trigger = 1, TriggerDashboard })
	if got := r.commands(); got != `{"cmd":"LOCK"}` {
		t.Fatalf("door opened during lockdown + gas, sent %q", got)
	}
	r.frame(func(t *Telemetry) { t.Relay = 0 })
	if err := r.h.LockDoor("dashboard"); err != nil {
		t.Fatalf("lock refused during gas emergency: %v", err)
	}
}

func TestGasDetectedFromReadingAlone(t *testing.T) {
	r := newRig(t)
	r.frame(nil)
	for i := 0; i < 3; i++ {
		r.frame(func(t *Telemetry) { t.Gas = 50 })
	}
	if !r.h.State().Security.GasEmergency {
		t.Fatal("3 low readings did not raise the emergency")
	}
}

func TestSameUnknownTagTappedAgainIsSeen(t *testing.T) {
	r := newRig(t)
	r.frame(nil)
	for i := 0; i < 3; i++ {
		// Sketch: the tag and RFID_DETECTED stay in every frame until another event.
		r.frame(func(t *Telemetry) { t.RFID, t.Trigger = "FFFF0001", TriggerRFIDDetected })
		r.frame(nil)
		if i < 2 {
			if got := r.commands(); got != `{"cmd":"LOCK"}` {
				t.Fatalf("tap %d: sent %q", i+1, got)
			}
			// LOCK on a locked relay only resets the trigger.
			r.frame(func(t *Telemetry) { t.Trigger = TriggerDashboard })
			r.h.mu.Lock()
			r.h.tagSeenAt["FFFF0001"] = time.Now().Add(-5 * time.Second)
			r.h.mu.Unlock()
		}
	}
	if !r.h.State().Door.WantLockdown {
		t.Fatal("3 taps of the same unknown tag did not trigger lockdown")
	}
}

func TestIntruderNeedsArmedAndPIR(t *testing.T) {
	r := newRig(t)
	r.frame(nil)
	r.frame(func(t *Telemetry) { t.PIR = 1 })
	if r.h.State().Security.Intruder != nil {
		t.Fatal("intruder while disarmed")
	}
	_ = r.h.Arm("dashboard")
	r.h.Tick(time.Now()) // exit delay 0 -> armed
	r.frame(func(t *Telemetry) { t.PIR = 1 })
	s := r.h.State()
	if s.Security.Intruder == nil || !s.Door.WantLockdown {
		t.Fatal("intruder not detected (camera unavailable -> PIR only)")
	}
	// Valid tag of a user does not open during lockdown, PIN disarm works.
	if err := r.h.Disarm("4321", "dashboard"); err != nil {
		t.Fatal(err)
	}
}

func TestEnrollRegistersNextTag(t *testing.T) {
	r := newRig(t)
	r.frame(nil)
	if err := r.h.StartEnroll("Mihai", "4321"); err != nil {
		t.Fatal(err)
	}
	r.frame(func(t *Telemetry) { t.RFID = "CAFE0001" })
	if u, ok := r.h.users.ByTag("CAFE0001"); !ok || u.Name != "Mihai" {
		t.Fatal("tag not enrolled")
	}
}

func TestSplitJPEG(t *testing.T) {
	data, err := os.ReadFile("testdata/two_frames.mjpg")
	if err != nil {
		t.Skip("no sample")
	}
	n := 0
	_ = splitJPEG(bytes.NewReader(data), func(f []byte) {
		if f[0] != 0xFF || f[1] != 0xD8 || f[len(f)-1] != 0xD9 {
			t.Fatal("bad frame boundaries")
		}
		n++
	})
	if n != 2 {
		t.Fatalf("got %d frames", n)
	}
}

// An UNLOCK the Arduino never answers is sent once more, then reported.
func TestUnconfirmedUnlockRetriedOnce(t *testing.T) {
	r := newRig(t)
	r.frame(nil)
	if err := r.h.UnlockDoor("dashboard", 0); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	n := len(r.sent)
	r.mu.Unlock()
	now := time.Now()
	r.h.Tick(now.Add(RetryAfter + 50*time.Millisecond))
	r.h.Tick(now.Add(2 * RetryAfter))
	if got := len(r.sent) - n; got != 1 || !strings.Contains(r.sent[len(r.sent)-1], `"UNLOCK"`) {
		t.Fatalf("want exactly one retry, got %d: %q", got, r.sent[n:])
	}
	r.h.Tick(now.Add(4 * time.Second))
	if r.h.pending != nil {
		t.Fatal("pending not cleared after 3 s")
	}
}

// A rejected command line is not logged as a relay activation.
func TestCmdRejectedIsNotAnUnlock(t *testing.T) {
	r := newRig(t)
	r.frame(nil)
	r.frame(func(f *Telemetry) { f.Relay, f.Trigger = 1, TriggerDashboard })
	before := len(r.ev.Query(0, 100, "door", false))
	r.frame(func(f *Telemetry) { f.Relay, f.Trigger = 1, TriggerCmdRejected })
	if after := len(r.ev.Query(0, 100, "door", false)); after != before {
		t.Fatalf("CMD_REJECTED logged as a door event")
	}
}

// aiWorking is AI person detection that reports a recent result.
func aiWorking() *PersonWatch {
	p := NewPersonWatch(nil, time.Second, nil)
	p.status.Ready, p.status.OK = true, true
	p.at = time.Now()
	return p
}

func armedRigWithAI(t *testing.T) *rig {
	r := newRig(t)
	r.h.SetPersonWatch(aiWorking())
	r.frame(nil)
	if r.h.WatchForPeople() {
		t.Fatal("AI asked to watch while disarmed")
	}
	_ = r.h.Arm("dashboard")
	r.h.Tick(time.Now()) // exit delay 0 -> armed
	if !r.h.WatchForPeople() {
		t.Fatal("AI not asked to watch while armed")
	}
	return r
}

var walking = []PersonBox{{X: 0.2, Y: 0.2, W: 0.2, H: 0.5, Score: 0.9, Moving: true}}

func TestCameraMotionWithoutAPersonIsNoIntruder(t *testing.T) {
	r := armedRigWithAI(t)
	// A curtain or the sun: camera motion, the PIR quiet, the AI sees nobody.
	r.h.OnCameraMotion(0.1)
	for range 3 {
		r.h.OnPersons(PersonResult{At: time.Now()})
	}
	if r.h.State().Security.Intruder != nil {
		t.Fatal("intruder without a person")
	}
	if e := r.lastEvent(); !strings.Contains(e.Msg, "no person") {
		t.Fatalf("last event %q", e.Msg)
	}
	// A person who does not move (a poster) does not count either.
	r.h.OnPersons(PersonResult{Boxes: []PersonBox{{X: 0.2, Y: 0.2, W: 0.2, H: 0.5, Score: 0.9}}, At: time.Now()})
	if r.h.State().Security.Intruder != nil {
		t.Fatal("intruder from a person who is not moving")
	}
	// A person walking is an intruder, even where the PIR does not see.
	r.h.OnPersons(PersonResult{Boxes: walking, At: time.Now()})
	s := r.h.State()
	if s.Security.Intruder == nil || !strings.Contains(s.Security.Intruder.Reason, "AI") || !s.Door.WantLockdown {
		t.Fatalf("intruder not detected: %+v", s.Security.Intruder)
	}
	if s.Security.PersonAgoMs < 0 || s.Security.PersonAgoMs > 1000 {
		t.Fatalf("person_ago_ms %d", s.Security.PersonAgoMs)
	}
}

// PIR motion alone raises the alarm at once; when the camera AI then sees the
// person, the intrusion gets their picture.
func TestPIRAloneRaisesTheAlarm(t *testing.T) {
	r := armedRigWithAI(t)
	r.frame(func(t *Telemetry) { t.PIR = 1 })
	s := r.h.State()
	if s.Security.Intruder == nil || s.Security.Intruder.Reason != "PIR motion" || !s.Door.WantLockdown {
		t.Fatalf("intruder %+v, lockdown %v", s.Security.Intruder, s.Door.WantLockdown)
	}
	r.h.OnPersons(PersonResult{Boxes: walking, At: time.Now()})
	if i := r.h.State().Security.Intruder; !strings.Contains(i.Reason, "person seen by the camera AI") {
		t.Fatalf("reason %q", i.Reason)
	}
	if e := r.lastEvent(); !strings.Contains(e.Msg, "the AI sees a person") {
		t.Fatalf("last event %q", e.Msg)
	}
}

// The owner walking out passes the PIR during the exit delay: not an intruder.
// Motion after the house armed is.
func TestPIRFromTheExitDelayIsNotAnIntruder(t *testing.T) {
	r := newRig(t)
	r.frame(nil)
	r.h.cfg.ExitDelay = time.Minute
	_ = r.h.Arm("dashboard")
	r.frame(func(t *Telemetry) { t.PIR = 1 })
	r.frame(func(t *Telemetry) { t.PIR = 0 })
	time.Sleep(time.Millisecond)
	r.h.mu.Lock()
	r.h.armAt = time.Now() // the exit delay ends now, 1 ms after the PIR
	r.h.mu.Unlock()
	r.h.Tick(time.Now())
	if s := r.h.State(); !s.Security.Armed || s.Security.Intruder != nil {
		t.Fatalf("armed %v, intruder %+v", s.Security.Armed, s.Security.Intruder)
	}
	r.frame(func(t *Telemetry) { t.PIR = 1 })
	if r.h.State().Security.Intruder == nil {
		t.Fatal("PIR motion while armed did not raise the alarm")
	}
}

func TestPersonsSeenWhileDisarmedAreIgnored(t *testing.T) {
	r := newRig(t)
	r.h.SetPersonWatch(aiWorking())
	r.frame(nil)
	r.h.OnPersons(PersonResult{Boxes: walking, At: time.Now()}) // someone at home, live view open
	if r.h.State().Security.Intruder != nil {
		t.Fatal("intruder while disarmed")
	}
	_ = r.h.Arm("dashboard")
	r.h.Tick(time.Now())
	r.h.OnCameraMotion(0.1)
	if r.h.State().Security.Intruder != nil {
		t.Fatal("a person seen before arming counted as an intruder")
	}
}

// The AI starts with the exit delay, so the first check after arming already
// has a fresh answer instead of falling back to the PIR + camera rule.
func TestAIWatchesFromTheExitDelay(t *testing.T) {
	r := newRig(t)
	r.frame(nil)
	if r.h.WatchForPeople() {
		t.Fatal("AI wanted while at home")
	}
	r.h.cfg.ExitDelay = time.Minute
	if err := r.h.Arm("dashboard"); err != nil {
		t.Fatal(err)
	}
	r.h.Tick(time.Now())
	if r.h.State().Security.Armed || !r.h.WatchForPeople() {
		t.Fatal("want: not armed yet, AI already looking")
	}
	if err := r.h.Disarm("4321", "dashboard"); err != nil {
		t.Fatal(err)
	}
	if r.h.WatchForPeople() {
		t.Fatal("AI still wanted after disarm")
	}
}

// The fire alarm: 3 readings at or above the limit raise it, armed or not. It
// cuts the heating and does not touch the door; ~5 s of normal readings end it.
func TestHighTemperatureRaisesTheFireAlarm(t *testing.T) {
	r := newRig(t)
	r.h.cfg.TempAlarmAbove = 40
	r.frame(nil)
	r.commands()
	hot, cool := 45.0, 25.0
	r.frame(func(t *Telemetry) { t.Temp = &hot })
	r.frame(nil)
	if r.h.State().Security.HeatAlarm {
		t.Fatal("alarm after 2 readings")
	}
	r.frame(nil)
	s := r.h.State()
	if !s.Security.HeatAlarm || s.Banner == nil || s.Banner.Kind != "heat" || s.Sensors.TempLevel != "alarm" || s.Sensors.TempAbove != 40 {
		t.Fatalf("fire alarm not raised: %+v %+v", s.Security, s.Banner)
	}
	for _, a := range s.Appliances {
		if a.Kind == "heater" && (a.On || a.Inhibit != "high temperature") {
			t.Fatalf("heater %+v", a)
		}
	}
	if got := r.commands(); got != "" {
		t.Fatalf("sent %q", got)
	}
	r.h.mu.Lock()
	r.h.heatStart = time.Now().Add(-time.Minute)
	r.h.mu.Unlock()
	r.frame(func(t *Telemetry) { t.Temp = &cool })
	for range 19 {
		r.frame(nil)
	}
	if s := r.h.State(); s.Security.HeatAlarm || s.Sensors.TempLevel != "ok" {
		t.Fatal("fire alarm did not end")
	}
}

// Gas and fire both block the heating: the end of one alarm keeps it blocked
// while the other lasts.
func TestHeaterStaysBlockedWhileAnyAlarmLasts(t *testing.T) {
	a := NewAppliances()
	heater := func() Appliance {
		list, _ := a.Snapshot()
		for _, x := range list {
			if x.Kind == "heater" {
				return x
			}
		}
		t.Fatal("no heater")
		return Appliance{}
	}
	a.GasEmergency(true)
	a.HeatAlarm(true)
	if h := heater(); h.On || h.Inhibit != "gas emergency, high temperature" {
		t.Fatalf("heater %+v", h)
	}
	a.HeatAlarm(false)
	if h := heater(); h.Inhibit != "gas emergency" {
		t.Fatalf("heater %+v", h)
	}
	a.GasEmergency(false)
	if h := heater(); h.Inhibit != "" {
		t.Fatalf("heater %+v", h)
	}
}

// The dashboard shows the simulator controls only when the Arduino is simulated.
func TestStateSaysWhenTheArduinoIsSimulated(t *testing.T) {
	r := newRig(t)
	if r.h.State().Sim {
		t.Fatal("sim set with a real Arduino")
	}
	r.h.cfg.Sim = true
	if !r.h.State().Sim {
		t.Fatal("sim not set with the simulated Arduino")
	}
}
