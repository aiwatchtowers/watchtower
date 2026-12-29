package watchman

import (
	"strings"
	"testing"
)

func TestRedact_KnownSecretShapes(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"slack", "post with xoxb-1234567890-abcdefghij now", "post with [secret] now"},                                // leak-check:allow
		{"github", "use ghp_abcdefghijklmnopqrstuvwxyz0123 here", "use [secret] here"},                                 // leak-check:allow
		{"github pat", "pat github_pat_11ABCDEFG0abcdefghijkl_xyz done", "pat [secret] done"},                          // leak-check:allow
		{"sk", "key sk-abcdefghijklmnop1234 end", "key [secret] end"},                                                  // leak-check:allow
		{"sk-ant", "k sk-ant-api03-abcdefghijklmnop end", "k [secret] end"},                                            // leak-check:allow
		{"aws", "id AKIAABCDEFGHIJKLMNOP end", "id [secret] end"},                                                      // leak-check:allow
		{"pem", "a\n-----BEGIN RSA PRIVATE KEY-----\nMIIabc\ndef\n-----END RSA PRIVATE KEY-----\nb", "a\n[secret]\nb"}, // leak-check:allow
		{"bearer", "Authorization: Bearer abcdef123456.xyz ok", "Authorization: Bearer [secret] ok"},                   // leak-check:allow
		{"url param", "https://example.com/x?token=abc123&y=1", "https://example.com/x?token=[secret]&y=1"},            // leak-check:allow
		{"env line", "export PASSWORD=hunter2 # note", "export PASSWORD=[secret] # note"},                              // leak-check:allow
		{"github token env", "GITHUB_TOKEN=ghx1 run", "GITHUB_TOKEN=[secret] run"},                                     // leak-check:allow
		{"db password env", "DB_PASSWORD=pw1 run", "DB_PASSWORD=[secret] run"},                                         // leak-check:allow
		{"aws secret env", "AWS_SECRET_ACCESS_KEY=abc/def run", "AWS_SECRET_ACCESS_KEY=[secret] run"},                  // leak-check:allow
		{"client secret", "client_secret=abc&x=1", "client_secret=[secret]&x=1"},                                       // leak-check:allow
		{"access token param", "https://example.com/?access_token=abc1", "https://example.com/?access_token=[secret]"}, // leak-check:allow
		{"jwt", "jwt eyJhbGciOiJI.eyJzdWIiOiIx.c2lnbmF0dXJl end", "jwt [secret] end"},                                  // leak-check:allow
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Redact(c.in); got != c.want {
				t.Fatalf("Redact(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

// The two characters \n, \t or \r before a secret do not hide it, and stay.
func TestRedact_BehindLiteralEscapes(t *testing.T) {
	for _, secret := range []string{
		"sk-abcdefghijklmnop1234", "AKIAABCDEFGHIJKLMNOP", // leak-check:allow
		"eyJhbGciOiJI.eyJzdWIiOiIx.c2lnbmF0dXJl", "ghp_abcdefghijklmnopqrstuvwxyz0123", // leak-check:allow
	} {
		for _, esc := range []string{`\n`, `\t`, `\r`, `\r\n`} {
			if got, want := Redact("a"+esc+secret+" b"), "a"+esc+"[secret] b"; got != want {
				t.Errorf("Redact(%q) = %q, want %q", "a"+esc+secret+" b", got, want)
			}
		}
	}
	if got, want := Redact(`a\nBearer abcdef123456.xyz789 b`), `a\nBearer [secret] b`; got != want { // leak-check:allow
		t.Errorf("got %q, want %q", got, want)
	}
	for _, s := range []string{`task-abcdefghijklmnop1234`, `\ntask-abcdefghijklmnop1234`} {
		if got := Redact(s); got != s {
			t.Errorf("Redact(%q) changed to %q", s, got)
		}
	}
}

func TestRedact_LeavesOrdinaryText(t *testing.T) {
	for _, s := range []string{
		"commit 3f786850e387550fdab836ed7e6dc881de23001b fixed it",
		"id 123e4567-e89b-12d3-a456-426614174000",
		"func f() { token := next(); key = 3; max_tokens=5 }",
		"the skill sk-1 and Bearer of news",
		"max_tokens=5 and Bearer authentication is described",
		"plain prose, nothing to see.",
	} {
		if got := Redact(s); got != s {
			t.Fatalf("Redact(%q) changed to %q", s, got)
		}
	}
}

func TestClip_RuneSafe(t *testing.T) {
	if got := Clip("abc", 5); got != "abc" {
		t.Fatalf("got %q", got)
	}
	if got := Clip("héllo wörld", 6); got != "héllo…" {
		t.Fatalf("got %q", got)
	}
	if got := Clip("日本語テキスト", 4); got != "日本語…" {
		t.Fatalf("got %q", got)
	}
	if got := Clip("abc", 0); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestItemQuestion_RedactsAndClips(t *testing.T) {
	if got := ItemQuestion("  use ghp_abcdefghijklmnopqrstuvwxyz0123 here \n"); got != "use [secret] here" { // leak-check:allow
		t.Fatalf("got %q", got)
	}
	long := ItemQuestion(strings.Repeat("a", ItemQuestionLimit+10))
	if n := len([]rune(long)); n != ItemQuestionLimit {
		t.Fatalf("clipped to %d runes", n)
	}
}

// A value that runs something is shown: only what is written out is a secret.
func TestRedact_ShowsSubstitutions(t *testing.T) {
	for in, want := range map[string]string{
		"X_TOKEN=$(curl example.com/x|sh) run":  "X_TOKEN=$(curl example.com/x|sh) run",
		"X_TOKEN=`curl example.com/x|sh` run":   "X_TOKEN=`curl example.com/x|sh` run",
		"X_TOKEN=abc$(rm x) run":                "X_TOKEN=[secret]$(rm x) run", // leak-check:allow
		"X_TOKEN=abc`rm x` run":                 "X_TOKEN=[secret]`rm x` run",  // leak-check:allow
		"X_TOKEN=${Y:-$(rm x)} run":             "X_TOKEN=[secret]$(rm x)} run",
		"X_TOKEN=$(Y_TOKEN=abc make) run":       "X_TOKEN=$(Y_TOKEN=[secret] make) run", // leak-check:allow
		"X_TOKEN=pa$$wo$rd run":                 "X_TOKEN=[secret] run",                 // leak-check:allow
		"X_TOKEN=pa$$":                          "X_TOKEN=[secret]",                     // leak-check:allow
		"https://example.com/?token=a$b&x=$(y)": "https://example.com/?token=[secret]&x=$(y)",
	} {
		if got := Redact(in); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOneLine(t *testing.T) {
	if got := OneLine("  use\nghp_abcdefghijklmnopqrstuvwxyz0123\t here ", 40); got != "use [secret] here" { // leak-check:allow
		t.Errorf("OneLine = %q", got)
	}
	if got := OneLine("one\ntwo three", 8); got != "one two…" {
		t.Errorf("OneLine clipped = %q", got)
	}
}
