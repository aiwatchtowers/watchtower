package agy

import (
	"context"
	"errors"
	"log"
	"path/filepath"
	"syscall"

	"watchtower/internal/config"
	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
)

// CLILaunchArgs is `workbench launch-args --agent agy`: the binary, its folder
// for PATH and the flags of a start. File edits need no question of agy's own:
// Watchtower's review of the changes stands behind them. No --model: a session
// has no model to pass, so agy uses the owner's.
func (module) CLILaunchArgs(e harness.Env, _ harness.SessionLaunch) (harness.LaunchArgs, error) {
	path, _ := setup{}.Binary(e)
	if path == "" {
		return harness.LaunchArgs{}, harness.ErrBinaryNotFound
	}
	return harness.LaunchArgs{Binary: path, PathPrepend: filepath.Dir(path), Args: []string{"--mode", "accept-edits"},
		SessionFlag: "-r", PromptFlag: "-i"}, nil
}

// LaunchCommand is agy as CLILaunchArgs resolved it: `-r <id>` for a resume,
// no session flag without an id (agy makes its own).
func (adapter) LaunchCommand(s sessionagent.Start) sessionagent.LaunchCommand {
	return sessionagent.FlagLaunchCommand(s)
}

// PrepareSession implements harness.SessionPreparer: the trust the owner gave
// the repository goes to the worktree the session starts in (copyTrust), and
// entries of worktrees that are gone leave. It never stops a start: without
// the trust agy asks the owner in its terminal.
func (module) PrepareSession(ctx context.Context, in harness.PrepareInput) ([]string, error) {
	settings, record, err := trustFiles()
	if err == nil {
		_, pruned := pruneTrust(ctx, settings, record)
		err = errors.Join(pruned, copyTrust(ctx, settings, record, in.Folder, in.MainFolder))
	}
	if err != nil {
		log.Printf("agy: session %d: folder trust: %s", in.Row, withoutPaths(err))
	}
	return nil, nil
}

// HookConfigPaths implements harness.WorkbenchSetup.
func (module) HookConfigPaths(string) []string { return nil }

// InstallUser implements harness.WorkbenchSetup.
func (module) InstallUser(harness.Env, string) error { return nil }

// RemoveUser implements harness.WorkbenchSetup.
func (module) RemoveUser(harness.Env) error { return nil }

// CleanupFiles implements harness.WorkbenchSetup: agy has no launch files, but
// the trust of worktrees that are gone is taken back here too. The paths are
// not in the answer, which lists removed files.
func (module) CleanupFiles(string, func() (map[string]bool, error)) ([]string, error) {
	settings, record, err := trustFiles()
	if err == nil {
		_, err = pruneTrust(context.Background(), settings, record)
	}
	return nil, err
}

// withoutPaths is err for a log line, which carries no path: the system's
// reason, "timeout" for a lock that stayed held, else trust.go's own words.
func withoutPaths(err error) string {
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		return errno.Error()
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "timeout"
	}
	return err.Error()
}

// trustFiles are agy's settings file and Watchtower's record of the trust it
// copied there. The record is one for all workspaces, as the settings are.
func trustFiles() (settings, record string, err error) {
	home := adapter{}.Home(harness.Env{})
	if home == "" {
		return "", "", errors.New("agy trust: no home folder")
	}
	support, err := config.AppSupportDir()
	if err != nil {
		return "", "", err //nolint:wrapcheck // says what is missing
	}
	return filepath.Join(home, "settings.json"), filepath.Join(support, "agy-trust.json"), nil
}

var (
	_ harness.CLILauncher     = module{}
	_ harness.SessionPreparer = module{}
	_ harness.WorkbenchSetup  = module{}
)
