package claude

import (
	"context"
	"os"
	"strings"
	"sync"

	"watchtower/internal/providers"
)

// Account: the CLI prefers ANTHROPIC_API_KEY over the owner's login
// (LoginOverride). The sign-in is never looked at (PLANUSAGE-01: no source
// names its credential store), so its route is the CLI's own answer.
func (module) Account() providers.Account {
	return providers.Account{KeyEnv: "ANTHROPIC_API_KEY", AskSignIn: askSignIn}
}

// askSignIn asks claude how it authenticates: the binary and the
// environment the daemon's own claude calls use (FindBinary of the
// configured path; the inherited environment without CLAUDECODE, with
// RichPATH). The stored key the calls also get is not passed: a
// stored key is the key route before the CLI is asked.
//
// The binary and PATH lookups may run a login shell with no deadline of
// their own (read once per process, shared with the daemon's claude
// calls), so the ask waits for them only until ctx ends: a hung shell
// costs one goroutine for the process, never a stuck refresh.
func askSignIn(ctx context.Context, path string) (string, error) {
	return signInLookups.ask(ctx, path)
}

// signInLookup runs claude's lookups off the ask's goroutine: each
// slow first call (a login shell behind its sync.Once) runs once per
// process in its own goroutine, and asks wait for it within ctx.
type signInLookup struct {
	richPATH  func() string
	find      func(override string) string
	pathOnce  sync.Once
	pathReady chan struct{}
	path      string // RichPATH's answer, set before pathReady closes
	findOnce  sync.Once
	findReady chan struct{}
}

var signInLookups = newSignInLookup(RichPATH, FindBinary)

// waitReady waits for ready until ctx ends.
func waitReady(ctx context.Context, ready <-chan struct{}) error {
	select {
	case <-ready:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func newSignInLookup(richPATH func() string, find func(string) string) *signInLookup {
	return &signInLookup{richPATH: richPATH, find: find, pathReady: make(chan struct{}), findReady: make(chan struct{})}
}

func (l *signInLookup) ask(ctx context.Context, path string) (string, error) {
	l.pathOnce.Do(func() {
		go func() {
			l.path = l.richPATH()
			close(l.pathReady)
		}()
	})
	if err := waitReady(ctx, l.pathReady); err != nil {
		return "", err
	}
	// A configured claude that is there is used as is (FindBinary's
	// override); only the default discovery may run a login shell.
	bin := path
	if info, err := os.Stat(path); path == "" || err != nil || info.IsDir() {
		l.findOnce.Do(func() {
			go func() {
				l.find("")
				close(l.findReady)
			}()
		})
		if err := waitReady(ctx, l.findReady); err != nil {
			return "", err
		}
		bin = l.find(path)
	}
	env := make([]string, 0, len(os.Environ())+1)
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, "CLAUDECODE=") || strings.HasPrefix(e, "PATH=") {
			continue
		}
		env = append(env, e)
	}
	env = append(env, "PATH="+l.path)
	return AuthRoute(ctx, bin, env)
}
