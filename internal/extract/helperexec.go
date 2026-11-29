package extract

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

// helperNice is the nice value a helper subprocess runs at: extraction is
// batch work inside the daemon's sync cycle and yields the CPU to the
// owner's foreground apps. A plain nice value, not the macOS background
// band (PRIO_DARWIN_BG): that band also throttles disk I/O and starves its
// processes under load, and the helpers run under fixed timeouts.
const helperNice = 10

// helperDeadline bounds one helper run (the OCR helper, the PDF parser):
// context.WithTimeout, which a test replaces to end a running helper's
// deadline on a process event instead of a real clock.
var helperDeadline = context.WithTimeout

// gateShell starts in place of a helper and holds it back until its
// priority is lowered: it reports ready on one pipe, waits for EOF on
// another, then execs the helper in place (same pid, so the nice value set
// on the shell carries over to the helper).
const gateShell = "/bin/sh"

// RunHelper runs a helper subprocess (the PDF parser, the OCR helper) like
// cmd.Run, at nice helperNice from the helper's first instruction. cmd is
// started behind gateShell; once the shell reports ready the priority is
// lowered, and only then is the gate opened and the helper exec'd. The
// ready handshake matters: a setpriority that lands while the shell's own
// exec is still in flight can be dropped (seen on macOS), so the shell must
// be running its script first. Failing to lower the priority is logged and
// the helper runs at its default priority; a shell that is already gone
// (killed by a cancel) has nothing to lower.
func RunHelper(cmd *exec.Cmd, logf logFunc) error {
	if cmd.Err != nil {
		return cmd.Err
	}
	gateR, gateW, err := os.Pipe()
	if err != nil {
		return err
	}
	defer gateW.Close() // on every path, so a started gate never blocks
	readyR, readyW, err := os.Pipe()
	if err != nil {
		_ = gateR.Close()
		return err
	}
	defer readyR.Close()
	helper := strings.Join(cmd.Args, " ")
	gateFD := 3 + len(cmd.ExtraFiles)
	readyFD := gateFD + 1
	script := fmt.Sprintf(`echo >&%[2]d; exec %[2]d>&-; read -r _ <&%[1]d; exec "$0" "$@" %[1]d<&-`, gateFD, readyFD)
	cmd.Args = append([]string{gateShell, "-c", script, cmd.Path}, cmd.Args[1:]...)
	cmd.Path = gateShell
	cmd.ExtraFiles = append(cmd.ExtraFiles, gateR, readyW)
	err = cmd.Start()
	_ = gateR.Close() // the child holds its own copies
	_ = readyW.Close()
	if err != nil {
		return err
	}
	// EOF instead of the ready byte: the shell is already gone.
	if _, err := readyR.Read(make([]byte, 1)); err == nil {
		err := syscall.Setpriority(syscall.PRIO_PROCESS, cmd.Process.Pid, helperNice)
		if err != nil && !errors.Is(err, syscall.ESRCH) {
			logf("%s: lowering the helper's priority: %v", helper, err)
		}
	}
	_ = gateW.Close() // EOF opens the gate
	return cmd.Wait()
}
