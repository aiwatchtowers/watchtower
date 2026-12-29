package sessionstart

import (
	"context"
	"os"
	"path/filepath"
	"strconv"

	"watchtower/internal/devpack"
	"watchtower/internal/harness"
)

// PrepareSession writes the files agent's session needs before its process
// starts (harness.SessionPreparer) and returns the environment entries that
// go with them; nothing for an agent that needs none, and for a shell. Both
// launch paths go through it, so a row's files are the same whoever starts
// it. in's MCPArgs (the workbench's server) and SkillDirs (the skills
// folders of folder, the one the agent starts in, that hold Watchtower's
// workbench skills: the agent reads them even with its .claude compat off),
// Folder and MainFolder are filled here.
func PrepareSession(ctx context.Context, agent, folder string, in harness.PrepareInput, workbenchID int64) ([]string, error) {
	h, err := harness.Lookup(harness.ID(agent))
	if err != nil {
		return nil, nil //nolint:nilerr // a shell; Launch has refused an unknown agent
	}
	p, ok := harness.As[harness.SessionPreparer](h)
	if !ok {
		return nil, nil
	}
	in.MCPArgs = []string{"mcp", "--workbench", strconv.FormatInt(workbenchID, 10), "--agent", agent}
	in.SkillDirs = nil
	for _, dir := range devpack.FolderSkillDirs(folder) {
		if info, err := os.Stat(dir); err == nil && info.IsDir() && filepath.IsAbs(dir) {
			in.SkillDirs = append(in.SkillDirs, dir)
		}
	}
	in.Folder, in.MainFolder = folder, ""
	if resolved, err := filepath.EvalSymlinks(folder); err == nil {
		in.Folder = resolved
	}
	if main, linked := devpack.MainCheckout(in.Folder); linked {
		in.MainFolder = main
	}
	return p.PrepareSession(ctx, in) //nolint:wrapcheck // the module's own sentence
}
