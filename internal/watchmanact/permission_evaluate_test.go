package watchmanact

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// A push whose text is no owner's action is allowed only when git says so:
// the guard hook lets one through that git could not read in time.
func TestEvaluatePermissionAllowsOnlyAPushGitCouldRead(t *testing.T) {
	const commit = "1111111111111111111111111111111111111111"
	push := func(ref, commit string) *GuardPush {
		return &GuardPush{Refs: []db.GuardRef{{Ref: ref, Commit: commit}}}
	}
	for _, c := range []struct {
		name, command string
		push          *GuardPush
		err           error
		want          string
	}{
		{"a branch", "git push origin feature/x", push("refs/heads/feature/x", commit), nil, PermissionAllow},
		{"a tag by a bare name", "git push origin nightly", push("refs/tags/nightly", commit), nil, ""},
		{"a deleted branch", "git push origin --delete feature/x", push("refs/heads/feature/x", db.NoCommit), nil, ""},
		{"git did not answer", "git push origin feature/x", nil, context.DeadlineExceeded, ""},
		{"several pushes", "git push origin a && git push origin b", nil, nil, ""},
		{"no push", "go test ./...", nil, errors.New("not asked"), PermissionAllow},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newTwinEnv(t)
			e.arm()
			got, _, err := EvaluatePermission(context.Background(), e.db, e.session, PermissionQuestion{Tool: "Bash", Summary: c.command},
				func(context.Context, string) string { return "feature/x" },
				func(context.Context, string, watchman.PermissionAsk) (*GuardPush, error) { return c.push, c.err }, time.Now())
			if got != c.want || (err != nil) != (c.name == "git did not answer") {
				t.Fatalf("%q, %v, want %q", got, err, c.want)
			}
		})
	}
}

// The user's scratch folder is the agent's, as it is to the guard hook.
func TestEvaluatePermissionKnowsTheScratchFolder(t *testing.T) {
	e := newTwinEnv(t)
	e.arm()
	command := fmt.Sprintf("rm -rf /private/tmp/claude-%d/s/abc/scratchpad/x", os.Getuid())
	got, _, err := EvaluatePermission(context.Background(), e.db, e.session, PermissionQuestion{Tool: "Bash", Summary: command},
		func(context.Context, string) string { return "feature/x" }, nil, time.Now())
	if err != nil || got != PermissionAllow {
		t.Fatalf("%q, %v, want allow", got, err)
	}
}
