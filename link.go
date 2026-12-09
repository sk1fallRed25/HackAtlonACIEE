package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// Dialer opens the byte stream to the Arduino (real serial port or simulator).
type Dialer func() (io.ReadWriteCloser, error)

var errNotConnected = errors.New("arduino not connected")

// CommandGap is the minimum time between two commands written to the
// Arduino. The MEGA's serial receive buffer holds only 64 bytes and its loop
// reads it every few tens of milliseconds, so two commands written back to
// back (e.g. LOCKDOWN 0 + UNLOCK = 77 bytes) overflowed it on the real board:
// the second command was cut and its remains corrupted the next one.
const CommandGap = 100 * time.Millisecond

// Link keeps the connection to the Arduino alive, hands every received line
// to onLine and writes commands, one at a time and at least gap apart. It
// reconnects automatically (USB unplug, Arduino reset).
type Link struct {
	dial      Dialer
	onLine    func(line []byte)
	onConnect func(connected bool, err error)
	gap       time.Duration
	queue     chan Command
	sign      Verifier      // signs every command (nil: unsigned, tests only)
	seq       func() uint32 // last telemetry seq accepted by the hub (nil: n not used)
	lastN     uint32        // n of the last command written (writeLoop only)

	mu   sync.Mutex
	port io.ReadWriteCloser
}

func NewLink(dial Dialer, sign Verifier, seq func() uint32, onLine func([]byte), onConnect func(bool, error)) *Link {
	return &Link{dial: dial, sign: sign, seq: seq, onLine: onLine, onConnect: onConnect, gap: CommandGap, queue: make(chan Command, 16)}
}

func (l *Link) Run(ctx context.Context) {
	for ctx.Err() == nil {
		port, err := l.dial()
		if err != nil {
			l.onConnect(false, err)
			sleepCtx(ctx, 2*time.Second)
			continue
		}
		l.drain() // never deliver commands queued for a previous connection
		l.lastN = 0
		l.mu.Lock()
		l.port = port
		l.mu.Unlock()
		l.onConnect(true, nil)

		done := make(chan struct{})
		go l.writeLoop(port, done)
		stop := context.AfterFunc(ctx, func() { port.Close() })
		err = l.readLoop(port)
		stop()
		close(done)
		port.Close()

		l.mu.Lock()
		l.port = nil
		l.mu.Unlock()
		if ctx.Err() == nil {
			l.onConnect(false, err)
			sleepCtx(ctx, time.Second)
		}
	}
}

func (l *Link) readLoop(r io.Reader) error {
	br := bufio.NewReaderSize(r, 1024)
	for {
		line, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			// Overlong garbage: drop it up to the next newline.
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = br.ReadSlice('\n')
			}
			continue
		}
		if err != nil {
			return err
		}
		l.onLine(line)
	}
}

// Send queues one command for the Arduino. It never blocks.
func (l *Link) Send(c Command) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.port == nil {
		return errNotConnected
	}
	select {
	case l.queue <- c:
		return nil
	default:
		return errors.New("command queue full")
	}
}

// writeLoop writes queued commands one by one, at least l.gap apart. Each
// command gets n = the newest telemetry seq, strictly greater than the n of
// the previous command (the sketch rejects anything else as a replay). The
// Arduino sends a frame right after every command, so the wait is short.
func (l *Link) writeLoop(w io.Writer, done <-chan struct{}) {
	for {
		select {
		case <-done:
			return
		case c := <-l.queue:
			n, ok := l.freshSeq(done)
			if !ok {
				log.Printf("serial: dropped %s: no fresh telemetry for n", c.Cmd)
				continue
			}
			c.N, l.lastN = n, n
			line := c.Encode()
			if l.sign != nil {
				line = c.EncodeSigned(l.sign)
			}
			// A leading newline ends whatever is left of an earlier line
			// that lost its own newline on the way, so this command always
			// arrives as a line of its own (the sketch ignores empty lines).
			line = append([]byte{'\n'}, line...)
			if _, err := w.Write(line); err != nil {
				log.Printf("serial: write: %v", err)
			}
			select {
			case <-done:
				return
			case <-time.After(l.gap):
			}
		}
	}
}

// freshSeq waits (up to 1 s) for a telemetry seq newer than the last n used.
func (l *Link) freshSeq(done <-chan struct{}) (uint32, bool) {
	if l.seq == nil {
		return 0, true
	}
	deadline := time.Now().Add(time.Second)
	for {
		cur := l.seq()
		if cur < l.lastN { // the Arduino restarted: its seq began again
			l.lastN = 0
		}
		if cur > l.lastN {
			return cur, true
		}
		if time.Now().After(deadline) {
			return 0, false
		}
		select {
		case <-done:
			return 0, false
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (l *Link) drain() {
	for {
		select {
		case <-l.queue:
		default:
			return
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// SerialDialer opens a serial port in raw mode. path "auto" picks the first
// /dev/ttyACM* or /dev/ttyUSB* device.
func SerialDialer(path string, baud int) Dialer {
	return func() (io.ReadWriteCloser, error) {
		p := path
		if p == "auto" {
			m, _ := filepath.Glob("/dev/ttyACM*")
			m2, _ := filepath.Glob("/dev/ttyUSB*")
			m = append(m, m2...)
			if len(m) == 0 {
				return nil, errors.New("no /dev/ttyACM* or /dev/ttyUSB* device found")
			}
			p = m[0]
		}
		return openSerial(p, baud)
	}
}

var baudRates = map[int]uint32{
	9600: unix.B9600, 19200: unix.B19200, 38400: unix.B38400,
	57600: unix.B57600, 115200: unix.B115200, 230400: unix.B230400,
}

func openSerial(path string, baud int) (*os.File, error) {
	speed, ok := baudRates[baud]
	if !ok {
		return nil, fmt.Errorf("unsupported baud rate %d", baud)
	}
	// Non-blocking so the Go runtime poller owns the fd and Close() unblocks Read().
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	t, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("%s is not a serial port: %w", path, err)
	}
	// Raw 8N1, no flow control, no echo, no line editing.
	t.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP | unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON | unix.IXOFF
	t.Oflag &^= unix.OPOST
	t.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
	t.Cflag &^= unix.CSIZE | unix.PARENB | unix.CSTOPB | unix.CRTSCTS | unix.CBAUD
	t.Cflag |= unix.CS8 | unix.CREAD | unix.CLOCAL | speed
	t.Ispeed, t.Ospeed = speed, speed
	t.Cc[unix.VMIN], t.Cc[unix.VTIME] = 1, 0
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, t); err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("configure %s: %w", path, err)
	}
	_ = unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIOFLUSH)
	log.Printf("serial: opened %s at %d baud", path, baud)
	return os.NewFile(uintptr(fd), path), nil
}
