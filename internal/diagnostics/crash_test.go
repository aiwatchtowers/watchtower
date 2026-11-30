package diagnostics

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// crashFiles writes the three log files (watchtower.log, watchtower.log.1,
// daemon.log) into a temp dir; an empty content leaves that file missing.
func crashFiles(t *testing.T, current, rotated, daemon string) []string {
	t.Helper()
	dir := t.TempDir()
	names := []string{"watchtower.log", "watchtower.log.1", "daemon.log"}
	contents := []string{current, rotated, daemon}
	files := make([]string, len(names))
	for i, n := range names {
		files[i] = filepath.Join(dir, n)
		if contents[i] == "" {
			continue
		}
		if err := os.WriteFile(files[i], []byte(contents[i]), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return files
}

func scanUTC(files []string) CrashScan {
	return ScanCrashes(files, time.Now().Add(time.Minute), time.Now, time.UTC)
}

const goTrace = "panic: something broke\n" +
	"\n" +
	"goroutine 7 [running]:\n" +
	"runtime.throw({0x1, 0x2})\n" +
	"\t/usr/local/go/src/runtime/panic.go:1 +0x1\n" +
	"watchtower/internal/sync.(*Syncer).run(0xc000123456, {0x1, 0x2})\n" +
	"\t/src/internal/sync/sync.go:10 +0x2\n" +
	"created by watchtower/cmd.runSync in goroutine 1\n" +
	"\t/src/cmd/sync.go:5 +0x3\n"

func TestDiagnostics_CrashRuntimeHeaders(t *testing.T) {
	got := scanUTC(crashFiles(t, goTrace, "", ""))
	if got.Count != 1 || got.Place != "watchtower/internal/sync.(*Syncer).run" {
		t.Fatalf("panic trace: got %+v", got)
	}

	fatal := "fatal error: concurrent map writes\n" +
		"\n" +
		"goroutine 1 [running]:\n" +
		"watchtower/internal/db.(*DB).Put(...)\n" +
		"\t/src/internal/db/db.go:3\n"
	got = scanUTC(crashFiles(t, fatal, "", ""))
	if got.Count != 1 || got.Place != "watchtower/internal/db.(*DB).Put" {
		t.Fatalf("fatal error trace: got %+v", got)
	}
}

func TestDiagnostics_CrashRecoveredRepanic(t *testing.T) {
	log := "2026/11/04 09:00:00 x\n" +
		"panic: first [recovered]\n" +
		"\tpanic: second\n" +
		"\n" +
		"goroutine 5 [running]:\n" +
		"watchtower/internal/ideas.Run(...)\n" +
		"\t/src/internal/ideas/run.go:1\n"
	got := scanUTC(crashFiles(t, log, "", ""))
	if got.Count != 1 || !got.TimeKnown || got.Place != "watchtower/internal/ideas.Run" {
		t.Fatalf("recovered re-panic: got %+v, want one crash", got)
	}
}

// unexpectedSignalTrace is the shape of a cgo crash: the signal line and the
// runtime stack come before the goroutine header (system-level header form).
func unexpectedSignalTrace(goroutineFrames string) string {
	return "fatal error: unexpected signal during runtime execution\n" +
		"[signal SIGSEGV: segmentation violation code=0x2 addr=0x0 pc=0x1]\n" +
		"\n" +
		"runtime stack:\n" +
		"runtime.throw({0x1, 0x2})\n" +
		"\t/usr/local/go/src/runtime/panic.go:1101 +0x38\n" +
		"runtime.sigpanic()\n" +
		"\t/usr/local/go/src/runtime/signal_unix.go:939 +0x22c\n" +
		"runtime.mstart1()\n" +
		"\t/usr/local/go/src/runtime/proc.go:1910 +0x34\n" +
		"runtime.mstart0()\n" +
		"\t/usr/local/go/src/runtime/proc.go:1860 +0x30\n" +
		"\n" +
		"goroutine 23 gp=0x14000102a80 m=5 mp=0x14000080808 [syscall]:\n" +
		"runtime.cgocall(0x1, 0x14000123456)\n" +
		"\t/usr/local/go/src/runtime/cgocall.go:167 +0x44\n" +
		goroutineFrames +
		"\n" +
		"goroutine 1 gp=0x140000021c0 m=nil [select]:\n" +
		"watchtower/internal/daemon.(*Daemon).loop(...)\n" +
		"\t/src/internal/daemon/daemon.go:9\n"
}

func TestDiagnostics_CrashRuntimeStack(t *testing.T) {
	frames := "watchtower/internal/sqlcipher._Cfunc_sqlite3_step(0x1)\n" +
		"\t_cgo_gotypes.go:1 +0x40\n" +
		"watchtower/internal/sqlcipher.(*SQLiteStmt).execSync(0x14000aa, {0x0, 0x0, 0x0})\n" +
		"\t/src/internal/sqlcipher/sqlite3.go:2500 +0x60\n"
	log := "2026/11/04 09:00:00 sync: page\n" + unexpectedSignalTrace(frames)
	got := scanUTC(crashFiles(t, log, "", ""))
	if got.Count != 1 || !got.TimeKnown || got.Place != "watchtower/internal/sqlcipher._Cfunc_sqlite3_step" {
		t.Fatalf("unexpected signal: got %+v, want one crash in the sqlcipher frame", got)
	}

	// No watchtower/ frame in the crashing goroutine: location unknown (the
	// other goroutine's watchtower/ frame never counts).
	got = scanUTC(crashFiles(t, unexpectedSignalTrace("main.main()\n\t/src/main.go:3\n"), "", ""))
	if got.Count != 1 || got.Place != "" {
		t.Fatalf("runtime-only: got %+v, want location unknown", got)
	}

	// The extension is capped: a runtime stack with no header within 200
	// lines is no crash.
	garbage := "fatal error: x\nruntime stack:\n" + strings.Repeat("runtime.f()\n", 200) +
		"goroutine 1 [running]:\n"
	if got := scanUTC(crashFiles(t, garbage, "", "")); got.Count != 0 {
		t.Fatalf("capped window: got %+v, want no crash", got)
	}
	// A "runtime stack:" line past the 5-line window extends nothing.
	late := "fatal error: x\n1\n2\n3\n4\n5\nruntime stack:\ngoroutine 1 [running]:\n"
	if got := scanUTC(crashFiles(t, late, "", "")); got.Count != 0 {
		t.Fatalf("runtime stack after the window: got %+v, want no crash", got)
	}
}

func TestDiagnostics_IgnoresLoggedPanicText(t *testing.T) {
	logged := "2026/11/04 09:00:00 recovered panic: x\n" +
		"goroutine 3 [running]:\n"
	if got := scanUTC(crashFiles(t, logged, "", "")); got.Count != 0 {
		t.Fatalf("timestamped panic text counted: %+v", got)
	}

	noHeader := "panic: x\n1\n2\n3\n4\n5\ngoroutine 1 [running]:\n"
	if got := scanUTC(crashFiles(t, noHeader, "", "")); got.Count != 0 {
		t.Fatalf("panic without a header within 5 lines counted: %+v", got)
	}

	withinFive := "panic: x\n1\n2\n3\n4\ngoroutine 1 [running]:\n"
	if got := scanUTC(crashFiles(t, withinFive, "", "")); got.Count != 1 {
		t.Fatalf("header on the 5th line not counted: %+v", got)
	}
}

func TestDiagnostics_CrashTimeAndPlace(t *testing.T) {
	log := "2026/11/04 09:10:00 sync: started\n" +
		"2026/11/04 09:12:30 sync: channel page\n" +
		goTrace
	got := scanUTC(crashFiles(t, log, "", ""))
	want := time.Date(2026, 11, 4, 9, 12, 30, 0, time.UTC)
	if got.Count != 1 || !got.TimeKnown || !got.Time.Equal(want) ||
		got.Place != "watchtower/internal/sync.(*Syncer).run" {
		t.Fatalf("got %+v, want time %v and a place", got, want)
	}
}

func TestDiagnostics_CrashTimeUnknownWithPlace(t *testing.T) {
	got := scanUTC(crashFiles(t, goTrace, "", ""))
	if got.Count != 1 || got.TimeKnown || got.Place == "" {
		t.Fatalf("got %+v, want time unknown with a place", got)
	}
}

const runtimeOnlyTrace = "fatal error: out of memory\n" +
	"\n" +
	"goroutine 1 [running]:\n" +
	"runtime.throw({0x1, 0x2})\n" +
	"\t/usr/local/go/src/runtime/panic.go:1 +0x1\n" +
	"main.main()\n" +
	"\t/src/main.go:3 +0x1\n" +
	"\n" +
	"goroutine 9 [select]:\n" +
	"watchtower/internal/daemon.(*Daemon).loop(...)\n" +
	"\t/src/internal/daemon/daemon.go:9\n"

func TestDiagnostics_CrashLocationUnknown(t *testing.T) {
	log := "2026/11/04 08:00:00 daemon: cycle\n" + runtimeOnlyTrace
	got := scanUTC(crashFiles(t, log, "", ""))
	if got.Count != 1 || !got.TimeKnown || got.Place != "" {
		t.Fatalf("got %+v, want time known and location unknown (frames of another goroutine never count)", got)
	}
}

func TestDiagnostics_CrashTimeAndLocationUnknown(t *testing.T) {
	got := scanUTC(crashFiles(t, runtimeOnlyTrace, "", ""))
	if got.Count != 1 || got.TimeKnown || got.Place != "" {
		t.Fatalf("got %+v, want time and location unknown", got)
	}
}

func TestDiagnostics_NoCrash(t *testing.T) {
	got := scanUTC(crashFiles(t, "2026/11/04 08:00:00 daemon: cycle\n", "", "nothing\n"))
	if got.Count != 0 || got.NoLogs || got.Stopped {
		t.Fatalf("got %+v, want no crash", got)
	}
}

func TestDiagnostics_CrashNoLogs(t *testing.T) {
	files := crashFiles(t, "", "", "")
	if got := scanUTC(files); !got.NoLogs || got.Count != 0 {
		t.Fatalf("got %+v, want NoLogs", got)
	}
	// A directory in a log's place is unreadable and skipped too.
	if err := os.Mkdir(files[0], 0o700); err != nil {
		t.Fatal(err)
	}
	if got := scanUTC(files); !got.NoLogs {
		t.Fatalf("directory as a log: got %+v, want NoLogs", got)
	}
}

func TestDiagnostics_CrashTimeLocalToUTC(t *testing.T) {
	plus3 := time.FixedZone("UTC+3", 3*60*60)
	log := "2026/11/04 12:12:00 sync: page\n" + goTrace
	got := ScanCrashes(crashFiles(t, log, "", ""), time.Now().Add(time.Minute), time.Now, plus3)
	want := time.Date(2026, 11, 4, 9, 12, 0, 0, time.UTC)
	if !got.TimeKnown || !got.Time.Equal(want) || got.Time.Location() != time.UTC {
		t.Fatalf("got %v (%v), want %v in UTC", got.Time, got.Time.Location(), want)
	}

	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skipf("no zoneinfo: %v", err)
	}
	// 02:30 happens twice on 2026-10-25 in Berlin; ParseInLocation decides.
	const overlap = "2026/10/25 02:30:00"
	log = overlap + " sync: page\n" + goTrace
	got = ScanCrashes(crashFiles(t, log, "", ""), time.Now().Add(time.Minute), time.Now, berlin)
	expected, err := time.ParseInLocation("2006/01/02 15:04:05", overlap, berlin)
	if err != nil {
		t.Fatal(err)
	}
	if !got.TimeKnown || !got.Time.Equal(expected.UTC()) {
		t.Fatalf("DST overlap: got %v, want %v", got.Time, expected.UTC())
	}
}

func TestDiagnostics_CrashOrderAcrossFiles(t *testing.T) {
	early := "2026/11/04 08:00:00 x\n" + strings.Replace(goTrace, "(*Syncer).run", "early", 1)
	late := "2026/11/04 10:00:00 x\n" + strings.Replace(goTrace, "(*Syncer).run", "late", 1)
	got := scanUTC(crashFiles(t, early, late, ""))
	if got.Count != 2 || got.Place != "watchtower/internal/sync.late" {
		t.Fatalf("newest by time: got %+v", got)
	}

	// Unknown times: watchtower.log over .1 over daemon.log.
	a := strings.Replace(goTrace, "(*Syncer).run", "current", 1)
	b := strings.Replace(goTrace, "(*Syncer).run", "rotated", 1)
	c := strings.Replace(goTrace, "(*Syncer).run", "daemon", 1)
	got = scanUTC(crashFiles(t, a, b, c))
	if got.Count != 3 || got.Place != "watchtower/internal/sync.current" {
		t.Fatalf("unknown times: got %+v", got)
	}
	got = scanUTC(crashFiles(t, "", b, c))
	if got.Place != "watchtower/internal/sync.rotated" {
		t.Fatalf("unknown times without watchtower.log: got %+v", got)
	}

	// Equal times: file order again.
	same := "2026/11/04 09:00:00 x\n"
	got = scanUTC(crashFiles(t, "", same+b, same+c))
	if got.Place != "watchtower/internal/sync.rotated" {
		t.Fatalf("equal times: got %+v", got)
	}

	// Mixed: watchtower.log's crash has an unknown time, .1's a known one —
	// an unknown time goes by file order, so watchtower.log wins.
	got = scanUTC(crashFiles(t, a, late, ""))
	if got.Count != 2 || got.TimeKnown || got.Place != "watchtower/internal/sync.current" {
		t.Fatalf("mixed known/unknown: got %+v", got)
	}

	// Two crashes in one file: the later one.
	got = scanUTC(crashFiles(t, early+late, "", ""))
	if got.Count != 2 || got.Place != "watchtower/internal/sync.late" {
		t.Fatalf("two in one file: got %+v", got)
	}
}

func TestDiagnostics_PanicDeeperThan256KB(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("2026/11/04 07:00:00 start\n")
	sb.WriteString(goTrace)
	line := "2026/11/04 07:00:01 " + strings.Repeat("x", 100) + "\n"
	for sb.Len() < 5<<20 {
		sb.WriteString(line)
	}
	got := scanUTC(crashFiles(t, "", "", sb.String()))
	if got.Count != 1 || got.Stopped || got.Place != "watchtower/internal/sync.(*Syncer).run" {
		t.Fatalf("got %+v, want the crash at the start of a 5 MB file", got)
	}
}

func TestDiagnostics_CrashLongLineDoesNotStopTheFile(t *testing.T) {
	log := strings.Repeat("y", 3<<20) + "\n" + goTrace
	if got := scanUTC(crashFiles(t, log, "", "")); got.Count != 1 {
		t.Fatalf("got %+v, want the crash after a 3 MB line", got)
	}
}

func TestDiagnostics_ScanBudget(t *testing.T) {
	line := strings.Repeat("z", 999) + "\n" // 1000 bytes
	big := goTrace + strings.Repeat(line, 6000)
	start := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	clock := start
	now := func() time.Time {
		clock = clock.Add(time.Second)
		return clock
	}
	files := crashFiles(t, big, big, big)
	got := ScanCrashes(files, start.Add(2*time.Second), now, time.UTC)
	if !got.Stopped || got.ScannedMB < 1 {
		t.Fatalf("1 s per read against a 2 s budget: got %+v, want Stopped with ScannedMB", got)
	}

	// A slower clock: about 2 000 lines read before the deadline.
	clock = start
	now = func() time.Time {
		clock = clock.Add(time.Millisecond)
		return clock
	}
	got = ScanCrashes(files, start.Add(2*time.Second), now, time.UTC)
	if !got.Stopped || got.ScannedMB < 1 || got.ScannedMB > 3 || got.Count != 1 {
		t.Fatalf("got %+v, want Stopped after about 2 MB with the first crash kept", got)
	}
}

// A frame line that does not read as a Go function name is never printed:
// the report is public, and a truncated or interleaved line could carry a
// path or other text.
func TestDiagnostics_CrashPlaceOnlyAFunctionName(t *testing.T) {
	for _, frame := range []string{
		"watchtower/internal/sync.(*Syncer).run /Users/someone/secret notes()",
		"watchtower/internal/sync.run: token=abc()",
		"watchtower/",
		"watchtower/internal/sync.(*Syncer).run-private-project()",
		"watchtower/internal/sync/customer_notes.txt",
		"watchtower/internal/sync.(*Syncer).run",
		"watchtower/x.run(0x1)alice",
		"watchtower/Users/alice/proj()",
		"watchtower/internal/sync.run/Users/alice/private()",
		"watchtower/internal/sync.run" + strings.Repeat("x", 200) + "()",
	} {
		trace := "panic: boom\n\ngoroutine 1 [running]:\n" + frame + "\n\t/src/x.go:1 +0x1\n"
		if got := scanUTC(crashFiles(t, trace, "", "")); got.Count != 1 || got.Place != "" {
			t.Errorf("frame %q: got %+v, want a crash with location unknown", frame, got)
		}
	}
	for frame, want := range map[string]string{
		"watchtower/internal/sync.(*Syncer).run.func1(0xc0, {0x1})":                                "watchtower/internal/sync.(*Syncer).run.func1",
		"watchtower/internal/x.Map[...](...)":                                                      "watchtower/internal/x.Map[...]",
		"watchtower/internal/kb.BuildMatch-range1(...)":                                            "watchtower/internal/kb.BuildMatch-range1",
		"watchtower/internal/sqlcipher.(*SQLiteConn).Backup.(*SQLiteConn).Backup.func2.func5(...)": "watchtower/internal/sqlcipher.(*SQLiteConn).Backup.(*SQLiteConn).Backup.func2.func5",
		"watchtower/internal/x.init.0()":                                                           "watchtower/internal/x.init.0",
		"watchtower/internal/x.run.func1.2()":                                                      "watchtower/internal/x.run.func1.2",
		"watchtower/internal/x.T.m(...)":                                                           "watchtower/internal/x.T.m",
		"watchtower/internal/x.glob..func1()":                                                      "watchtower/internal/x.glob..func1",
		"watchtower/internal/x.(*T).Run-fm(...)":                                                   "watchtower/internal/x.(*T).Run-fm",
		"watchtower/cmd.runSync.gowrap1()":                                                         "watchtower/cmd.runSync.gowrap1",
		"watchtower/internal/x.(*Box[...]).Get(...)":                                               "watchtower/internal/x.(*Box[...]).Get",
	} {
		trace := "panic: boom\n\ngoroutine 1 [running]:\n" + frame + "\n\t/src/x.go:1 +0x1\n"
		if got := scanUTC(crashFiles(t, trace, "", "")); got.Place != want {
			t.Errorf("frame %q: place %q, want %q", frame, got.Place, want)
		}
	}
}
