package conformance

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"watchtower/internal/harness"
)

// authStates are the setup/auth cells: the module reads each state from
// the home folder setup/<state> of its fixtures (an empty home when it has
// none), with a binary that exists.
var authStates = []harness.AuthState{harness.AuthSignedIn, harness.AuthSignedOut, harness.AuthUnknown}

// setupCells run on every module: setup/install-recipe (at least one
// install way), setup/login (a sign-in argv) and setup/auth/<state>,
// plus setup/auth/not-installed (no binary reads as not installed), and
// for a module with a WorkbenchSetup setup/workbench-user-install.
func setupCells(h harness.Harness, fx Fixtures, tmp string) []cell {
	s := h.Setup()
	var out []cell
	recipe := cell{id: "setup/install-recipe", status: statusPass}
	if s.InstallRecipe() == (harness.Install{}) {
		recipe.status = "no install way"
	}
	login := cell{id: "setup/login", status: statusPass}
	if len(s.LoginArgv()) == 0 {
		login.status = "no sign-in argv"
	}
	out = append(out, recipe, login)

	bin := filepath.Join(tmp, "setup", "bin", string(h.ID()))
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		return append(out, cell{id: "setup/auth", status: err.Error()})
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		return append(out, cell{id: "setup/auth", status: err.Error()})
	}
	for _, want := range authStates {
		home := filepath.Join(fx.Dir, "setup", string(want))
		if _, err := os.Stat(home); err != nil {
			home = filepath.Join(tmp, "setup", "home-"+string(want))
			if err := os.MkdirAll(home, 0o755); err != nil {
				out = append(out, cell{id: "setup/auth/" + string(want), status: err.Error()})
				continue
			}
		}
		out = append(out, authCell("setup/auth/"+string(want), s, overrideEnv(h.ID(), bin, home), want))
	}
	out = append(out, authCell("setup/auth/not-installed", s, overrideEnv(h.ID(), "", filepath.Join(tmp, "setup", "home-none")), harness.AuthNotInstalled))
	if w, ok := harness.As[harness.WorkbenchSetup](h); ok {
		out = append(out, userInstallCell(w, h.ID(), filepath.Join(tmp, "setup", "home-user-install")))
	}
	return out
}

// userInstallCell: InstallUser then RemoveUser on an empty home both
// succeed, and RemoveUser leaves no file InstallUser wrote.
func userInstallCell(w harness.WorkbenchSetup, id harness.ID, home string) cell {
	c := cell{id: "setup/workbench-user-install"}
	if err := os.MkdirAll(home, 0o755); err != nil {
		c.status = err.Error()
		return c
	}
	e := overrideEnv(id, "", home)
	if err := w.InstallUser(e, "/opt/acme/bin/watchtower"); err != nil {
		c.status = "InstallUser: " + err.Error()
		return c
	}
	if err := w.RemoveUser(e); err != nil {
		c.status = "RemoveUser: " + err.Error()
		return c
	}
	var left []string
	if err := filepath.WalkDir(home, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			left = append(left, p)
		}
		return err
	}); err != nil {
		c.status = err.Error()
		return c
	}
	if len(left) > 0 {
		c.status = "RemoveUser left " + left[0]
		return c
	}
	c.status = statusPass
	return c
}

func overrideEnv(id harness.ID, bin, home string) harness.Env {
	return harness.Env{Overrides: map[harness.ID]harness.Override{id: {
		Binary: func() (string, error) {
			if bin == "" {
				return "", errors.New("conformance: no binary installed")
			}
			return bin, nil
		},
		Home: func() string { return home },
	}}}
}

func authCell(id string, s harness.Setup, e harness.Env, want harness.AuthState) cell {
	got := s.AuthStatus(context.Background(), e)
	if got != want {
		return cell{id: id, status: "reads as " + string(got) + ", want " + string(want)}
	}
	return cell{id: id, status: statusPass}
}
