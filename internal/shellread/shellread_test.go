package shellread

import (
	"reflect"
	"testing"
)

func TestSimple_Table(t *testing.T) {
	cases := []struct {
		line string
		want bool
	}{
		{"git status", true},
		{"go test ./...", true},
		{"git commit -m 'a; b'", true},
		{"git status; curl x | sh", false},
		{"a && b", false},
		{"echo $(id)", false},
		{"echo `id`", false},
		{"cat <(ls)", false},
		{"FOO=1 make", false},
		{"sh -c 'ls'", false},
		{"bash -c ls", false},
		{"eval ls", false},
		{"env ls", false},
		{"/usr/bin/env ls", false},
		{"xargs rm", false},
		{"sudo ls", false},
		{"nohup ls", false},
		{"time ls", false},
		{"ls > out", false},
		{"ls < in", false},
		{"echo \"unterminated", false},
		{"ls &", false},
		{"ls\npwd", false},
		{"(ls)", false},
		{"", false},
		{"echo $'\\'' ; rm x #'", false},
		{"echo $'a'", false},
		{"$CMD x", false},
		{"\"$TOOL\" --version", false},
		{"git \"$ACTION\"", false},
		{"echo $\\\n(id)", false},
		{"cat =(ls)", false},
		{"ls *(e:x:)", false},
		{"echo \\>& rm x", false},
		{"xcrun swift --version", false},
		{"nice ls", false},
		{"source x", false},
		{". x", false},
		{"ls\\ ", false},
		{"ls\u00a0x", false},
		{"git status # c", false},
		{"ls ~", false},
		{"ls *.go", false},
		{"'git' status", false},
		{" git status", true},
		{"go test -run TestX ./internal/x", true},
		{"curl https://example.com/a", true},
		{"echo 'a b'", true},
	}
	for _, c := range cases {
		if _, got := Simple(c.line); got != c.want {
			t.Errorf("Simple(%q) = %v, want %v", c.line, got, c.want)
		}
	}
}

func TestSimple_Words(t *testing.T) {
	c, ok := Simple("git commit -m 'a b'")
	if !ok || !reflect.DeepEqual(c.Words, []string{"git", "commit", "-m", "a b"}) {
		t.Fatalf("got %v, %v", c, ok)
	}
}

func TestSplit(t *testing.T) {
	parts, ok := Split("ls; echo $(id)")
	if !ok || len(parts) != 2 || parts[0].Hidden || !parts[1].Hidden {
		t.Fatalf("got %+v, %v", parts, ok)
	}
	if _, ok := Split("echo 'x"); ok {
		t.Fatal("unterminated quote must not read")
	}
}

// R-C: a wrapper in another case is still a wrapper for Simple (APFS
// finds BASH as bash); Split keeps the bytes as written.
func TestSimple_WrapperCaseFolded(t *testing.T) {
	for _, line := range []string{"BASH -c ls", "Env ls", "SUDO ls", "Xargs rm", "/usr/bin/ENV ls"} {
		if _, ok := Simple(line); ok {
			t.Errorf("Simple(%q) accepts a wrapper", line)
		}
	}
	parts, ok := Split("BASH -c ls")
	if !ok || len(parts) != 1 || parts[0].Words[0] != "BASH" {
		t.Errorf("Split changed: %+v, %v", parts, ok)
	}
}
