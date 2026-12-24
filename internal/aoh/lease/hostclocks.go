package lease

import "time"

// HostClocks are the clocks of this host a Lease reads: Wall only for the
// MaxSkew check, Boot (monotonic, counts sleep) and Mono (monotonic, stops
// in sleep) for the deadline. A nil field keeps the system's clock.
type HostClocks struct {
	Wall func() time.Time
	Boot func() (time.Duration, error)
	Mono func() time.Duration
}

// SetHostClocks replaces the host clocks: tests of the packages that gate
// on the lease run it on a fake relay's time. Call it before the first Tick.
func (l *Lease) SetHostClocks(c HostClocks) {
	l.op.Lock()
	defer l.op.Unlock()
	l.mu.Lock()
	defer l.mu.Unlock()
	if c.Wall != nil {
		l.wall = c.Wall
	}
	if c.Boot != nil {
		l.boot = c.Boot
	}
	if c.Mono != nil {
		l.mono = c.Mono
	}
}
