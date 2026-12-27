//go:build darwin && cgo

package powerstate

/*
#cgo LDFLAGS: -framework IOKit -framework CoreFoundation
#include <CoreFoundation/CoreFoundation.h>
#include <IOKit/ps/IOPowerSources.h>
#include <IOKit/ps/IOPSKeys.h>

// wtOnBattery returns 1 when the Mac draws on its internal battery, 0 when it
// does not (mains or a UPS), and -1 when the power source cannot be read.
static int wtOnBattery(void) {
	CFTypeRef info = IOPSCopyPowerSourcesInfo();
	if (info == NULL) {
		return -1;
	}
	int rc = -1;
	CFStringRef source = IOPSGetProvidingPowerSourceType(info); // owned by info
	if (source != NULL) {
		rc = CFStringCompare(source, CFSTR(kIOPMBatteryPowerKey), 0) == kCFCompareEqualTo ? 1 : 0;
	}
	CFRelease(info);
	return rc;
}
*/
import "C"

import "errors"

var errNoPowerSource = errors.New("the power source cannot be read")

func readBattery() (bool, error) {
	switch C.wtOnBattery() {
	case 0:
		return false, nil
	case 1:
		return true, nil
	}
	return false, errNoPowerSource
}
