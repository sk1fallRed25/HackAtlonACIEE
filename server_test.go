package main

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"slices"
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

	res, err := http.Get(srv.URL + "/app.js")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("app.js: %s, Cache-Control %q", res.Status, res.Header.Get("Cache-Control"))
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
