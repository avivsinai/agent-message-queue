package board

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// machineLoadOldAfter is two idle watch passes: by then a running watch has
// replaced the reading.
const machineLoadOldAfter = 2 * usage.HistoryPublishInterval

const machineLoadScope = "whole computer, all projects"

// MachineLoad is one reading of the whole computer, not of this project. The
// freshness stamp carries it, because a quiet pass publishes no generation.
// It holds values only: readers compare stamps with ==. A zero Cores or
// AvailableMemoryBytes, and a load without LoadKnown, was not read.
type MachineLoad struct {
	At        time.Time `json:"at,omitzero"`
	Cores     int       `json:"cores,omitempty"`
	LoadKnown bool      `json:"load_known,omitempty"`
	Load1     float64   `json:"load_1m,omitempty"`
	Load5     float64   `json:"load_5m,omitempty"`
	// AvailableMemoryBytes is what programs can get without swap: free
	// memory plus the caches the system can drop.
	AvailableMemoryBytes uint64 `json:"available_memory_bytes,omitempty"`
}

// setLoad keeps two decimals, as the systems print them.
func (l *MachineLoad) setLoad(one, five float64) {
	for _, v := range []float64{one, five} {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return
		}
	}
	l.LoadKnown, l.Load1, l.Load5 = true, math.Round(one*100)/100, math.Round(five*100)/100
}

// parseProcMachineLoad reads the text of /proc/loadavg, /proc/stat and
// /proc/meminfo. A value that a text does not hold stays unknown.
func parseProcMachineLoad(at time.Time, loadavg, stat, meminfo string) MachineLoad {
	l := MachineLoad{At: at.UTC()}
	if fields := strings.Fields(loadavg); len(fields) >= 2 {
		one, oneErr := strconv.ParseFloat(fields[0], 64)
		five, fiveErr := strconv.ParseFloat(fields[1], 64)
		if oneErr == nil && fiveErr == nil {
			l.setLoad(one, five)
		}
	}
	for line := range strings.Lines(stat) {
		// "cpu" is the total; each online core has its own "cpuN" line.
		if len(line) > 3 && strings.HasPrefix(line, "cpu") && line[3] >= '0' && line[3] <= '9' {
			l.Cores++
		}
	}
	for line := range strings.Lines(meminfo) {
		value, ok := strings.CutPrefix(line, "MemAvailable:")
		if !ok {
			continue
		}
		if fields := strings.Fields(value); len(fields) == 2 && fields[1] == "kB" {
			if kib, err := strconv.ParseUint(fields[0], 10, 54); err == nil {
				l.AvailableMemoryBytes = kib << 10
			}
		}
	}
	return l
}

// StatusMachine is the Status face of a MachineLoad. A value that was not
// read is null, never 0.
type StatusMachine struct {
	Scope                string     `json:"scope"`
	State                string     `json:"state"` // current, old or unknown
	ReadAt               *time.Time `json:"read_at"`
	Cores                *int       `json:"cores"`
	Load1                *float64   `json:"load_1m"`
	Load5                *float64   `json:"load_5m"`
	AvailableMemoryBytes *uint64    `json:"available_memory_bytes"`
}

func statusMachine(l MachineLoad, now time.Time) StatusMachine {
	v := StatusMachine{Scope: machineLoadScope, State: "unknown"}
	if l.At.IsZero() {
		return v
	}
	if l.Cores > 0 {
		v.Cores = &l.Cores
	}
	if l.LoadKnown {
		v.Load1, v.Load5 = &l.Load1, &l.Load5
	}
	if l.AvailableMemoryBytes > 0 {
		v.AvailableMemoryBytes = &l.AvailableMemoryBytes
	}
	if v.Cores == nil && v.Load1 == nil && v.AvailableMemoryBytes == nil {
		return v
	}
	v.ReadAt, v.State = &l.At, "current"
	if now.Sub(l.At) > machineLoadOldAfter {
		v.State = "old"
	}
	return v
}

// line is the one text line of the reading.
func (v StatusMachine) line(now time.Time) string {
	if v.State == "unknown" {
		return "Computer load: unknown (" + v.Scope + ")"
	}
	label, load, cores, memory := "Computer load", "unknown", "unknown number of cores", "available memory unknown"
	if v.State == "old" {
		label = "Computer load (old reading)"
	}
	if v.Load1 != nil && v.Load5 != nil {
		load = fmt.Sprintf("%.1f (1 min), %.1f (5 min)", *v.Load1, *v.Load5)
	}
	if v.Cores != nil {
		cores = pluralize(*v.Cores, "core")
	}
	if v.AvailableMemoryBytes != nil {
		memory = fmt.Sprintf("%.1f GiB memory available", float64(*v.AvailableMemoryBytes)/(1<<30))
	}
	return fmt.Sprintf("%s: %s on %s; %s; read %s ago (%s)", label, load, cores, memory, age(now.Sub(*v.ReadAt)), v.Scope)
}
