package pathglob

import "testing"

func TestMatch(t *testing.T) {
	for _, tc := range []struct {
		glob, path string
		want       bool
	}{
		{"src/**/*.go", "src/a.go", true},
		{"src/**/*.go", "src/x/y/a.go", true},
		{"src/**/*.go", "srcs/a.go", false},
		{"*.go", "src/a.go", false},
		{"**", "a/b", true},
		{"a/**", "a", true},
		{"a/*", "a/b/c", false},
	} {
		if got := Match(tc.glob, tc.path); got != tc.want {
			t.Errorf("Match(%q, %q) = %v", tc.glob, tc.path, got)
		}
	}
}

func TestValid(t *testing.T) {
	for glob, want := range map[string]bool{"a/**/*.go": true, "": false, "/a": false, "a/": false, "./a": false, "../a": false, "[": false, "a//b": false} {
		if got := Valid(glob); got != want {
			t.Errorf("Valid(%q) = %v", glob, got)
		}
	}
}
