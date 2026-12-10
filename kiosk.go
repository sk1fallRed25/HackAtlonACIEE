package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The wall screen's browser (kiosk.sh) can be closed from the dashboard, after
// the admin PIN: without the PIN anyone at the screen would reach the desktop.

// findKiosk returns the pids of the Chromium browsers started with --kiosk,
// read from procDir (/proc). Chromium's helpers (--type=renderer, gpu…) are
// left out: closing the browser process closes them.
func findKiosk(procDir string) []int {
	entries, err := os.ReadDir(procDir)
	if err != nil {
		return nil
	}
	var pids []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(procDir, e.Name(), "cmdline"))
		if err != nil || len(raw) == 0 {
			continue
		}
		args := strings.Split(string(bytes.TrimRight(raw, "\x00")), "\x00")
		if len(args) == 1 {
			// Chromium rewrites its command line as one string, arguments
			// joined by spaces.
			args = strings.Fields(args[0])
		}
		if len(args) == 0 || !strings.Contains(filepath.Base(args[0]), "chrom") {
			continue
		}
		kiosk, helper := false, false
		for _, a := range args[1:] {
			kiosk = kiosk || a == "--kiosk"
			helper = helper || strings.HasPrefix(a, "--type=")
		}
		if kiosk && !helper {
			pids = append(pids, pid)
		}
	}
	return pids
}

// closeKioskBrowser closes the kiosk browser and says how many it found. It
// waits a moment first, so the browser that asked gets its answer.
func closeKioskBrowser() int {
	pids := findKiosk("/proc")
	time.AfterFunc(300*time.Millisecond, func() {
		for _, pid := range pids {
			syscall.Kill(pid, syscall.SIGTERM)
		}
	})
	return len(pids)
}
