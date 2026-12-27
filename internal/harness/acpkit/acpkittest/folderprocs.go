package acpkittest

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// process is one line of ps. Its start tells it from a later one with its pid.
type process struct {
	parent, group int
	start         string
}

// processes is every process of the machine, by pid.
func processes() (map[int]process, error) {
	cmd := exec.Command("/bin/ps", "-A", "-o", "pid=,ppid=,pgid=,lstart=")
	cmd.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC0") // lstart is compared between processes
	out, err := cmd.Output()                              // names ps itself too
	if err != nil {
		return nil, fmt.Errorf("ps: %w", err)
	}
	all := map[int]process{}
	for line := range strings.Lines(string(out)) {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		var n [3]int
		for i := range n {
			if n[i], err = strconv.Atoi(f[i]); err != nil {
				return nil, fmt.Errorf("ps: %w", err)
			}
		}
		all[n[0]] = process{parent: n[1], group: n[2], start: strings.Join(f[3:], " ")}
	}
	delete(all, cmd.Process.Pid)
	return all, nil
}

// family is the processes of one agent as they were at the start of its server:
// the server, its wrapper, the agent, which is the test's own child, and all
// others in their groups, by pid, and the groups, by the group's id. The values are the starts of the process
// and of the group's leader ("" when it had none).
type family struct {
	Procs, Groups map[int]string
}

func familyOf(test, wrapper, server int) (family, error) {
	f := family{Procs: map[int]string{}, Groups: map[int]string{}}
	all, err := processes()
	if err != nil {
		return f, err
	}
	add := func(pid int) {
		p := all[pid]
		f.Procs[pid], f.Groups[p.group] = p.start, all[p.group].start
	}
	add(server)
	add(wrapper)
	agent := wrapper
	for all[agent].parent != test {
		if agent = all[agent].parent; agent <= 1 {
			return f, fmt.Errorf("the wrapper of the server is no descendant of the test")
		}
	}
	add(agent)
	for pid, p := range all {
		if _, known := f.Groups[p.group]; known && p.group != all[test].group {
			f.Procs[pid] = p.start
		}
	}
	return f, nil
}

// left is the pids of f that all still has: its processes and everything in
// their groups. A pid or a group id that went to somebody else since is not
// f's, and neither is anything in this test's own group but server, wrapper and
// agent.
func (f family) left(all map[int]process) []int {
	var pids []int
	for pid, p := range all {
		start, ours := f.Procs[pid]
		ours = ours && start == p.start
		if _, known := f.Groups[p.group]; known && f.mayOwn(p.group, all) {
			ours = true
		}
		if ours && pid != os.Getpid() {
			pids = append(pids, pid)
		}
	}
	return pids
}

// owns says whether the group is still f's for sure and may be signalled as
// one: it has its leader, or a process that f knows.
func (f family) owns(group int, all map[int]process) bool {
	if !f.mayOwn(group, all) {
		return false
	}
	if leader, there := all[group]; there && leader.group == group {
		return true
	}
	for pid, start := range f.Procs {
		if p, there := all[pid]; there && p.group == group && p.start == start {
			return true
		}
	}
	return false
}

// mayOwn is owns, and true also for a group without a leader of which f knows
// no process: one that a process of the agent started later, or another's. It
// is told as left, and not signalled.
func (f family) mayOwn(group int, all map[int]process) bool {
	leader, led := all[group]
	return group > 1 && group != syscall.Getpgrp() && (!led || leader.start == f.Groups[group])
}

// kill ends what is left of f.
func (f family) kill() {
	all, err := processes()
	if err != nil {
		return // nothing is signalled that was not looked at
	}
	for group := range f.Groups {
		if f.owns(group, all) {
			_ = syscall.Kill(-group, syscall.SIGKILL)
		}
	}
	for pid, start := range f.Procs {
		if p, there := all[pid]; there && p.start == start && pid != os.Getpid() {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

// left is the pids that outlive the call by more than wait.
func (f *FolderTurn) left(wait time.Duration) []int {
	f.t.Helper()
	for end := time.Now().Add(wait); ; time.Sleep(50 * time.Millisecond) {
		all, err := processes()
		if err != nil {
			f.t.Error(err)
			return nil
		}
		var pids []int
		for _, s := range f.starts() {
			pids = append(pids, s.Family.left(all)...)
		}
		if len(pids) == 0 || time.Now().After(end) {
			return pids
		}
	}
}

// gone fails the test for a process of the agent, of its group or of the
// server's that is still there some time after the call.
func (f *FolderTurn) gone() {
	f.t.Helper()
	for _, s := range f.starts() {
		if s.Unseen != "" {
			f.t.Errorf("the processes of the agent are not known: %s", s.Unseen)
		}
	}
	if pids := f.left(10 * time.Second); len(pids) > 0 {
		f.t.Errorf("%d processes of the agent or of the folder server outlive the call", len(pids))
	}
}

func (f *FolderTurn) kill() {
	for _, s := range f.starts() {
		s.Family.kill()
	}
}
