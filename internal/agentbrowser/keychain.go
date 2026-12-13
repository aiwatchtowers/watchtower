package agentbrowser

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// ErrKeychainRefused is the error when the owner refuses (or the Keychain
// otherwise denies) the "Chrome Safe Storage" password: the grant goes on
// without imported cookies.
var ErrKeychainRefused = errors.New("Keychain access refused")

// ErrChromeKeyMissing is the error when the Keychain holds no "Chrome Safe
// Storage" item (Chrome never ran, or not as this user).
var ErrChromeKeyMissing = errors.New("no Chrome Safe Storage item in the Keychain")

// securityItemNotFound is `security`'s exit code for errSecItemNotFound.
const securityItemNotFound = 44

// Keychain reads the password Chrome encrypts its macOS cookies with.
type Keychain interface {
	ChromePassword(ctx context.Context) (string, error)
}

// securityPath is macOS's Keychain command-line tool.
const securityPath = "/usr/bin/security"

// SecurityKeychain is the Keychain read through `security
// find-generic-password`; macOS shows its own prompt, which is the owner's
// consent. The prompt blocks until the owner answers it, so callers pass a
// ctx with a deadline: its expiry kills `security` and returns ctx's error.
func SecurityKeychain() Keychain {
	return securityKeychain{run: runCommand}
}

type securityKeychain struct {
	// run runs a command and returns its stdout and exit code; err is set
	// only when the command could not run at all.
	run func(ctx context.Context, name string, args ...string) ([]byte, int, error)
}

func (k securityKeychain) ChromePassword(ctx context.Context) (string, error) {
	out, code, err := k.run(ctx, securityPath, "find-generic-password", "-w", "-s", "Chrome Safe Storage")
	if err != nil {
		return "", fmt.Errorf("agentbrowser: running security: %w", err)
	}
	if code == securityItemNotFound {
		return "", fmt.Errorf("agentbrowser: %w", ErrChromeKeyMissing)
	}
	if code != 0 {
		return "", fmt.Errorf("agentbrowser: %w (security exit %d)", ErrKeychainRefused, code)
	}
	pw := strings.TrimRight(string(out), "\r\n")
	if pw == "" {
		return "", errors.New("agentbrowser: the Keychain returned an empty Chrome Safe Storage password")
	}
	return pw, nil
}

// runCommand runs name with args and returns its stdout and exit code; err
// is set only when the command did not start or was killed by ctx.
func runCommand(ctx context.Context, name string, args ...string) ([]byte, int, error) {
	var stdout bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = &stdout
	err := cmd.Run()
	if err == nil {
		return stdout.Bytes(), 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && ctx.Err() == nil && exitErr.ExitCode() >= 0 {
		return stdout.Bytes(), exitErr.ExitCode(), nil
	}
	return nil, -1, err
}
