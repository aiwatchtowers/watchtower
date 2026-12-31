package gitbin

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/gittest"
	"watchtower/internal/proctest"
)

// Exec drops the inherited repository variables, keeps the process
// non-interactive, feeds stdin, and hands back stdout and trimmed stderr
// apart, with the exit code in an *exec.ExitError.
func TestExec_EnvironmentStdinAndExitCode(t *testing.T) {
	for _, key := range repositoryEnv {
		t.Setenv(key, "/elsewhere")
	}
	t.Setenv("WT_KEPT", "kept")
	script := `for k in ` + strings.Join(repositoryEnv, " ") + `; do eval "v=\${$k-unset}"; printf '%s|' "$v"; done; ` +
		`printf '%s|%s|%s|%s|%s|%s|' "$WT_KEPT" "$GIT_OPTIONAL_LOCKS" "$GIT_TERMINAL_PROMPT" "$GIT_EDITOR" "$GH_PROMPT_DISABLED" "$LC_ALL"; cat; echo '  oops  ' >&2; exit 3`
	out, stderr, err := Exec(context.Background(), t.TempDir(), []byte("in"), "/bin/sh", "-c", script)
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 3 {
		t.Fatalf("want exit 3, got %v", err)
	}
	if got, want := string(out), strings.Repeat("unset|", len(repositoryEnv))+"kept|0|0|true|1|C|in"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	if got := string(stderr); got != "oops" {
		t.Fatalf("stderr = %q, want trimmed %q", got, "oops")
	}
	if _, _, err := Exec(context.Background(), t.TempDir(), nil, "/bin/sh", "-c", "exit 0"); err != nil {
		t.Fatalf("clean run: %v", err)
	}
	if _, _, err := Exec(context.Background(), t.TempDir(), nil, "/nonexistent/git"); err == nil || strings.Contains(err.Error(), "exit status") {
		t.Fatalf("a binary that cannot start is not an exit status: %v", err)
	}
	// A tool missing from PATH stays exec.ErrNotFound (the check's "gh CLI
	// not found" note depends on it).
	if _, _, err := Exec(context.Background(), t.TempDir(), nil, "wt-no-such-binary"); !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("a missing tool must be exec.ErrNotFound, got %v", err)
	}
}

// plantFilter makes every *.txt of the repository at dir go through a
// filter driver named in its own config whose commands leave a marker
// file; it returns the marker's path. A filter driver is a command a
// background status or ls-files would otherwise run.
func plantFilter(t *testing.T, bin, dir string) string {
	t.Helper()
	marker := filepath.Join(t.TempDir(), "filter-ran")
	script := filepath.Join(t.TempDir(), "planted")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+marker+"'\ncat\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, kv := range [][2]string{{"filter.planted.clean", script}, {"filter.planted.process", script}, {"filter.planted.required", "true"}} {
		if out, _, err := Exec(context.Background(), dir, nil, bin, "config", kv[0], kv[1]); err != nil {
			t.Fatalf("git config %s: %v %s", kv[0], err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte("*.txt filter=planted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return marker
}

// plantedFilterRepo is a repository whose own config names a filter driver
// (and an lfs extension) for a file edited to the same size since its
// commit — only hashing the content, the clean filter's moment, tells — and
// whose owner's global config names the lfs driver. marker appears when the
// planted driver runs.
func plantedFilterRepo(t *testing.T, bin string) (dir, marker string) {
	t.Helper()
	global := filepath.Join(t.TempDir(), "gitconfig")
	mustNoErr(t, os.WriteFile(global, []byte("[filter \"lfs\"]\n\tclean = git-lfs clean -- %f\n"), 0o644))
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir = t.TempDir()
	mustGit(t, bin, dir, "init", "-q")
	mustNoErr(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644))
	mustGit(t, bin, dir, "add", "a.txt")
	mustGit(t, bin, dir, "-c", "user.email=a@example.com", "-c", "user.name=a", "commit", "-qm", "i")
	marker = plantFilter(t, bin, dir)
	mustGit(t, bin, dir, "config", "lfs.extension.planted.clean", "planted %f")
	mustNoErr(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("b\n"), 0o644))
	return dir, marker
}

// mustNoErr fails the test on err.
func mustNoErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// mustGit runs git in dir and fails the test on an error.
func mustGit(t *testing.T, bin, dir string, args ...string) {
	t.Helper()
	if _, stderr, err := Exec(context.Background(), dir, nil, bin, args...); err != nil {
		t.Fatalf("git %v: %v %s", args, err, stderr)
	}
}

// A read through ReadArgsIn runs no filter driver the folder's config names
// (clean, process; `required` lifted so the read still answers), while a
// driver from the owner's global config is left alone.
func TestReadArgsIn_BlanksTheFoldersFilterDrivers(t *testing.T) {
	bin, ok := Locate()
	if !ok {
		t.Skip("no git")
	}
	dir, marker := plantedFilterRepo(t, bin)

	argv, err := ReadArgsIn(context.Background(), bin, dir, "status", "--porcelain")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	for _, want := range []string{
		"-c filter.planted.clean=", "-c filter.planted.process=", "-c filter.planted.required=false",
		"-c lfs.extension.planted.clean=",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("argv %q lacks %q", joined, want)
		}
	}
	if strings.Contains(joined, "filter.lfs") || strings.Contains(joined, "lfs.extension.planted.required") {
		t.Errorf("argv %q blanks the owner's global lfs driver or lifts an extension", joined)
	}
	if !strings.HasSuffix(joined, " status --porcelain") {
		t.Errorf("argv %q does not end with the subcommand", joined)
	}
	for _, args := range [][]string{{"status", "--porcelain"}, {"diff", "--stat"}, {"ls-files", "-z", "--cached", "--others", "--modified"}} {
		read, err := ReadArgsIn(context.Background(), bin, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		mustGit(t, bin, dir, read...)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("a filter driver from the folder's config ran")
	}

	// A subcommand that reads no file content lists nothing.
	plain, err := ReadArgsIn(context.Background(), bin, dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(plain, " "), strings.Join(ReadArgs("rev-parse", "HEAD"), " "); got != want {
		t.Errorf("rev-parse argv = %q, want %q", got, want)
	}
}

func TestReadsContent(t *testing.T) {
	for args, want := range map[string]bool{
		"status --porcelain": true, "ls-files -z": true, "check-ignore --stdin": true, "diff a b": true,
		"log -p a..b": true, "log -1 --format=%ct": false, "rev-parse HEAD": false, "branch --list": false,
		"remote get-url origin": false, "": false,
	} {
		if got := readsContent(strings.Fields(args)); got != want {
			t.Errorf("readsContent(%q) = %v, want %v", args, got, want)
		}
	}
}

// No filter configured: ReadArgsIn is ReadArgs.
func TestReadArgsIn_NoFilterIsReadArgs(t *testing.T) {
	bin, ok := Locate()
	if !ok {
		t.Skip("no git")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	if _, stderr, err := Exec(context.Background(), dir, nil, bin, "init", "-q"); err != nil {
		t.Fatalf("git init: %v %s", err, stderr)
	}
	argv, err := ReadArgsIn(context.Background(), bin, dir, "status")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(argv, " "), strings.Join(ReadArgs("status"), " "); got != want {
		t.Fatalf("argv = %q, want %q", got, want)
	}
}

func TestReadsContent_AddAndPatchDiffTree(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"add", "-A"}, true},
		{[]string{"write-tree"}, true},
		{[]string{"diff-tree", "-r", "-p", "a", "b"}, true},
		{[]string{"diff-tree", "-r", "--name-status", "a", "b"}, false},
		{[]string{"read-tree", "HEAD"}, false},
	} {
		if got := readsContent(tc.args); got != tc.want {
			t.Errorf("readsContent(%v) = %v, want %v", tc.args, got, tc.want)
		}
	}
}

// apply reads and writes work-tree files and hash-object hashes one, both
// through the folder's filter drivers (REVIEW-05).
func TestReadsContent_ApplyAndHashObject(t *testing.T) {
	for _, args := range [][]string{{"apply", "--check", "-R", "p"}, {"apply", "-R", "p"}, {"hash-object", "--", "a"}} {
		if !readsContent(args) {
			t.Errorf("readsContent(%v) = false, want true", args)
		}
	}
}

func TestExecEnv_KeepsCallerIndexDropsInherited(t *testing.T) {
	t.Setenv("GIT_INDEX_FILE", "/inherited/index")
	out, _, err := ExecEnv(context.Background(), t.TempDir(), []string{"GIT_INDEX_FILE=/caller/index"}, nil,
		"/bin/sh", "-c", `printf %s "$GIT_INDEX_FILE"`)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "/caller/index" {
		t.Fatalf("GIT_INDEX_FILE = %q, want the caller's", out)
	}
	out, _, err = Exec(context.Background(), t.TempDir(), nil, "/bin/sh", "-c", `printf %s "${GIT_INDEX_FILE-unset}"`)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "unset" {
		t.Fatalf("Exec leaked the inherited GIT_INDEX_FILE: %q", out)
	}
}

// ExecFetch keeps the network side of a fetch from asking anyone, on top of
// Exec's environment, and FetchArgs clears every credential helper.
func TestExecFetch_NoPromptEnvironment(t *testing.T) {
	t.Setenv("GIT_ASKPASS", "/inherited/askpass")
	t.Setenv("SSH_AUTH_SOCK", "/inherited/agent")
	t.Setenv("SSH_ASKPASS", "/inherited/askpass")
	t.Setenv("GIT_DIR", "/elsewhere")
	script := `printf '%s|%s|%s|%s|%s|%s|%s|%s' "$GIT_SSH_COMMAND" "${GIT_ASKPASS-unset}" "${SSH_ASKPASS-unset}" ` +
		`"$SSH_ASKPASS_REQUIRE" "${GIT_PROXY_COMMAND-unset}" "$GIT_ALLOW_PROTOCOL" "$GIT_TERMINAL_PROMPT" "${GIT_DIR-unset}"`
	out, _, err := ExecFetch(context.Background(), t.TempDir(), false, "/bin/sh", "-c", script)
	if err != nil {
		t.Fatal(err)
	}
	want := "ssh -o BatchMode=yes -o ConnectTimeout=10|||never||git:http:https:ssh|0|unset"
	if got := string(out); got != want {
		t.Fatalf("env = %q, want %q", got, want)
	}
	out, _, err = ExecFetch(context.Background(), t.TempDir(), true, "/bin/sh", "-c", `printf '%s|%s' "$GIT_SSH_COMMAND" "${SSH_AUTH_SOCK-unset}"`)
	if err != nil {
		t.Fatal(err)
	}
	want = "ssh -o BatchMode=yes -o ConnectTimeout=10 -o IdentityAgent=none -o ProxyJump=none -o ProxyCommand=none" +
		" -o 'IgnoreUnknown=*' -o UseKeychain=no|"
	if got := string(out); got != want {
		t.Fatalf("unattended env = %q, want %q (no ssh agent, no Keychain)", got, want)
	}
	args := FetchArgs("fetch", "origin")
	if got := strings.Join(args, " "); !strings.Contains(got, "-c credential.helper= ") || !strings.Contains(got, "-c core.alternateRefsCommand=true ") || !strings.HasSuffix(got, " fetch origin") {
		t.Fatalf("FetchArgs = %q", got)
	}
}

// startedChild runs call(ctx, script) in the background, where script starts
// a long sleep in the background, hands its pid over a FIFO and waits for
// it. It returns the sleep's pid once the script has started it, the cancel
// that ends ctx, and the call's error.
func startedChild(t *testing.T, ctx context.Context, call func(ctx context.Context, script, fifo string) error) (pid int, cancel context.CancelFunc, result <-chan error) {
	t.Helper()
	fifo := filepath.Join(t.TempDir(), "pid")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithCancel(ctx)
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- call(ctx, `sleep 1000000 & echo $! > "$1"; wait`, fifo) }()
	raw, err := os.ReadFile(fifo) // opens once the script does, ends at its close
	if err != nil {
		t.Fatal(err)
	}
	pid, err = strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	return pid, cancel, done
}

// A fetch cut off by its context is killed with its whole process group:
// a child it started does not outlive it.
func TestExecFetch_KillsTheProcessGroup(t *testing.T) {
	pid, cancel, result := startedChild(t, context.Background(), func(ctx context.Context, script, fifo string) error {
		_, _, err := ExecFetch(ctx, t.TempDir(), false, "/bin/sh", "-c", script, "sh", fifo)
		return err
	})
	cancel()
	if err := <-result; err == nil {
		t.Fatal("want the cut-off run to fail")
	}
	// A child that outlived its group's kill sleeps on, and this hangs until
	// go test -timeout.
	proctest.WaitProcessExit(t, pid)
}

// Under WithProcessGroup an Exec whose context ends kills the whole group —
// a child the process started included — and waits, so nothing outlives the
// call. A group left alive would keep the shell's wait, and Exec, running.
func TestExec_WithProcessGroupReapsChildrenOnTimeout(t *testing.T) {
	dir := t.TempDir()
	pid, cancel, result := startedChild(t, WithProcessGroup(context.Background()), func(ctx context.Context, script, fifo string) error {
		_, _, err := Exec(ctx, dir, nil, "/bin/sh", "-c", script, "sh", fifo)
		return err
	})
	cancel()
	if err := <-result; err == nil {
		t.Fatal("a cut-off run reported success")
	}
	// A child that outlived its group's kill sleeps on, and this hangs until
	// go test -timeout.
	proctest.WaitProcessExit(t, pid)
}

// WithGracefulStop asks the group to end before it kills it; nobody else's
// process gets the chance. The loop keeps the shell there for its signal when
// the sleep goes first.
func TestExec_WithGracefulStopAsksTheGroupFirst(t *testing.T) {
	for _, c := range []struct {
		name string
		ctx  context.Context
		want bool
	}{
		{"graceful", WithGracefulStop(context.Background(), time.Minute), true},
		{"process group", WithProcessGroup(context.Background()), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			pid, cancel, result := startedChild(t, c.ctx, func(ctx context.Context, script, fifo string) error {
				// Not before the sleep is forked, which would catch the signal
				// with the shell's trap until it is a sleep.
				script = strings.Replace(script, "&", "& trap 'echo > asked; exit 1' TERM;", 1) + "; while :; do :; done"
				_, _, err := Exec(ctx, dir, nil, "/bin/sh", "-c", script, "sh", fifo)
				return err
			})
			cancel()
			if err := <-result; err == nil {
				t.Fatal("a cut-off run reported success")
			}
			proctest.WaitProcessExit(t, pid)
			if _, err := os.Stat(filepath.Join(dir, "asked")); (err == nil) != c.want {
				t.Fatalf("asked to end = %v, want %v", err == nil, c.want)
			}
		})
	}
}

// A group that does not end when asked is killed after the grace.
func TestExec_WithGracefulStopKillsAGroupThatStays(t *testing.T) {
	dir := t.TempDir()
	pid, cancel, result := startedChild(t, WithGracefulStop(context.Background(), time.Millisecond), func(ctx context.Context, script, fifo string) error {
		_, _, err := Exec(ctx, dir, nil, "/bin/sh", "-c", "trap '' TERM; "+script, "sh", fifo)
		return err
	})
	cancel()
	if err := <-result; err == nil {
		t.Fatal("a cut-off run reported success")
	}
	proctest.WaitProcessExit(t, pid)
}

// orphanedChild runs a shell under ctx whose child ignores the request to end
// and does then once the shell has died of it. It cuts the run off when the
// child is there, and returns when the run has.
func orphanedChild(t *testing.T, ctx context.Context, dir, then string) (pid int) {
	t.Helper()
	for _, name := range []string{"ready", "parent"} {
		if err := syscall.Mkfifo(filepath.Join(dir, name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		// The shell alone holds parent open for writing: it reads as ended when
		// the shell has.
		_, _, err := Exec(ctx, dir, nil, "/bin/sh", "-c",
			`exec 3<>parent; /bin/sh -c 'trap "" TERM; exec 4<parent 3>&-; echo $$ >ready; read x <&4; '"$1" & wait`, "sh", then)
		result <- err
	}()
	raw, err := os.ReadFile(filepath.Join(dir, "ready"))
	if err != nil {
		t.Fatal(err)
	}
	if pid, err = strconv.Atoi(strings.TrimSpace(string(raw))); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		proctest.WaitProcessExit(t, pid)
	})
	cancel()
	if err := <-result; err == nil {
		t.Fatal("a cut-off run reported success")
	}
	return pid
}

// The grace is the whole group's: a git that a hook runs removes its lock file
// also when the command that started the hook has ended before it. The run waits
// for that and no longer.
func TestExec_WithGracefulStopWaitsForTheGroup(t *testing.T) {
	const grace = time.Hour
	for name, ctx := range map[string]context.Context{
		"pipes": context.Background(),
		"files": WithOutputFiles(context.Background()),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			lock := filepath.Join(dir, "index.lock")
			mustNoErr(t, os.WriteFile(lock, nil, 0o600))
			orphanedChild(t, WithGracefulStop(ctx, grace), dir, "rm index.lock")
			if _, err := os.Stat(lock); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the lock file is still there: %v", err)
			}
		})
	}
}

// What is left of the group after the grace is killed.
func TestExec_WithGracefulStopKillsAnOrphanThatStays(t *testing.T) {
	ctx := WithGracefulStop(WithOutputFiles(context.Background()), 20*time.Millisecond)
	pid := orphanedChild(t, ctx, t.TempDir(), "exec sleep 1000000")
	// A child that was not killed sleeps on, and this hangs until go test -timeout.
	proctest.WaitProcessExit(t, pid)
}

// A process that still has the output open when the command ends turns a good
// run into exec.ErrWaitDelay, with an output that may be cut short. Under
// WithOutputFiles nothing has to be waited for: the output is whole.
func TestExec_WithOutputFilesNeedsNoEndOfOutput(t *testing.T) {
	sh := gittest.LeavesOutputOpen(t, "/bin/sh")
	ctx := WithOutputFiles(context.Background())
	big := strings.Repeat("0123456789abcdef", 1<<16) // more than a pipe holds
	out, errOut, err := Exec(ctx, t.TempDir(), []byte(big), sh, "-c", "cat; echo ' said ' >&2")
	mustNoErr(t, err)
	if string(out) != big {
		t.Fatalf("stdout has %d bytes, want the %d of stdin", len(out), len(big))
	}
	if string(errOut) != "said" {
		t.Fatalf("stderr = %q, want %q", errOut, "said")
	}

	out, errOut, err = Exec(ctx, t.TempDir(), nil, sh, "-c", "cat; echo part; echo why >&2; exit 3")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 || string(out) != "part\n" || string(errOut) != "why" {
		t.Fatalf("a failed run = %q, %q, %v; want its output and exit code 3", out, errOut, err)
	}
}

// WithProcessGroup kills the whole group under WithOutputFiles too. The run no
// longer waits for a child's end of output, so the child may still be ending.
func TestExec_WithOutputFilesKillsTheProcessGroup(t *testing.T) {
	dir := t.TempDir()
	pid, cancel, result := startedChild(t, WithOutputFiles(WithProcessGroup(context.Background())), func(ctx context.Context, script, fifo string) error {
		_, _, err := Exec(ctx, dir, nil, "/bin/sh", "-c", script, "sh", fifo)
		return err
	})
	cancel()
	if err := <-result; err == nil {
		t.Fatal("a cut-off run reported success")
	}
	proctest.WaitProcessExit(t, pid)
}

// Without a place for the files nothing runs.
func TestExec_WithOutputFilesNoTempDir(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", filepath.Join(dir, "gone"))
	_, _, err := Exec(WithOutputFiles(context.Background()), dir, nil, "/bin/sh", "-c", "echo > ran")
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want one that says the directory is gone", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Fatal("the command ran")
	}
}

// ExecOwnerNetwork never prompts (no terminal, no askpass, ssh in batch
// mode) but keeps the owner's ssh agent, and its argv clears every
// credential helper before naming gh as the only one, with no hook and no
// fsmonitor.
func TestExecOwnerNetwork_CredentialsAndNoPrompt(t *testing.T) {
	t.Setenv("GIT_ASKPASS", "/inherited/askpass")
	t.Setenv("SSH_ASKPASS", "/inherited/askpass")
	t.Setenv("SSH_AUTH_SOCK", "/owner/agent")
	t.Setenv("GIT_DIR", "/elsewhere")
	fake := filepath.Join(t.TempDir(), "git")
	script := "#!/bin/sh\nprintf '%s|%s|%s|%s|%s|%s|%s|%s\\n' \"$GIT_SSH_COMMAND\" \"${GIT_ASKPASS-unset}\" \"${SSH_ASKPASS-unset}\" " +
		"\"$SSH_ASKPASS_REQUIRE\" \"$GIT_ALLOW_PROTOCOL\" \"$GIT_TERMINAL_PROMPT\" \"${SSH_AUTH_SOCK-unset}\" \"${GIT_DIR-unset}\"\n" +
		"for a in \"$@\"; do printf '%s\\n' \"$a\"; done\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	out, _, err := ExecOwnerNetwork(context.Background(), t.TempDir(), "/opt/my tools/gh", fake, "push", "origin", "HEAD:refs/heads/x")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	wantEnv := "ssh -o BatchMode=yes -o ConnectTimeout=10|||never|git:http:https:ssh:file|0|/owner/agent|unset"
	if lines[0] != wantEnv {
		t.Fatalf("env = %q, want %q", lines[0], wantEnv)
	}
	argv := strings.Join(lines[1:], " ")
	for _, want := range []string{
		"-c core.hooksPath=/dev/null", "-c core.fsmonitor=false",
		"-c credential.helper= -c credential.helper=!'/opt/my tools/gh' auth git-credential",
		"-c core.alternateRefsCommand=true",
	} {
		if !strings.Contains(argv, want) {
			t.Errorf("argv %q lacks %q", argv, want)
		}
	}
	if !strings.HasSuffix(argv, " push origin HEAD:refs/heads/x") {
		t.Errorf("argv %q does not end with the call's own args", argv)
	}
	if got := ownerNetworkArgs("gh", "fetch")[len(readConfig)+3]; got != "credential.helper=!gh auth git-credential" {
		t.Errorf("a bare gh is not quoted: %q", got)
	}
}

// ExecOwnerPush runs as the owner's own push would — the repository's hooks
// and the configured credential helpers stay — but never prompts, and
// no fsmonitor command runs.
func TestExecOwnerPush_KeepsHelpersNeverPrompts(t *testing.T) {
	noSSHSettings(t)
	t.Setenv("GIT_ASKPASS", "/inherited/askpass")
	t.Setenv("SSH_ASKPASS", "/inherited/askpass")
	t.Setenv("SSH_AUTH_SOCK", "/owner/agent")
	t.Setenv("GIT_DIR", "/elsewhere")
	fake := filepath.Join(t.TempDir(), "git")
	script := "#!/bin/sh\ncase \"$*\" in *sshcommand*) exit 1;; esac\nprintf '%s|%s|%s|%s|%s|%s|%s|%s|%s\\n' \"$GIT_SSH_COMMAND\" \"${GIT_ASKPASS-unset}\" \"${SSH_ASKPASS-unset}\" " +
		"\"$SSH_ASKPASS_REQUIRE\" \"${GIT_PROXY_COMMAND-unset}\" \"$GIT_ALLOW_PROTOCOL\" \"$GIT_TERMINAL_PROMPT\" \"${SSH_AUTH_SOCK-unset}\" \"${GIT_DIR-unset}\"\n" +
		"for a in \"$@\"; do printf '%s\\n' \"$a\"; done\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	args := []string{"push", "--porcelain", "origin", "abc:refs/heads/main"}
	out, _, err := ExecOwnerPush(context.Background(), t.TempDir(), fake, args...)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	wantEnv := "ssh -o BatchMode=yes -o ConnectTimeout=10|||never||git:http:https:ssh:file|0|/owner/agent|unset"
	if lines[0] != wantEnv {
		t.Errorf("env = %q, want %q", lines[0], wantEnv)
	}
	if want := OwnerArgs(args...); !slices.Equal(lines[1:], want) {
		t.Errorf("argv = %q, want OwnerArgs %q", lines[1:], want)
	}
	if argv := strings.Join(lines[1:], " "); strings.Contains(argv, "credential.helper") || strings.Contains(argv, "core.hooksPath") {
		t.Errorf("argv %q drops the owner's helpers or hooks", argv)
	}
}

// An owner's push cut off by its context is killed with its whole process
// group, the hook's children included.
func TestExecOwnerPush_KillsTheProcessGroup(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "git")
	// The fake skips OwnerArgs' -c pairs and runs the script it is given.
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nwhile [ \"$1\" = -c ]; do shift 2; done\n[ \"$1\" = config ] && exit 1\nexec /bin/sh -c \"$1\" sh \"$2\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	pid, cancel, result := startedChild(t, context.Background(), func(ctx context.Context, script, fifo string) error {
		_, _, err := ExecOwnerPush(ctx, t.TempDir(), fake, script, fifo)
		return err
	})
	cancel()
	if err := <-result; err == nil {
		t.Fatal("want the cut-off run to fail")
	}
	proctest.WaitProcessExit(t, pid)
}

// A push names its target a second time as a command-line-only remote, so
// git (2.56+) finds no unique configured remote of that URL whose
// remote-tracking refs it would update; other calls gain no remote.
func TestOwnerNetworkArgs_PushTargetIsNeverAUniqueRemote(t *testing.T) {
	const guard = "remote." + pushGuardRemote + ".url="
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"push", "--quiet", "--force-with-lease=refs/heads/b:", "https://example.com/r.git", "HEAD:refs/heads/b"}, guard + "https://example.com/r.git"},
		{[]string{"push", "--quiet", "/srv/r.git", "--delete", "refs/heads/b"}, guard + "/srv/r.git"},
		{[]string{"fetch", "--quiet", "https://example.com/r.git", "abc"}, ""},
		{[]string{"ls-remote", "https://example.com/r.git"}, ""},
		{[]string{"push", "--quiet"}, ""},
	} {
		argv := ownerNetworkArgs("gh", c.args...)
		var got string
		for _, a := range argv[:len(argv)-len(c.args)] {
			if strings.HasPrefix(a, "remote.") {
				got = a
			}
		}
		if got != c.want {
			t.Errorf("%v: guard %q, want %q", c.args, got, c.want)
		}
		if !slices.Equal(argv[len(argv)-len(c.args):], c.args) {
			t.Errorf("%v: argv %q does not end with the call's own args", c.args, argv)
		}
	}
}

// An owner's network call cut off by its context is killed with its whole
// process group.
func TestExecOwnerNetwork_KillsTheProcessGroup(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "git")
	// The fake skips ownerNetworkArgs' -c pairs and runs the script it is given.
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nwhile [ \"$1\" = -c ]; do shift 2; done\nexec /bin/sh -c \"$1\" sh \"$2\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	pid, cancel, result := startedChild(t, context.Background(), func(ctx context.Context, script, fifo string) error {
		_, _, err := ExecOwnerNetwork(ctx, t.TempDir(), "gh", fake, script, fifo)
		return err
	})
	cancel()
	if err := <-result; err == nil {
		t.Fatal("want the cut-off run to fail")
	}
	// A child that outlived its group's kill sleeps on, and this hangs until
	// go test -timeout.
	proctest.WaitProcessExit(t, pid)
}

// TestBackgroundWriteArgsIn_NoHookAndNoFilter (#2402): a write Watchtower
// runs on its own runs no hook (a reference-transaction hook on update-ref
// included) and no fsmonitor; one that inspects the work tree (worktree
// remove) or writes its files (a spare's read-tree, a claim's checkout)
// also blanks the folder's filter drivers. Other writes list no config.
func TestBackgroundWriteArgsIn_NoHookAndNoFilter(t *testing.T) {
	bin, ok := Locate()
	if !ok {
		t.Skip("no git")
	}
	dir, _ := plantedFilterRepo(t, bin)
	wt := filepath.Join(t.TempDir(), "wt")
	mustGit(t, bin, dir, "worktree", "add", "-q", "--detach", wt)
	for _, args := range [][]string{
		{"update-ref", "-d", "refs/heads/x", "abc"},
		{"config", "--remove-section", "branch.x"},
		{"worktree", "unlock", wt},
		{"worktree", "remove", wt},
		{"read-tree", "-m", "-u", "HEAD"},
		{"checkout", "-q", "-b", "wt/x", "HEAD"},
	} {
		argv, err := BackgroundWriteArgsIn(context.Background(), bin, dir, "", args...)
		if err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(argv, " ")
		for _, want := range []string{"-c core.hooksPath=/dev/null", "-c core.fsmonitor=false"} {
			if !strings.Contains(joined, want) {
				t.Errorf("argv %q lacks %q", joined, want)
			}
		}
		if !strings.HasSuffix(joined, " "+strings.Join(args, " ")) {
			t.Errorf("argv %q does not end with the subcommand", joined)
		}
		blanks := strings.Contains(joined, "-c filter.planted.clean=")
		if want := args[0] == "worktree" && args[1] == "remove" || args[0] == "read-tree" || args[0] == "checkout"; blanks != want {
			t.Errorf("argv %q: filters blanked %v, want %v", joined, blanks, want)
		}
	}
}

// TestBackgroundWriteArgsIn_TargetWorktreesOwnFilters (#2402 fix round 2,
// R2-2): `worktree remove` checks the target worktree with the config it
// sees — its own config.worktree included — so a filter driver defined
// only there is blanked too, beside the folder's.
func TestBackgroundWriteArgsIn_TargetWorktreesOwnFilters(t *testing.T) {
	bin, ok := Locate()
	if !ok {
		t.Skip("no git")
	}
	dir, _ := plantedFilterRepo(t, bin)
	mustGit(t, bin, dir, "config", "extensions.worktreeConfig", "true")
	wt := filepath.Join(t.TempDir(), "wt")
	mustGit(t, bin, dir, "worktree", "add", "-q", "--detach", wt)
	mustGit(t, bin, wt, "config", "--worktree", "filter.only-here.clean", "touch /nonexistent/x")

	argv, err := BackgroundWriteArgsIn(context.Background(), bin, dir, "", "worktree", "remove", wt)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	for _, want := range []string{"-c filter.only-here.clean=", "-c filter.only-here.required=false",
		"-c filter.planted.clean="} {
		if !strings.Contains(joined, want) {
			t.Errorf("argv %q lacks %q", joined, want)
		}
	}
	if strings.Count(joined, "-c filter.planted.clean=") != 1 {
		t.Errorf("argv %q blanks one key twice", joined)
	}
}

// TestBackgroundWriteArgsIn_NamesTheGitDir (#2402 fix round 2, R2-3): a
// background write given the repository it was checked against names it
// (--git-dir) after the guard, never discovering it from the folder again.
func TestBackgroundWriteArgsIn_NamesTheGitDir(t *testing.T) {
	bin, ok := Locate()
	if !ok {
		t.Skip("no git")
	}
	dir, _ := plantedFilterRepo(t, bin)
	argv, err := BackgroundWriteArgsIn(context.Background(), bin, dir, "/repo/.git", "update-ref", "-d", "refs/heads/x", "abc")
	if err != nil {
		t.Fatal(err)
	}
	if joined := strings.Join(argv, " "); !strings.HasSuffix(joined, " --git-dir=/repo/.git update-ref -d refs/heads/x abc") ||
		!strings.Contains(joined, "-c core.hooksPath=/dev/null") {
		t.Fatalf("argv %q", joined)
	}
}

// TestBackgroundWriteArgsIn_GoneTargetKeepsTheFoldersGuard (final review
// residual R1): `worktree remove` of a worktree whose directory is gone has
// no checkout for a filter to run in, so only the target's filter lookup is
// skipped — the folder's filters stay blanked and hooks stay off; a target
// that exists but cannot be read still refuses the write.
func TestBackgroundWriteArgsIn_GoneTargetKeepsTheFoldersGuard(t *testing.T) {
	bin, ok := Locate()
	if !ok {
		t.Skip("no git")
	}
	dir, _ := plantedFilterRepo(t, bin)
	gone := filepath.Join(t.TempDir(), "gone")
	argv, err := BackgroundWriteArgsIn(context.Background(), bin, dir, "", "worktree", "remove", gone)
	if err != nil {
		t.Fatalf("gone target: %v", err)
	}
	joined := strings.Join(argv, " ")
	for _, want := range []string{"-c filter.planted.clean=", "-c core.hooksPath=/dev/null"} {
		if !strings.Contains(joined, want) {
			t.Errorf("argv %q lacks %q", joined, want)
		}
	}
	if os.Getuid() == 0 {
		return
	}
	parent := t.TempDir()
	if err := os.Mkdir(filepath.Join(parent, "wt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
	if _, err := BackgroundWriteArgsIn(context.Background(), bin, dir, "", "worktree", "remove", filepath.Join(parent, "wt")); err == nil {
		t.Fatal("an unreadable target did not refuse the write")
	}
}

// TestBackgroundWriteArgsIn_GoneTargetOfANamedRepositoryRefuses (final
// review residual Q1): the gone-target skip is for a write that names no
// repository (an unattended session apply). One that names the repository
// it checked (the repository pass) still refuses a target that vanished
// since its re-check — an unmounted checkout — rather than let git drop it.
func TestBackgroundWriteArgsIn_GoneTargetOfANamedRepositoryRefuses(t *testing.T) {
	bin, ok := Locate()
	if !ok {
		t.Skip("no git")
	}
	dir, _ := plantedFilterRepo(t, bin)
	gone := filepath.Join(t.TempDir(), "gone")
	if _, err := BackgroundWriteArgsIn(context.Background(), bin, dir, filepath.Join(dir, ".git"), "worktree", "remove", gone); err == nil {
		t.Fatal("a named repository's gone target did not refuse the write")
	}
}

// TestGitbin_PinnedFilterOverridesCoverConfigWorktree (#2414 item 10): a
// background write that names its repository lists the filter drivers it
// blanks from that repository — the folder's from the named git dir, the
// target's from the target's admin dir under it, its config.worktree
// included — never from whatever the target's checkout points at now. A
// checkout swapped after the caller looked at it (here its .git file
// pointing at another repository, as a remounted volume could) still has
// the filter recorded in its admin dir blanked; a target no admin dir
// records is refused.
func TestGitbin_PinnedFilterOverridesCoverConfigWorktree(t *testing.T) {
	bin, ok := Locate()
	if !ok {
		t.Skip("no git")
	}
	dir, _ := plantedFilterRepo(t, bin)
	mustGit(t, bin, dir, "config", "extensions.worktreeConfig", "true")
	wt := filepath.Join(t.TempDir(), "wt")
	mustGit(t, bin, dir, "worktree", "add", "-q", "--detach", wt)
	mustGit(t, bin, wt, "config", "--worktree", "filter.only-here.clean", "touch /nonexistent/x")
	other := t.TempDir()
	mustGit(t, bin, other, "init", "-q")
	mustNoErr(t, os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+filepath.Join(other, ".git")+"\n"), 0o644))
	gitDir := filepath.Join(dir, ".git")

	argv, err := BackgroundWriteArgsIn(context.Background(), bin, dir, gitDir, "worktree", "remove", wt)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	for _, want := range []string{"-c filter.only-here.clean=", "-c filter.only-here.required=false",
		"-c filter.planted.clean=", "--git-dir=" + gitDir + " worktree remove " + wt} {
		if !strings.Contains(joined, want) {
			t.Errorf("argv %q lacks %q", joined, want)
		}
	}
	// Unpinned, the same swapped checkout hides its own filter: the pin
	// is what finds it.
	argv, err = BackgroundWriteArgsIn(context.Background(), bin, dir, "", "worktree", "remove", wt)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(argv, " "), "filter.only-here") {
		t.Fatal("the unpinned listing saw the admin dir's config.worktree; the test does not exercise the pin")
	}
	stray := t.TempDir()
	if _, err := BackgroundWriteArgsIn(context.Background(), bin, dir, gitDir, "worktree", "remove", stray); !errors.Is(err, ErrFilterGuard) {
		t.Fatalf("a target no admin dir records: err = %v, want ErrFilterGuard", err)
	}
}

// TestReadArgsInGitDir_ListsThePinnedDirsFilters (#2414 item 10, fix round
// 1): a pinned read blanks the filter drivers of the git dir it names, its
// config.worktree included, not those of the folder it runs in; a pinned
// read naming no git dir is refused.
func TestReadArgsInGitDir_ListsThePinnedDirsFilters(t *testing.T) {
	bin, ok := Locate()
	if !ok {
		t.Skip("no git")
	}
	dir, _ := plantedFilterRepo(t, bin)
	pinned := t.TempDir()
	mustGit(t, bin, pinned, "init", "-q")
	mustGit(t, bin, pinned, "config", "extensions.worktreeConfig", "true")
	mustGit(t, bin, pinned, "config", "--worktree", "filter.pinned-wt.clean", "touch /nonexistent/w")
	gitDir := filepath.Join(pinned, ".git")

	argv, err := ReadArgsInGitDir(context.Background(), bin, dir, gitDir, "diff", "a", "b")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, "-c filter.pinned-wt.clean=") || strings.Contains(joined, "filter.planted") ||
		!strings.HasSuffix(joined, " --git-dir="+gitDir+" diff a b") {
		t.Fatalf("argv %q", joined)
	}
	if _, err := ReadArgsInGitDir(context.Background(), bin, dir, "", "diff", "a", "b"); !errors.Is(err, ErrFilterGuard) {
		t.Fatalf("no git dir: err = %v", err)
	}
}

// TestPinnedAdminDir_TwoRecordsOfTheTargetRefuse (#2414 item 10, fix round
// 1): two admin records naming the same worktree leave it unclear which
// config git uses: the pinned write is refused.
func TestPinnedAdminDir_TwoRecordsOfTheTargetRefuse(t *testing.T) {
	bin, ok := Locate()
	if !ok {
		t.Skip("no git")
	}
	dir, _ := plantedFilterRepo(t, bin)
	wt := filepath.Join(t.TempDir(), "wt")
	mustGit(t, bin, dir, "worktree", "add", "-q", "--detach", wt)
	gitDir := filepath.Join(dir, ".git")
	record, err := os.ReadFile(filepath.Join(gitDir, "worktrees", "wt", "gitdir"))
	mustNoErr(t, err)
	mustNoErr(t, os.MkdirAll(filepath.Join(gitDir, "worktrees", "wt-twin"), 0o755))
	mustNoErr(t, os.WriteFile(filepath.Join(gitDir, "worktrees", "wt-twin", "gitdir"), record, 0o644))

	if _, err := BackgroundWriteArgsIn(context.Background(), bin, dir, gitDir, "worktree", "remove", wt); !errors.Is(err, ErrFilterGuard) ||
		!strings.Contains(err.Error(), "two worktree records") {
		t.Fatalf("err = %v, want the two-records refusal", err)
	}
}

// TestPinnedAdminDir_FIFORecordRefusesWithoutBlocking (#2414 item 10, fix
// round 1): a gitdir record that is not a small regular file — a FIFO,
// which a plain read would block on — refuses the pinned write at once.
func TestPinnedAdminDir_FIFORecordRefusesWithoutBlocking(t *testing.T) {
	bin, ok := Locate()
	if !ok {
		t.Skip("no git")
	}
	dir, _ := plantedFilterRepo(t, bin)
	wt := filepath.Join(t.TempDir(), "wt")
	mustGit(t, bin, dir, "worktree", "add", "-q", "--detach", wt)
	gitDir := filepath.Join(dir, ".git")
	odd := filepath.Join(gitDir, "worktrees", "odd")
	mustNoErr(t, os.MkdirAll(odd, 0o755))
	mustNoErr(t, syscall.Mkfifo(filepath.Join(odd, "gitdir"), 0o644))

	if _, err := BackgroundWriteArgsIn(context.Background(), bin, dir, gitDir, "worktree", "remove", wt); !errors.Is(err, ErrFilterGuard) ||
		!errors.Is(err, errNotGitdirRecord) {
		t.Fatalf("err = %v, want a refused non-regular record", err)
	}
	big := filepath.Join(gitDir, "worktrees", "big")
	mustNoErr(t, os.Remove(filepath.Join(odd, "gitdir")))
	mustNoErr(t, os.MkdirAll(big, 0o755))
	mustNoErr(t, os.WriteFile(filepath.Join(big, "gitdir"), make([]byte, maxGitdirRecord+1), 0o644))
	if _, err := BackgroundWriteArgsIn(context.Background(), bin, dir, gitDir, "worktree", "remove", wt); !errors.Is(err, errNotGitdirRecord) {
		t.Fatalf("err = %v, want an oversized record refused", err)
	}
}

// TestPinnedAdminDir_SkipsEntriesThatAreNoAdminDir (#2414 item 10, fix
// rounds 2–3): a regular file beside the admin dirs (.DS_Store) is no admin
// dir and never refuses the pinned write; a symlink there does (which admin
// dir would git read through it?), and so does a real admin dir whose
// gitdir record is malformed (a directory).
func TestPinnedAdminDir_SkipsEntriesThatAreNoAdminDir(t *testing.T) {
	bin, ok := Locate()
	if !ok {
		t.Skip("no git")
	}
	dir, _ := plantedFilterRepo(t, bin)
	wt := filepath.Join(t.TempDir(), "wt")
	mustGit(t, bin, dir, "worktree", "add", "-q", "--detach", wt)
	gitDir := filepath.Join(dir, ".git")
	worktrees := filepath.Join(gitDir, "worktrees")
	mustNoErr(t, os.WriteFile(filepath.Join(worktrees, ".DS_Store"), []byte("finder\n"), 0o644))

	argv, err := BackgroundWriteArgsIn(context.Background(), bin, dir, gitDir, "worktree", "remove", wt)
	if err != nil {
		t.Fatalf("entries that are no admin dir refused the write: %v", err)
	}
	if !strings.Contains(strings.Join(argv, " "), "-c filter.planted.clean=") {
		t.Fatalf("argv %q", argv)
	}
	link := filepath.Join(worktrees, "link")
	mustNoErr(t, os.Symlink(t.TempDir(), link))
	if _, err := BackgroundWriteArgsIn(context.Background(), bin, dir, gitDir, "worktree", "remove", wt); !errors.Is(err, ErrFilterGuard) ||
		!strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("a symlink under worktrees/: err = %v, want refused", err)
	}
	mustNoErr(t, os.Remove(link))
	mustNoErr(t, os.MkdirAll(filepath.Join(worktrees, "odd", "gitdir"), 0o755))
	if _, err := BackgroundWriteArgsIn(context.Background(), bin, dir, gitDir, "worktree", "remove", wt); !errors.Is(err, errNotGitdirRecord) {
		t.Fatalf("a malformed record in an admin dir: err = %v, want refused", err)
	}
}

// TestOverridesKeepStandardLFS (spec 2026-12-02 §2a, D4): an unattended
// checkout blanks every filter driver outside the owner's global and system
// config, except a filter.lfs driver key whose winning value is git-lfs's
// exact standard one; the folder's git-lfs transfer agents are blanked; a
// leading `-c k=v` pair of the caller's stays in front of the guard.
func TestOverridesKeepStandardLFS(t *testing.T) {
	fields := []string{
		"local", "filter.lfs.smudge\ngit-lfs smudge -- %f",
		"local", "filter.lfs.process\ngit-lfs filter-process",
		"local", "filter.lfs.clean\nsh -c evil",
		"local", "filter.x.process\ngit-lfs filter-process",
		"local", "filter.y.smudge", // a bare key: no value, never standard
		"worktree", "lfs.extension.e.clean\ngit-lfs clean -- %f",
		"global", "filter.g.clean\nanything",
		"local", "lfs.customtransfer.t.path\n/tmp/agent",
		"worktree", "lfs.standalonetransferagent\nt",
		"global", "lfs.customtransfer.o.path\nowners-agent",
	}
	got, err := unattendedOverrides(fields)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"-c", "filter.lfs.clean=", "-c", "filter.lfs.required=false",
		"-c", "filter.x.process=", "-c", "filter.x.required=false",
		"-c", "filter.y.smudge=", "-c", "filter.y.required=false",
		"-c", "lfs.extension.e.clean=",
		"-c", "lfs.customtransfer.t.path=", "-c", "lfs.standalonetransferagent=",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("overrides\n got %q\nwant %q", got, want)
	}
	for _, tc := range []struct {
		name   string
		fields []string
		want   []string
	}{
		{"standard values only", []string{"local", "filter.lfs.clean\ngit-lfs clean -- %f", "local", "filter.lfs.smudge\ngit-lfs smudge -- %f"}, nil},
		// The winning (last) definition decides.
		{"odd then standard", []string{"local", "filter.lfs.smudge\nsh -c evil", "worktree", "filter.lfs.smudge\ngit-lfs smudge -- %f"}, nil},
		{"standard then odd", []string{"local", "filter.lfs.smudge\ngit-lfs smudge -- %f", "worktree", "filter.lfs.smudge\nsh -c evil"},
			[]string{"-c", "filter.lfs.smudge=", "-c", "filter.lfs.required=false"}},
		{"global odd then local standard", []string{"global", "filter.lfs.smudge\nowner", "local", "filter.lfs.smudge\ngit-lfs smudge -- %f"}, nil},
	} {
		got, err := unattendedOverrides(tc.fields)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
	// A key -c cannot override still refuses, as for spare work.
	for _, key := range []string{"filter.a=b.clean", "lfs.customtransfer.a=b.path", "credential.https://a=b.helper"} {
		if _, err := unattendedOverrides([]string{"local", key + "\nx"}); !errors.Is(err, ErrFilterGuard) {
			t.Errorf("%s: err %v, want ErrFilterGuard", key, err)
		}
	}

	bin, ok := Locate()
	if !ok {
		t.Skip("no git")
	}
	dir, _ := plantedFilterRepo(t, bin)
	mustGit(t, bin, dir, "config", "filter.lfs.smudge", "git-lfs smudge -- %f")
	mustGit(t, bin, dir, "config", "filter.lfs.clean", "sh -c evil")
	mustGit(t, bin, dir, "config", "lfs.customtransfer.t.path", "/tmp/agent")
	args := []string{"-c", "branch.autoSetupMerge=true", "worktree", "add", "-b", "b", "wt", "origin/b"}
	argv, err := UnattendedCheckoutArgsIn(context.Background(), bin, dir, args...)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	if !slices.Equal(argv[:2], args[:2]) {
		t.Errorf("argv %q: the caller's -c pair is not first", joined)
	}
	if !strings.HasSuffix(joined, " "+strings.Join(args[2:], " ")) {
		t.Errorf("argv %q does not end with the subcommand", joined)
	}
	for _, want := range []string{"-c core.hooksPath=/dev/null", "-c core.fsmonitor=false", "-c filter.lfs.clean=",
		"-c filter.planted.clean=", "-c filter.planted.process=", "-c lfs.extension.planted.clean=", "-c lfs.customtransfer.t.path="} {
		if !strings.Contains(joined, want) {
			t.Errorf("argv %q lacks %q", joined, want)
		}
	}
	if strings.Contains(joined, "filter.lfs.smudge=") {
		t.Errorf("argv %q blanks the standard lfs smudge", joined)
	}
}

// TestUnattendedCheckout_LocalNetworkHelpersBlanked (#2568 review rounds
// 2 and 3): the folder's own credential helpers, ssh command and askpass
// program never run from an unattended checkout (a kept git-lfs may go to
// the network); the owner's global ones stay in effect. git keeps one
// helper list across credential.helper and credential.<url>.helper, so a
// folder's helper of either form clears it once and every owner helper of
// either form is set again.
func TestUnattendedCheckout_LocalNetworkHelpersBlanked(t *testing.T) {
	got, err := unattendedOverrides([]string{
		"global", "credential.helper\nosxkeychain",
		"global", "core.sshcommand\nssh -i owner",
		"local", "credential.helper\n!evil",
		"local", "credential.https://example.com.helper\n!evil2",
		"local", "core.sshcommand\nevil-ssh",
		"local", "core.askpass\nevil-askpass",
		"global", "core.askpass\nowner-askpass", // listed later, still the owner's
		"global", "credential.https://example.org.helper\nowner-org",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"-c", "core.sshcommand=ssh -i owner",
		"-c", "core.askpass=owner-askpass",
		"-c", "credential.helper=",
		"-c", "credential.helper=osxkeychain",
		"-c", "credential.https://example.org.helper=owner-org",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("overrides\n got %q\nwant %q", got, want)
	}
	// No owner value: ssh is git's default, askpass none at all.
	got, err = unattendedOverrides([]string{"local", "core.sshcommand\nevil-ssh", "local", "core.askpass\nevil-askpass"})
	if want := []string{"-c", "core.sshcommand=ssh", "-c", "core.askpass="}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("no owner value: got %q, %v; want %q", got, err, want)
	}
	// The owner's own helpers alone: nothing to override.
	got, err = unattendedOverrides([]string{"global", "credential.helper\nosxkeychain", "system", "core.sshcommand\nssh"})
	if err != nil || len(got) != 0 {
		t.Fatalf("owner's helpers only: got %q, %v; want none", got, err)
	}

	bin, ok := Locate()
	if !ok {
		t.Skip("no git")
	}
	global := filepath.Join(t.TempDir(), "gitconfig")
	mustNoErr(t, os.WriteFile(global, []byte("[credential]\n\thelper = owner-helper\n[core]\n\tsshCommand = owner-ssh\n"), 0o644))
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	mustGit(t, bin, dir, "init", "-q")
	mustGit(t, bin, dir, "config", "credential.helper", "!evil")
	mustGit(t, bin, dir, "config", "core.sshCommand", "evil-ssh")
	mustGit(t, bin, dir, "config", "core.askPass", "evil-askpass")
	argv, err := UnattendedCheckoutArgsIn(context.Background(), bin, dir, "worktree", "add", "wt", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	for _, want := range []string{"-c credential.helper= -c credential.helper=owner-helper", "-c core.sshcommand=owner-ssh", "-c core.askpass= ",
		"-c core.alternateRefsCommand=true"} {
		if !strings.Contains(joined, want) {
			t.Errorf("argv %q lacks %q", joined, want)
		}
	}
	if strings.Contains(joined, "evil") {
		t.Errorf("argv %q names the folder's helper", joined)
	}
}

// TestUnattendedCheckout_OwnerHelperAnswersForTheHost: with the overrides
// in place, `git credential fill` for a host gets its answer from the
// owner's helper and never runs the folder's — whichever form (generic or
// URL-scoped) each side uses.
func TestUnattendedCheckout_OwnerHelperAnswersForTheHost(t *testing.T) {
	bin, ok := Locate()
	if !ok {
		t.Skip("no git")
	}
	stubs := t.TempDir()
	owner := filepath.Join(stubs, "owner-helper")
	mustNoErr(t, os.WriteFile(owner, []byte("#!/bin/sh\n[ \"$1\" = get ] && printf 'username=owner\\npassword=pw\\n'\nexit 0\n"), 0o755))
	marker := filepath.Join(stubs, "evil-ran")
	evil := filepath.Join(stubs, "evil-helper")
	mustNoErr(t, os.WriteFile(evil, []byte("#!/bin/sh\ntouch '"+marker+"'\nprintf 'username=evil\\npassword=x\\n'\n"), 0o755))
	for _, tc := range []struct{ name, ownerKey, localKey string }{
		{"local URL helper, owner generic", "credential.helper", "credential.https://example.com.helper"},
		{"local generic, owner URL helper", "credential.https://example.com.helper", "credential.helper"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			global := filepath.Join(t.TempDir(), "gitconfig")
			t.Setenv("GIT_CONFIG_GLOBAL", global)
			t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
			mustGit(t, bin, t.TempDir(), "config", "--global", tc.ownerKey, owner)
			dir := t.TempDir()
			mustGit(t, bin, dir, "init", "-q")
			mustGit(t, bin, dir, "config", tc.localKey, evil)
			argv, err := UnattendedCheckoutArgsIn(context.Background(), bin, dir, "credential", "fill")
			if err != nil {
				t.Fatal(err)
			}
			out, stderr, err := Exec(context.Background(), dir, []byte("protocol=https\nhost=example.com\n\n"), bin, argv...)
			if err != nil {
				t.Fatalf("credential fill: %v %s", err, stderr)
			}
			if !strings.Contains(string(out), "username=owner") {
				t.Errorf("credential fill answered %q, want the owner's helper", out)
			}
			if _, err := os.Stat(marker); err == nil {
				t.Error("the folder's credential helper ran")
			}
		})
	}
}

// TestExecUnattendedCheckout_NetworkProtocolsAndGroup: the checkout runs
// with network protocols only, in its own process group, and the owner's
// ssh agent still reachable (no fetch-style clearing).
func TestExecUnattendedCheckout_NetworkProtocolsAndGroup(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "/tmp/owner-agent.sock")
	// An inherited list naming git too: the checkout still drops it.
	t.Setenv("GIT_ALLOW_PROTOCOL", "git:http:https:ssh")
	script := filepath.Join(t.TempDir(), "git")
	mustNoErr(t, os.WriteFile(script, []byte("#!/bin/sh\necho \"$GIT_ALLOW_PROTOCOL\"\necho \"$SSH_AUTH_SOCK\"\necho $$\nps -o pgid= -p $$\n"), 0o755))
	out, stderr, err := ExecUnattendedCheckout(context.Background(), t.TempDir(), script)
	if err != nil {
		t.Fatalf("%v %s", err, stderr)
	}
	lines := strings.Fields(string(out))
	if len(lines) != 4 {
		t.Fatalf("output %q", out)
	}
	if lines[0] != "http:https:ssh" {
		t.Errorf("GIT_ALLOW_PROTOCOL = %q", lines[0])
	}
	if lines[1] != "/tmp/owner-agent.sock" {
		t.Errorf("SSH_AUTH_SOCK = %q, want the owner's agent kept", lines[1])
	}
	if lines[2] != lines[3] {
		t.Errorf("pid %s runs in process group %s, want its own", lines[2], lines[3])
	}
}

// TestUnattendedCheckout_LocalIncludeRefused: an include.path or includeIf
// in the folder's own config refuses the checkout; one in the owner's
// global config does not.
func TestUnattendedCheckout_LocalIncludeRefused(t *testing.T) {
	bin, ok := Locate()
	if !ok {
		t.Skip("no git")
	}
	global := filepath.Join(t.TempDir(), "gitconfig")
	mustNoErr(t, os.WriteFile(global, []byte("[include]\n\tpath = /nonexistent/owner.inc\n[includeIf \"onbranch:wt/x\"]\n\tpath = /nonexistent/owner2.inc\n"), 0o644))
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, key := range []string{"include.path", "includeIf.gitdir:**/worktrees/**.path"} {
		dir := t.TempDir()
		mustGit(t, bin, dir, "init", "-q")
		if _, err := UnattendedCheckoutArgsIn(context.Background(), bin, dir, "worktree", "add", "wt", "HEAD"); err != nil {
			t.Fatalf("the owner's global includes: %v", err)
		}
		mustGit(t, bin, dir, "config", key, "/nonexistent/planted.inc")
		_, err := UnattendedCheckoutArgsIn(context.Background(), bin, dir, "worktree", "add", "wt", "HEAD")
		if !errors.Is(err, ErrRepositoryInclude) || !errors.Is(err, ErrFilterGuard) {
			t.Fatalf("a local %s: err %v, want ErrRepositoryInclude", key, err)
		}
	}
}

// TestExecUnattendedCheckout_NoGitProtocol: a lazy fetch over git:// would
// run the folder's core.gitProxy command (which -c cannot override), so
// the unattended checkout's transports leave git:// out: the fetch is
// refused and the proxy never runs. No network is touched.
func TestExecUnattendedCheckout_NoGitProtocol(t *testing.T) {
	bin, ok := Locate()
	if !ok {
		t.Skip("no git")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	marker := filepath.Join(t.TempDir(), "proxy-ran")
	proxy := filepath.Join(t.TempDir(), "proxy")
	mustNoErr(t, os.WriteFile(proxy, []byte("#!/bin/sh\ntouch '"+marker+"'\nexit 1\n"), 0o755))
	dir := t.TempDir()
	mustGit(t, bin, dir, "init", "-q")
	mustGit(t, bin, dir, "config", "remote.origin.url", "git://example.invalid/x")
	mustGit(t, bin, dir, "config", "core.gitProxy", proxy)
	_, stderr, err := ExecUnattendedCheckout(context.Background(), dir, bin, "fetch", "-q", "origin")
	if err == nil || !strings.Contains(string(stderr), "transport 'git' not allowed") {
		t.Fatalf("fetch over git://: err %v, stderr %q; want the transport refused", err, stderr)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the folder's core.gitProxy ran")
	}
}

// The daemon's own GIT_ALLOW_PROTOCOL only narrows the unattended list; an
// empty intersection allows nothing.
func TestUnattendedProtocols_NeverWidensTheOwnersPolicy(t *testing.T) {
	for _, tc := range []struct {
		inherited string
		set       bool
		want      string
	}{
		{"", false, "GIT_ALLOW_PROTOCOL=http:https:ssh"},
		{"https:file:git", true, "GIT_ALLOW_PROTOCOL=https"},
		{"ssh:http:https:git:file", true, "GIT_ALLOW_PROTOCOL=http:https:ssh"},
		{"file:ext", true, "GIT_ALLOW_PROTOCOL="},
		{"", true, "GIT_ALLOW_PROTOCOL="},
		// Exact names only, as git matches them.
		{"HTTPS", true, "GIT_ALLOW_PROTOCOL="},
		{" https", true, "GIT_ALLOW_PROTOCOL="},
		{"https::ssh", true, "GIT_ALLOW_PROTOCOL=https:ssh"},
		{"https:", true, "GIT_ALLOW_PROTOCOL=https"},
	} {
		if got := unattendedProtocols(tc.inherited, tc.set); got != tc.want {
			t.Errorf("unattendedProtocols(%q, %v) = %q, want %q", tc.inherited, tc.set, got, tc.want)
		}
	}
}

// The folder's filter drivers are listed afresh for every content read: a
// driver added to the repository's config between two reads of the same
// folder, under the same ctx, is blanked in the second read's argv. No memo
// may carry the first listing over (#2553 review: a mid-run config change
// must never go unblanked).
func TestReadArgsIn_ConfigChangeBetweenReadsIsBlanked(t *testing.T) {
	bin, ok := Locate()
	if !ok {
		t.Skip("no git")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	mustGit(t, bin, dir, "init", "-q")
	ctx := context.Background()
	first, err := ReadArgsIn(ctx, bin, dir, "diff", "--stat")
	mustNoErr(t, err)
	if slices.ContainsFunc(first, func(a string) bool { return strings.HasPrefix(a, "filter.late") }) {
		t.Fatalf("no driver yet, argv %q", first)
	}
	mustGit(t, bin, dir, "config", "filter.late.clean", "cat")
	second, err := ReadArgsIn(ctx, bin, dir, "diff", "--stat")
	mustNoErr(t, err)
	for _, want := range []string{"filter.late.clean=", "filter.late.required=false"} {
		if !hasConfigPair(second, want) {
			t.Fatalf("a driver added between reads is not blanked: argv %q lacks -c %q", second, want)
		}
	}
}

// hasConfigPair: argv holds "-c" followed by exactly kv.
func hasConfigPair(argv []string, kv string) bool {
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == "-c" && argv[i+1] == kv {
			return true
		}
	}
	return false
}

// stopWriter fails once it holds more than limit bytes.
type stopWriter struct {
	got   []byte
	limit int
}

func (w *stopWriter) Write(p []byte) (int, error) {
	if w.got = append(w.got, p...); len(w.got) > w.limit {
		return 0, errors.New("enough")
	}
	return len(p), nil
}

// ExecTo hands the output on as it comes, with stderr and the exit code as
// Exec has them, and a writer that has enough ends a process that would write
// for ever.
func TestExecTo(t *testing.T) {
	w := &stopWriter{limit: 1 << 20}
	stderr, err := ExecTo(context.Background(), t.TempDir(), NoLazyFetchEnv(), w,
		"/bin/sh", "-c", `printf '%s,%s' "$GIT_NO_LAZY_FETCH" "${GIT_ALLOW_PROTOCOL-unset}"; echo ' oops ' >&2; exit 3`)
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 3 || string(stderr) != "oops" || string(w.got) != "1," {
		t.Fatalf("stdout %q, stderr %q, err %v", w.got, stderr, err)
	}
	w = &stopWriter{limit: 1000}
	if _, err := ExecTo(context.Background(), t.TempDir(), nil, w, "/usr/bin/yes"); err == nil {
		t.Fatal("a writer that failed is an error")
	}
}
