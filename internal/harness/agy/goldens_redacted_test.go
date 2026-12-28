package agy

import (
	"io/fs"
	"os"
	"regexp"
	"strings"
	"testing"
)

// zeroUUID stands for every id in the captures.
const zeroUUID = "00000000-0000-0000-0000-000000000000"

// The conformance runner writes its own made-up session id into this golden;
// no capture may hold it.
const (
	runnerGolden  = "conformance/analytics/rows.golden.json"
	runnerSession = "00000000-0000-4000-8000-000000000555"
)

// redactionRules is what a capture may not hold (the repository is public);
// a match that allowed accepts is a placeholder.
var redactionRules = []struct {
	name    string
	re      *regexp.Regexp
	allowed func(string) bool
}{
	{"macOS home path", regexp.MustCompile(`/Users/[^/\s"\\]+`), func(m string) bool { return m == "/Users/user" }},
	{"Linux home path", regexp.MustCompile(`/home/[^/\s"\\]+`), func(m string) bool { return m == "/home/user" }},
	{"email", regexp.MustCompile(`[A-Za-z0-9._%+-]+@([A-Za-z0-9-]+\.)+[A-Za-z]{2,}`), func(m string) bool { return strings.HasSuffix(m, "@example.com") }},
	// The last digit may tell a parent from its subagent.
	{"UUID", regexp.MustCompile(`(?i)\b[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}\b`), func(m string) bool { return m[:len(m)-1] == zeroUUID[:len(zeroUUID)-1] }},
	{"temporary folder", regexp.MustCompile(`/private/|/var/folders/|/tmp/`), func(string) bool { return false }},
	{"name of a live run's root", regexp.MustCompile(`agy-probe`), func(string) bool { return false }},
	{"call id", regexp.MustCompile(`\bcall_\d{6,}`), func(string) bool { return false }},
	{"account tier", regexp.MustCompile(`"tier":\s*\{`), func(string) bool { return false }},
	{"account plan beside the email", regexp.MustCompile(`(<email>|\S+@\S+) \([^)\n]*\)`), func(m string) bool {
		return strings.HasSuffix(m, "(<plan>)") || strings.HasSuffix(m, "(Google OAuth)")
	}},
	{"account plan", regexp.MustCompile(`Antigravity [^()<\n]*Quota`), func(string) bool { return false }},
	{"grounding URL", regexp.MustCompile(`vertexaisearch|grounding-api-redirect`), func(string) bool { return false }},
	{"Google token or JWT", regexp.MustCompile(`ya29\.|AIza|eyJ`), func(string) bool { return false }},
}

// unredacted names what text holds that a public capture may not.
func unredacted(text string) []string {
	var found []string
	for _, r := range redactionRules {
		for _, m := range r.re.FindAllString(text, -1) {
			if !r.allowed(m) {
				found = append(found, r.name)
			}
		}
	}
	return found
}

func TestAgyGoldensRedacted(t *testing.T) {
	root, err := os.OpenRoot("testdata")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	files := root.FS()
	seen := 0
	err = fs.WalkDir(files, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(files, path)
		if err != nil {
			return err
		}
		seen++
		text := string(b)
		if path == runnerGolden {
			text = strings.ReplaceAll(text, runnerSession, zeroUUID)
		}
		// The kind only: a failing run must not print what it found.
		for _, name := range unredacted(text) {
			t.Errorf("%s: %s", path, name)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen < 2 {
		t.Fatalf("%d capture files read", seen)
	}
	v, err := fs.ReadFile(files, "l0/VERSION")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(strings.TrimSpace(string(v))) {
		t.Error("testdata/l0/VERSION: want only the agy version the captures were taken from, as MAJOR.MINOR.PATCH")
	}
}

// The rules catch what they are for, and let the placeholders through.
func TestAgyRedactionRulesCatch(t *testing.T) {
	for _, bad := range []string{
		"/Users/" + "someone/x", "/home/" + "someone", "a@" + "corp.test",
		"/private" + "/x", "/var" + "/folders/x", "/tmp" + "/x", ".agy-" + "probe-0", "call_" + "1234567", `"ti` + `er": {`,
		"vertexai" + "search.example.com", "/grounding-api-" + "redirect/x",
		"12345678-1234-4234-8234-123456789abc", runnerSession, "ya" + "29.x", "AI" + "zaSy", "ey" + "J0",
		"<email> (" + "Some Plan)", "Antigravity " + "Some Quota",
	} {
		if len(unredacted(bad)) == 0 {
			t.Errorf("%q passes", bad)
		}
	}
	if got := unredacted("/Users/user/x user@example.com <email> (<plan>) <email> (Google OAuth) " + zeroUUID); got != nil {
		t.Errorf("placeholders fail: %v", got)
	}
}
