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

// Each span holds its word with the quotes, and the texts are SplitWords'.
func TestSplitSpans(t *testing.T) {
	text := "git  commit -m'a b' \\\n --x=\"c \\\" d\" '' e\\ f"
	spans, ok := SplitSpans(text)
	if !ok {
		t.Fatal("not read")
	}
	want := [][2]string{{"git", "git"}, {"commit", "commit"}, {"-ma b", "-m'a b'"}, {`--x=c " d`, `--x="c \" d"`}, {"", "''"}, {"e f", `e\ f`}}
	if len(spans) != len(want) {
		t.Fatalf("spans = %+v", spans)
	}
	for i, s := range spans {
		if s.Text != want[i][0] || text[s.Start:s.End] != want[i][1] {
			t.Errorf("span %d = %q raw %q, want %q", i, s.Text, text[s.Start:s.End], want[i])
		}
	}
	if _, ok := SplitSpans("echo 'open"); ok {
		t.Error("an unterminated quote was read")
	}
}

// An & is part of a redirect only after a > or < that is one itself: after an
// escaped or quoted one it sends the command to the background.
func TestHiddenText_Background(t *testing.T) {
	for text, want := range map[string]bool{
		`echo \>& ls`: true, `echo \<& ls`: true, `echo x\>& ls`: true, `echo '>'& ls`: true, `echo ">"& ls`: true,
		`echo > \>& ls`: true, `echo & ls`: true, `echo \\\>& ls`: true,
		`echo 2>&1`: false, `echo >&2`: false, `echo \\>&2`: false, `cat <&3`: false, `echo \>>&2`: false, `echo &> x`: false,
		`echo '\>& ls'`: false, `echo "\>& ls"`: false,
	} {
		if got := HiddenText(text); got != want {
			t.Errorf("HiddenText(%q) = %v, want %v", text, got, want)
		}
	}
}
