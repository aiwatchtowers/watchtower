package gitpush

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/gitdir"
	"watchtower/internal/workbenchgit"
)

// mainBranchesFile holds the name each repository's server gave its default
// branch: the repository's common dir → the name. The app never writes
// origin/HEAD, which may be the owner's own choice.
const mainBranchesFile = "main-branches.json"

// RememberedMain is the default branch folder's server named last, "" when
// it was never asked: the hint LocalMain takes.
func RememberedMain(workspaceDir, folder string) string {
	key, err := repositoryKey(folder)
	if err != nil {
		return ""
	}
	return readMainBranches(filepath.Join(workspaceDir, scratchDir, mainBranchesFile))[key]
}

// MainName is the name of main for the texts about o's folder, as Status
// names it: without the network, and "main" when it cannot be read.
func MainName(ctx context.Context, workspaceDir string, o workbenchgit.Options) string {
	remembered := RememberedMain(workspaceDir, o.Folder)
	main, _, err := workbenchgit.LocalMain(workbenchgit.WithoutLazyFetch(ctx), o, remembered)
	if err != nil {
		log.Printf("automations: reading the name of main in %s: %v", o.Folder, err)
	}
	return mainName(main, remembered)
}

// mainName: main as found here (zero when it was not), else what its server
// named last, else "main".
func mainName(main workbenchgit.MainRef, remembered string) string {
	return cmp.Or(main.Branch, remembered, fallbackMain)
}

// readMainBranches is empty for a missing or broken file: the next fetch
// fills it again.
func readMainBranches(path string) map[string]string {
	names := map[string]string{}
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &names) != nil || names == nil {
		return map[string]string{}
	}
	return names
}

// repositoryKey is the repository's common dir, one for all its checkouts.
func repositoryKey(folder string) (string, error) {
	_, gitDir, found, err := gitdir.FindWorkTree(folder)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("%s is not in a git repository", folder)
	}
	common, err := gitdir.CommonDir(gitDir)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(common)
}

// mains knows main of each repository during one run: one fetch for all its
// recipes, a failed one included, until a push moved main.
type mains struct {
	file    string
	names   map[string]string
	fetched map[string]fetchedMain
}

type fetchedMain struct {
	main workbenchgit.MainRef
	err  error
}

func newMains(file string) *mains {
	return &mains{file: file, names: readMainBranches(file), fetched: map[string]fetchedMain{}}
}

// fetch is main as origin has it, asked once per run. The caller holds the
// queue's lock.
func (m *mains) fetch(ctx context.Context, key string, o workbenchgit.Options) (workbenchgit.MainRef, error) {
	if f, ok := m.fetched[key]; ok {
		return f.main, f.err
	}
	err := workbenchgit.ClearLeftCheckout(ctx, o)
	var main workbenchgit.MainRef
	if err == nil {
		main, err = workbenchgit.FetchMain(ctx, o)
	}
	m.fetched[key] = fetchedMain{main, err}
	if err == nil && m.names[key] != main.Branch {
		m.names[key] = main.Branch
		if err := m.save(); err != nil {
			// The push does not need it: the next fetch writes it again.
			log.Printf("automations push: remembering the name of main: %v", err)
		}
	}
	return main, err
}

// has reports whether fetch would answer without the network.
func (m *mains) has(key string) bool {
	_, ok := m.fetched[key]
	return ok
}

// moved drops what the last fetch said.
func (m *mains) moved(key string) { delete(m.fetched, key) }

// local is main without the network.
func (m *mains) local(ctx context.Context, key string, o workbenchgit.Options) (workbenchgit.MainRef, bool, error) {
	return workbenchgit.LocalMain(ctx, o, m.names[key])
}

func (m *mains) save() error {
	data, err := json.Marshal(m.names)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(m.file), 0o700); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(m.file, data, 0o600)
}

// learnMains asks the server for main's name in each In Git folder that has
// recipes and no main known here, so the cards can compare with it. Without
// an answer the next launch asks again.
func (s *session) learnMains(ctx context.Context) error {
	all, err := s.DB.ListAutomations(db.AutomationFilter{Scope: "workbench"})
	if err != nil {
		return err
	}
	folders := map[string]db.AutomationPush{}
	for _, a := range all {
		folders[recipeFolder(a.Path)] = db.AutomationPush{Path: a.Path, WorkbenchID: a.ProjectID}
	}
	for _, p := range folders {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := s.learnMain(ctx, p)
		if err != nil && ctx.Err() == nil && !noOrigin(err) &&
			!workbenchgit.IsNetworkError(err) && !errors.Is(err, workbenchgit.ErrNoDefaultBranch) {
			log.Printf("automations push: asking origin for the name of main: %v", err)
		}
	}
	return ctx.Err()
}

func (s *session) learnMain(ctx context.Context, p db.AutomationPush) error {
	rc, reason, err := s.locate(ctx, p)
	if err != nil || reason != "" {
		return err
	}
	if _, known, err := s.mains.local(ctx, rc.key, rc.o); known || err != nil {
		return err
	}
	_, err = s.mains.fetch(ctx, rc.key, rc.o)
	return err
}
