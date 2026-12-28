package digest

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// unguardedCallers call a cloud model past the ai.local_only guard, by design:
// their calls hold nothing raw. The value is the number of files with a call,
// so one that moves away or joins is noticed.
var unguardedCallers = map[string]int{
	"cmd/workbench_askguard_stop.go": 1,
	"internal/coach/":                1,
	"internal/watchman/":             4,
	"internal/watchmanact/":          2,
	"internal/watchmangoal/":         1,
}

// A raw source added to the row of one of these calls would go to the cloud
// unseen: put the caller behind the guard first (cmd's routedGenerator).
func TestLocalCalls_UnguardedCallersSendNothingRaw(t *testing.T) {
	scan := scanGenerateCalls(t)
	for prefix, want := range unguardedCallers {
		files := 0
		for file, tags := range scan.byFile {
			if !strings.HasPrefix(filepath.ToSlash(file), prefix) {
				continue
			}
			files++
			for _, tag := range tags {
				if raw := RawSourcesFor(WithSource(context.Background(), tag)); len(raw) > 0 {
					t.Errorf("%s calls a cloud model without the guard, but its tag %q has raw sources %v", file, tag, raw)
				}
			}
		}
		if files != want {
			t.Errorf("%s: %d files call Generate, want %d: check them and update unguardedCallers", prefix, files, want)
		}
	}
}
