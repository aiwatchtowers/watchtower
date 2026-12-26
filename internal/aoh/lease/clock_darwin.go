package lease

/*
#include <sys/timex.h>

// wt_ntp_state reads the kernel's NTP state without changing it (modes 0,
// no privilege needed): the return value is the clock state, *status the
// status bits timed keeps.
static int wt_ntp_state(long *status) {
	struct timex tx = {0};
	int state = ntp_adjtime(&tx);
	*status = tx.status;
	return state;
}
*/
import "C"

import (
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

// ntpSynced is the Mac's clock sync as timed keeps it in the kernel's NTP
// state (ntp_adjtime(2) read only). A failed read (-1) counts as not
// synchronised.
func ntpSynced() bool {
	var status C.long
	state := int(C.wt_ntp_state(&status))
	if state < 0 {
		return false
	}
	return synced(state, int64(status))
}

// bootClock is a monotonic reading that keeps counting while the Mac
// sleeps (macOS's CLOCK_MONOTONIC; Go's own monotonic clock,
// mach_absolute_time, stops), so a sleep shows as the gap between the two.
func bootClock() (time.Duration, error) {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts); err != nil {
		return 0, fmt.Errorf("aoh lease: reading CLOCK_MONOTONIC: %w", err)
	}
	return time.Duration(ts.Nano()), nil
}
