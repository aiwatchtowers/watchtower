package cmd

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionstart"
)

// What a launch whose flags are made per session (harness.PerSessionLaunch)
// needs from this computer, shared by its writers and its cleanup: the
// session starts of the CLI and the daemon, `workbench launch-args` (the
// Desktop), `integrate user-setup` and `workbench cleanup`.

// stableCLIPath is the watchtower CLI an agent's user-level setup names: the
// Desktop's installed copy (<app support>/bin/watchtower), which survives an
// app update and is the same for every writer; without one (a computer with
// no Desktop, a developer build) this binary. The copy wins even over a
// newer binary run by hand, so two writers never flip the file.
func stableCLIPath() (string, error) {
	if dir, err := config.AppSupportDir(); err == nil {
		p := filepath.Join(dir, "bin", "watchtower")
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	bin, err := workbenchExecutable()
	if err != nil {
		return "", fmt.Errorf("determining the watchtower binary path: %w", err)
	}
	return bin, nil
}

// launchRuntimeDir is the folder of per-session launch files
// (harness.SessionLaunch.RuntimeDir) of the workspace whose database is at
// dbPath. It is beside the database so that cleanup compares the files with
// the rows that own them.
func launchRuntimeDir(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), "harness", "launch")
}

// launchMCPArgs are the global flags a session's MCP server needs to read
// the config and workspace this process uses: none for the defaults.
func launchMCPArgs() ([]string, error) {
	var args []string
	if flagConfig != "" && flagConfig != builtinConfigPath() {
		path, err := filepath.Abs(flagConfig)
		if err != nil {
			return nil, fmt.Errorf("resolving the config path: %w", err)
		}
		args = append(args, "--config", path)
	}
	if flagWorkspace != "" {
		args = append(args, "--workspace", flagWorkspace)
	}
	return args, nil
}

// launchEnv is the harness Env of a per-session launch: agentSeamsEnv with
// the launch-args seam over it.
func launchEnv(cfg *config.Config) harness.Env {
	e := agentSeamsEnv(cfg)
	for id, o := range launchArgsOverrides {
		e.Overrides[id] = o
	}
	return e
}

// sessionLaunchHost is this computer's sessionstart.LaunchHost for cfg's
// workspace.
func sessionLaunchHost(cfg *config.Config) (sessionstart.LaunchHost, error) {
	cli, err := stableCLIPath()
	if err != nil {
		return sessionstart.LaunchHost{}, err
	}
	bin, err := workbenchExecutable()
	if err != nil {
		return sessionstart.LaunchHost{}, fmt.Errorf("determining the watchtower binary path: %w", err)
	}
	mcpArgs, err := launchMCPArgs()
	if err != nil {
		return sessionstart.LaunchHost{}, err
	}
	return sessionstart.LaunchHost{Env: launchEnv(cfg), CLI: cli, MCPCLI: bin, MCPArgs: mcpArgs,
		RuntimeDir: launchRuntimeDir(cfg.DBPath())}, nil
}

// cleanupLaunchFiles removes the per-session launch files of every module
// whose session no row of database, opened at dbPath, names any more, and
// returns their paths.
// One module's failure does not stop the next.
func cleanupLaunchFiles(dbPath string, database *db.DB) ([]string, error) {
	var removed []string
	var errs []error
	for _, h := range harness.With[harness.WorkbenchSetup]() {
		setup, _ := harness.As[harness.WorkbenchSetup](h)
		paths, err := setup.CleanupFiles(launchRuntimeDir(dbPath), database.RowAgentSessionIDs)
		removed = append(removed, paths...)
		if err != nil {
			errs = append(errs, err)
		}
	}
	return removed, errors.Join(errs...)
}

// launchFilesStep is cleanupLaunchFiles for `workbench cleanup`: only a
// whole --apply outside an agent's terminal session (coachScratchStep's
// rule) runs it; a failure is a note on stderr, never the cleanup's.
func launchFilesStep(errOut io.Writer, f cleanupFlags, caller int64, dbPath string, database *db.DB) []string {
	if f.sweep || !f.apply || len(f.items) > 0 || caller != 0 {
		return nil
	}
	removed, err := cleanupLaunchFiles(dbPath, database)
	if err != nil {
		fmt.Fprintf(errOut, "cleanup: removing ended sessions' launch files: %v\n", err)
	}
	return removed
}

// launchFilesPass is cleanupLaunchFiles in the daemon's cleanup pass, which
// covers the rows the Desktop deleted. The log carries counts and the
// error's type only (FILES-01: the text has paths).
func launchFilesPass(dbPath string, database *db.DB, logger *log.Logger) {
	removed, err := cleanupLaunchFiles(dbPath, database)
	if len(removed) > 0 {
		logger.Printf("session cleanup: %d launch file(s) of ended sessions removed", len(removed))
	}
	if err != nil {
		logger.Printf("session cleanup: removing launch files failed (%T)", err)
	}
}
