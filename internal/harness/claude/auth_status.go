package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// authStatusScript is the only command AuthRoute runs: the CLI ($0) with
// the pinned arguments `auth status --json`, under a /bin/sh
// that leads the process group, then kills the group itself: the group is
// killed while its leader is alive, so a helper the CLI left in it dies
// with it and the signal never reaches a reused id.
const authStatusScript = `"$0" auth status --json; kill -KILL 0`

// authStatusOutputCap bounds what is read of the answer (a few hundred
// bytes in practice).
const authStatusOutputCap = 64 << 10

// Auth routes AuthRoute reports.
const (
	AuthRoutePlan = "plan" // a claude.ai sign-in or a plan OAuth token
	AuthRouteKey  = "key"  // an API key, or another API-billed method
	AuthRouteNone = "none" // not signed in
)

// ErrAuthStatusUnreadable is AuthRoute's error for an answer that is not
// the status JSON.
var ErrAuthStatusUnreadable = errors.New("claude auth status: unreadable answer")

// AuthRoute asks the installed CLI how it authenticates: bin `auth status
// --json`, run in the neutral temp folder with env, in its own process
// group (killed whole when ctx ends, and by its /bin/sh leader once the
// CLI exits — authStatusScript), stdin and stderr on the null device,
// stdout capped. Only the answer's loggedIn and authMethod are decoded; the
// rest (account names, ids) is dropped unread. Watchtower never reads the
// CLI's credential store itself (PLANUSAGE-01); the CLI answers about its
// own. A missing CLI is errCLIMissing (IsCLIMissing); an answer that is not
// the status JSON is ErrAuthStatusUnreadable; ctx's end is ctx's error.
// os/exec owns the stdout copy, so WaitDelay also bounds a descendant that
// left the group holding the pipe.
func AuthRoute(ctx context.Context, bin string, env []string) (string, error) {
	path, err := exec.LookPath(bin)
	if err != nil {
		return "", errCLIMissing
	}
	// A relative bin was found against our cwd; the child runs in Dir (as
	// usageProcess).
	if !filepath.IsAbs(path) {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		// Not filepath.Join: cleaning a/../claude would change what
		// LookPath checked.
		path = wd + string(filepath.Separator) + path
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", authStatusScript, path)
	cmd.Dir = os.TempDir()
	cmd.Env = withoutShellStartup(env)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	out := &cappedBuffer{max: authStatusOutputCap}
	cmd.Stdout = out
	// The leader ends by its own kill: runErr is never nil; the answer
	// decides (not signed in also answers with the JSON).
	runErr := cmd.Run()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	route, ok := authRouteFromAnswer(out.buf.Bytes())
	if !ok {
		return "", errors.Join(ErrAuthStatusUnreadable, runErr)
	}
	return route, nil
}

// cappedBuffer keeps the first max bytes written and drops the rest.
type cappedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// authRouteFromAnswer maps the status JSON to a route.
func authRouteFromAnswer(out []byte) (string, bool) {
	var a struct {
		LoggedIn   *bool  `json:"loggedIn"`
		AuthMethod string `json:"authMethod"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &a); err != nil || a.LoggedIn == nil {
		return "", false
	}
	switch {
	case !*a.LoggedIn || a.AuthMethod == "none" || a.AuthMethod == "":
		return AuthRouteNone, true
	case a.AuthMethod == "claude.ai" || a.AuthMethod == "oauth_token":
		return AuthRoutePlan, true
	default:
		return AuthRouteKey, true
	}
}

// IsCLIMissing reports whether err is AuthRoute's missing-CLI answer.
func IsCLIMissing(err error) bool { return errors.Is(err, errCLIMissing) }

// withoutShellStartup drops the variables that make /bin/sh run a startup
// file or take options (errexit would end the leader before its kill),
// so authStatusScript runs as written.
func withoutShellStartup(env []string) []string {
	out := make([]string, 0, len(env))
	for _, e := range env {
		name, _, _ := strings.Cut(e, "=")
		switch name {
		case "SHELLOPTS", "BASHOPTS", "ENV", "BASH_ENV":
			continue
		}
		out = append(out, e)
	}
	return out
}
