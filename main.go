// Command smarthome is the Raspberry Pi hub of the smart home: it talks to
// the Arduino MEGA over serial, makes all security decisions locally (no
// cloud), runs camera-based intruder detection and serves the touchscreen
// dashboard plus a token-protected API for the mobile app.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

func main() {
	var (
		addr       = flag.String("addr", "127.0.0.1:8080", "HTTP listen address (use 0.0.0.0:8080 to allow the mobile app on the LAN)")
		serialPort = flag.String("serial", "auto", `Arduino serial port, or "auto"`)
		baud       = flag.Int("baud", 115200, "serial baud rate")
		sim        = flag.Bool("sim", false, "simulate the Arduino (no hardware needed)")
		dataDir    = flag.String("data", "data", "directory for users, event log and snapshots")
		sigMode    = flag.String("sig", "fnv16", "telemetry signature check: fnv16 (sketch_dec9a.ino), hmac or none; secret in SMARTHOME_SIG_KEY")
		unlockMs   = flag.Int("unlock-ms", 5000, "how long UNLOCK keeps the door open")
		exitDelay  = flag.Duration("exit-delay", 15*time.Second, "time to leave after arming AWAY mode")
		gasBelow   = flag.Int("gas-alarm-below", 100, "raw gas reading below which gas is present (matches GAS_EMERGENCY_RAW in the sketch; 0 = only the GAS_EMERGENCY trigger)")
		tempAbove  = flag.Float64("temp-alarm-above", 40, "fire alarm: temperature in °C at or above which it goes off (the DHT11 reads up to 50 °C; 0 = off)")
		rfidAuth   = flag.String("rfid-authority", "pi", `"pi": the hub's user list decides and re-locks unknown tags; "arduino": trust the sketch`)
		camOn      = flag.Bool("camera", true, "enable the Pi camera (live view + motion detection)")
		camW       = flag.Int("cam-width", 640, "camera width")
		camH       = flag.Int("cam-height", 480, "camera height")
		camFPS     = flag.Int("cam-fps", 10, "camera frame rate")
		motion     = flag.Float64("motion-threshold", 0.03, "fraction of the image that must change to count as motion")
		personAI   = flag.String("person-model", "ai/yolox_nano.onnx", `YOLOX model for AI person detection (./setup-ai.sh downloads it; "" = off: PIR + camera motion only)`)
		personMin  = flag.Float64("person-threshold", 0.5, "AI confidence (0-1) needed to count a person")
		aiThreads  = flag.Int("ai-threads", 2, "CPU cores one AI detection may use (a Pi 4 has 4)")
	)
	flag.Parse()
	log.SetFlags(log.Ltime | log.Lmicroseconds)

	key := os.Getenv("SMARTHOME_SIG_KEY")
	if key == "" && *sigMode == "fnv16" {
		key = "CHANGE_ME_RC522_SECRET" // the default in secret.h.example
		log.Printf("WARNING: SMARTHOME_SIG_KEY not set, using the sketch's default secret")
	}
	verifier, err := NewVerifier(*sigMode, key)
	if err != nil {
		log.Fatalf("signature: %v", err)
	}
	pin := os.Getenv("SMARTHOME_PIN")
	if pin == "" {
		pin = "1234"
		log.Printf("WARNING: SMARTHOME_PIN not set, using the default PIN 1234")
	}

	snapDir := filepath.Join(*dataDir, "snapshots")
	if err := os.MkdirAll(snapDir, 0o700); err != nil {
		log.Fatal(err)
	}
	events, err := OpenEventLog(filepath.Join(*dataDir, "events.jsonl"))
	if err != nil {
		log.Fatal(err)
	}
	defer events.Close()
	users, err := OpenUserStore(filepath.Join(*dataDir, "users.json"))
	if err != nil {
		log.Fatal(err)
	}
	token, err := loadOrCreateToken(filepath.Join(*dataDir, "api_token"))
	if err != nil {
		log.Fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	hub := NewHub()
	events.Subscribe(func(e Event) { hub.Broadcast("event", e) })

	var cam *Camera
	if *camOn {
		cam = NewCamera(CameraConfig{Width: *camW, Height: *camH, FPS: *camFPS, Threshold: *motion}, snapDir)
	}

	// State pushes are coalesced: many changes per frame -> at most ~6 pushes/s.
	dirty := make(chan struct{}, 1)
	notify := func() {
		select {
		case dirty <- struct{}{}:
		default:
		}
	}

	var link *Link
	send := func(c Command) error { return link.Send(c) }
	home := NewHome(HomeConfig{
		UnlockMs: *unlockMs, ExitDelay: *exitDelay, GasAlarmBelow: *gasBelow,
		RFIDAuthority: *rfidAuth, PINHash: HashPIN(pin), TempAlarmAbove: *tempAbove, Sim: *sim,
	}, verifier, users, events, NewAppliances(), cam, send, notify)

	var simA *SimArduino
	var dial Dialer
	if *sim {
		simA = NewSimArduino(verifier)
		dial = simA.Dial(ctx)
		log.Printf("running with the SIMULATED Arduino")
	} else {
		dial = SerialDialer(*serialPort, *baud)
	}
	link = NewLink(dial, verifier, home.LastSeq, home.HandleLine, home.OnConnect)

	if cam != nil {
		cam.SetMotionHandler(home.OnCameraMotion)
		go cam.Run(ctx)
		if *personAI != "" {
			// The model loads in the background; until then (or without it)
			// the intruder rule is PIR + camera motion.
			ai := NewPersonWatch(cam, time.Second, func() (Detector, error) {
				return NewPersonDetector(*personAI, *aiThreads, *personMin, *camW, *camH)
			})
			ai.SetWanted(func() bool { return home.WatchForPeople() || cam.Viewers() > 0 })
			ai.SetHandler(home.OnPersons)
			home.SetPersonWatch(ai)
			go ai.Run(ctx)
		}
	}
	go link.Run(ctx)
	go func() {
		tick := time.NewTicker(200 * time.Millisecond)
		push := time.NewTicker(160 * time.Millisecond)
		defer tick.Stop()
		defer push.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-tick.C:
				home.Tick(now)
			case <-push.C:
				select {
				case <-dirty:
					hub.Broadcast("state", home.State())
				default:
				}
			}
		}
	}()

	srv := &Server{home: home, events: events, hub: hub, cam: cam, sim: simA, token: token, snapDir: snapDir}
	httpSrv := &http.Server{Addr: *addr, Handler: srv.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		httpSrv.Shutdown(sctx)
	}()

	events.Add(LevelInfo, "system", "Smart home hub started (signature mode "+verifier.Name()+")", nil)
	log.Printf("dashboard: http://%s  (remote clients need the token in %s)", *addr, filepath.Join(*dataDir, "api_token"))
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
