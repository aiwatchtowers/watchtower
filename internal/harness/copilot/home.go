package copilot

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"watchtower/internal/harness"
)

// homeDir is the Copilot home a reader looks in: the Env override, else the
// recorded home of session e.Session when the session's folder is there
// (recordedHome), else COPILOT_HOME when absolute, else ~/.copilot ("" when
// the user home is unknown). Copilot owns everything under it; Watchtower
// only reads it, except the hook file. It never asks the login shell.
func homeDir(e harness.Env) string {
	if o, ok := e.Overrides[ID]; ok && o.Home != nil {
		return o.Home()
	}
	if rec := recordedHome(e.LaunchDir, e.Session); rec != "" && holdsSession(rec, e.Session) {
		return rec
	}
	if v := os.Getenv(homeVar); filepath.IsAbs(v) {
		return v
	}
	return defaultHome()
}

func defaultHome() string {
	h, err := os.UserHomeDir()
	if err != nil || h == "" {
		return ""
	}
	return filepath.Join(h, ".copilot")
}

// loginHome is the login shell's COPILOT_HOME ("" for none, or one that is
// no absolute path); ok is false when the shell gave no answer. An answer is
// kept for the process, a failure is asked again. Tests replace it.
var loginHome = rememberAnswer(askLoginHome)

func askLoginHome(ctx context.Context) (string, error) {
	out, err := harness.LoginShellHome(&harness.LoginShellLimit{Ctx: ctx, Timeout: harness.LoginShellTimeout}, loginShell(), homeVar)
	if err != nil {
		return "", err //nolint:wrapcheck // read as "no answer"
	}
	if !filepath.IsAbs(out) {
		out = ""
	}
	return out, nil
}

// rememberAnswer keeps ask's first answer. Nothing is held while ask runs:
// a caller whose ctx ends never waits for another's shell.
func rememberAnswer(ask func(context.Context) (string, error)) func(context.Context) (string, bool) {
	var mu sync.Mutex
	var known bool
	var answer string
	return func(ctx context.Context) (string, bool) {
		mu.Lock()
		v, have := answer, known
		mu.Unlock()
		if have {
			return v, true
		}
		v, err := ask(ctx)
		if err != nil {
			return "", false
		}
		mu.Lock()
		defer mu.Unlock()
		answer, known = v, true
		return v, true
	}
}

// ResolveLaunchHome implements harness.LaunchHomes: homeDir's order with the
// login shell asked too, since a launch runs in one: a COPILOT_HOME only the
// owner's profile sets is the home Copilot uses, while a process started by
// the app or launchd does not see it. The hook file goes there, and a chosen
// home is written into the launch (LaunchArgs.Env), so the session and the
// file agree whatever the profile says. A login shell that gives no answer
// reads as none set: the hook file goes to ~/.copilot and nothing is pinned,
// so a home the profile does set is still the session's (it then runs
// without the hooks).
func (Module) ResolveLaunchHome(ctx context.Context, e harness.Env) harness.LaunchHome {
	if o, ok := e.Overrides[ID]; ok && o.Home != nil {
		dir := o.Home()
		return harness.LaunchHome{Dir: dir, Chosen: dir != "", LoginKnown: true}
	}
	h := harness.LaunchHome{Dir: defaultHome()}
	h.Login, h.LoginKnown = loginHome(ctx)
	if v := os.Getenv(homeVar); filepath.IsAbs(v) {
		h.Dir, h.Chosen = v, true
	} else if h.Login != "" {
		h.Dir, h.Chosen = h.Login, true
	}
	return h
}

// launchHomeOf is the home the launch behind e resolved, asked for here when
// the caller resolved none.
func launchHomeOf(e harness.Env) harness.LaunchHome {
	if e.LaunchHome != nil {
		return *e.LaunchHome
	}
	return Module{}.ResolveLaunchHome(context.Background(), e)
}

// sessionHome is the home a launch of session id uses: home, the one this
// launch resolved, unless rec, the home of the session's last launch
// (recordedHome), is another one the session may be in. The owner can have
// changed COPILOT_HOME since; home then wins only when the session's folder
// is there (moved along) or rec was read and has none. rec also stands in for
// a login shell that gives no answer this time.
func sessionHome(home harness.LaunchHome, rec, id string) harness.LaunchHome {
	if rec == "" || rec == home.Dir || holdsSession(home.Dir, id) {
		return home
	}
	if (home.LoginKnown || home.Chosen) && holdsNoSession(rec, rec != defaultHome(), id) {
		return home
	}
	home.Dir, home.Chosen = rec, true
	return home
}

// sessionNeverRan reports that Copilot never created session id: no
// session-state/<id> in the home this launch uses, nor in any an earlier
// one could have (rec, the recorded one; the login shell's; ~/.copilot). It
// is true only on that evidence. A home that cannot be read, a chosen one
// that is not there (a disk not mounted), a login shell with no answer:
// false, and the caller resumes as it always did — Copilot then says so
// itself, where starting the id anew could lose a conversation.
func sessionNeverRan(e harness.Env, home harness.LaunchHome, rec, id string) bool {
	if !sessionIDRe.MatchString(id) || home.Dir == "" || !holdsNoSession(home.Dir, home.Chosen, id) {
		return false
	}
	if o, ok := e.Overrides[ID]; ok && o.Home != nil {
		return true
	}
	return home.LoginKnown &&
		(home.Login == "" || holdsNoSession(home.Login, true, id)) &&
		(rec == "" || holdsNoSession(rec, rec != defaultHome(), id)) &&
		holdsNoSession(defaultHome(), false, id)
}

// holdsSession reports session id's folder in dir.
func holdsSession(dir, id string) bool {
	info, err := os.Stat(filepath.Join(dir, "session-state", id))
	return dir != "" && sessionIDRe.MatchString(id) && err == nil && info.IsDir()
}

// holdsNoSession reports a home that was read and has no folder of session
// id; a missing home counts as read unless it is chosen. A link that leads
// nowhere is not read.
func holdsNoSession(home string, chosen bool, id string) bool {
	if home == "" {
		return false
	}
	for _, dir := range []string{home, filepath.Join(home, "session-state")} {
		if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
			return dir != home || !chosen
		}
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			return false
		}
	}
	_, err := os.Lstat(filepath.Join(home, "session-state", id))
	return errors.Is(err, fs.ErrNotExist)
}

var _ harness.LaunchHomes = Module{}
