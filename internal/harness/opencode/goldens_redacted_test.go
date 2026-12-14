package opencode

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The repository is public: live captures must carry no local paths,
// mailboxes, keys or Slack ids, and the capture set names the OpenCode
// version it was taken from.
var redactionRules = []struct {
	name string
	re   *regexp.Regexp
}{
	{"macOS home path", regexp.MustCompile(`/Users/[^$/\s"]`)},
	{"Linux home path", regexp.MustCompile(`/home/[a-z]`)},
	{"API key prefix", regexp.MustCompile(`\b(sk-[A-Za-z0-9]{8,}|ghp_[A-Za-z0-9]{8,}|xox[bp]-[A-Za-z0-9-]{8,})`)},
	{"Slack id", regexp.MustCompile(`\b[UTCW][A-Z0-9]{8,10}\b`)},
	{"real session id", regexp.MustCompile(`ses_[A-Za-z0-9]{20,}`)},
}

var emailRe = regexp.MustCompile(`[A-Za-z0-9._%+-]+@([A-Za-z0-9-]+\.)+[A-Za-z]{2,}`)

func TestOpenCodeGoldensRedacted(t *testing.T) {
	root := "testdata"
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text := string(b)
		for _, r := range redactionRules {
			if m := r.re.FindString(text); m != "" && !redactedSessionID(m) {
				t.Errorf("%s: %s %q", path, r.name, m)
			}
		}
		for _, m := range emailRe.FindAllString(text, -1) {
			if !strings.HasSuffix(m, "@example.com") && !strings.HasSuffix(m, ".example.com") {
				t.Errorf("%s: email %q", path, m)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	v, err := os.ReadFile(filepath.Join(root, "l0", "VERSION"))
	if err != nil {
		t.Fatalf("testdata/l0/VERSION: %v", err)
	}
	if !strings.Contains(string(v), "opencode v2.") {
		t.Errorf("testdata/l0/VERSION = %q, want an \"opencode v2.\" line", v)
	}
}

// redactedSessionID accepts the placeholder the captures use in place of a
// real session id.
func redactedSessionID(m string) bool {
	return strings.Trim(strings.TrimPrefix(m, "ses_"), "0") == ""
}
