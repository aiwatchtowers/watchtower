package copilot

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"watchtower/internal/harness"
)

// homeDir is the Copilot home a reader looks in: the Env override, else the
// recorded home of session e.Session when the session's events file is there
// (recordedHome), else COPILOT_HOME when absolute, else ~/.copilot ("" when
// the user home is unknown). Copilot owns everything under it; Watchtower
// only reads it, except the hook file. It never asks the login shell.
func homeDir(e harness.Env) string {
	return homeDirIn(e, func() []string {
		homes, _ := recordedHomes(e.LaunchDir) // unreadable: no record
		return homes
	}, holdsSession)
}

// homeDirIn is homeDir with the recorded homes from homes (recordedHomeIn)
// and holds as the check that a home has the session's events file.
func homeDirIn(e harness.Env, homes func() []string, holds func(dir, id string) bool) string {
	if o, ok := e.Overrides[ID]; ok && o.Home != nil {
		return o.Home()
	}
	if rec := recordedHomeIn(e.LaunchDir, e.Session, homes, holds); rec != "" && holds(rec, e.Session) {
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
// session never ran as far as the disk says. p is the home this launch would
// choose, rec the recorded one ("" for none). Only the session's events file
// is a trace of it (sessionTrace): Copilot makes the session's folder at
// startup, before any prompt, and --resume of such a session fails. The
// session stays where it is seen; when it is seen nowhere, rec stays its
// home, and it never ran unless one of the homes could not be read. A record
// alone says nothing, and the row's word comes first (CLILaunchArgs). A home
// other than p is pinned. The table is in the plan's as-built notes of
// Task C8.
func sessionHome(e harness.Env, p harness.LaunchHome, rec, id string) (home harness.LaunchHome, neverRan bool) {
	at := func(dir string) harness.LaunchHome {
		h := p
		h.Dir, h.Chosen = dir, true
		return h
	}
	homes := []harness.LaunchHome{}
	if rec == "" || p.Chosen || p.LoginKnown { // else p is a guess, and rec is not
		homes = append(homes, p)
	}
	if rec != "" {
		homes = append(homes, at(rec))
	}
	if o, ok := e.Overrides[ID]; !ok || o.Home == nil {
		homes = append(homes, at(p.Login), at(defaultHome()))
	}
	neverRan = sessionIDRe.MatchString(id)
	for _, h := range homes {
		seen, read := sessionTrace(h.Dir, id)
		if seen {
			return h, false
		}
		neverRan = neverRan && read
	}
	if rec != "" {
		return at(rec), neverRan
	}
	return p, neverRan
}

// holdsSession reports session id's events file in dir.
func holdsSession(dir, id string) bool {
	_, ok := LocateEvents(dir, id, "")
	return ok
}

// sessionTrace looks for session id's events file in home. read is false
// when home could not be asked: no permission, or something in the file's
// place that is not this session's. A home that is not there was read.
func sessionTrace(home, id string) (seen, read bool) {
	if home == "" || holdsSession(home, id) {
		return home != "", true
	}
	_, err := os.Stat(filepath.Join(home, "session-state", id, eventsFile))
	return false, errors.Is(err, fs.ErrNotExist)
}

// uncheckedHome is why the home a session should be in (rec, else p) could
// not be asked, for harness.LaunchArgs.Unchecked: it is not there, it is a
// link to something that is not there (a disk not mounted), or its
// session-state, session id's folder there or its events file is, or the
// login shell did not say which one it is. "" when it was asked.
func uncheckedHome(p harness.LaunchHome, rec, id string) string {
	if rec == "" && !p.Chosen && !p.LoginKnown {
		return "the login shell did not say which Copilot folder it uses, and only " + p.Dir + " was looked in"
	}
	home := cmp.Or(rec, p.Dir)
	if home == "" {
		return "the Copilot folder is not known"
	}
	if gone(home) {
		return "the Copilot folder " + home + " is not there"
	}
	state := filepath.Join(home, "session-state")
	for _, at := range [][2]string{{state, "folder"}, {filepath.Join(state, id), "folder"}, {filepath.Join(state, id, eventsFile), "file"}} {
		if _, err := os.Lstat(at[0]); err == nil && gone(at[0]) { // a link; no such name at all is an answer
			return "the Copilot " + at[1] + " " + at[0] + " is a link to a " + at[1] + " that is not there"
		}
	}
	return ""
}

func gone(path string) bool {
	_, err := os.Stat(path)
	return errors.Is(err, fs.ErrNotExist)
}

var _ harness.LaunchHomes = Module{}
