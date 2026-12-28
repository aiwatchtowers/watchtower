package gitbin

import (
	"cmp"
	"context"
	"errors"
	"os"
	"os/exec"
	"path"
	"strings"
)

const sshCommandEnv = "GIT_SSH_COMMAND"

// ownerSSH is what a git call in dir adds to its environment to run the
// owner's own ssh without a prompt: the command git would take
// (GIT_SSH_COMMAND, core.sshCommand, GIT_SSH, ssh, in this order; the
// repository's config counts, as in the owner's own push), with quietSSH
// when it is OpenSSH. Another program gets no option it may not know. An
// error is git's own, with its stderr.
func ownerSSH(ctx context.Context, dir, name string) (env []string, stderr []byte, err error) {
	command, variant, stderr, err := configuredSSH(ctx, dir, name)
	if err != nil {
		return nil, stderr, err
	}
	if inherited := os.Getenv(sshCommandEnv); inherited != "" {
		command = inherited
	}
	if command == "" { // GIT_SSH is a program's path, not a command line
		command = shellQuote(cmp.Or(os.Getenv("GIT_SSH"), "ssh"))
	}
	if isOpenSSH(firstShellWord(command), variant) {
		command += quietSSH
	}
	return []string{sshCommandEnv + "=" + command}, nil, nil
}

// configuredSSH reads core.sshCommand and ssh.variant, "" for one not set.
// GIT_SSH_VARIANT outranks the latter.
func configuredSSH(ctx context.Context, dir, name string) (command, variant string, stderr []byte, err error) {
	out, stderr, err := run(ctx, dir, nil, nil, true, name,
		OwnerArgs("config", "-z", "--get-regexp", `^(core\.sshcommand|ssh\.variant)$`)...)
	var exited *exec.ExitError
	if err != nil && !(errors.As(err, &exited) && exited.ExitCode() == 1) { // 1: neither is set
		return "", "", stderr, err
	}
	for entry := range strings.SplitSeq(string(out), "\x00") { // the last one of a key wins
		switch key, value, _ := strings.Cut(entry, "\n"); key {
		case "core.sshcommand":
			command = value
		case "ssh.variant":
			variant = value
		}
	}
	if inherited, ok := os.LookupEnv("GIT_SSH_VARIANT"); ok {
		variant = inherited
	}
	return command, variant, nil, nil
}

// isOpenSSH is git's own rule: ssh.variant when it names a kind, else the
// program's name. git asks a program of another name what it is; here it is
// simply left as it is.
func isOpenSSH(program, variant string) bool {
	switch variant {
	case "", "auto":
		base := path.Base(program)
		return strings.EqualFold(base, "ssh") || strings.EqualFold(base, "ssh.exe")
	case "plink", "putty", "tortoiseplink", "simple":
		return false
	}
	return true
}

// firstShellWord is the program a command line starts with, its quotes taken
// off; "" for one git could not split either.
func firstShellWord(command string) string {
	var word strings.Builder
	var quote rune
	escaped := false
	for _, c := range strings.TrimLeft(command, " \t\n") {
		switch {
		case escaped:
			word.WriteRune(c)
			escaped = false
		case c == '\\' && quote != '\'':
			escaped = true
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '\'' || c == '"'):
			quote = c
		case quote == 0 && strings.ContainsRune(" \t\n", c):
			return word.String()
		default:
			word.WriteRune(c)
		}
	}
	if quote != 0 || escaped {
		return ""
	}
	return word.String()
}
