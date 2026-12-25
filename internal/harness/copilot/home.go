package copilot

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"watchtower/internal/harness"
)

// homeDir is the Copilot home: the Env override, else COPILOT_HOME when
// absolute, else ~/.copilot ("" when the user home is unknown). Copilot
// owns everything under it; Watchtower only reads it, except the hook file.
func homeDir(e harness.Env) string {
	if o, ok := e.Overrides[ID]; ok && o.Home != nil {
		return o.Home()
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
var loginHome = rememberAnswer(func() (string, error) {
	out, err := harness.LoginShellHome(&harness.LoginShellLimit{Ctx: context.Background(),
		Timeout: harness.LoginShellTimeout}, loginShell(), homeVar)
	if err != nil {
		return "", err //nolint:wrapcheck // read as "no answer"
	}
	if out = strings.TrimSpace(out); !filepath.IsAbs(out) {
		out = ""
	}
	return out, nil
})

func rememberAnswer(ask func() (string, error)) func() (string, bool) {
	var mu sync.Mutex
	var known bool
	var answer string
	return func() (string, bool) {
		mu.Lock()
		defer mu.Unlock()
		if !known {
			v, err := ask()
			if err != nil {
				return "", false
			}
			answer, known = v, true
		}
		return answer, true
	}
}

// launchHome is the Copilot home one launch uses.
type launchHome struct {
	dir string
	// chosen: the owner (or a test) named it; false for ~/.copilot.
	chosen bool
}

// launchHomeDir is homeDir, asking the login shell too: a launch runs in
// one, so a COPILOT_HOME only the owner's profile sets is the home Copilot
// uses, while a process started by the app or launchd does not see it. The
// hook file goes there, and a chosen home is written into the launch
// (LaunchArgs.Env), so the session and the file agree whatever the profile
// says. A login shell that gives no answer reads as none set: the hook file
// goes to ~/.copilot and nothing is pinned, so a home the profile does set
// is still the session's (it then runs without the hooks).
func launchHomeDir(e harness.Env) launchHome {
	if o, ok := e.Overrides[ID]; ok && o.Home != nil {
		dir := o.Home()
		return launchHome{dir: dir, chosen: dir != ""}
	}
	if v := os.Getenv(homeVar); filepath.IsAbs(v) {
		return launchHome{dir: v, chosen: true}
	}
	if v, _ := loginHome(); v != "" {
		return launchHome{dir: v, chosen: true}
	}
	return launchHome{dir: defaultHome()}
}

// sessionNeverRan reports that Copilot never created session id: no
// session-state/<id> in the home this launch uses, nor in any an earlier
// one could have (the login shell's, ~/.copilot). It is true only on that
// evidence. A home that cannot be read, a chosen one that is not there (a
// disk not mounted), a login shell with no answer: false, and the caller
// resumes as it always did — Copilot then says so itself, where starting
// the id anew could lose a conversation.
func sessionNeverRan(e harness.Env, home launchHome, id string) bool {
	if !sessionIDRe.MatchString(id) || home.dir == "" {
		return false
	}
	homes := []launchHome{home}
	if o, ok := e.Overrides[ID]; !ok || o.Home == nil {
		login, known := loginHome()
		if !known {
			return false
		}
		if login != "" {
			homes = append(homes, launchHome{dir: login, chosen: true})
		}
		homes = append(homes, launchHome{dir: defaultHome()})
	}
	for _, h := range homes {
		if !holdsNoSession(h, id) {
			return false
		}
	}
	return true
}

// holdsNoSession reports a home that was read and has no folder of session
// id. A link that leads nowhere is not read.
func holdsNoSession(h launchHome, id string) bool {
	for _, dir := range []string{h.dir, filepath.Join(h.dir, "session-state")} {
		if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
			return dir != h.dir || !h.chosen
		}
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			return false
		}
	}
	_, err := os.Lstat(filepath.Join(h.dir, "session-state", id))
	return errors.Is(err, fs.ErrNotExist)
}
