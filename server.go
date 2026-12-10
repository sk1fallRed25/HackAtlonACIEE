package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web
var webFS embed.FS

// webVersion names the dashboard files built into this binary. Every stream
// starts with it: a dashboard that reconnects to a hub with other files
// reloads itself, so the kiosk (no address bar, often no keyboard) picks up
// an update on its own.
var webVersion = hashFiles(webFS)

// hashFiles is a short hash of every file's path and content.
func hashFiles(fsys fs.FS) string {
	h := sha256.New()
	_ = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s %d\n", p, len(b))
		h.Write(b)
		return nil
	})
	return hex.EncodeToString(h.Sum(nil)[:6])
}

// Hub fans out server-sent events to every connected dashboard / mobile app.
type Hub struct {
	mu      sync.Mutex
	clients map[chan []byte]struct{}
}

func NewHub() *Hub { return &Hub{clients: map[chan []byte]struct{}{}} }

func (h *Hub) Broadcast(event string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	msg := []byte("event: " + event + "\ndata: " + string(b) + "\n\n")
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		select {
		case c <- msg:
		default: // slow client: drop, the next state push catches it up
		}
	}
}

func (h *Hub) add() chan []byte {
	c := make(chan []byte, 32)
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
	return c
}

func (h *Hub) remove(c chan []byte) {
	h.mu.Lock()
	delete(h.clients, c)
	h.mu.Unlock()
}

type Server struct {
	home    *Home
	events  *EventLog
	hub     *Hub
	cam     *Camera
	sim     *SimArduino
	token   string
	snapDir string
	// closeKiosk closes the wall screen's browser and says how many it found
	// (closeKioskBrowser when nil; tests replace it).
	closeKiosk func() int
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(webFS, "web")
	mux.Handle("GET /", http.FileServerFS(static))

	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, s.home.State()) })
	mux.HandleFunc("GET /api/stream", s.stream)
	mux.HandleFunc("GET /api/events", s.listEvents(false))
	mux.HandleFunc("GET /api/alerts", s.listEvents(true))

	mux.HandleFunc("POST /api/door/unlock", s.act(func(r *http.Request, b body) error { return s.home.UnlockDoor(who(r), b.Ms) }))
	mux.HandleFunc("POST /api/door/lock", s.act(func(r *http.Request, b body) error { return s.home.LockDoor(who(r)) }))
	mux.HandleFunc("POST /api/security/arm", s.act(func(r *http.Request, b body) error { return s.home.Arm(who(r)) }))
	mux.HandleFunc("POST /api/security/disarm", s.act(func(r *http.Request, b body) error { return s.home.Disarm(b.PIN, who(r)) }))
	mux.HandleFunc("POST /api/security/lockdown", s.act(func(r *http.Request, b body) error { return s.home.SetLockdown(b.On, b.PIN, who(r)) }))
	mux.HandleFunc("POST /api/kiosk/close", s.act(func(r *http.Request, b body) error {
		close := s.closeKiosk
		if close == nil {
			close = closeKioskBrowser
		}
		return s.home.CloseKiosk(b.PIN, who(r), close)
	}))
	mux.HandleFunc("POST /api/security/ack", s.act(func(r *http.Request, b body) error { s.home.Acknowledge(who(r)); return nil }))
	mux.HandleFunc("POST /api/security/test", func(w http.ResponseWriter, r *http.Request) {
		var b body
		if !readBody(w, r, &b) {
			return
		}
		verdict, err := s.home.SecurityTest(b.Kind)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, map[string]string{"verdict": verdict})
	})

	mux.HandleFunc("POST /api/appliances/{id}", func(w http.ResponseWriter, r *http.Request) {
		var p AppliancePatch
		if !readBody(w, r, &p) {
			return
		}
		if err := s.home.SetAppliance(r.PathValue("id"), p, who(r)); err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})

	mux.HandleFunc("POST /api/users/enroll", s.act(func(r *http.Request, b body) error { return s.home.StartEnroll(b.Name, b.PIN) }))
	mux.HandleFunc("POST /api/users/enroll/cancel", s.act(func(r *http.Request, b body) error { s.home.CancelEnroll(); return nil }))
	mux.HandleFunc("POST /api/users/{id}/delete", s.act(func(r *http.Request, b body) error { return s.home.DeleteUser(r.PathValue("id"), b.PIN) }))
	mux.HandleFunc("POST /api/users/{id}/enable", s.act(func(r *http.Request, b body) error {
		return s.home.SetUserEnabled(r.PathValue("id"), b.On, b.PIN)
	}))

	mux.HandleFunc("GET /api/camera.mjpg", s.mjpeg)
	mux.HandleFunc("GET /api/camera.jpg", func(w http.ResponseWriter, r *http.Request) {
		f, _ := s.cam.Latest()
		if f == nil {
			http.Error(w, "no camera frame", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(f)
	})
	mux.HandleFunc("GET /api/snapshots/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if !snapName.MatchString(name) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		http.ServeFile(w, r, filepath.Join(s.snapDir, name))
	})

	mux.HandleFunc("POST /api/sim/{kind}", s.act(func(r *http.Request, b body) error {
		if s.sim == nil {
			return errors.New("simulator not enabled (start with -sim)")
		}
		arg := b.Tag
		if r.PathValue("kind") == "gas" {
			arg = map[bool]string{true: "on", false: "off"}[b.On]
		}
		return s.sim.Inject(r.PathValue("kind"), arg)
	}))

	return s.secure(mux)
}

var snapName = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}\.[0-9]{3}-[a-z-]+\.jpg$`)

// body is the union of the small JSON bodies the API accepts.
type body struct {
	Ms   int    `json:"ms,omitempty"`
	PIN  string `json:"pin,omitempty"`
	On   bool   `json:"on,omitempty"`
	Name string `json:"name,omitempty"`
	Kind string `json:"kind,omitempty"`
	Tag  string `json:"tag,omitempty"`
}

func (s *Server) act(fn func(*http.Request, body) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var b body
		if !readBody(w, r, &b) {
			return
		}
		if err := fn(r, b); err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	}
}

func readBody(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		http.Error(w, `{"error":"invalid JSON body"}`, http.StatusBadRequest)
		return false
	}
	return true
}

// who names the origin of a request for the audit log.
func who(r *http.Request) string {
	if isLoopback(r) {
		return "dashboard"
	}
	return "mobile app (" + clientIP(r) + ")"
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

func (s *Server) listEvents(alerts bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 || limit > ringSize {
			limit = 100
		}
		writeJSON(w, s.events.Query(since, limit, r.URL.Query().Get("kind"), alerts))
	}
}

// stream sends "state" snapshots and "event" log entries as server-sent events.
func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	c := s.hub.add()
	defer s.hub.remove(c)
	b, _ := json.Marshal(s.home.State())
	fmt.Fprintf(w, "retry: 1000\nevent: hello\ndata: {\"web\":\"%s\"}\n\nevent: state\ndata: %s\n\n", webVersion, b)
	fl.Flush()
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case msg := <-c:
			if _, err := w.Write(msg); err != nil {
				return
			}
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
		}
		fl.Flush()
	}
}

// mjpeg serves the live camera as multipart/x-mixed-replace (works in <img>).
func (s *Server) mjpeg(w http.ResponseWriter, r *http.Request) {
	if s.cam == nil {
		http.Error(w, "camera disabled", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=frame")
	w.Header().Set("Cache-Control", "no-store")
	defer s.cam.Watch()() // AI person detection runs while someone watches
	fl, _ := w.(http.Flusher)
	for {
		frame, next := s.cam.Latest()
		if frame != nil {
			fmt.Fprintf(w, "--frame\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(frame))
			if _, err := w.Write(append(frame, '\r', '\n')); err != nil {
				return
			}
			if fl != nil {
				fl.Flush()
			}
		}
		select {
		case <-r.Context().Done():
			return
		case <-next:
		case <-time.After(2 * time.Second):
		}
	}
}

// ---------------------------------------------------------------- security middleware

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func isLoopback(r *http.Request) bool {
	ip := net.ParseIP(clientIP(r))
	return ip != nil && ip.IsLoopback()
}

// secure applies the hub's access rules:
//   - the touchscreen kiosk (loopback) is trusted;
//   - any other client (the future mobile app on the home LAN) must present
//     the API token as "Authorization: Bearer <token>" (or ?token= for
//     EventSource / <img> which cannot set headers);
//   - state-changing requests need the X-Smarthome header, which a foreign
//     web page cannot send cross-origin without a CORS preflight (CSRF guard);
//   - strict security headers, no third-party resources.
func (s *Server) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		} else {
			h.Set("Cache-Control", "no-cache") // dashboard files: always the ones this hub serves
		}
		if !isLoopback(r) {
			tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if tok == "" {
				tok = r.URL.Query().Get("token")
			}
			if subtle.ConstantTimeCompare([]byte(tok), []byte(s.token)) != 1 {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("X-Smarthome") != "1" {
			http.Error(w, "missing X-Smarthome header", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// loadOrCreateToken returns the API token for remote clients, creating a
// random one (0600) on first start.
func loadOrCreateToken(path string) (string, error) {
	if b, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(b))) >= 32 {
		return strings.TrimSpace(string(b)), nil
	}
	tok := randomHex(24)
	return tok, os.WriteFile(path, []byte(tok+"\n"), 0o600)
}
