//go:build linux

package daemon

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// linuxClockTicks is USER_HZ, the unit of /proc/<pid>/stat's starttime. The
// kernel fixes it at 100 for the userspace ABI on every architecture Go
// supports, so it is a constant here rather than a cgo sysconf call.
const linuxClockTicks = 100

// readProcessIdentityOS reads pid's start time, command name and boot key
// from procfs. The always-on hub runs this daemon on Linux (a Raspberry Pi or
// another Linux box), so this is a production reader, not a CI fallback: no `ps`
// subprocess (minimal images may not ship procps). The start time is boot
// time (/proc/stat btime, whole seconds) plus starttime ticks, and btime is
// the CURRENT wall clock minus the time since boot: every wall-clock step
// moves it, by days on a Pi with no RTC that takes its first NTP step after
// the daemon started. The boot key (boot_id plus starttime ticks) does not
// move, and identifyProcess compares it instead of the time when the pid
// file carries one.
func readProcessIdentityOS(pid int) (processIdentity, error) {
	return readProcIdentity("/proc", pid)
}

// readProcIdentity is readProcessIdentityOS against a procfs mounted at root,
// so tests can feed it crafted files.
func readProcIdentity(root string, pid int) (processIdentity, error) {
	stat, err := os.ReadFile(filepath.Join(root, strconv.Itoa(pid), "stat"))
	if err != nil {
		return processIdentity{}, err
	}
	// comm sits inside "(…)" verbatim and may itself hold spaces and
	// parentheses; the last ')' ends it.
	open := bytes.IndexByte(stat, '(')
	end := bytes.LastIndexByte(stat, ')')
	if open < 0 || end < open {
		return processIdentity{}, fmt.Errorf("parsing /proc/%d/stat: no comm field", pid)
	}
	comm := string(stat[open+1 : end])
	// After comm come fields 3 (state) onward; starttime is field 22.
	rest := strings.Fields(string(stat[end+1:]))
	const startField = 22 - 3
	if len(rest) <= startField {
		return processIdentity{}, fmt.Errorf("parsing /proc/%d/stat: %d fields after comm", pid, len(rest))
	}
	ticks, err := strconv.ParseUint(rest[startField], 10, 64)
	if err != nil {
		return processIdentity{}, fmt.Errorf("parsing /proc/%d/stat starttime: %w", pid, err)
	}
	btime, err := readBootTime(filepath.Join(root, "stat"))
	if err != nil {
		return processIdentity{}, err
	}
	// Without boot_id (/proc/sys masked in a hardened container) the
	// identity keeps its start time and comm and the boot key stays empty:
	// identifyProcess then falls back to comparing start times.
	bootKey := ""
	if bootID, err := os.ReadFile(filepath.Join(root, "sys", "kernel", "random", "boot_id")); err == nil {
		if id := strings.TrimSpace(string(bootID)); id != "" {
			bootKey = id + ":" + strconv.FormatUint(ticks, 10)
		}
	}
	// Whole seconds and the remainder apart: ticks*time.Second overflows
	// int64 past ~1068 days of uptime.
	start := btime.Add(time.Duration(ticks/linuxClockTicks)*time.Second +
		time.Duration(ticks%linuxClockTicks)*(time.Second/linuxClockTicks))
	return processIdentity{
		startTime: start,
		comm:      comm,
		bootKey:   bootKey,
	}, nil
}

// readBootTime reads the btime line of /proc/stat: the boot moment in epoch
// seconds.
func readBootTime(path string) (time.Time, error) {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		v, ok := strings.CutPrefix(sc.Text(), "btime ")
		if !ok {
			continue
		}
		sec, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("parsing btime: %w", err)
		}
		return time.Unix(sec, 0), nil
	}
	if err := sc.Err(); err != nil {
		return time.Time{}, fmt.Errorf("reading %s: %w", path, err)
	}
	return time.Time{}, fmt.Errorf("no btime line in %s", path)
}
