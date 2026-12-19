package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"watchtower/internal/fsutil"
)

// BindFileName is the hub dir's record of the workspace its runner serves.
// The hub dir is one per host and the workspace link names no workspace,
// so without it a daemon started for another workspace of the same data
// root would run the runner on that workspace's database: journal its rows
// into the linked workspace's zone and apply the peer's batches into it.
const BindFileName = "aoh-runner-workspace.json"

// ErrOtherWorkspace is returned when the hub dir's runner serves another workspace.
var ErrOtherWorkspace = errors.New("aoh host: this host's workspace link serves another workspace")

type binding struct {
	Zone      string `json:"zone"`
	Workspace string `json:"workspace"`
}

// CheckWorkspace refuses workspace when the hub dir's link (zone) is
// bound to another one, and writes nothing: the daemon asks it before it
// touches the database (journal triggers) for a runner, while New writes a
// new binding only once that setup went through, so a start that fails
// half-way never pins the link to a workspace whose runner never ran.
func CheckWorkspace(hubDir, zone, workspace string) error {
	_, err := boundTo(hubDir, zone, workspace)
	return err
}

// boundTo reports whether zone is already bound to workspace; an error is
// a binding to another workspace or a file that cannot be read.
func boundTo(hubDir, zone, workspace string) (bool, error) {
	if workspace == "" {
		return true, nil
	}
	raw, err := os.ReadFile(filepath.Join(hubDir, BindFileName))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("aoh host: reading %s: %w", BindFileName, err)
	}
	var b binding
	if err := json.Unmarshal(raw, &b); err != nil {
		return false, fmt.Errorf("aoh host: reading %s: %w", BindFileName, err)
	}
	if b.Zone != zone {
		return false, nil
	}
	if b.Workspace != workspace {
		return false, fmt.Errorf("%w (%q, not %q)", ErrOtherWorkspace, b.Workspace, workspace)
	}
	return true, nil
}

// BoundWorkspace is the workspace the hub dir's runner is bound to, ""
// when none is (or the file cannot be read): the CLI asks it to probe the
// daemon that runs the link's removal.
func BoundWorkspace(hubDir string) string {
	raw, err := os.ReadFile(filepath.Join(hubDir, BindFileName))
	if err != nil {
		return ""
	}
	var b binding
	if json.Unmarshal(raw, &b) != nil {
		return ""
	}
	return b.Workspace
}

// bindWorkspace binds the hub dir's link (zone) to workspace at the first
// runner start under that link, and refuses a later start for another
// workspace under the same link. A new link (another zone) binds afresh,
// to the workspace of the first daemon that runs it. workspace "" binds
// nothing (tests).
//
// Failure: a file that cannot be read or parsed refuses the start (fail
// closed: the daemon's gate keeps every gated phase off and retries); a
// failed write refuses it as well, so the next start binds again.
// Writers: the runner start only, under the runner's flock.
func bindWorkspace(hubDir, zone, workspace string) error {
	if ok, err := boundTo(hubDir, zone, workspace); ok || err != nil {
		return err
	}
	raw, err := json.Marshal(binding{Zone: zone, Workspace: workspace})
	if err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(filepath.Join(hubDir, BindFileName), raw, 0o600); err != nil {
		return fmt.Errorf("aoh host: writing %s: %w", BindFileName, err)
	}
	return nil
}
