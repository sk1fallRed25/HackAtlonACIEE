package main

import (
	"bufio"
	"encoding/json"
	"log"
	"os"
	"sync"
	"time"
)

// Event levels. "alert" events are pushed to the mobile app.
const (
	LevelInfo  = "info"
	LevelWarn  = "warn"
	LevelAlert = "alert"
)

// Event is one line of the audit log: door activations, access decisions,
// security decisions, appliance changes, link problems.
type Event struct {
	ID       int64          `json:"id"`
	Time     time.Time      `json:"time"`
	Level    string         `json:"level"`
	Kind     string         `json:"kind"` // door, access, security, gas, link, appliance, user, system
	Msg      string         `json:"msg"`
	Data     map[string]any `json:"data,omitempty"`
	Snapshot string         `json:"snapshot,omitempty"` // camera snapshot file name
}

const ringSize = 500

// EventLog keeps recent events in memory and appends every event to a
// JSON-lines file so the history survives restarts.
type EventLog struct {
	mu     sync.Mutex
	ring   []Event
	nextID int64
	f      *os.File
	subs   []func(Event)
}

func OpenEventLog(path string) (*EventLog, error) {
	l := &EventLog{nextID: 1}
	if f, err := os.Open(path); err == nil {
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			var e Event
			if json.Unmarshal(sc.Bytes(), &e) == nil {
				l.push(e)
				l.nextID = e.ID + 1
			}
		}
		f.Close()
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	l.f = f
	return l, nil
}

func (l *EventLog) push(e Event) {
	l.ring = append(l.ring, e)
	if len(l.ring) > ringSize {
		l.ring = append(l.ring[:0:0], l.ring[len(l.ring)-ringSize:]...)
	}
}

// Subscribe registers fn to be called (synchronously) for every new event.
func (l *EventLog) Subscribe(fn func(Event)) {
	l.mu.Lock()
	l.subs = append(l.subs, fn)
	l.mu.Unlock()
}

func (l *EventLog) Add(level, kind, msg string, data map[string]any) Event {
	return l.AddEvent(Event{Level: level, Kind: kind, Msg: msg, Data: data})
}

func (l *EventLog) AddEvent(e Event) Event {
	l.mu.Lock()
	e.ID = l.nextID
	l.nextID++
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	l.push(e)
	if l.f != nil {
		b, _ := json.Marshal(e)
		if _, err := l.f.Write(append(b, '\n')); err != nil {
			log.Printf("events: write: %v", err)
		}
	}
	subs := l.subs
	l.mu.Unlock()
	log.Printf("[%s/%s] %s", e.Level, e.Kind, e.Msg)
	for _, fn := range subs {
		fn(e)
	}
	return e
}

// Query returns up to limit events, newest first, with ID > since, optionally
// filtered by kind and minimum level.
func (l *EventLog) Query(since int64, limit int, kind string, alertsOnly bool) []Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := []Event{}
	for i := len(l.ring) - 1; i >= 0 && len(out) < limit; i-- {
		e := l.ring[i]
		if e.ID <= since {
			break
		}
		if kind != "" && e.Kind != kind {
			continue
		}
		if alertsOnly && e.Level != LevelAlert {
			continue
		}
		out = append(out, e)
	}
	return out
}

func (l *EventLog) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil {
		l.f.Close()
		l.f = nil
	}
}
