package agentbrowser

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/harness/claude"
)

// minNodeMajor is the oldest Node.js @playwright/mcp runs on.
const minNodeMajor = 20

// nodeVersionTimeout bounds `node --version`.
const nodeVersionTimeout = 10 * time.Second

// requirements is how CheckRequirements looks for what the child needs;
// tests replace each lookup.
type requirements struct {
	// LookPath finds a command the child is started with.
	LookPath func(name string) (string, error)
	// NodeVersion runs `<node> --version`.
	NodeVersion func(ctx context.Context, node string) (string, error)
	// ChromeInstalled reports whether Google Chrome is installed.
	ChromeInstalled func() bool
}

// chromeChannelPath is where Playwright's chrome channel (--browser
// chrome) launches Google Chrome on goos: the one path it tries; "" where
// the browser is not supported.
func chromeChannelPath(goos string) string {
	switch goos {
	case "darwin":
		return "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
	case "linux":
		return "/opt/google/chrome/chrome"
	default:
		return ""
	}
}

// chromeInstalledAt reports whether a regular file is at path.
func chromeInstalledAt(path string) func() bool {
	return func() bool {
		if path == "" {
			return false
		}
		info, err := os.Stat(path)
		return err == nil && info.Mode().IsRegular()
	}
}

// systemRequirements looks on this machine: commands on the same rich PATH
// the child is started with, Chrome where Playwright's chrome channel
// looks for it.
func systemRequirements() requirements {
	path := claude.RichPATH()
	lookPath := func(name string) (string, error) {
		for _, dir := range filepath.SplitList(path) {
			if p, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
				return p, nil
			}
		}
		return "", fmt.Errorf("%s: %w", name, exec.ErrNotFound)
	}
	return requirements{
		LookPath: lookPath,
		NodeVersion: func(ctx context.Context, node string) (string, error) {
			ctx, cancel := context.WithTimeout(ctx, nodeVersionTimeout)
			defer cancel()
			out, err := exec.CommandContext(ctx, node, "--version").Output()
			if err != nil {
				return "", fmt.Errorf("running node --version: %w", err)
			}
			return string(out), nil
		},
		ChromeInstalled: chromeInstalledAt(chromeChannelPath(runtime.GOOS)),
	}
}

// CheckRequirements reports what this machine lacks to run the browser:
// Node.js 20 or newer with npx, and Google Chrome. Each missing one is
// named; nothing falls back silently.
func CheckRequirements(ctx context.Context) error {
	return systemRequirements().check(ctx)
}

// check is CheckRequirements over r's lookups.
func (r requirements) check(ctx context.Context) error {
	var errs []error
	if err := r.checkNode(ctx); err != nil {
		errs = append(errs, err)
	}
	if _, err := r.LookPath("npx"); err != nil {
		errs = append(errs, errors.New("npx not found on PATH (it ships with Node.js)"))
	}
	if !r.ChromeInstalled() {
		errs = append(errs, errors.New("need Google Chrome: not installed"))
	}
	return errors.Join(errs...)
}

func (r requirements) checkNode(ctx context.Context) error {
	node, err := r.LookPath("node")
	if err != nil {
		return fmt.Errorf("need Node.js %d or newer: node not found on PATH", minNodeMajor)
	}
	out, err := r.NodeVersion(ctx, node)
	if err != nil {
		return fmt.Errorf("need Node.js %d or newer: %w", minNodeMajor, err)
	}
	version := strings.TrimSpace(out)
	major, ok := nodeMajor(version)
	if !ok {
		return fmt.Errorf("need Node.js %d or newer: cannot read version %q", minNodeMajor, version)
	}
	if major < minNodeMajor {
		return fmt.Errorf("need Node.js %d or newer: found %s", minNodeMajor, version)
	}
	return nil
}

// nodeMajor parses "v20.11.1" into 20.
func nodeMajor(version string) (int, bool) {
	rest, ok := strings.CutPrefix(version, "v")
	if !ok {
		return 0, false
	}
	majorStr, _, _ := strings.Cut(rest, ".")
	major, err := strconv.Atoi(majorStr)
	return major, err == nil
}
