package lease

import (
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

// ntpSynced is timedatectl's NTPSynchronized without starting a process:
// adjtimex(2) with no modes set only reads the kernel's NTP state (no
// privilege needed), and systemd's rule reads its maximum error
// (maxErrorSynced). A failed read counts as not synchronised.
func ntpSynced() bool {
	var tx unix.Timex
	if _, err := unix.Adjtimex(&tx); err != nil {
		return false
	}
	return maxErrorSynced(int64(tx.Maxerror)) //nolint:unconvert // Timex.Maxerror is int32 on 32-bit Linux
}

// bootClock is a monotonic reading that keeps counting while the host is
// suspended (CLOCK_BOOTTIME; Go's own monotonic clock, CLOCK_MONOTONIC,
// stops), so a sleep shows as the gap between the two.
func bootClock() (time.Duration, error) {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &ts); err != nil {
		return 0, fmt.Errorf("aoh lease: reading CLOCK_BOOTTIME: %w", err)
	}
	return time.Duration(ts.Nano()), nil
}
