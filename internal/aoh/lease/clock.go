package lease

import "time"

// ClockCheck says whether this host's own clock is synchronised. A host
// refuses to take the lease until it is (spec §6.1): a Pi has no RTC and
// boots with a wrong clock. Tests fake it.
type ClockCheck interface{ Synced() bool }

// SystemClock is the operating system's view of the clock's sync: on Linux
// systemd's rule (timedatectl's NTPSynchronized: the kernel's maximum
// error below 16 s), on the Mac the kernel NTP state the time daemon keeps
// (clock_linux.go, clock_darwin.go). Each call is one syscall, no process.
func SystemClock() ClockCheck { return systemClock{} }

type systemClock struct{}

func (systemClock) Synced() bool { return ntpSynced() }

// maxErrorUnsynced is the kernel's ceiling for the NTP maximum error in
// microseconds (NTP_PHASE_LIMIT, 16 s): the kernel lets it grow there once
// no daemon disciplines the clock.
const maxErrorUnsynced = 16_000_000

// maxErrorSynced is systemd's ntp_synced(): synchronised while the maximum
// error (µs) stays below 16 s. It ignores STA_UNSYNC, which some setups
// keep set only to stop the kernel writing the RTC.
func maxErrorSynced(maxerror int64) bool { return maxerror < maxErrorUnsynced }

// The kernel's NTP state as the Mac's ntp_adjtime returns it (sys/timex.h):
// timeError while the clock is not synchronised; status carries staUnsync
// until the time daemon set it.
const (
	timeError = 5
	staUnsync = 0x0040
)

// synced reads one Mac kernel NTP answer: synchronised only when neither
// the state nor the status says otherwise.
func synced(state int, status int64) bool {
	return state != timeError && status&staUnsync == 0
}

// BootClock is this host's boot clock as the lease reads it: monotonic,
// counting sleep (CLOCK_BOOTTIME on Linux, CLOCK_MONOTONIC on the Mac). A
// HeldUntil deadline is a reading of it; another process of the same boot
// compares its own reading with that deadline.
func BootClock() (time.Duration, error) { return bootClock() }
