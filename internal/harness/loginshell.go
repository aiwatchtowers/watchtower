package harness

import (
	"context"
	"errors"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// LoginShellTimeout is the cap of one login shell where a binary lookup is
// capped at all: every module's under `watchtower agents`, and Copilot's
// everywhere. A slower profile then reads as a failed lookup.
const LoginShellTimeout = 5 * time.Second

// LoginShellReap is how long a shell's output may stay open after it ended.
const LoginShellReap = time.Second

// LoginShellLimit ends a login shell: Timeout after its start, or with Ctx.
type LoginShellLimit struct {
	Ctx     context.Context
	Timeout time.Duration
}

// LoginShellPATH is what `echo $PATH` prints in a login shell.
func LoginShellPATH(l *LoginShellLimit, shell string) (string, error) {
	return loginShellOutput(l, shell, "echo $PATH")
}

// LoginShellWhich is what `which <name>` prints in a login shell. Anything but
// a bare binary name is refused before the shell starts.
func LoginShellWhich(l *LoginShellLimit, shell, name string) (string, error) {
	if !bareName.MatchString(name) {
		return "", errors.New("not a bare binary name")
	}
	return loginShellOutput(l, shell, "which "+name)
}

// LoginShellHome is the value of name, a variable that holds an agent's home
// folder, in a login shell ("" when it is not set): what the owner's profile
// sets, so the shell starts without this process's own name. Any other
// variable (a token's) is refused before the shell starts. The profile may print what it
// likes: only what stands between the two marks is the value, and an output
// without both is an error, never "not set".
func LoginShellHome(l *LoginShellLimit, shell, name string) (string, error) {
	if !homeVarName.MatchString(name) {
		return "", errors.New("not a home variable")
	}
	out, err := loginShellOutput(l, shell, `printf '%s%s%s\n' '`+homeBegin+`' "$`+name+`" '`+homeEnd+`'`, name)
	if err != nil {
		return "", err
	}
	return betweenHomeMarks(out)
}

// homeBegin and homeEnd frame the value in the login shell's output.
const (
	homeBegin = "<<watchtower-home:"
	homeEnd   = ":watchtower-home>>"
)

var errNoHomeMarks = errors.New("the login shell did not print the value")

// betweenHomeMarks is the value printed last in out: a profile that traces
// its commands to stdout shows the command, marks included, before that.
func betweenHomeMarks(out string) (string, error) {
	i := strings.LastIndex(out, homeBegin)
	if i < 0 {
		return "", errNoHomeMarks
	}
	value, _, ok := strings.Cut(out[i+len(homeBegin):], homeEnd)
	if !ok {
		return "", errNoHomeMarks
	}
	return value, nil
}

var homeVarName = regexp.MustCompile(`\A[A-Z][A-Z0-9_]*_HOME\z`)

var bareName = regexp.MustCompile(`\A[A-Za-z0-9_][A-Za-z0-9_-]*\z`)

// loginShellOutput is the stdout of `<shell> -l -c <command>`. Unexported on
// purpose: the usage ledger's guard (LLMUSAGE-01) exempts it, so no other
// package may choose the command, which could be a model call. The shell has
// this process's environment but the variables named in without.
//
// With no limit (nil) the shell takes as long as its profile needs and stays
// in this process's group, so a terminal's Ctrl-C reaches it. With one it
// leads its own group, killed whole at the limit: whoever sets the limit
// cancels Ctx on a signal, since the terminal's no longer reaches the shell.
func loginShellOutput(l *LoginShellLimit, shell, command string, without ...string) (string, error) {
	args := []string{"-l", "-c", command}
	cmd := exec.Command(shell, args...)
	killed := false // set by Cancel, which Output waits for
	if l != nil {
		ctx, cancel := context.WithTimeout(l.Ctx, l.Timeout)
		defer cancel()
		cmd = exec.CommandContext(ctx, shell, args...)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error {
			killed = true
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
	}
	for _, name := range without {
		cmd.Env = slices.DeleteFunc(cmd.Environ(), func(kv string) bool { return strings.HasPrefix(kv, name+"=") })
	}
	cmd.WaitDelay = LoginShellReap
	out, err := cmd.Output()
	if killed {
		// Best effort: a child forked as the group was killed escapes that
		// kill; the group lives on while it does, so its id still names it.
		// ESRCH (the group already gone) is the usual answer, ignored. A limit
		// that ends after the shell did kills nothing: the answer stands, and
		// so does what the profile left running.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	// ErrWaitDelay: the shell exited well, but a process its profile left in
	// the background still holds stdout. The answer is complete.
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return "", err
	}
	return string(out), nil
}
