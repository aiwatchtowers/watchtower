package extract

import (
	"context"
	"os/exec"
	"strconv"
)

// helperNice is the nice value a helper subprocess runs at: extraction is
// batch work inside the daemon's sync cycle and yields the CPU to the
// owner's foreground apps. A plain nice value, not the macOS background
// band (PRIO_DARWIN_BG): that band also throttles disk I/O and starves its
// processes under load, and the helpers run under fixed timeouts.
const helperNice = 10

// nicePath is nice(1), at this path on macOS and Linux.
const nicePath = "/usr/bin/nice"

// helperDeadline bounds one helper run (the OCR helper, the PDF parser):
// context.WithTimeout, which a test replaces to end a running helper's
// deadline on a process event instead of a real clock.
var helperDeadline = context.WithTimeout

// RunHelper runs a helper subprocess (the PDF parser, the OCR helper) like
// cmd.Run, at nice helperNice from its first instruction: when this
// process runs below helperNice, cmd is started as
// `nice -n <helperNice-own> -- <cmd.Path> <cmd.Args[1:]…>` — RunHelper
// rewrites cmd.Path and cmd.Args for that and nothing else (the helper's
// argv[0] becomes cmd.Path; Env, Dir, SysProcAttr stay; nice execs the
// helper in place, so the pid and a Setpgid process group are the
// helper's). nice lowers itself before the exec, so no instruction of the
// helper, nor any thread or child of it, runs at the default priority. A
// process already at or past helperNice runs the helper directly: raising
// its priority back needs privilege. A missing helper still fails with
// cmd.Start's own error, not as nice's exit status; a missing nice or an
// unreadable own priority is logged and the helper runs unwrapped.
func RunHelper(cmd *exec.Cmd, logf logFunc) error {
	own, err := ownNice()
	if err != nil {
		logf("%s: reading this process's priority: %v", cmd.Path, err)
		return cmd.Run()
	}
	path, args, wrap := niceArgv(own, cmd.Path, cmd.Args)
	if !wrap {
		return cmd.Run()
	}
	if _, err := exec.LookPath(cmd.Path); err != nil {
		return cmd.Run() // the helper is missing: Start's own error, not nice's exit 127
	}
	if _, err := exec.LookPath(nicePath); err != nil {
		logf("%s: lowering the helper's priority: %v", cmd.Path, err)
		return cmd.Run()
	}
	cmd.Path, cmd.Args = path, args
	return cmd.Run()
}

// niceArgv is the command that runs path with args (args[0] is the
// helper's own argv[0]) at helperNice from a process at nice own; wrap is
// false when own is already at or past helperNice and the helper runs as is.
func niceArgv(own int, path string, args []string) (string, []string, bool) {
	d := helperNice - own
	if d <= 0 {
		return path, args, false
	}
	argv := []string{nicePath, "-n", strconv.Itoa(d), "--", path}
	if len(args) > 1 {
		argv = append(argv, args[1:]...)
	}
	return nicePath, argv, true
}
