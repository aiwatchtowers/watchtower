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
	return homeDirIn(e, func() []string {
		homes, _ := recordedHomes(e.LaunchDir) // unreadable: no record
		return homes
	})
}

// homeDirIn is homeDir with the recorded homes from homes (recordedHomeIn).
func homeDirIn(e harness.Env, homes func() []string) string {
	if o, ok := e.Overrides[ID]; ok && o.Home != nil {
		return o.Home()
	}
	if rec := recordedHomeIn(e.LaunchDir, e.Session, homes); rec != "" && holdsSession(rec, e.Session) {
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
// reads as none set, and nothing is pinned: a home the profile does set is
// still the session's. In a process of a Watchtower session COPILOT_HOME may
// be that session's pin, not the owner's choice, and is not read.
func (Module) ResolveLaunchHome(ctx context.Context, e harness.Env) harness.LaunchHome {
	if o, ok := e.Overrides[ID]; ok && o.Home != nil {
		dir := o.Home()
		return harness.LaunchHome{Dir: dir, Chosen: dir != "", LoginKnown: true}
	}
	h := harness.LaunchHome{Dir: defaultHome()}
	h.Login, h.LoginKnown = loginHome(ctx)
	if v := os.Getenv(homeVar); filepath.IsAbs(v) && os.Getenv(terminalSessionEnv) == "" {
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

// sessionHome is the home a launch of session id uses, and whether the
// session never ran. p is the home this launch would choose, rec the
// recorded one ("" for none). The rules are the table in the plan's
// as-built notes of Task C8: rec stays the session's home unless the session
// was seen in p, and a session with a record is never one that never ran: an
// earlier launch was handed to Copilot, and a home without the session may be
// an empty one made again in the place of a lost one. A home taken from the
// record is pinned.
func sessionHome(e harness.Env, p harness.LaunchHome, rec, id string) (home harness.LaunchHome, neverRan bool) {
	if rec == "" {
		return p, sessionNeverRan(e, p, id)
	}
	if (p.Chosen || p.LoginKnown) && holdsSession(p.Dir, id) {
		return p, false
	}
	p.Dir, p.Chosen = rec, true
	return p, false
}

// sessionNeverRan reports that Copilot never created session id, which no
// launch has recorded: every home it could be in was read and has none
// (lacksSession). Anything less is
// false and the session is resumed: Copilot then says so itself, where
// starting the id anew could lose a conversation.
func sessionNeverRan(e harness.Env, p harness.LaunchHome, id string) bool {
	homes := []string{p.Dir}
	if p.Login != "" {
		homes = append(homes, p.Login)
	}
	if o, ok := e.Overrides[ID]; !ok || o.Home == nil {
		homes = append(homes, defaultHome())
	}
	for _, home := range homes {
		if !lacksSession(home, id) {
			return false
		}
	}
	return p.LoginKnown && sessionIDRe.MatchString(id)
}

// holdsSession reports session id's folder in dir.
func holdsSession(dir, id string) bool {
	info, err := os.Stat(filepath.Join(dir, "session-state", id))
	return dir != "" && sessionIDRe.MatchString(id) && err == nil && info.IsDir()
}

// lacksSession reports a home that was read and has no folder of session id.
// A home that is not there proves nothing (a disk not mounted), but for
// ~/.copilot. A link that leads nowhere is not read.
func lacksSession(home, id string) bool {
	if home == "" {
		return false
	}
	for _, dir := range []string{home, filepath.Join(home, "session-state")} {
		if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
			return dir != home || home == defaultHome()
		}
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			return false
		}
	}
	_, err := os.Lstat(filepath.Join(home, "session-state", id))
	return errors.Is(err, fs.ErrNotExist)
}

var _ harness.LaunchHomes = Module{}
