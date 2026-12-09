package main

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
)

// Appliance is a mock appliance (no real hardware). Its behaviour is
// simulated from the real temperature reported by the Arduino so the
// dashboard can show realistic control: a heater only "heats" while the
// room is below its setpoint, etc.
type Appliance struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	Kind    string  `json:"kind"` // light, ac, heater, fan
	Room    string  `json:"room"`
	On      bool    `json:"on"`
	Level   int     `json:"level"`            // light brightness 0-100, fan speed 1-3
	Target  float64 `json:"target,omitempty"` // ac / heater setpoint °C
	Mode    string  `json:"mode,omitempty"`   // ac: cool, dry, fan
	Active  bool    `json:"active"`           // currently working (heating, cooling)
	Watts   float64 `json:"watts"`
	Inhibit string  `json:"inhibit,omitempty"` // why the appliance is blocked (e.g. gas)
}

// AppliancePatch is a partial update from the UI or the API.
type AppliancePatch struct {
	On     *bool    `json:"on,omitempty"`
	Level  *int     `json:"level,omitempty"`
	Target *float64 `json:"target,omitempty"`
	Mode   *string  `json:"mode,omitempty"`
}

type Appliances struct {
	mu           sync.Mutex
	list         []*Appliance
	temp         *float64
	heaterBlocks map[string]bool // why the heating is off and blocked (gas, high temperature)
}

func NewAppliances() *Appliances {
	return &Appliances{list: []*Appliance{
		{ID: "light-living", Name: "Living room lights", Kind: "light", Room: "Living room", Level: 80},
		{ID: "light-kitchen", Name: "Kitchen lights", Kind: "light", Room: "Kitchen", Level: 100},
		{ID: "light-bedroom", Name: "Bedroom lights", Kind: "light", Room: "Bedroom", Level: 40},
		{ID: "ac-living", Name: "Air conditioning", Kind: "ac", Room: "Living room", Target: 22, Mode: "cool"},
		{ID: "heater-bedroom", Name: "Heating", Kind: "heater", Room: "Bedroom", Target: 21},
		{ID: "fan-kitchen", Name: "Ventilation", Kind: "fan", Room: "Kitchen", Level: 1},
	}}
}

func (a *Appliances) find(id string) *Appliance {
	i := slices.IndexFunc(a.list, func(x *Appliance) bool { return x.ID == id })
	if i < 0 {
		return nil
	}
	return a.list[i]
}

// Apply validates and applies a patch. It returns a human readable summary.
func (a *Appliances) Apply(id string, p AppliancePatch) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	x := a.find(id)
	if x == nil {
		return "", errors.New("no such appliance")
	}
	if p.On != nil && *p.On && x.Inhibit != "" {
		return "", fmt.Errorf("%s is blocked: %s", x.Name, x.Inhibit)
	}
	if p.Level != nil {
		lo, hi := 0, 100
		if x.Kind == "fan" {
			lo, hi = 1, 3
		} else if x.Kind != "light" {
			return "", errors.New("level not supported")
		}
		if *p.Level < lo || *p.Level > hi {
			return "", fmt.Errorf("level must be %d-%d", lo, hi)
		}
	}
	if p.Target != nil {
		if x.Kind != "ac" && x.Kind != "heater" {
			return "", errors.New("target not supported")
		}
		if *p.Target < 16 || *p.Target > 30 || math.IsNaN(*p.Target) {
			return "", errors.New("target must be 16-30 °C")
		}
	}
	if p.Mode != nil && (x.Kind != "ac" || !slices.Contains([]string{"cool", "dry", "fan"}, *p.Mode)) {
		return "", errors.New("invalid mode")
	}
	if p.On != nil {
		x.On = *p.On
	}
	if p.Level != nil {
		x.Level = *p.Level
		if x.Kind == "light" {
			x.On = x.Level > 0
		}
	}
	if p.Target != nil {
		x.Target = *p.Target
	}
	if p.Mode != nil {
		x.Mode = *p.Mode
	}
	a.recomputeLocked()
	return describe(x), nil
}

func describe(x *Appliance) string {
	if !x.On {
		return x.Name + " OFF"
	}
	switch x.Kind {
	case "light":
		return fmt.Sprintf("%s ON %d%%", x.Name, x.Level)
	case "fan":
		return fmt.Sprintf("%s ON speed %d", x.Name, x.Level)
	case "ac":
		return fmt.Sprintf("%s ON %s %.1f°C", x.Name, x.Mode, x.Target)
	case "heater":
		return fmt.Sprintf("%s ON %.1f°C", x.Name, x.Target)
	}
	return x.Name + " ON"
}

// SetTemperature feeds the real room temperature into the simulation.
func (a *Appliances) SetTemperature(t *float64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if t == nil {
		a.temp = nil
	} else {
		v := *t
		a.temp = &v
	}
	a.recomputeLocked()
}

func (a *Appliances) recomputeLocked() {
	for _, x := range a.list {
		x.Active, x.Watts = false, 0
		if !x.On {
			continue
		}
		switch x.Kind {
		case "light":
			x.Active = x.Level > 0
			x.Watts = 12 * float64(x.Level) / 100
		case "fan":
			x.Active = true
			x.Watts = 15 * float64(x.Level)
		case "ac":
			x.Watts = 35
			// Hysteresis around the setpoint; without a reading assume it works.
			if a.temp == nil || *a.temp > x.Target+0.3 || (x.Mode == "fan") {
				x.Active = true
				x.Watts = map[string]float64{"cool": 1100, "dry": 600, "fan": 60}[x.Mode]
			}
		case "heater":
			x.Watts = 5
			if a.temp == nil || *a.temp < x.Target-0.3 {
				x.Active = true
				x.Watts = 1800
			}
		}
	}
}

// Snapshot returns copies for the dashboard and the total power draw.
func (a *Appliances) Snapshot() ([]Appliance, float64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]Appliance, len(a.list))
	total := 0.0
	for i, x := range a.list {
		out[i] = *x
		total += x.Watts
	}
	return out, total
}

// GasEmergency switches heating off (ignition source), blocks it and runs
// the ventilation at full speed.
func (a *Appliances) GasEmergency(on bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.blockHeaterLocked("gas emergency", on)
	for _, x := range a.list {
		if x.Kind == "fan" && on {
			x.On, x.Level = true, 3
		}
	}
	a.recomputeLocked()
}

// HeatAlarm switches the heating off and blocks it while the temperature is
// at the fire alarm level.
func (a *Appliances) HeatAlarm(on bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.blockHeaterLocked("high temperature", on)
	a.recomputeLocked()
}

// blockHeaterLocked keeps the heating off while any reason holds: the end of
// the gas alarm must not unblock it during a fire alarm, and the other way round.
func (a *Appliances) blockHeaterLocked(reason string, on bool) {
	if a.heaterBlocks == nil {
		a.heaterBlocks = map[string]bool{}
	}
	if on {
		a.heaterBlocks[reason] = true
	} else {
		delete(a.heaterBlocks, reason)
	}
	why := strings.Join(slices.Sorted(maps.Keys(a.heaterBlocks)), ", ")
	for _, x := range a.list {
		if x.Kind == "heater" {
			if on {
				x.On = false
			}
			x.Inhibit = why
		}
	}
}

// AllLights turns every light on (intruder deterrent) or off (leaving home).
func (a *Appliances) AllLights(on bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, x := range a.list {
		if x.Kind == "light" {
			x.On = on
			if on {
				x.Level = 100
			}
		}
	}
	a.recomputeLocked()
}
