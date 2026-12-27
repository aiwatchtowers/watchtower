package all

import (
	"flag"
	"os"
	"path/filepath"
	"testing"

	"watchtower/internal/prompts"
)

var updateCoachPrompt = flag.Bool("update", false, "rewrite testdata/coach_propose.golden.txt")

// TestCoachPromptUnchanged pins the coach.propose system prompt byte for
// byte with every module registered. The golden was captured before the
// prompt's harness lines moved into the modules' Coach fragments (harness
// modules, Task 8); the assembled text must stay the same, or the version
// (prompts.DefaultVersions) is bumped on purpose.
func TestCoachPromptUnchanged(t *testing.T) {
	path := filepath.Join("testdata", "coach_propose.golden.txt")
	got := prompts.Defaults[prompts.CoachPropose]
	if *updateCoachPrompt {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("coach.propose changed:\n--- got\n%s\n--- want\n%s", got, want)
	}
	if v := prompts.DefaultVersions[prompts.CoachPropose]; v != 3 {
		t.Fatalf("coach.propose version = %d, want 3", v)
	}
}
