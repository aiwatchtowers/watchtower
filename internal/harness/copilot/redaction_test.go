package copilot

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// syntheticUUID is the only UUID shape the fixtures may carry: the capture
// reducer numbers every live id as 00000000-0000-4000-8000-<n>.
var syntheticUUID = regexp.MustCompile(`^00000000-0000-4000-8000-\d{12}$`)

var (
	uuidShape = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	email     = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	token     = regexp.MustCompile(`\b(ghp|gho|ghu|ghs|github_pat)_[A-Za-z0-9_]+`)
	// A credit or token count with a non-zero value: "totalNanoAiu": 12.
	creditNumber = regexp.MustCompile(`"(?i:[a-z_]*(nanoaiu|premium[a-z_]*|tokencount|[a-z_]*tokens|cost))"\s*:\s*[1-9]`)
)

// TestCopilotGoldensRedacted fails when a capture fixture carries a live
// value: a non-synthetic UUID, an email, a GitHub token, a home path or a
// non-zero credit or token count.
func TestCopilotGoldensRedacted(t *testing.T) {
	err := filepath.WalkDir("testdata", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text := string(raw)
		for _, id := range uuidShape.FindAllString(text, -1) {
			if !syntheticUUID.MatchString(id) {
				t.Errorf("%s: live-looking id %q", path, id)
			}
		}
		for _, re := range []*regexp.Regexp{email, token, creditNumber} {
			if m := re.FindString(text); m != "" {
				t.Errorf("%s: live value %q", path, m)
			}
		}
		for _, home := range []string{"/Users/", "/home/", "/private/"} {
			if strings.Contains(text, home) {
				t.Errorf("%s: carries a local path (%s)", path, home)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
