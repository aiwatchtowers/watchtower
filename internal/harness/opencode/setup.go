package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/harness"
)

const (
	// bareName is the command name the lookup searches for.
	bareName = "opencode"
	// nativeDir is where the vendor's installer puts the binary, relative
	// to the home folder.
	nativeDir = ".opencode/bin"
	// npmPackage is the v2 package; `opencode-ai` is the v1 line and is
	// never offered (L0-11).
	npmPackage = "@opencode/cli"
	// callTimeout bounds one CLI call, and a whole AuthStatus: the Desktop
	// gives `agents --json`, which asks every module, 10 s in all.
	callTimeout = 5 * time.Second
	// pipeGrace bounds the wait for a call's output once it exited or was
	// killed.
	pipeGrace = time.Second
)

// pathKey is OpenCode's binary path key, agents.opencode.path.
var pathKey = config.AgentPathKey(string(ID))

// setup finds, installs and signs in to the OpenCode CLI.
type setup struct{}

// Binary is agents.opencode.path when it names a file, else the Env's
// finder (findBinary by default); "" when none finds it.
func (setup) Binary(e harness.Env) (string, string) {
	if e.Config != nil {
		if p := e.Config.AgentPath(string(ID)); p != "" {
			if info, err := os.Stat(p); err == nil && !info.IsDir() {
				return p, bareName
			}
		}
	}
	if o, ok := e.Overrides[ID]; ok && o.Binary != nil {
		p, err := o.Binary()
		if err != nil {
			return "", bareName
		}
		return p, bareName
	}
	return findBinary(), bareName
}

// InstallRecipe is the npm package and the vendor's installer. Homebrew's
// `opencode` is a formula, which Install (casks) cannot carry; a Homebrew
// install is updated through SetupCopy.Updates' "brew_formula".
func (setup) InstallRecipe() harness.Install {
	return harness.Install{NPM: npmPackage, Native: "curl -fsSL https://opencode.ai/v2/install | bash"}
}

func (setup) LoginArgv() []string { return []string{"opencode", "auth", "login"} }

// AuthStatus asks the CLI. No binary, or OpenCode 1, is not installed. A
// connected integration is signed in; with none, a model of any provider
// but OpenCode's own free ones (a key in the environment or the config, a
// local server) is too, else signed out. A call that fails, hangs
// (callTimeout) or answers in a shape this version does not know is
// unknown, never a guess. No credential is read: only how many
// integrations there are and the models' provider names. Every call runs
// --standalone, so none starts or joins OpenCode's shared background
// service (P9).
func (s setup) AuthStatus(ctx context.Context, e harness.Env) harness.AuthState {
	bin, _ := s.Binary(e)
	if bin == "" {
		return harness.AuthNotInstalled
	}
	ctx, cancel := callContext(ctx)
	defer cancel()
	out, err := run(ctx, bin, "--version")
	if err != nil {
		return harness.AuthUnknown
	}
	major, ok := majorVersion(out)
	if !ok {
		return harness.AuthUnknown
	}
	if major < 2 {
		return harness.AuthNotInstalled
	}
	out, err = run(ctx, bin, "auth", "list", "--format", "json", "--standalone")
	if err != nil {
		return harness.AuthUnknown
	}
	var integrations []struct{} // the count only
	if json.Unmarshal(out, &integrations) != nil || integrations == nil {
		return harness.AuthUnknown
	}
	if len(integrations) > 0 {
		return harness.AuthSignedIn
	}
	out, err = run(ctx, bin, "models", "--standalone")
	if err != nil {
		return harness.AuthUnknown
	}
	return modelsAuth(out)
}

// versionLine is `opencode --version`: "opencode v2.5.1", or a bare
// "1.19.6" from the v1 line.
var versionLine = regexp.MustCompile(`(?m)^(?:opencode )?v?(\d+)\.\d+`)

func majorVersion(out []byte) (int, bool) {
	m := versionLine.FindSubmatch(out)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(string(m[1]))
	return n, err == nil
}

// modelLine is one line of `opencode models`: provider/model.
var modelLine = regexp.MustCompile(`^([A-Za-z0-9._@-]+)/\S+$`)

// modelsAuth reads the sign-in from the models list when no integration is
// connected: OpenCode's own provider lists its free models to everyone, any
// other one is there only when it can be used.
func modelsAuth(out []byte) harness.AuthState {
	state := harness.AuthSignedOut
	for line := range strings.Lines(string(out)) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		m := modelLine.FindStringSubmatch(line)
		if m == nil {
			return harness.AuthUnknown
		}
		if m[1] != "opencode" {
			state = harness.AuthSignedIn
		}
	}
	return state
}

func callContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, callTimeout)
}

// run is the stdout of one bounded call of bin, in a process group of its
// own that is killed when ctx or callTimeout ends and once the call
// returned. It runs in the temporary folder, so no project's OpenCode
// config is picked up, with the tool folders ahead of PATH: an npm install
// starts through `node`.
func run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = os.TempDir()
	home, _ := os.UserHomeDir()
	dirs := append([]string{filepath.Dir(bin)}, searchDirs(os.Getenv("PATH"), home)...)
	cmd.Env = append(os.Environ(), "PATH="+strings.Join(dirs, string(filepath.ListSeparator)))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd) }
	cmd.WaitDelay = pipeGrace
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	err := cmd.Wait()
	_ = killGroup(cmd) // a child it left behind goes with it
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return out.Bytes(), err
}

// killGroup kills the call's whole process group; one already gone is not
// an error.
func killGroup(cmd *exec.Cmd) error {
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// loginPATH is the login shell's PATH, read once: a Mac app starts with a
// minimal one.
var loginPATH = sync.OnceValue(func() string {
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}
	return loginShellPATH(shell)
})

// loginShellPATH is the last line the login shell prints, after whatever
// its startup files do; "" when the shell fails. printenv prints it the
// same way under every shell (fish's $PATH is a list).
func loginShellPATH(shell string) string {
	out, err := run(context.Background(), shell, "-l", "-c", "/usr/bin/printenv PATH")
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// findBinary is the installed `opencode`; "" when there is none.
func findBinary() string {
	home, _ := os.UserHomeDir()
	return lookup(searchDirs(os.Getenv("PATH"), home), loginPATH)
}

// lookup is the first executable `opencode` in dirs, then in the login
// shell's PATH, which it asks for only when dirs have none.
func lookup(dirs []string, shellPATH func() string) string {
	if p := lookIn(dirs); p != "" {
		return p
	}
	return lookIn(absolute(shellPATH()))
}

func lookIn(dirs []string) string {
	for _, dir := range dirs {
		p := filepath.Join(dir, bareName)
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return p
		}
	}
	return ""
}

// searchDirs is path's absolute folders, then the native installer's, the
// Node version managers' and Homebrew's.
func searchDirs(path, home string) []string {
	dirs := absolute(path)
	if home != "" {
		dirs = append(dirs, filepath.Join(home, filepath.FromSlash(nativeDir)))
		nvm := filepath.Join(home, ".nvm", "versions", "node")
		if entries, err := os.ReadDir(nvm); err == nil {
			for i := len(entries) - 1; i >= 0; i-- {
				dirs = append(dirs, filepath.Join(nvm, entries[i].Name(), "bin"))
			}
		}
		dirs = append(dirs, filepath.Join(home, ".volta", "bin"), filepath.Join(home, ".fnm", "current", "bin"),
			filepath.Join(home, ".local", "bin"))
	}
	return append(dirs, "/opt/homebrew/bin", "/usr/local/bin")
}

func absolute(path string) []string {
	var dirs []string
	for _, dir := range filepath.SplitList(path) {
		if filepath.IsAbs(dir) {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}
