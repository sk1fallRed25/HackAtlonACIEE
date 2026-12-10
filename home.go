package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
)

// Home is the brain of the hub. It validates every telemetry frame
// (signature + sequence), keeps the real physical state reported by the
// Arduino, makes the access/security decisions and records why the relay
// moved. All decisions are taken locally on the Pi.
type Home struct {
	cfg    HomeConfig
	send   func(Command) error
	verify Verifier
	users  *UserStore
	events *EventLog
	appl   *Appliances
	cam    *Camera      // may be nil
	ai     *PersonWatch // AI person detection; may be nil
	notify func()

	mu sync.Mutex

	// Link to the Arduino
	connected bool
	connErr   string
	online    bool // valid frames are arriving
	haveSeq   bool
	lastSeq   uint32
	tele      Telemetry
	teleAt    time.Time
	haveTele  bool
	lastRaw   []byte
	lastBoot  string // last non-JSON line (boot banner)
	stats     LinkStats
	rateLimit map[string]time.Time

	// Door
	pending *Pending

	// RFID
	lastTag   string
	tagSeenAt map[string]time.Time
	lastScan  *Scan
	denials   []time.Time
	enroll    *Enroll

	// Security
	mode          string // HOME or AWAY
	armed         bool   // AWAY and exit delay elapsed
	armAt         time.Time
	wantLockdown  bool
	lockdownSync  bool // waiting for the Arduino to confirm the lockdown state
	lockdownSent  time.Time
	lockdownTries int
	pirAt, camAt  time.Time
	camScore      float64
	motionWarnAt  time.Time
	personAt      time.Time   // last time the AI saw a person moving, while armed
	personFrame   []byte      // ... in this camera frame
	personBoxes   []PersonBox // ... at these places
	aiEmpty       int         // AI results in a row without a moving person, during motion
	intruder      *Intrusion
	gasEmergency  bool
	gasStart      time.Time // emergency start (or last GAS_EMERGENCY report)
	gasLow        int       // consecutive frames below the alarm level
	gasOK         int       // consecutive frames above it
	heatAlarm     bool      // temperature at or above TempAlarmAbove
	heatStart     time.Time
	heatHigh      int // consecutive frames at or above the alarm temperature
	heatOK        int // consecutive frames clearly below it
	banner        *Banner
	pinFails      int
	pinBlockUntil time.Time
}

type HomeConfig struct {
	UnlockMs       int
	ExitDelay      time.Duration
	GasAlarmBelow  int    // raw gas value below which gas is present (sketch: GAS_EMERGENCY_RAW = 100); 0 = trigger only
	RFIDAuthority  string // "pi": the hub's user list is the authority
	PINHash        [32]byte
	TempAlarmAbove float64 // °C at or above which the fire alarm goes off (the DHT11 reads up to 50); 0 = off
	Sim            bool    // the Arduino is simulated: the dashboard shows the simulator controls
}

type LinkStats struct {
	Frames    uint64 `json:"frames"`
	BadSig    uint64 `json:"bad_sig"`
	Replays   uint64 `json:"replays"`
	Malformed uint64 `json:"malformed"`
	Gaps      uint64 `json:"gaps"`
	Reboots   uint64 `json:"reboots"`
}

type Pending struct {
	Cmd    string    `json:"cmd"`
	Source string    `json:"source"`
	User   string    `json:"user,omitempty"`
	At     time.Time `json:"at"`
	Sent   bool      `json:"sent"`

	command Command   // what was sent, for one retry
	sentAt  time.Time // last time it was written
	retried bool
}

// RetryAfter: an UNLOCK/LOCK the Arduino has not confirmed by then is sent
// once more (with a fresh n and signature). The sketch reports every executed
// command at once, so silence means the line was lost or rejected (e.g. bytes
// dropped while the MEGA was busy reading the DHT11).
const RetryAfter = 600 * time.Millisecond

func unlockTrigger(t string) bool {
	return t == TriggerDashboard || t == TriggerRFID
}

func newPending(c Command, source, user string, now time.Time) *Pending {
	return &Pending{Cmd: c.Cmd, Source: source, User: user, At: now, Sent: true, command: c, sentAt: now}
}

type Scan struct {
	Tag     string    `json:"tag"`
	Name    string    `json:"name,omitempty"`
	Granted bool      `json:"granted"`
	At      time.Time `json:"at"`
}

type Enroll struct {
	Name  string    `json:"name"`
	Until time.Time `json:"until"`
}

type Intrusion struct {
	At       time.Time `json:"at"`
	Reason   string    `json:"reason"`
	Snapshot string    `json:"snapshot,omitempty"`
	person   bool      // the camera AI's picture of the person is attached
}

type Banner struct {
	Level    string    `json:"level"`
	Kind     string    `json:"kind"`
	Msg      string    `json:"msg"`
	At       time.Time `json:"at"`
	Snapshot string    `json:"snapshot,omitempty"`
}

func NewHome(cfg HomeConfig, v Verifier, users *UserStore, ev *EventLog, appl *Appliances, cam *Camera, send func(Command) error, notify func()) *Home {
	return &Home{
		cfg: cfg, verify: v, users: users, events: ev, appl: appl, cam: cam, send: send, notify: notify,
		mode: "HOME", lastTag: "NONE",
		rateLimit: map[string]time.Time{}, tagSeenAt: map[string]time.Time{},
	}
}

// LastSeq is the seq of the last valid telemetry frame. The link puts it in
// every command ("n") so the Arduino can reject stale or replayed commands.
func (h *Home) LastSeq() uint32 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastSeq
}

func HashPIN(pin string) [32]byte { return sha256.Sum256([]byte("smarthome-pin:" + pin)) }

// ---------------------------------------------------------------- link input

// OnConnect is called by the Link when the serial port opens or closes.
func (h *Home) OnConnect(connected bool, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	defer h.notify()
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if connected == h.connected && msg == h.connErr {
		return
	}
	h.connected, h.connErr = connected, msg
	if connected {
		// Opening the port resets the Arduino, so a fresh sequence is expected.
		h.haveSeq = false
		h.events.Add(LevelInfo, "link", "Serial link to Arduino opened", nil)
	} else {
		h.online = false
		h.events.Add(LevelWarn, "link", "Serial link to Arduino unavailable: "+msg, nil)
	}
}

// HandleLine processes one line received from the Arduino.
func (h *Home) HandleLine(raw []byte) { h.handle(raw, "serial") }

func (h *Home) handle(raw []byte, origin string) string {
	t, payload, err := ParseFrame(raw)
	now := time.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	defer h.notify()

	switch {
	case errors.Is(err, errNotFrame):
		if s := strings.TrimSpace(string(raw)); s != "" {
			h.lastBoot = s
			log.Printf("arduino: %s", s)
		}
		return "ignored"
	case err != nil:
		h.stats.Malformed++
		return "rejected: " + err.Error()
	}

	if !h.verify.Verify(payload, t.Sig) {
		h.stats.BadSig++
		h.limited("badsig", 10*time.Second, LevelAlert, "security",
			fmt.Sprintf("Rejected telemetry with an invalid signature (seq %d) — possible spoofing", t.Seq),
			map[string]any{"seq": t.Seq, "origin": origin})
		return "rejected: invalid signature"
	}
	if h.haveSeq && t.Seq <= h.lastSeq {
		// A real reboot restarts at seq 1 after a silent gap (bootloader).
		// A replayed frame arrives in the middle of a live stream.
		if !(t.Seq <= 3 && now.Sub(h.teleAt) > 800*time.Millisecond) {
			h.stats.Replays++
			h.limited("replay", 10*time.Second, LevelAlert, "security",
				fmt.Sprintf("Rejected replayed telemetry (seq %d, last %d)", t.Seq, h.lastSeq),
				map[string]any{"seq": t.Seq, "last": h.lastSeq, "origin": origin})
			return "rejected: replay (old sequence number)"
		}
		h.stats.Reboots++
		h.events.Add(LevelWarn, "link", "Arduino restarted (sequence counter reset)", nil)
	} else if h.haveSeq && t.Seq > h.lastSeq+1 {
		h.stats.Gaps += uint64(t.Seq - h.lastSeq - 1)
	}

	h.haveSeq, h.lastSeq = true, t.Seq
	h.stats.Frames++
	prev, had := h.tele, h.haveTele
	h.tele, h.teleAt, h.haveTele = t, now, true
	h.lastRaw = append(h.lastRaw[:0], bytes.TrimSpace(raw)...)
	if !h.online {
		h.online = true
		h.events.Add(LevelInfo, "link", "Arduino telemetry online (signature + sequence verified)", nil)
	}
	h.process(prev, had, t, now)
	return "accepted"
}

func (h *Home) process(prev Telemetry, had bool, t Telemetry, now time.Time) {
	h.appl.SetTemperature(t.Temp)

	triggerEdge := had && t.Trigger != prev.Trigger

	// RFID: the sketch keeps the last tag in "rfid" and announces each read
	// with trigger RFID_DETECTED / RFID_BLOCKED. A scan is a new tag value or
	// a fresh RFID trigger.
	rfidTrigger := t.Trigger == TriggerRFIDDetected || t.Trigger == TriggerRFIDBlocked
	if t.RFID != "NONE" && (t.RFID != h.lastTag || (triggerEdge && rfidTrigger)) {
		h.onScan(t.RFID, now)
	}
	h.lastTag = t.RFID

	if triggerEdge {
		switch t.Trigger {
		case TriggerLockdownReject:
			h.events.Add(LevelWarn, "door", "Arduino refused to unlock: lockdown is active", map[string]any{"seq": t.Seq})
			if h.pending != nil && h.pending.Cmd == "UNLOCK" {
				h.pending = nil // a definite answer: do not retry
			}
		case TriggerRFIDReadFailed:
			h.events.Add(LevelInfo, "access", "RFID read failed — tap the tag again", nil)
		case TriggerCmdRejected:
			h.events.Add(LevelWarn, "link", "Arduino rejected a command line (damaged, unsigned or stale) — it was not executed", map[string]any{"seq": t.Seq})
		}
	}

	// LOCK on a door that is already locked changes nothing in the relay:
	// a locked relay is the confirmation.
	if p := h.pending; p != nil && p.Cmd == "LOCK" && t.Relay == 0 {
		h.pending = nil
	}
	// A new unlock while the door is already open shows up as a new unlock
	// trigger; other triggers (rejections, RFID, gas reports) are not relay events.
	if !had || prev.Relay != t.Relay || (t.Relay == 1 && prev.Trigger != t.Trigger && unlockTrigger(t.Trigger)) {
		h.onRelay(had, t, now)
	}
	if had && prev.Lockdown != t.Lockdown {
		state := "RELEASED"
		if t.Lockdown == 1 {
			state = "ENGAGED"
		}
		h.events.Add(LevelInfo, "security", "Lockdown "+state+" (confirmed by Arduino)", map[string]any{"seq": t.Seq})
	}

	h.checkGas(t, triggerEdge && t.Trigger == TriggerGasEmergency, now)
	h.checkHeat(t, now)

	if t.PIR == 1 {
		h.pirAt = now
		if h.mode == "AWAY" && h.armed {
			h.ai.Poke() // look for a person now
		}
	}
	h.evaluateIntrusion(now)
}

// checkGas: the sketch's gas sensor reads ~1017 in clean air and drops below
// GAS_EMERGENCY_RAW (100) when gas is present. The sketch then reports
// trigger GAS_EMERGENCY and the hub declares the emergency. The door is never
// opened for it: a gas sensor anyone can blow gas at from outside must not
// be a way into the house.
func (h *Home) checkGas(t Telemetry, reported bool, now time.Time) {
	if h.cfg.GasAlarmBelow > 0 && t.Gas < h.cfg.GasAlarmBelow {
		h.gasLow, h.gasOK = h.gasLow+1, 0
	} else {
		h.gasLow, h.gasOK = 0, h.gasOK+1
	}
	if !h.gasEmergency {
		if reported || h.gasLow >= 3 {
			h.startGas(t, now)
		}
		return
	}
	if reported {
		h.gasStart = now
	}
	calm, minDur := h.gasOK >= 20, 15*time.Second // ~5 s of clean readings
	if h.cfg.GasAlarmBelow == 0 {
		calm, minDur = true, time.Minute
	}
	if calm && now.Sub(h.gasStart) > minDur {
		h.gasEmergency = false
		h.appl.GasEmergency(false)
		h.events.Add(LevelInfo, "gas", "Gas level back to normal — heating unblocked", map[string]any{"gas": t.Gas})
	}
}

func (h *Home) startGas(t Telemetry, now time.Time) {
	h.gasEmergency, h.gasStart = true, now
	h.appl.GasEmergency(true)
	e := h.events.Add(LevelAlert, "gas", fmt.Sprintf("Gas emergency (sensor %d) — heating cut, ventilation at maximum; the door is not opened automatically", t.Gas), map[string]any{"gas": t.Gas})
	h.banner = &Banner{Level: LevelAlert, Kind: "gas", Msg: "Gas leak detected — leave the house", At: e.Time}
}

// checkHeat is the fire alarm: the temperature at or above TempAlarmAbove on
// 3 readings in a row raises it, armed or not. Like the gas alarm it cuts
// the heating and leaves the door alone.
func (h *Home) checkHeat(t Telemetry, now time.Time) {
	limit := h.cfg.TempAlarmAbove
	if limit <= 0 || t.Temp == nil {
		return
	}
	switch {
	case *t.Temp >= limit:
		h.heatHigh, h.heatOK = h.heatHigh+1, 0
	case *t.Temp < limit-2: // 2 °C of margin, so readings around the limit do not flicker
		h.heatHigh, h.heatOK = 0, h.heatOK+1
	default:
		h.heatHigh, h.heatOK = 0, 0
	}
	if !h.heatAlarm && h.heatHigh >= 3 {
		h.heatAlarm, h.heatStart = true, now
		h.appl.HeatAlarm(true)
		e := h.events.Add(LevelAlert, "fire", fmt.Sprintf("High temperature %.1f°C (alarm at %.0f°C) — possible fire, heating cut", *t.Temp, limit), map[string]any{"t": *t.Temp})
		h.banner = &Banner{Level: LevelAlert, Kind: "heat", Msg: fmt.Sprintf("Temperature %.1f°C — possible fire", *t.Temp), At: e.Time}
	}
	if h.heatAlarm && h.heatOK >= 20 && now.Sub(h.heatStart) > 15*time.Second { // ~5 s of normal readings
		h.heatAlarm = false
		h.appl.HeatAlarm(false)
		h.events.Add(LevelInfo, "fire", fmt.Sprintf("Temperature back to normal (%.1f°C) — heating unblocked", *t.Temp), map[string]any{"t": *t.Temp})
	}
}

func (h *Home) onRelay(had bool, t Telemetry, now time.Time) {
	if t.Relay == 0 {
		if had {
			h.events.Add(LevelInfo, "door", "Door locked (relay 0) — "+t.Trigger, map[string]any{"relay": 0, "trigger": t.Trigger, "seq": t.Seq})
		}
		if h.pending != nil && h.pending.Cmd == "LOCK" {
			h.pending = nil
		}
		return
	}

	data := map[string]any{"relay": 1, "trigger": t.Trigger, "seq": t.Seq}
	who, source := "", t.Trigger
	if p := h.pending; p != nil && p.Cmd == "UNLOCK" && now.Sub(p.At) < 6*time.Second {
		who, source = p.User, p.Source
		data["requested_by"] = p.Source
		data["latency_ms"] = now.Sub(p.At).Milliseconds()
		h.pending = nil
	}
	if s := h.lastScan; t.Trigger == TriggerRFID && who == "" && s != nil && now.Sub(s.At) < 6*time.Second {
		who = s.Name
		if who == "" {
			who = "unregistered tag " + maskTag(s.Tag)
		}
	}
	if who != "" {
		data["user"] = who
	}
	// Source = who asked (hub's record); the Arduino's own trigger is shown
	// when it differs (the current sketch reports DASHBOARD_UI for every UNLOCK).
	msg := "Door unlocked (relay 1) — " + source
	if who != "" {
		msg += " · " + who
	}
	if source != t.Trigger {
		msg += " (Arduino trigger " + t.Trigger + ")"
	}
	h.events.Add(LevelInfo, "door", msg, data)

	// Guardian: the hub's user list is the authority for RFID access.
	if t.Trigger == TriggerRFID && h.cfg.RFIDAuthority == "pi" {
		s := h.lastScan
		if s == nil || !s.Granted || now.Sub(s.At) > 6*time.Second {
			h.sendLocked(CmdLock())
			h.alert("security", "Arduino unlocked for a tag that is not authorised on the hub — door re-locked", "")
			return
		}
	}
	if h.lockdownActive() {
		h.sendLocked(CmdLock())
		h.alert("security", "Door unlocked during lockdown — re-locked", "")
	}
}

func (h *Home) onScan(tag string, now time.Time) {
	if last, ok := h.tagSeenAt[tag]; ok && now.Sub(last) < 2*time.Second {
		h.tagSeenAt[tag] = now
		return
	}
	h.tagSeenAt[tag] = now

	if e := h.enroll; e != nil && now.Before(e.Until) {
		h.enroll = nil
		u, err := h.users.Add(e.Name, tag)
		if err != nil {
			h.events.Add(LevelWarn, "user", "Could not register tag: "+err.Error(), nil)
			return
		}
		h.lastScan = &Scan{Tag: tag, Name: u.Name, Granted: true, At: now}
		h.events.Add(LevelInfo, "user", fmt.Sprintf("Registered RFID tag %s for %s", maskTag(tag), u.Name), map[string]any{"user": u.Name})
		h.rearmRFID()
		return
	}

	u, known := h.users.ByTag(tag)
	scan := &Scan{Tag: tag, Name: u.Name, At: now}
	h.lastScan = scan
	data := map[string]any{"tag": maskTag(tag)}
	switch {
	case known && u.Enabled && !h.lockdownActive():
		scan.Granted = true
		h.users.Touch(u.ID)
		h.events.Add(LevelInfo, "access", "Access granted: "+u.Name, data)
		if h.mode == "AWAY" {
			h.setMode("HOME", u.Name+" (RFID)")
		}
		// The sketch leaves the relay to the Pi: the hub opens the door.
		if h.tele.Relay == 0 {
			c := CmdUnlock(h.cfg.UnlockMs, TriggerRFID)
			h.pending = newPending(c, TriggerRFID, u.Name, now)
			h.sendLocked(c)
		}
	case known && u.Enabled:
		h.alert("access", "Access denied for "+u.Name+": system is in lockdown", "")
		h.rearmRFID()
	case known:
		h.events.Add(LevelWarn, "access", "Access denied: tag of "+u.Name+" is disabled", data)
		h.rearmRFID()
	default:
		h.rearmRFID()
		snap := h.cam.Snapshot("unknown-tag")
		h.events.AddEvent(Event{Level: LevelWarn, Kind: "access", Msg: "Unknown RFID tag " + maskTag(tag) + " — access denied", Data: data, Snapshot: snap})
		h.denials = append(h.denials, now)
		recent := h.denials[:0]
		for _, d := range h.denials {
			if now.Sub(d) < time.Minute {
				recent = append(recent, d)
			}
		}
		h.denials = recent
		if len(recent) >= 3 {
			h.denials = nil
			h.engageLockdown("3 unknown RFID tags within one minute", snap)
		}
	}
}

// rearmRFID: the sketch keeps the last tag and trigger RFID_DETECTED until
// something else happens, so a second tap of the same tag would look exactly
// like the first. LOCK while the relay is already locked changes nothing
// physically but resets the trigger, so the next tap is seen.
func (h *Home) rearmRFID() {
	if h.haveTele && h.tele.Relay == 0 {
		h.sendLocked(CmdLock())
	}
}

// evaluateIntrusion: while armed, PIR motion or a person the camera AI sees
// moving is an intruder. Motion only the camera saw is logged, not alarmed:
// without a person it is a curtain, the sun or a pet.
func (h *Home) evaluateIntrusion(now time.Time) {
	if h.mode != "AWAY" || !h.armed {
		return
	}
	const window = 4 * time.Second
	// Motion counts once the house is armed: the PIR still seeing the owner
	// leave during the exit delay is not an intruder.
	pir := now.Sub(h.pirAt) < window && !h.pirAt.Before(h.armAt)
	person := now.Sub(h.personAt) < window
	if (pir || person) && (h.intruder == nil || now.Sub(h.intruder.At) > time.Minute) {
		reason := "PIR motion"
		switch {
		case pir && person:
			reason = "PIR motion + person seen by the camera AI"
		case person:
			reason = "person seen moving by the camera AI"
		}
		var snap string
		if person {
			snap = h.cam.SnapshotBoxes("intruder", h.personFrame, h.personBoxes)
		} else {
			snap = h.cam.Snapshot("intruder")
		}
		h.intruder = &Intrusion{At: now, Reason: reason, Snapshot: snap, person: person}
		h.alert("security", "Intruder detected ("+reason+")", snap)
		h.appl.AllLights(true)
		h.engageLockdown("intruder detected", snap)
		return
	}
	if pir || person || now.Sub(h.camAt) >= window || now.Sub(h.motionWarnAt) < 30*time.Second {
		return
	}
	switch { // camera motion alone
	case !h.ai.OK():
		h.motionWarnAt = now
		h.events.AddEvent(Event{Level: LevelWarn, Kind: "security",
			Msg:      "Camera motion while armed, PIR quiet — check the snapshot",
			Snapshot: h.cam.Snapshot("motion")})
	case h.aiEmpty >= 3:
		h.motionWarnAt = now
		h.events.AddEvent(Event{Level: LevelWarn, Kind: "security",
			Msg:      "Camera motion while armed, but the AI sees no person — not treated as an intruder",
			Snapshot: h.cam.Snapshot("no-person")})
	}
}

// OnCameraMotion is called by the camera goroutine.
func (h *Home) OnCameraMotion(score float64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	h.camAt, h.camScore = now, score
	if h.mode == "AWAY" && h.armed {
		h.ai.Poke()
	}
	h.evaluateIntrusion(now)
	h.notify()
}

// SetPersonWatch connects AI person detection (call before starting it).
func (h *Home) SetPersonWatch(p *PersonWatch) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ai = p
}

// WatchForPeople tells the AI to keep looking: the house is armed or arming.
// It starts with the exit delay so it has a fresh answer the moment the
// house arms; what it sees before then is ignored (OnPersons).
func (h *Home) WatchForPeople() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.mode == "AWAY"
}

// OnPersons is called by the AI person detection with each result.
func (h *Home) OnPersons(r PersonResult) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	if h.mode == "AWAY" && h.armed {
		moving := false
		for _, b := range r.Boxes {
			moving = moving || b.Moving
		}
		switch {
		case moving:
			h.personAt, h.personFrame, h.personBoxes, h.aiEmpty = r.At, r.Frame, r.Boxes, 0
			if i := h.intruder; i != nil && !i.person && now.Sub(i.At) < time.Minute {
				// The PIR raised the alarm; now the camera shows who it is.
				i.person, i.Reason = true, i.Reason+" + person seen by the camera AI"
				i.Snapshot = h.cam.SnapshotBoxes("intruder", r.Frame, r.Boxes)
				h.events.AddEvent(Event{Level: LevelAlert, Kind: "security", Msg: "Intruder on camera: the AI sees a person", Snapshot: i.Snapshot})
			}
		case now.Sub(h.camAt) < 4*time.Second:
			h.aiEmpty++
		default:
			h.aiEmpty = 0
		}
	}
	h.evaluateIntrusion(now)
	h.notify()
}

// Tick runs time-based checks; call it a few times per second.
func (h *Home) Tick(now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	changed := false

	if h.online && now.Sub(h.teleAt) > 2*time.Second {
		h.online, changed = false, true
		level := LevelWarn
		if h.armed {
			level = LevelAlert
		}
		h.events.Add(level, "link", "Arduino telemetry lost (no valid frame for 2 s)", nil)
	}
	if p := h.pending; p != nil && p.Sent && !p.retried && h.online && now.Sub(p.sentAt) > RetryAfter {
		p.retried, p.sentAt = true, now
		h.sendLocked(p.command)
		h.events.Add(LevelInfo, "door", p.Cmd+" not confirmed yet — sent again", map[string]any{"source": p.Source})
		changed = true
	}
	if p := h.pending; p != nil && now.Sub(p.At) > 3*time.Second {
		h.pending, changed = nil, true
		if p.Sent {
			h.events.Add(LevelWarn, "door", p.Cmd+" command was not confirmed by the Arduino — physical state unchanged", map[string]any{"source": p.Source})
		}
	}
	if h.lockdownSync && h.online {
		if (h.tele.Lockdown == 1) == h.wantLockdown {
			h.lockdownSync = false
		} else if now.Sub(h.lockdownSent) > 2*time.Second {
			if h.lockdownTries < 5 {
				h.lockdownTries++
				h.lockdownSent = now
				h.sendLocked(CmdLockdown(h.wantLockdown))
			} else {
				h.lockdownSync = false
				h.events.Add(LevelAlert, "security", "Arduino did not confirm the lockdown command after 5 attempts", nil)
			}
		}
	}
	if h.mode == "AWAY" && !h.armed && !now.Before(h.armAt) {
		h.armed, changed = true, true
		h.events.Add(LevelInfo, "security", "System armed — intruder detection active", nil)
	}
	if h.mode == "AWAY" {
		changed = true // countdown on screen
	}
	h.evaluateIntrusion(now)
	if changed {
		h.notify()
	}
}

// ---------------------------------------------------------------- helpers

func (h *Home) sendLocked(c Command) {
	if err := h.send(c); err != nil {
		h.limited("send-"+c.Cmd, 5*time.Second, LevelWarn, "link", "Could not send "+c.Cmd+" to Arduino: "+err.Error(), nil)
		return
	}
	log.Printf("-> arduino %s", bytes.TrimSpace(c.Encode()))
}

func (h *Home) limited(key string, every time.Duration, level, kind, msg string, data map[string]any) {
	now := time.Now()
	if now.Sub(h.rateLimit[key]) < every {
		return
	}
	h.rateLimit[key] = now
	h.events.Add(level, kind, msg, data)
}

func (h *Home) alert(kind, msg, snap string) {
	e := h.events.AddEvent(Event{Level: LevelAlert, Kind: kind, Msg: msg, Snapshot: snap})
	h.banner = &Banner{Level: LevelAlert, Kind: kind, Msg: msg, At: e.Time, Snapshot: snap}
}

func (h *Home) lockdownActive() bool {
	return h.wantLockdown || (h.haveTele && h.tele.Lockdown == 1)
}

func (h *Home) engageLockdown(reason, snap string) {
	if !h.wantLockdown {
		h.events.AddEvent(Event{Level: LevelAlert, Kind: "security", Msg: "Lockdown requested: " + reason, Snapshot: snap})
	}
	h.wantLockdown, h.lockdownSync, h.lockdownTries, h.lockdownSent = true, true, 0, time.Now()
	h.sendLocked(CmdLockdown(true))
	if h.haveTele && h.tele.Relay == 1 {
		h.sendLocked(CmdLock())
	}
}

func (h *Home) setMode(mode, by string) {
	if mode == h.mode {
		return
	}
	h.mode = mode
	// What the AI saw belongs to one armed period only.
	h.personAt, h.personFrame, h.personBoxes, h.aiEmpty = time.Time{}, nil, nil, 0
	if mode == "AWAY" {
		h.armed, h.armAt = false, time.Now().Add(h.cfg.ExitDelay)
		h.appl.AllLights(false)
		h.events.Add(LevelInfo, "security", fmt.Sprintf("Away mode set by %s — arming in %s", by, h.cfg.ExitDelay), nil)
	} else {
		h.armed = false
		h.events.Add(LevelInfo, "security", "System disarmed by "+by, nil)
	}
}

var (
	errPIN       = errors.New("wrong PIN")
	errPINLocked = errors.New("too many wrong PINs — try again in a minute")
)

func (h *Home) checkPINLocked(pin string) error {
	now := time.Now()
	if now.Before(h.pinBlockUntil) {
		return errPINLocked
	}
	want := h.cfg.PINHash
	got := HashPIN(pin)
	if subtle.ConstantTimeCompare(want[:], got[:]) == 1 {
		h.pinFails = 0
		return nil
	}
	h.pinFails++
	if h.pinFails >= 5 {
		h.pinFails = 0
		h.pinBlockUntil = now.Add(time.Minute)
		h.alert("security", "5 wrong PIN attempts on the dashboard — PIN entry blocked for 1 minute", h.cam.Snapshot("pin"))
		return errPINLocked
	}
	return errPIN
}

// ---------------------------------------------------------------- actions (UI / API)

func (h *Home) do(fn func() error) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	defer h.notify()
	return fn()
}

func (h *Home) UnlockDoor(by string, ms int) error {
	return h.do(func() error {
		switch {
		case h.lockdownActive():
			return errors.New("Lockdown is active — release it first with the PIN")
		case !h.online:
			return errors.New("Arduino is offline — cannot unlock")
		case ms == 0:
			ms = h.cfg.UnlockMs
		case ms < 1000 || ms > 15000:
			return errors.New("ms must be 1000-15000")
		}
		c := CmdUnlock(ms, TriggerDashboard)
		if err := h.send(c); err != nil {
			return err
		}
		h.pending = newPending(c, TriggerDashboard, by, time.Now())
		h.events.Add(LevelInfo, "door", "Unlock requested from "+by+" — waiting for the Arduino to confirm", map[string]any{"ms": ms})
		return nil
	})
}

func (h *Home) LockDoor(by string) error {
	return h.do(func() error {
		if !h.online {
			return errors.New("Arduino is offline")
		}
		if err := h.send(CmdLock()); err != nil {
			return err
		}
		h.pending = newPending(CmdLock(), TriggerDashboard, by, time.Now())
		h.events.Add(LevelInfo, "door", "Lock requested from "+by, nil)
		return nil
	})
}

func (h *Home) Arm(by string) error {
	return h.do(func() error {
		h.setMode("AWAY", by)
		return nil
	})
}

func (h *Home) Disarm(pin, by string) error {
	return h.do(func() error {
		if err := h.checkPINLocked(pin); err != nil {
			return err
		}
		h.setMode("HOME", by)
		return nil
	})
}

// CloseKiosk closes the dashboard on the wall screen, after the admin PIN.
func (h *Home) CloseKiosk(pin, by string, close func() int) error {
	return h.do(func() error {
		if err := h.checkPINLocked(pin); err != nil {
			return err
		}
		if close() == 0 {
			return errors.New("The dashboard is not open on the Pi's screen")
		}
		h.events.Add(LevelInfo, "security", "Dashboard on the Pi's screen closed by "+by, nil)
		return nil
	})
}

func (h *Home) SetLockdown(on bool, pin, by string) error {
	return h.do(func() error {
		if on {
			h.engageLockdown("manual ("+by+")", "")
			return nil
		}
		if err := h.checkPINLocked(pin); err != nil {
			return err
		}
		h.wantLockdown, h.lockdownSync, h.lockdownTries, h.lockdownSent = false, true, 0, time.Now()
		h.intruder = nil
		h.sendLocked(CmdLockdown(false))
		h.events.Add(LevelInfo, "security", "Lockdown release requested by "+by, nil)
		return nil
	})
}

func (h *Home) Acknowledge(by string) {
	_ = h.do(func() error {
		if h.banner != nil {
			h.events.Add(LevelInfo, "security", "Alert acknowledged by "+by+": "+h.banner.Msg, nil)
			h.banner = nil
		}
		return nil
	})
}

func (h *Home) StartEnroll(name, pin string) error {
	return h.do(func() error {
		if err := h.checkPINLocked(pin); err != nil {
			return err
		}
		n, err := validName(name)
		if err != nil {
			return err
		}
		h.enroll = &Enroll{Name: n, Until: time.Now().Add(30 * time.Second)}
		h.events.Add(LevelInfo, "user", "Waiting 30 s for a new RFID tag for "+n, nil)
		return nil
	})
}

func (h *Home) CancelEnroll() {
	_ = h.do(func() error { h.enroll = nil; return nil })
}

func (h *Home) DeleteUser(id, pin string) error {
	return h.do(func() error {
		if err := h.checkPINLocked(pin); err != nil {
			return err
		}
		u, err := h.users.Delete(id)
		if err == nil {
			h.events.Add(LevelInfo, "user", "Removed user "+u.Name, nil)
		}
		return err
	})
}

func (h *Home) SetUserEnabled(id string, on bool, pin string) error {
	return h.do(func() error {
		if err := h.checkPINLocked(pin); err != nil {
			return err
		}
		u, err := h.users.SetEnabled(id, on)
		if err == nil {
			state := "disabled"
			if on {
				state = "enabled"
			}
			h.events.Add(LevelInfo, "user", "Tag of "+u.Name+" "+state, nil)
		}
		return err
	})
}

func (h *Home) SetAppliance(id string, p AppliancePatch, by string) error {
	return h.do(func() error {
		msg, err := h.appl.Apply(id, p)
		if err == nil {
			h.events.Add(LevelInfo, "appliance", msg+" ("+by+")", nil)
		}
		return err
	})
}

// SecurityTest feeds a forged frame into the same pipeline as the serial
// data to demonstrate anti-replay and anti-spoofing on the live system.
func (h *Home) SecurityTest(kind string) (string, error) {
	h.mu.Lock()
	last := append([]byte(nil), h.lastRaw...)
	t, seq, have := h.tele, h.lastSeq, h.haveTele
	h.mu.Unlock()
	if !have {
		return "", errors.New("no telemetry received yet")
	}
	var frame []byte
	switch kind {
	case "replay":
		frame = last // a perfect copy of a genuine, correctly signed frame
	case "spoof":
		// Attacker forges "door unlocked" with a fresh sequence number but
		// cannot produce a valid signature without the key.
		t.Seq, t.Relay, t.Trigger = seq+1, 1-t.Relay, TriggerDashboard
		k := make([]byte, 16)
		for i := 0; i < 256; i++ {
			_, _ = rand.Read(k)
			frame = EncodeFrame(t, hmacVerifier{key: k})
			if ft, body, err := ParseFrame(frame); err == nil && !h.verify.Verify(body, ft.Sig) {
				break
			}
		}
	default:
		return "", errors.New("kind must be replay or spoof")
	}
	verdict := h.handle(frame, "self-test")
	h.events.Add(LevelInfo, "security", fmt.Sprintf("Security self-test (%s): %s", kind, verdict), map[string]any{"frame": string(bytes.TrimSpace(frame))})
	return verdict, nil
}

// ---------------------------------------------------------------- state for the dashboard

type State struct {
	Now        time.Time    `json:"now"`
	Link       LinkView     `json:"link"`
	Sensors    *SensorView  `json:"sensors"`
	Door       DoorView     `json:"door"`
	Security   SecurityView `json:"security"`
	Appliances []Appliance  `json:"appliances"`
	PowerW     float64      `json:"power_w"`
	Users      []PublicUser `json:"users"`
	Enroll     *Enroll      `json:"enroll"`
	Banner     *Banner      `json:"banner"`
	Camera     CameraStatus `json:"camera"`
	AI         AIStatus     `json:"ai"`
	Sim        bool         `json:"sim"`
}

type LinkView struct {
	Connected bool      `json:"connected"`
	Error     string    `json:"error,omitempty"`
	Online    bool      `json:"online"`
	AgeMs     int64     `json:"age_ms"`
	Seq       uint32    `json:"seq"`
	SigMode   string    `json:"sig_mode"`
	Stats     LinkStats `json:"stats"`
	LastRaw   string    `json:"last_raw"`
	Boot      string    `json:"boot,omitempty"`
}

type SensorView struct {
	Temp      *float64 `json:"t"`
	Hum       *float64 `json:"h"`
	Gas       int      `json:"gas"`
	GasLevel  string   `json:"gas_level"`
	GasBelow  int      `json:"gas_alarm_below"`
	PIR       int      `json:"pir"`
	RFID      string   `json:"rfid"`
	TempLevel string   `json:"temp_level"`       // ok, alarm
	TempAbove float64  `json:"temp_alarm_above"` // 0 = no fire alarm
}

type DoorView struct {
	Known        bool     `json:"known"`
	Relay        int      `json:"relay"`
	Trigger      string   `json:"trigger"`
	Lockdown     int      `json:"lockdown"`
	WantLockdown bool     `json:"want_lockdown"`
	Pending      *Pending `json:"pending"`
	LastScan     *Scan    `json:"last_scan"`
}

type SecurityView struct {
	Mode         string     `json:"mode"`
	Armed        bool       `json:"armed"`
	ArmInS       int        `json:"arm_in_s"`
	Intruder     *Intrusion `json:"intruder"`
	PIRAgoMs     int64      `json:"pir_ago_ms"`
	CamAgoMs     int64      `json:"cam_ago_ms"`
	PersonAgoMs  int64      `json:"person_ago_ms"` // moving person seen by the AI while armed
	GasEmergency bool       `json:"gas_emergency"`
	HeatAlarm    bool       `json:"heat_alarm"`
}

func ago(now, t time.Time) int64 {
	if t.IsZero() {
		return -1
	}
	return now.Sub(t).Milliseconds()
}

func (h *Home) State() State {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	s := State{Now: now, Sim: h.cfg.Sim}
	s.Link = LinkView{
		Connected: h.connected, Error: h.connErr, Online: h.online, AgeMs: ago(now, h.teleAt),
		Seq: h.lastSeq, SigMode: h.verify.Name(), Stats: h.stats, LastRaw: string(h.lastRaw), Boot: h.lastBoot,
	}
	if h.haveTele {
		t := h.tele
		lvl := "ok"
		if h.gasEmergency {
			lvl = "emergency"
		}
		rfid := t.RFID
		if rfid != "NONE" {
			rfid = maskTag(rfid)
		}
		heat := "ok"
		if h.heatAlarm {
			heat = "alarm"
		}
		s.Sensors = &SensorView{Temp: t.Temp, Hum: t.Hum, Gas: t.Gas, GasLevel: lvl, GasBelow: h.cfg.GasAlarmBelow, PIR: t.PIR, RFID: rfid,
			TempLevel: heat, TempAbove: h.cfg.TempAlarmAbove}
		s.Door = DoorView{Known: true, Relay: t.Relay, Trigger: t.Trigger, Lockdown: t.Lockdown}
	}
	s.Door.WantLockdown = h.wantLockdown
	if h.pending != nil {
		p := *h.pending
		s.Door.Pending = &p
	}
	if h.lastScan != nil {
		sc := *h.lastScan
		sc.Tag = maskTag(sc.Tag)
		s.Door.LastScan = &sc
	}
	s.Security = SecurityView{Mode: h.mode, Armed: h.armed, Intruder: h.intruder,
		PIRAgoMs: ago(now, h.pirAt), CamAgoMs: ago(now, h.camAt), PersonAgoMs: ago(now, h.personAt), GasEmergency: h.gasEmergency, HeatAlarm: h.heatAlarm}
	if h.mode == "AWAY" && !h.armed {
		s.Security.ArmInS = int(time.Until(h.armAt).Seconds()) + 1
	}
	s.Appliances, s.PowerW = h.appl.Snapshot()
	s.Users = h.users.List()
	if h.enroll != nil && now.Before(h.enroll.Until) {
		e := *h.enroll
		s.Enroll = &e
	}
	s.Banner = h.banner
	s.Camera = h.cam.Status()
	s.AI = h.ai.Status()
	return s
}
