package main

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func TestHashFilesFollowsTheContent(t *testing.T) {
	a := fstest.MapFS{"index.html": {Data: []byte("<p>1</p>")}, "app.js": {Data: []byte("x")}}
	b := fstest.MapFS{"index.html": {Data: []byte("<p>2</p>")}, "app.js": {Data: []byte("x")}}
	if hashFiles(a) != hashFiles(a) || hashFiles(a) == hashFiles(b) {
		t.Fatal("the version must change exactly when a file changes")
	}
	if len(webVersion) != 12 {
		t.Fatalf("webVersion %q", webVersion)
	}
}

// The dashboard reloads itself when the "hello" of a reconnected stream names
// other files, and the browser must then fetch them again, not reuse its cache.
func TestStreamStartsWithTheDashboardVersion(t *testing.T) {
	r := newRig(t)
	r.frame(nil)
	srv := httptest.NewServer((&Server{home: r.h, events: r.ev, hub: NewHub()}).Handler())
	defer srv.Close()

	res, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("index.html: %s, Cache-Control %q", res.Status, res.Header.Get("Cache-Control"))
	}

	res, err = http.Get(srv.URL + "/api/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(nil, 1<<20)
	var got []string
	for len(got) < 5 && sc.Scan() {
		got = append(got, sc.Text())
	}
	want := []string{"retry: 1000", "event: hello", `data: {"web":"` + webVersion + `"}`, "", "event: state"}
	if !slices.Equal(got, want) {
		t.Fatalf("stream starts with %q, want %q", got, want)
	}
}

// Closing the wall screen's dashboard needs the admin PIN, then closes the
// kiosk browser and logs who did it.
func TestCloseKioskNeedsThePIN(t *testing.T) {
	r := newRig(t)
	found, calls := 1, 0
	h := (&Server{home: r.h, events: r.ev, hub: NewHub(), closeKiosk: func() int { calls++; return found }}).Handler()
	post := func(pin string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/kiosk/close", strings.NewReader(`{"pin":"`+pin+`"}`))
		req.RemoteAddr = "127.0.0.1:5000"
		req.Header.Set("X-Smarthome", "1")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code
	}
	if code := post("0000"); code != http.StatusConflict || calls != 0 {
		t.Fatalf("wrong PIN: status %d, kiosk closed %d times", code, calls)
	}
	if code := post("4321"); code != http.StatusOK || calls != 1 {
		t.Fatalf("right PIN: status %d, kiosk closed %d times", code, calls)
	}
	if e := r.lastEvent(); !strings.Contains(e.Msg, "closed by dashboard") {
		t.Fatalf("event %q", e.Msg)
	}
	found = 0
	if code := post("4321"); code != http.StatusConflict {
		t.Fatalf("no kiosk open: status %d", code)
	}
}

func TestFindKioskSkipsHelpersAndOtherBrowsers(t *testing.T) {
	proc := t.TempDir()
	write := func(pid string, args ...string) {
		os.MkdirAll(filepath.Join(proc, pid), 0o755)
		os.WriteFile(filepath.Join(proc, pid, "cmdline"), []byte(strings.Join(args, "\x00")+"\x00"), 0o644)
	}
	// The way Chromium shows itself: one string, arguments joined by spaces.
	write("100", "/usr/lib/chromium/chromium --kiosk --incognito http://127.0.0.1:8080")
	write("101", "/usr/lib/chromium/chromium", "--type=renderer", "--kiosk")
	write("102", "/usr/lib/chromium/chromium", "https://example.org")
	write("103", "/usr/bin/bash", "kiosk.sh", "--kiosk")
	write("self", "/usr/lib/chromium/chromium", "--kiosk")
	if got := findKiosk(proc); !slices.Equal(got, []int{100}) {
		t.Fatalf("findKiosk = %v, want [100]", got)
	}
}
