package claude

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/providers"
)

// authStub writes an executable shell script answering like `claude auth
// status --json` and recording its argv and working folder.
func authStub(t *testing.T, body string) (bin, record string) {
	t.Helper()
	dir := t.TempDir()
	record = filepath.Join(dir, "argv")
	bin = filepath.Join(dir, "claude")
	script := "#!/bin/sh\nprintf '%s|' \"$@\" > " + record + "\necho >> " + record + "\npwd >> " + record + "\n" + body + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin, record
}

// TestAOHClaudeAuthRoute: the answer maps to plan for a claude.ai sign-in
// or a plan OAuth token, key for an API key or another method, none when
// signed out (exit 1 with the JSON); the argv is pinned and the child runs
// in the temp folder; a non-JSON answer and a missing CLI are errors.
func TestAOHClaudeAuthRoute(t *testing.T) {
	cases := []struct {
		name, body, want string
	}{
		{"claude.ai", `echo '{"loggedIn":true,"authMethod":"claude.ai","email":"x@example.com"}'`, providers.SignInPlan},
		{"oauth token", `echo '{"loggedIn":true,"authMethod":"oauth_token"}'`, providers.SignInPlan},
		{"api key", `echo '{"loggedIn":true,"authMethod":"api_key"}'`, providers.SignInKey},
		{"other method", `echo '{"loggedIn":true,"authMethod":"bedrock"}'`, providers.SignInKey},
		{"signed out", `echo '{"loggedIn":false,"authMethod":"none"}'; exit 1`, providers.SignInNone},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bin, record := authStub(t, c.body)
			got, err := AuthRoute(context.Background(), bin, os.Environ())
			if err != nil || got != c.want {
				t.Fatalf("AuthRoute = %q, %v; want %q", got, err, c.want)
			}
			rec, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			argv, wd, _ := strings.Cut(strings.TrimSpace(string(rec)), "\n")
			if argv != "auth|status|--json|" {
				t.Fatalf("argv %q", argv)
			}
			tmp, _ := filepath.EvalSymlinks(os.TempDir())
			if got, _ := filepath.EvalSymlinks(wd); got != tmp {
				t.Fatalf("ran in %q, want the temp folder %q", wd, tmp)
			}
		})
	}

	bin, _ := authStub(t, `echo 'error: boom' ; exit 2`)
	if _, err := AuthRoute(context.Background(), bin, os.Environ()); !errors.Is(err, providers.ErrSignInUnreadable) {
		t.Fatalf("non-JSON answer: %v", err)
	}
	if _, err := AuthRoute(context.Background(), filepath.Join(t.TempDir(), "claude"), nil); !errors.Is(err, providers.ErrSignInCLIMissing) {
		t.Fatalf("missing CLI: %v", err)
	}
}

// TestAOHClaudeAuthRouteHungChildKilled: a child that never answers is
// killed with its whole group when ctx ends (a grandchild holding stdout
// included), and AuthRoute returns the ctx error instead of hanging.
func TestAOHClaudeAuthRouteHungChildKilled(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	bin, _ := authStub(t, "sleep 300 &\necho $! > "+pidFile+"\nwait")
	t.Cleanup(func() {
		if b, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	// ctx ends once the grandchild's pid is on file, not after a fixed time:
	// a loaded machine may need seconds to start the stub.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := AuthRoute(ctx, bin, os.Environ())
		result <- err
	}()
	var pid int
	for pid == 0 {
		select {
		case err := <-result:
			t.Fatalf("AuthRoute returned before ctx ended: %v", err)
		case <-time.After(5 * time.Millisecond):
		}
		// The newline is written last: without it the pid may be cut short.
		if b, err := os.ReadFile(pidFile); err == nil && strings.HasSuffix(string(b), "\n") {
			if pid, err = strconv.Atoi(strings.TrimSpace(string(b))); err != nil {
				t.Fatal(err)
			}
		}
	}
	cancel()
	// Before the result: with nothing killed, AuthRoute returns the same error
	// once the stub's sleep is over.
	if !gone(pid) {
		t.Fatalf("grandchild %d still alive", pid)
	}
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v, want the ctx error", err)
	}
}

// TestAOHClaudeAuthRouteRelativeBin: a relative bin found against our cwd
// still runs although the child's folder is the temp folder.
func TestAOHClaudeAuthRouteRelativeBin(t *testing.T) {
	bin, _ := authStub(t, `echo '{"loggedIn":true,"authMethod":"claude.ai"}'`)
	t.Chdir(filepath.Dir(bin))
	got, err := AuthRoute(context.Background(), "./claude", os.Environ())
	if err != nil || got != providers.SignInPlan {
		t.Fatalf("AuthRoute = %q, %v", got, err)
	}
	// A path with .. runs as LookPath checked it (not cleaned): sub is a
	// link to far/x, so sub/../claude is far/claude (key), while the
	// cleaned path would be ./claude (plan).
	far := t.TempDir()
	if err := os.MkdirAll(filepath.Join(far, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(far, "claude"), []byte("#!/bin/sh\necho '{\"loggedIn\":true,\"authMethod\":\"api_key\"}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(far, "x"), "sub"); err != nil {
		t.Fatal(err)
	}
	got, err = AuthRoute(context.Background(), "sub/../claude", os.Environ())
	if err != nil || got != providers.SignInKey {
		t.Fatalf("AuthRoute(sub/../claude) = %q, %v; want the linked folder's claude", got, err)
	}
}

// TestAOHClaudeAuthRouteEscapedDescendant: a descendant that left the
// group and holds stdout does not hang the ask past WaitDelay; the answer
// already written is used. The stub answers only once the descendant has
// left the group, and the descendant is still alive when the ask returns:
// it was WaitDelay that ended the ask, not the end of the descendant.
func TestAOHClaudeAuthRouteEscapedDescendant(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is needed to leave the process group")
	}
	dir := t.TempDir()
	pidFile, ready := filepath.Join(dir, "pid"), filepath.Join(dir, "ready")
	bin, _ := authStub(t, `python3 -c 'import os,time; os.setpgid(0,0); open("`+ready+`","w").close(); time.sleep(300)' &
echo $! > `+pidFile+`
while [ ! -e `+ready+` ] && kill -0 $! 2>/dev/null; do sleep 0.05; done
[ -e `+ready+` ] || exit 3
echo '{"loggedIn":true,"authMethod":"claude.ai"}'`)
	pid := 0
	t.Cleanup(func() { killAndWait(pid) })
	start := time.Now()
	got, err := AuthRoute(context.Background(), bin, os.Environ())
	if b, rerr := os.ReadFile(pidFile); rerr == nil {
		pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	if err != nil || got != providers.SignInPlan {
		t.Fatalf("AuthRoute = %q, %v", got, err)
	}
	// Far above WaitDelay's 2 s, for a loaded machine.
	if d := time.Since(start); d > time.Minute {
		t.Fatalf("took %v", d)
	}
	if pid <= 0 || syscall.Kill(pid, 0) != nil {
		t.Fatalf("the escaped descendant %d is not alive: nothing held stdout", pid)
	}
}

// TestAOHClaudeAuthRouteHelperInGroupKilled: a helper the CLI left in its
// group after answering is killed when the ask returns, so helpers do not
// pile up with each poll.
func TestAOHClaudeAuthRouteHelperInGroupKilled(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	bin, _ := authStub(t, `sleep 300 >/dev/null 2>&1 &
echo $! > `+pidFile+`
echo '{"loggedIn":true,"authMethod":"api_key"}'`)
	pid := 0
	t.Cleanup(func() { killAndWait(pid) })
	got, err := AuthRoute(context.Background(), bin, os.Environ())
	if b, rerr := os.ReadFile(pidFile); rerr == nil {
		pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	if err != nil || got != providers.SignInKey {
		t.Fatalf("AuthRoute = %q, %v", got, err)
	}
	if pid <= 0 {
		t.Fatal("no helper pid")
	}
	if !gone(pid) {
		t.Fatalf("helper %d still alive", pid)
	}
}

// killAndWait kills a test's leftover process and waits (bounded) until it
// is gone, so no stub outlives the test.
func killAndWait(pid int) {
	if pid <= 0 {
		return
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	gone(pid)
}

// gone waits until a stub's process has ended. A killed one ends at once, but
// a loaded machine may take seconds to reap it; false after a minute means it
// was not killed (the stubs sleep for 300 s).
func gone(pid int) bool {
	deadline := time.Now().Add(time.Minute)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
	return true
}

// TestAOHClaudeAuthRouteShellOptionsIgnored: shell options inherited from
// the environment (bash's SHELLOPTS=errexit, an ENV file) do not stop the
// sh leader before it kills its group after a signed-out (exit 1) answer.
func TestAOHClaudeAuthRouteShellOptionsIgnored(t *testing.T) {
	dir := t.TempDir()
	pidFile, envFile := filepath.Join(dir, "pid"), filepath.Join(dir, "env.sh")
	if err := os.WriteFile(envFile, []byte("exit 7\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin, _ := authStub(t, `sleep 300 >/dev/null 2>&1 &
echo $! > `+pidFile+`
echo '{"loggedIn":false,"authMethod":"none"}'
exit 1`)
	pid := 0
	t.Cleanup(func() { killAndWait(pid) })
	env := append(os.Environ(), "SHELLOPTS=errexit", "BASH_ENV="+envFile, "ENV="+envFile)
	got, err := AuthRoute(context.Background(), bin, env)
	if b, rerr := os.ReadFile(pidFile); rerr == nil {
		pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	if err != nil || got != providers.SignInNone {
		t.Fatalf("AuthRoute = %q, %v", got, err)
	}
	if pid <= 0 {
		t.Fatal("no helper pid")
	}
	if !gone(pid) {
		t.Fatalf("helper %d outlived the leader's kill", pid)
	}
}
