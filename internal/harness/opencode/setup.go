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
	// callTimeout bounds one CLI call (spec P15). AuthStatus's context
	// bounds it as a whole; Binary has no context, so its version calls
	// have this timeout alone.
	callTimeout = 5 * time.Second
	// pipeGrace bounds the wait for a call's output once it exited (a child
	// it left can hold the output open) or was killed.
	pipeGrace = time.Second
)

// graceKey carries a shorter pipe grace in a context, for tests.
type graceKey struct{}

func pipeGraceOf(ctx context.Context) time.Duration {
	if d, ok := ctx.Value(graceKey{}).(time.Duration); ok {
		return d
	}
	return pipeGrace
}

// pathKey is OpenCode's binary path key, agents.opencode.path.
var pathKey = config.AgentPathKey(string(ID))

// setup finds, installs and signs in to the OpenCode CLI.
type setup struct{}

// Binary is agents.opencode.path when it is an absolute path of a file, else
// the Env's finder (findBinary by default); "" when none finds it. OpenCode
// 1 is passed over at both, as if it were not installed. A relative path is
// passed over too: run starts the CLI from another folder than the caller's.
// The `--version` calls of its search are bounded by callTimeout, and by the
// context of e.LoginShell where a caller limits the lookup.
func (s setup) Binary(e harness.Env) (string, string) {
	ctx := context.Background()
	if e.LoginShell != nil {
		ctx = e.LoginShell.Ctx
	}
	return s.binary(ctx, e), bareName
}

func (setup) binary(ctx context.Context, e harness.Env) string {
	if e.Config != nil {
		if p := e.Config.AgentPath(string(ID)); filepath.IsAbs(p) {
			if info, err := os.Stat(p); err == nil && !info.IsDir() && !isV1(ctx, p) {
				return p
			}
		}
	}
	if o, ok := e.Overrides[ID]; ok && o.Binary != nil {
		p, err := o.Binary()
		if err != nil {
			return ""
		}
		return p
	}
	return findBinary(ctx, e.LoginShell)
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
// unknown, never a guess. No credential is read: only the integrations' ids
// and the models' provider names. Every call runs
// --standalone, so none starts or joins OpenCode's shared background
// service (P9). One call asks a candidate path `--version` at most once,
// a failure included; a later call asks again.
func (s setup) AuthStatus(ctx context.Context, e harness.Env) harness.AuthState {
	ctx = withVersionMemo(ctx)
	bin := s.binary(ctx, e)
	if bin == "" {
		return harness.AuthNotInstalled
	}
	major, ok := versions.major(ctx, bin)
	if !ok {
		return harness.AuthUnknown
	}
	if major < 2 {
		return harness.AuthNotInstalled
	}
	return authState(ctx, func(ctx context.Context, args ...string) ([]byte, error) { return run(ctx, bin, args...) })
}

// authState asks the CLI through call, which bounds each call itself.
func authState(ctx context.Context, call func(ctx context.Context, args ...string) ([]byte, error)) harness.AuthState {
	out, err := call(ctx, "auth", "list", "--format", "json", "--standalone")
	if err != nil {
		return harness.AuthUnknown
	}
	var integrations []struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(out, &integrations) != nil || integrations == nil {
		return harness.AuthUnknown
	}
	for _, i := range integrations {
		if i.ID == "" {
			return harness.AuthUnknown // null, an error, or another shape
		}
	}
	if len(integrations) > 0 {
		return harness.AuthSignedIn
	}
	out, err = call(ctx, "models", "--standalone")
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

// versionKey is one installed file: an upgrade in place changes its size or
// its modification time, and one behind a symlink its resolved path.
type versionKey struct {
	path  string
	size  int64
	mtime int64
}

// versionCache remembers the major version each binary answered.
type versionCache struct {
	mu     sync.Mutex
	majors map[versionKey]int
}

var versions = &versionCache{majors: map[versionKey]int{}}

// memoKey carries a versionMemo in a context.
type memoKey struct{}

// versionMemo is what one AuthStatus call learned of each path's version,
// a failure included, so the lookup's answer is not asked for again. It
// ends with the call: a failure is never remembered past it.
type versionMemo struct {
	mu      sync.Mutex
	results map[string]versionResult
}

type versionResult struct {
	major int
	ok    bool
}

func withVersionMemo(ctx context.Context) context.Context {
	return context.WithValue(ctx, memoKey{}, &versionMemo{results: map[string]versionResult{}})
}

func memoOf(ctx context.Context) *versionMemo {
	m, _ := ctx.Value(memoKey{}).(*versionMemo)
	return m
}

// major is bin's major version, asked once per installed file; false when
// the call fails or its answer is no version, which is not remembered
// beyond the AuthStatus call that asked (versionMemo).
func (c *versionCache) major(ctx context.Context, bin string) (int, bool) {
	if m := memoOf(ctx); m != nil {
		m.mu.Lock()
		r, ok := m.results[bin]
		m.mu.Unlock()
		if ok {
			return r.major, r.ok
		}
	}
	n, ok := c.ask(ctx, bin)
	if m := memoOf(ctx); m != nil {
		m.mu.Lock()
		m.results[bin] = versionResult{n, ok}
		m.mu.Unlock()
	}
	return n, ok
}

func (c *versionCache) ask(ctx context.Context, bin string) (int, bool) {
	key, keyed := keyOf(bin)
	if keyed {
		c.mu.Lock()
		n, ok := c.majors[key]
		c.mu.Unlock()
		if ok {
			return n, true
		}
	}
	out, err := run(ctx, bin, "--version")
	if err != nil {
		return 0, false
	}
	n, ok := majorVersion(out)
	if ok && keyed {
		c.mu.Lock()
		c.majors[key] = n
		c.mu.Unlock()
	}
	return n, ok
}

func keyOf(bin string) (versionKey, bool) {
	path, err := filepath.EvalSymlinks(bin)
	if err != nil {
		return versionKey{}, false
	}
	info, err := os.Stat(path)
	if err != nil {
		return versionKey{}, false
	}
	return versionKey{path: path, size: info.Size(), mtime: info.ModTime().UnixNano()}, true
}

// isV1 reports a binary that says it is older than OpenCode 2; one whose
// version cannot be read is not (AuthStatus calls that unknown).
func isV1(ctx context.Context, bin string) bool {
	n, ok := versions.major(ctx, bin)
	return ok && n < 2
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
// starts through `node`. Its environment and config folder are those of the AI
// call it is for (withBase), else this process's: Settings and a session ask
// about the owner's own OpenCode.
func run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	if base, ok := ctx.Value(baseKey{}).(callBase); ok {
		return runEnv(ctx, callEnv(ctx, base.env, bin, base.configDir), bin, args...)
	}
	return runEnv(ctx, append(os.Environ(), "PATH="+childPATH(bin)), bin, args...)
}

// childPATH is the PATH an `opencode` at bin runs with.
func childPATH(bin string) string {
	home, _ := os.UserHomeDir()
	dirs := append([]string{filepath.Dir(bin)}, searchDirs(os.Getenv("PATH"), home)...)
	return strings.Join(dirs, string(filepath.ListSeparator))
}

// runEnv is run with exactly env.
func runEnv(ctx context.Context, env []string, bin string, args ...string) ([]byte, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = os.TempDir()
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd) }
	cmd.WaitDelay = pipeGraceOf(ctx)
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
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil // it exited 0; only a child it left held the output open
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
	return loginShellPATH(context.Background(), loginShell())
})

func loginShell() string {
	if shell := os.Getenv("SHELL"); shell != "" {
		return shell
	}
	return "/bin/sh"
}

// loginShellPATH is the last line the login shell prints, after whatever
// its startup files do; "" when the shell fails. printenv prints it the
// same way under every shell (fish's $PATH is a list). The answer serves every
// call of this process, so the shell gets shellEnv alone, no call's own.
func loginShellPATH(ctx context.Context, shell string) string {
	out, err := runEnv(ctx, shellEnv(), shell, "-l", "-c", "/usr/bin/printenv PATH")
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// shellEnv is what a login shell needs of this process's environment to find
// and run its startup files. No key or token. Never nil: exec gives a nil
// environment the whole of this process's.
func shellEnv() []string {
	env := []string{}
	for _, name := range []string{"HOME", "USER", "LOGNAME", "SHELL", "PATH", "TMPDIR", "LANG", "LC_ALL", "LC_CTYPE", "ZDOTDIR", "XDG_CONFIG_HOME", dataHomeEnv} {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	return env
}

// findBinary is the installed `opencode`; "" when there is none. Under a
// limit the login shell ends with it, and its answer is not kept: one cut
// short must not stand for the whole process.
func findBinary(ctx context.Context, l *harness.LoginShellLimit) string {
	home, _ := os.UserHomeDir()
	return lookup(ctx, searchDirs(os.Getenv("PATH"), home), func() string {
		if l == nil {
			return within(ctx, loginPATH)
		}
		return loginPATHIn(l)
	})
}

// loginPATHIn is the PATH of a login shell of its own, ended at l.
func loginPATHIn(l *harness.LoginShellLimit) string {
	ctx, cancel := context.WithTimeout(l.Ctx, l.Timeout)
	defer cancel()
	return loginShellPATH(ctx, loginShell())
}

// lookup is the first executable `opencode` in dirs that is not OpenCode 1,
// then in the login shell's PATH, which it asks for only when dirs have
// none.
func lookup(ctx context.Context, dirs []string, shellPATH func() string) string {
	if p := lookIn(ctx, dirs); p != "" {
		return p
	}
	return lookIn(ctx, absolute(shellPATH()))
}

func lookIn(ctx context.Context, dirs []string) string {
	for _, dir := range dirs {
		p := filepath.Join(dir, bareName)
		info, err := os.Stat(p)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 || isV1(ctx, p) {
			continue
		}
		return p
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
