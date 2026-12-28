// Package macload reads how loaded this Mac is: CPU, memory and disk, by
// system calls alone.
package macload

import (
	"errors"
	"time"
)

// Pressure is the kernel's memory pressure level; "" is unknown.
type Pressure string

const (
	PressureNormal   Pressure = "normal"
	PressureWarning  Pressure = "warning"
	PressureCritical Pressure = "critical"
)

// Counters is one raw reading. A nil field could not be read.
type Counters struct {
	At                          time.Time // carries the monotonic clock
	CPUBusy, CPUTotal           *uint64   // ticks, all cores
	MemUsed, MemTotal, SwapUsed *uint64   // bytes
	Pressure                    Pressure
	DiskFree, DiskTotal         *uint64 // bytes, /System/Volumes/Data
	DiskRead, DiskWritten       *uint64 // cumulative bytes, physical drives
}

// Reader takes readings. It is safe for concurrent use. A number it cannot
// read is a nil field; an error means it read none.
type Reader interface{ Read() (Counters, error) }

// ErrUnsupported is what Read returns off darwin.
var ErrUnsupported = errors.New("reading the machine's load is supported only on macOS")

// errNothingRead is a Reader's error when every source failed. Declared for
// every system: the service's tests use it too.
var errNothingRead = errors.New("none of the machine's load counters could be read")

// Sample is one point. A nil field is absent.
type Sample struct {
	At                              time.Time
	CPU, CPUPeak                    *float64 // percent 0-100; CPUPeak only on hourly points
	MemUsed, MemTotal, SwapUsed     *uint64
	Pressure                        Pressure
	DiskFree, DiskTotal             *uint64
	ReadPerSecond, WrittenPerSecond *float64
}

// maxGap is the longest time between two readings that still says something
// about now.
const maxGap = 90 * time.Second

// Between turns two readings into the point at cur. CPU and the disk speeds
// need both readings, cur after prev by at most maxGap, and counters that did
// not go back; otherwise they are absent. The rest is cur's own.
func Between(prev, cur Counters) Sample {
	s := Sample{
		At:      cur.At,
		MemUsed: cur.MemUsed, MemTotal: cur.MemTotal, SwapUsed: cur.SwapUsed,
		Pressure: cur.Pressure,
		DiskFree: cur.DiskFree, DiskTotal: cur.DiskTotal,
	}
	gap := cur.At.Sub(prev.At)
	if gap <= 0 || gap > maxGap {
		return s
	}
	s.CPU = percent(growth(prev.CPUBusy, cur.CPUBusy), growth(prev.CPUTotal, cur.CPUTotal))
	s.ReadPerSecond = perSecond(growth(prev.DiskRead, cur.DiskRead), gap)
	s.WrittenPerSecond = perSecond(growth(prev.DiskWritten, cur.DiskWritten), gap)
	return s
}

// growth is how much a counter grew, nil when either side is unread or it
// went back.
func growth(prev, cur *uint64) *uint64 {
	if prev == nil || cur == nil || *cur < *prev {
		return nil
	}
	return new(*cur - *prev)
}

func percent(part, whole *uint64) *float64 {
	if part == nil || whole == nil || *whole == 0 || *part > *whole {
		return nil
	}
	return new(100 * float64(*part) / float64(*whole))
}

func perSecond(grown *uint64, over time.Duration) *float64 {
	if grown == nil {
		return nil
	}
	return new(float64(*grown) / over.Seconds())
}
