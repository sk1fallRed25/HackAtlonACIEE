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
runs camera intruder detection with on-device AI person detection, simulates the appliances and serves the touchscreen dashboard.

| File | What it does |
|---|---|
| `protocol.go` | Telemetry parsing, signature check (`fnv16` / `hmac`), signed command encoding |
| `link.go` | Serial port (raw 115200 8N1), auto-reconnect, commands queued ≥ 100 ms apart |
| `home.go` | The brain: anti-replay, relay audit log, RFID access, lockdown, gas and fire alarms, intruder detection, PIN |
| `camera.go` | `rpicam-vid` MJPEG → live view + motion detection + snapshots |
| `person.go`, `person_model.go` | AI person detection on the camera (YOLOX-nano): when it runs, pre/post-processing |
| `nn.go`, `onnx.go` | A small pure-Go neural network runner and ONNX model reader (no external library) |
| `appliances.go` | Mock lights / AC / heating / ventilation, simulated against the real temperature |
| `users.go`, `events.go` | Residents + RFID tags (`data/users.json`), audit log (`data/events.jsonl`) |
| `server.go` | JSON/SSE API, serves the dashboard |
| `ui/` → `web/` | Dashboard source (React + TypeScript), built into `web/`, which is embedded in the binary |
| `sim.go` | Simulated Arduino, so the hub can be developed and demoed without the hardware |

## Run

```bash
go build -o bin/smarthome .
SMARTHOME_PIN=4321 SMARTHOME_SIG_KEY='<SHARED_SECRET from secret.h>' ./bin/smarthome   # real Arduino on /dev/ttyACM*
SMARTHOME_PIN=4321 ./bin/smarthome -sim         # no hardware: simulated Arduino
```

Open http://127.0.0.1:8080. `./bin/smarthome -h` lists every option.

## Run at boot (Pi)

```bash
go build -o bin/smarthome . && mkdir -p data
./setup-ai.sh                                                       # AI person detection model (3.6 MB)
sudo install -m 600 smarthome.env.example /etc/smarthome.env      # then: sudo nano /etc/smarthome.env
sudo cp smarthome.service smarthome-time.service /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now smarthome-time smarthome
sudo apt install -y chromium
mkdir -p ~/.config/autostart && cp smarthome-kiosk.desktop ~/.config/autostart/
```

* `/etc/smarthome.env` holds the PIN, the shared secret and the listen address (root only, never in git).
  Set `SMARTHOME_ADDR=0.0.0.0:8080` when the mobile app needs access.
* `smarthome-time.service` runs `settime.sh`: on networks that block NTP it sets the clock from the `Date`
  header of an HTTPS server, so the audit log has the right times. Check with `date`.
* The kiosk (`kiosk.sh`) opens the dashboard full screen at login, once the hub answers. Close it with the power
  button at the top right (asks for the admin PIN, so nobody at the screen reaches the desktop) or Alt+F4;
  open it again with `./kiosk.sh`.
* After `git pull`: `go build -o bin/smarthome . && sudo systemctl restart smarthome`. Logs: `journalctl -u smarthome -f`.
  The kiosk reloads itself when the new hub serves other dashboard files: no F5 needed.

Note: `go test -race` does not work on this Pi's kernel (39-bit address space), use `go test ./...`.

## Dashboard (`ui/`)

The touch dashboard is a React + TypeScript app (Vite, Tailwind CSS 4, shadcn/ui), drawn with the
*Glassy Dashboard* component from [21st.dev](https://21st.dev) (`ui/src/components/ui/glassy-dashboard.*`):
frosted glass over a photo, light and dark themes, a dock with the six views (Home, Security, Devices,
Camera, Users, Log). On the 800×480 kiosk the layout tightens and the dock sits on the left; a phone
gets the dock at the bottom. The Pi's GPU cannot redo a live blur on every frame, so on the kiosk the
frost is painted into the photo once (`ui/public/background-kiosk-*.jpg`) and views open without animation. An address can open a view directly: `http://127.0.0.1:8080/#camera`.

The touchscreen reaches Chromium as a mouse (labwc maps touch with `mouseEmulation="yes"`), so a finger
drag would select text instead of scrolling. The dashboard turns text selection off, scrolls on a drag
itself (`ui/src/lib/drag-scroll.ts`, with a short glide after a flick) and hides the scrollbars.

The build in `web/` is committed, so `go build` needs no Node. After changing `ui/`:

```bash
cd ui && npm ci && npm run build && cd .. && go build -o bin/smarthome .
```

`npm run dev` (in `ui/`) serves it with hot reload on http://127.0.0.1:5173 and passes `/api` to the hub
on 127.0.0.1:8080 (`HUB=http://<pi>:8080 npm run dev` for another one). Node comes from `mise.toml`.

Everything is served by the hub, nothing from the internet (fonts and the photo included), and the page
works under the hub's strict Content-Security-Policy: no inline styles or scripts, no `data:` fonts.

Credits: background photo by GoodLifeConstruction on [Unsplash](https://unsplash.com/photos/e0oJLc5FYsg)
(Unsplash License); Manrope font (SIL OFL 1.1); Lucide icons (ISC); GSAP (GreenSock standard no-charge
license); React, Tailwind CSS, shadcn/ui and Radix (MIT).

## Demo script

1. **Users → Add user**: type a name, admin PIN, tap the tag on the reader. The tag is now that user's key.
2. Tap the tag: the sketch reports `RFID_DETECTED`, the hub checks the user list and sends `UNLOCK` → *Access granted: Ana*, then *Door unlocked (relay 1) — RFID_GUARDIAN · Ana* once the Arduino reports `relay:1`.
3. **Unlock** button: the door panel pulses and says *waiting for the Arduino…*. It reads *Unlocked* only when the Arduino reports `relay:1, trigger:DASHBOARD_UI`.
4. Three unknown tags within a minute → automatic **lockdown** (RFID and dashboard unlock refused, PIN to release).
5. **Camera** tab: the AI draws a box around each person (red = moving) and shows the time per detection.
   **Arm away** → after the exit delay, PIR motion or a person the camera AI sees moving → **Intruder detected**: snapshot,
   lockdown, all lights on. Camera motion without a person (a curtain, the sun) is only logged.
6. Gas emergency (sketch trigger `GAS_EMERGENCY` or 3 readings below 100) → red screen, heating cut and blocked, ventilation at max.
   The door is **not** opened and the lockdown stays: a gas sensor anyone can reach from outside must not unlock the house.
   Fire alarm: 3 readings at or above 40 °C (`-temp-alarm-above`, the DHT11 reads up to 50 °C) → *High temperature* screen,
   heating cut and blocked. Both alarms work armed or not.
7. **Security → Try a replay attack / Try a forged frame**: injects attacks into the live pipeline and shows them rejected.

In `-sim` mode the Security tab has buttons to scan demo tags, trigger PIR and a gas leak.

## AI person detection (camera)

The camera alone cannot tell a burglar from a cat, a shadow or a curtain. The hub therefore runs a small
neural network on every camera frame it needs to judge: **YOLOX-nano** (Megvii, Apache-2.0, 0.9 M parameters,
trained on COCO), which finds people and where they are.

* **All on the Pi, in Go.** `nn.go` runs the model on the CPU in pure Go (convolutions, SiLU, pooling, …);
  `onnx.go` reads the `.onnx` file. No Python, no ONNX Runtime, no cloud: no image leaves the Pi.
  (Debian's ONNX Runtime crashes on the Pi 4's CPU: it needs ARMv8.2 instructions the Cortex-A72 lacks.)
* **Speed**: about 0.3 s per frame on 2 of the 4 cores. The model runs at the camera's 4:3 shape (416×320).
* **When it runs**: only in AWAY mode, from the exit delay on so it has an answer the moment the house arms
  (every second, at once when the PIR or the camera reports motion), or while someone has the Camera tab open
  (for the boxes). At home it costs nothing.
* **Intruder rule** while armed: **PIR motion**, or **a person the AI sees moving** (motion inside the person's box,
  so a poster or a photo does not count) → alarm. PIR motion from the exit delay (the owner leaving) does not count.
  When the PIR raised the alarm, the AI's picture of the person is added as soon as it sees them.
  Camera motion without a person is logged with a snapshot, not alarmed.
* **Setup**: `./setup-ai.sh` downloads the model into `ai/` (checked against its SHA-256). Without it the hub
  runs as before and the dashboard says why the AI is off.
* Options: `-person-model` (`""` turns it off), `-person-threshold 0.5`, `-ai-threads 2`.
* Test on your own photos: `PERSON_MODEL=ai/yolox_nano.onnx PERSON_IMAGES=a.jpg,b.jpg go test -run TestPersonModel -v .`

## Security design

* **Anti-spoofing**: `sig` is the sketch's `keyedSignature()` (16-bit, keyed with `SHARED_SECRET`) over the values joined with `|`; the hub recomputes it with `SMARTHOME_SIG_KEY` (`-sig fnv16`). `sig` must be the last field. Verified against frames captured from the real board.
* **Signed commands (Pi → Arduino)**: every command ends with `,"sig":"xxxx"}`, the same `keyedSignature()` over every byte before `,"sig":"`, plus `"n"` = the last telemetry `seq` the Pi saw. The sketch runs a command only if the signature matches, `n` is from its last 40 frames (~10 s) and `n` is greater than the previous command's. A lost byte, a forged command or a replayed recording is rejected and reported as trigger `CMD_REJECTED` (logged by the hub).
* **Serial buffer**: the MEGA's receive buffer is 64 bytes (under 6 ms at 115200 baud) and a signed `UNLOCK` is longer. The hub writes commands at least 100 ms apart; the sketch empties the ports every millisecond, also while it writes telemetry, and drops overlong or malformed lines. An `UNLOCK`/`LOCK` not confirmed within 600 ms is sent once more (fresh `n` and signature), for the rare line lost while the DHT11 is read.
* **Anti-replay**: `seq` must increase. A reset is accepted only as a real reboot (seq ≤ 3 after a silent gap ≥ 0.8 s) or when the port is reopened.
* **The dashboard never assumes**: buttons only send commands; the state shown is always what the Arduino reports. Unconfirmed commands are logged after 3 s.
* **Every relay activation is logged** with time, `trigger`, who asked for it (dashboard / RFID user) and latency.
* **RFID authority = the Pi**: the sketch only reports the tag; the hub decides with its user list and sends `UNLOCK` with `"src":"RFID_GUARDIAN"`. If the relay opens with trigger `RFID_GUARDIAN` without a granted scan (or during lockdown), the hub sends `LOCK` and raises an alert.
* **Gas and fire never open the door**: a sensor anyone can reach from outside (gas blown at it, a lighter under it) must not be a way in. The hub sends no `UNLOCK` for them and keeps the lockdown; the sketch refuses every `UNLOCK` during lockdown, with no exception.
* **PIN** (hashed with SHA-256, constant-time compare, 5 tries then a 1-minute block) for disarm, lockdown release and user management.
* **HTTP**: loopback (the kiosk) is trusted; other clients need `Authorization: Bearer <data/api_token>`. POSTs need the `X-Smarthome: 1` header (CSRF guard). Strict CSP, no third-party resources. Listens on 127.0.0.1 by default.

## API (for the mobile app)

Start with `-addr 0.0.0.0:8080` and send the token from `data/api_token`.

| Method | Path | Body |
|---|---|---|
| GET | `/api/state` | full live state |
| GET | `/api/stream` | Server-Sent Events: `hello` (version of the dashboard files), `state` and `event` |
| GET | `/api/alerts?since=<id>` | alerts only (poll for push notifications) |
| GET | `/api/events?since=&limit=&kind=` | audit log |
| POST | `/api/door/unlock` / `/api/door/lock` | `{"ms":5000}` optional |
| POST | `/api/security/arm` / `/api/security/disarm` | disarm: `{"pin":"…"}` |
| POST | `/api/security/lockdown` | `{"on":true}` or `{"on":false,"pin":"…"}` |
| POST | `/api/appliances/{id}` | `{"on":true,"level":60,"target":22.5,"mode":"cool"}` |
| GET | `/api/camera.mjpg`, `/api/camera.jpg`, `/api/snapshots/{name}` | camera |

## Arduino sketch (sketch_dec9a.ino)

* **Secret:** `SHARED_SECRET` lives in `secret.h`, which git ignores. Copy `secret.h.example` to `secret.h` next to the
  sketch (same folder in the Arduino IDE), set your own value, and put the same value in `SMARTHOME_SIG_KEY` on the Pi
  (for example in `mise.local.toml`, also ignored). Never commit the real secret.
* **Commands** are read from USB (`Serial`) and `Serial1`. Only signed, fresh commands are executed (see Security design);
  the sketch reports `src` (`RFID_GUARDIAN`, otherwise `DASHBOARD_UI`) as the trigger of an unlock. During lockdown it
  refuses every `UNLOCK`.
* **RFID**: the tag is reported once (`latestRfid` goes back to `NONE` right after), so the same tag tapped twice counts twice.
* The sketch and the hub must be updated together: a hub that signs commands needs a sketch that checks them, and the
  other way round.

**Strength:** the 16-bit `keyedSignature()` (telemetry and commands) is good for showing the idea, not for real security: its internal state is
only 16 bits, so someone who records one frame can find it and sign anything. For a real product use a MAC such as
HMAC-SHA256 (Arduino library "Crypto" by rweather). The hub already supports `-sig hmac` (first 2 bytes of
HMAC-SHA256 over the same `|`-joined body).
