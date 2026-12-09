# Tineti minte sa dati git pull si git push!!!

**Nu folositi un folder src!!!**
Puneti fisierele in directorul root.
Folosim go 1.27.3. Instalam folosind https://mise.jdx.dev/.

# Typical Day-to-Day Loop

1. Write code and add external `import` statements in your `.go` files.
2. Run **`go mod tidy`** to fetch the packages.
3. Run **`go fmt ./... && go vet ./...`** to format code and catch static errors.
4. Run **`go test -race ./...`** to verify tests pass, then **`go build`** to produce your binary.

Use `go run` during active development to execute code immediately, and `go build` when you want a standalone executable binary. Run all commands from the root directory where your `go.mod` file lives.

---
# How to compile/run
### 1. Run Immediately During Development (`go run`)

`go run` compiles your code into a temporary directory, executes it, and deletes the temporary binary when the program exits.

* **If `main.go` is in the root folder:**
```bash
go run .

```


Use `.` instead of `main.go` so Go compiles every `.go` file in `package main` together rather than just a single file.
* **If `main.go` is inside a `cmd/` subfolder:**
```bash
go run ./cmd/api

```


* **Passing flags or arguments to your app:** Place them after the package path:
```bash
go run . --port=8080

```



---

### 2. Compile into an Executable Binary (`go build`)

`go build` compiles your code and all dependencies into a single native binary that runs without Go installed on the target machine.

1. **Compile the binary** into a `bin/` folder so executables do not clutter your root directory:
```bash
# Single-root layout
go build -o bin/app .

# Multi-binary cmd/ layout
go build -o bin/api ./cmd/api

```


*(On Windows, include the `.exe` extension: `go build -o bin\app.exe .`)*
2. **Execute the compiled binary:**
```bash
# macOS / Linux
./bin/app

---

# Smart home hub (Raspberry Pi)

Everything that runs on the Pi lives in this folder as one Go program (`package main`):
it talks to the Arduino MEGA over USB serial, makes every security decision locally (no cloud),
runs camera intruder detection, simulates the appliances and serves the touchscreen dashboard.

| File | What it does |
|---|---|
| `protocol.go` | Telemetry parsing, signature check (`xor8` / `hmac`), command encoding |
| `link.go` | Serial port (raw 115200 8N1), auto-reconnect |
| `home.go` | The brain: anti-replay, relay audit log, RFID access, lockdown, gas, intruder fusion, PIN |
| `camera.go` | `rpicam-vid` MJPEG → live view + motion detection + snapshots |
| `appliances.go` | Mock lights / AC / heating / ventilation, simulated against the real temperature |
| `users.go`, `events.go` | Residents + RFID tags (`data/users.json`), audit log (`data/events.jsonl`) |
| `server.go`, `web/` | Dashboard (800×480 touch UI, embedded in the binary) + JSON/SSE API |
| `sim.go` | Simulated Arduino, so the hub can be developed and demoed without the hardware |

## Run

```bash
go build -o bin/smarthome .
SMARTHOME_PIN=4321 SMARTHOME_SIG_KEY='<SHARED_SECRET from the sketch>' ./bin/smarthome   # real Arduino on /dev/ttyACM*
SMARTHOME_PIN=4321 ./bin/smarthome -sim         # no hardware: simulated Arduino
```

Open http://127.0.0.1:8080. On the touchscreen: `sudo apt install -y chromium`, then `./kiosk.sh`.
At boot: see `smarthome.service`. `./bin/smarthome -h` lists every option.

Note: `go test -race` does not work on this Pi's kernel (39-bit address space), use `go test ./...`.

## Demo script

1. **Users → Add user**: type a name, admin PIN, tap the tag on the reader. The tag is now that user's key.
2. Tap the tag: the sketch reports `RFID_DETECTED`, the hub checks the user list and sends `UNLOCK` → *Access granted: Ana*, then *Door UNLOCKED — RFID_GUARDIAN · Ana* once the Arduino reports `relay:1`.
3. **Unlock** button: the card shows *waiting for Arduino…*. It turns green only when the Arduino reports `relay:1, trigger:DASHBOARD_UI`.
4. Three unknown tags within a minute → automatic **LOCKDOWN** (RFID and dashboard unlock refused, PIN to release).
5. **Arm (Away)** → after the exit delay, PIR + camera motion → **INTRUDER**: snapshot, lockdown, all lights on.
6. Gas emergency (sketch trigger `GAS_EMERGENCY` or 3 readings below 100) → red screen, heating cut and blocked, ventilation at max, lockdown lifted, the hub unlocks the door (re-sent every 50 s) and refuses to lock it.
7. **Security → Test: replay attack / forged frame**: injects attacks into the live pipeline and shows them rejected.

In `-sim` mode the Security tab has buttons to scan demo tags, trigger PIR and a gas leak.

## Security design

* **Anti-spoofing**: `sig` is the sketch's `keyedSignature()` (16-bit, keyed with `SHARED_SECRET`) over the values joined with `|`; the hub recomputes it with `SMARTHOME_SIG_KEY` (`-sig fnv16`). `sig` must be the last field. Verified against frames captured from the real board.
* **Anti-replay**: `seq` must increase. A reset is accepted only as a real reboot (seq ≤ 3 after a silent gap ≥ 0.8 s) or when the port is reopened.
* **The dashboard never assumes**: buttons only send commands; the state shown is always what the Arduino reports. Unconfirmed commands are logged after 3 s.
* **Every relay activation is logged** with time, `trigger`, who asked for it (dashboard / RFID user) and latency.
* **RFID authority = the Pi**: the sketch only reports the tag; the hub decides with its user list and sends `UNLOCK` with `"src":"RFID_GUARDIAN"`. If the relay opens with trigger `RFID_GUARDIAN` without a granted scan (or during lockdown), the hub sends `LOCK` and raises an alert. A gas evacuation is never overridden.
* **PIN** (hashed with SHA-256, constant-time compare, 5 tries then a 1-minute block) for disarm, lockdown release and user management.
* **HTTP**: loopback (the kiosk) is trusted; other clients need `Authorization: Bearer <data/api_token>`. POSTs need the `X-Smarthome: 1` header (CSRF guard). Strict CSP, no third-party resources. Listens on 127.0.0.1 by default.

## API (for the mobile app)

Start with `-addr 0.0.0.0:8080` and send the token from `data/api_token`.

| Method | Path | Body |
|---|---|---|
| GET | `/api/state` | full live state |
| GET | `/api/stream` | Server-Sent Events: `state` and `event` |
| GET | `/api/alerts?since=<id>` | alerts only (poll for push notifications) |
| GET | `/api/events?since=&limit=&kind=` | audit log |
| POST | `/api/door/unlock` / `/api/door/lock` | `{"ms":5000}` optional |
| POST | `/api/security/arm` / `/api/security/disarm` | disarm: `{"pin":"…"}` |
| POST | `/api/security/lockdown` | `{"on":true}` or `{"on":false,"pin":"…"}` |
| POST | `/api/appliances/{id}` | `{"on":true,"level":60,"target":22.5,"mode":"cool"}` |
| GET | `/api/camera.mjpg`, `/api/camera.jpg`, `/api/snapshots/{name}` | camera |

## Notes for the Arduino team (sketch_dec9a.ino)

The hub matches the sketch as it is. Three small changes would make it complete:

1. **Read commands from USB too.** `readCommands()` only reads `Serial1` (D18/D19), but the Pi is connected over USB
   (`Serial`), so `UNLOCK` / `LOCK` / `LOCKDOWN` from the Pi are ignored today. Replace `readCommands()` with:

   ```cpp
   char usbLine[128];
   byte usbLength = 0;

   void readPort(Stream& port, char* buf, byte& len) {
     while (port.available()) {
       char c = (char)port.read();
       if (c == '\n') {
         buf[len] = '\0';
         if (len > 0) handleCommand(buf);
         len = 0;
       } else if (c != '\r' && len < 127) {
         buf[len++] = c;
       } else if (len >= 127) {
         len = 0;
       }
     }
   }

   void readCommands() {
     readPort(Serial1, commandLine, commandLength);
     readPort(Serial, usbLine, usbLength);
   }
   ```

2. **Report who asked for the unlock.** The Pi sends `{"cmd":"UNLOCK","ms":5000,"src":"RFID_GUARDIAN"}` (or `GAS_EMERGENCY`,
   `DASHBOARD_UI`). The sketch ignores `src` and always reports `DASHBOARD_UI`. The hub logs the real source anyway, but
   for the relay to report it itself, in `handleCommand()` use:

   ```cpp
   const char* src = "DASHBOARD_UI";
   if (strstr(line, "\"src\":\"RFID_GUARDIAN\"")) src = "RFID_GUARDIAN";
   if (strstr(line, "\"src\":\"GAS_EMERGENCY\"")) src = "GAS_EMERGENCY";
   unlockFor(milliseconds, src);
   ```

3. **Clear the tag after reporting it.** `latestRfid` keeps the last tag forever, so the same unknown tag tapped twice
   in a row is indistinguishable from one tap (the counter for "3 unknown tags → lockdown" misses it). In `checkRfid()`,
   right after `sendTelemetry();` add `latestRfid = "NONE";`.

**Secret:** `SHARED_SECRET` is still `CHANGE_ME_RC522_SECRET` and it is committed to the repo. Change it before the demo,
flash the sketch, and start the hub with the same value in `SMARTHOME_SIG_KEY` (don't commit the real one).

**Strength:** the 16-bit `keyedSignature()` is good for showing the idea, not for real security: its internal state is
only 16 bits, so someone who records one frame can find it and sign anything. For a real product use a MAC such as
HMAC-SHA256 (Arduino library "Crypto" by rweather). The hub already supports `-sig hmac` (first 2 bytes of
HMAC-SHA256 over the same `|`-joined body).
