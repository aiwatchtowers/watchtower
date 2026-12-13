package sessionagent

import (
	"os"
	"strings"
	"testing"
	"time"
)

// procStart is written in UTC: the probe's start time, read as UTC, is the
// test process's real start, not one shifted by the local zone.
func TestProcStartIsReadInUTC(t *testing.T) {
	started, err := SystemProcs{}.Start(os.Getpid())
	if err != nil {
		t.Fatalf("start(self) not read: %v", err)
	}
	at, err := time.ParseInLocation("Mon Jan 2 15:04:05 2006", strings.Join(strings.Fields(started), " "), time.UTC)
	if err != nil {
		t.Fatalf("start(self) = %q: %v", started, err)
	}
	if age := time.Since(at); age < -time.Minute || age > 30*time.Minute {
		t.Errorf("start(self) = %q read as UTC is %v from now; want the recent past", started, age)
	}
}
