package docscheck

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// fixture is a small tree that breaks no rule; each case adds to it.
func fixture(changes map[string]string) map[string]string {
	files := map[string]string{
		"CLAUDE.md":               "# Notes\n",
		"cmd/root.go":             "package cmd\n",
		"internal/db/open.go":     "package db\n",
		"docs/README.md":          "# Docs\n\n| Folder | Holds |\n|---|---|\n| `features/` | Notes |\n| `inventory/` | Contracts |\n",
		"docs/features/README.md": "# Notes\n\n- [Alpha](alpha.md): what it does.\n",
		"docs/features/alpha.md":  "# Alpha\n\n## How it works\n",
		"docs/inventory/chat.md":  "# Chat\n",
	}
	maps.Copy(files, changes)
	return files
}

func repoOf(files map[string]string) *Repo {
	fsys := fstest.MapFS{}
	for name, text := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(text)}
	}
	return NewRepo(fsys, slices.Collect(maps.Keys(files)))
}

// check returns the findings as "file:line: message".
func check(t *testing.T, changes map[string]string) []string {
	t.Helper()
	found, err := repoOf(fixture(changes)).Check()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range found {
		out = append(out, f.String())
	}
	return out
}

func TestRules(t *testing.T) {
	const note = "docs/features/alpha.md"
	tests := []struct {
		name    string
		changes map[string]string
		// want holds the start of each finding, in order; none when empty.
		want []string
	}{
		{"clean", nil, nil},

		{"dead link", map[string]string{note: "# A\n\n[x](beta.md)\n"},
			[]string{note + `:3: link "beta.md" leads to docs/features/beta.md`}},
		{"dead image, reference and html link", map[string]string{"README.md": "![p](p.png)\n[x][r]\n<img src=\"q.png\">\n\n[r]: gone.md\n"},
			[]string{`README.md:1: link "p.png"`, `README.md:2: link "gone.md"`, `README.md:3: link "q.png"`}},
		{"dead anchor", map[string]string{note: "# A\n\n[x](#nowhere) [y](../README.md#nope)\n"},
			[]string{note + `:3: link "#nowhere": docs/features/alpha.md has no heading`, note + `:3: link "../README.md#nope": docs/README.md has no heading`}},
		{"wrong letter case", map[string]string{note: "[x](../readme.md)\n"},
			[]string{note + `:1: link "../readme.md"`}},
		{"a skill's link", map[string]string{".claude/skills/s/SKILL.md": "[x](gone.md)\n"},
			[]string{`.claude/skills/s/SKILL.md:1: link "gone.md"`}},
		{"good links", map[string]string{
			note: "# A `b`: c_d\n## Same\n## Same\n<a id=\"own\"></a>\n[1](#a-b-c_d) [2](#same-1) [3](#own) [4](../) [5](../../cmd/root.go#L3)\n" +
				"[6](https://x.example/a.md) [7](mailto:a@example.com) [8](alpha.md \"title\") [9](../../cmd)\n"}, nil},
		{"repeated headings", map[string]string{note: "# Setup\n## Setup-1\n## Setup\n\n[x](#setup-1) [y](#setup-2) [z](#setup-3)\n"},
			[]string{note + `:5: link "#setup-3"`}},
		{"links in code", map[string]string{note: "`[x](gone.md)` and ``a ` [x](gone.md)``\n\n```md\n[x](gone.md)\n```\n\n- item\n  ~~~\n  [x](gone.md)\n  ~~~\n"}, nil},
		{"link after a lone backtick", map[string]string{note: "a ` b\n\n[x](gone.md) ` c\n"},
			[]string{note + `:3: link "gone.md"`}},
		{"link forms", map[string]string{"cmd/a(b).md": "", note: "[x](../../cmd/a(b).md) [x](gone(1).md)\n[x](\ngone.md) \\[x](esc.md)\n\n- a ` b\n- [x](two.md) ` c\n"},
			[]string{note + `:1: link "gone(1).md"`, note + `:2: link "gone.md"`, note + `:6: link "two.md"`}},
		{"html tags", map[string]string{note: "<p>\n<IMG alt=\"a\"\n  SRC='gone.png' srcset=\"a.png 1x, b.png 2x\">\n<!--\n<img src=\"c.png\"> --><a href=\"gone.md\">\n</p>\n"},
			[]string{note + `:2: link "gone.png"`, note + `:5: link "gone.md"`}},
		{"html after a comment of several lines", map[string]string{note: "<!-- a\nb --> <a id=\"own\" href=\"gone.md\">x</a>\n\n[x](#own)\n"},
			[]string{note + `:2: link "gone.md"`}},
		{"root-relative, query and escapes", map[string]string{"cmd/a b.md": "# Ü\n", note: "[1](/docs/README.md) [2](/docs/gone.md) [3](../README.md?x=1#docs) [4](gone.md?x=1)\n[5](../../cmd/a%20b.md#%C3%BC) [6](gone%20b.md)\n"},
			[]string{note + `:1: link "/docs/gone.md" leads to docs/gone.md`, note + `:1: link "gone.md?x=1" leads to docs/features/gone.md`, note + `:2: link "gone%20b.md" leads to docs/features/gone b.md`}},
		{"fence on a list line", map[string]string{note: "- ```sh\n  a\n\n[x](gone.md)\n"},
			[]string{note + `:4: link "gone.md"`}},
		{"open fence", map[string]string{note: "a\n\n```\n[x](gone.md)\n\n", "CLAUDE.md": "```\na\n```\n```\n", "README.md": "- a\n  ```\n  b\n"},
			[]string{"CLAUDE.md:4: the code block", "README.md:2: the code block", note + ":3: the code block"}},
		{"closed fences", map[string]string{note: "```\n```\n\n> ```\n> a\n> ```\n\n- ```\n  a\n  ```"}, nil},
		{"heading forms", map[string]string{note: "Big *one*\n===\n\nTwo\n---\n\n## [A](#two) `b_c` <b>d</b> &amp; **e**\n\n[1](#big-one) [2](#two) [3](#a-b_c-d--e)\n"}, nil},
		{"test data and other documents", map[string]string{"cmd/testdata/a.md": "[x](gone.md)\n", "streamdeck/README.md": "[x](gone.md)\n"},
			[]string{`streamdeck/README.md:1: link "gone.md"`}},
		{"history links into code that moved", map[string]string{
			"docs/README.md":              "| Folder | Holds |\n|---|---|\n| `features/`, `inventory/`, `research/`, `superpowers/`, `incidents/` | x |\n",
			"docs/superpowers/plans/a.md": "[code](../../../internal/gone.go)\n",
			"docs/incidents/a.md":         "[code](../../internal/gone.go)\n",
			"docs/research/2026-01-01.md": "[code](../../internal/gone.go#L3)\n[doc](../gone.md)\n"},
			[]string{`docs/research/2026-01-01.md:2: link "../gone.md"`}},

		{"dead path", map[string]string{note: "Wraps `go test\n./internal/gone` and `cmd/gone.go:12`.\n"},
			[]string{note + ":2: path `cmd/gone.go` does not exist", note + ":2: path `internal/gone` does not exist"}},
		{"dead path before a placeholder", map[string]string{note: "`internal/gone/<pkg>/x.go`\n"},
			[]string{note + ":1: path `internal/gone` does not exist"}},
		{"an extension is not a symbol", map[string]string{note: "`internal/db.go`\n"},
			[]string{note + ":1: path `internal/db.go` does not exist"}},
		{"list and wildcard", map[string]string{note: "`{cmd,internal}/{root,db}.go` `cmd/*.swift` `cmd/roo?.go` `cmd?/root.go` `cmd/root?go` `cmd/?.go`\n"},
			[]string{note + ":1: path `cmd/*.swift`", note + ":1: path `cmd/?.go`", note + ":1: path `cmd/db.go`", note + ":1: path `internal/db.go`", note + ":1: path `internal/root.go`"}},
		{"where paths are checked", map[string]string{"CLAUDE.md": "`cmd/gone`\n", "CONTRIBUTING.md": "`cmd/gone`\n", ".claude/agents/a.md": "`cmd/gone`\n",
			".claude/skills/a/SKILL.md": "`cmd/gone`\n", ".claude/commands/a.md": "`cmd/gone`\n", "README.md": "`cmd/gone`\n", "WatchtowerKit/README.md": "`cmd/gone`\n",
			"docs/README.md":     "| Folder | Holds |\n|---|---|\n| `features/`, `inventory/`, `security/`, `appstore/`, `design/`, `review/`, `modules.md`, `development.md` | `cmd/gone` |\n",
			"docs/security/a.md": "`cmd/gone`\n", "docs/appstore/a.md": "`cmd/gone`\n", "docs/modules.md": "`cmd/gone`\n", "docs/development.md": "`cmd/gone`\n",
			"docs/design/desktop-style-guide.md": "`cmd/gone`\n", "docs/design/b.md": "`cmd/gone`\n",
			"docs/review/review-rules.md": "`cmd/gone`\n", "docs/review/review-lessons.md": "`cmd/gone`\n"},
			[]string{".claude/agents/a.md:1:", ".claude/commands/a.md:1:", ".claude/skills/a/SKILL.md:1:", "CLAUDE.md:1:", "CONTRIBUTING.md:1:", "README.md:1:",
				"docs/README.md:3:", "docs/appstore/a.md:1:", "docs/design/desktop-style-guide.md:1:", "docs/development.md:1:", "docs/modules.md:1:",
				"docs/review/review-rules.md:1:", "docs/security/a.md:1:"}},
		{"path roots", map[string]string{note: "`scripts/x` `docs/x` `.claude/skills/x` `streamdeck/x` `packaging/x`\n`.github/workflows/x.yml` `.github/ISSUE_TEMPLATE/x.md` `.github/x`\n" +
			"`WatchtowerDesktop/x` `WatchtowerKit/x` `WatchtowerMobile/x`\n`WatchtowerInterface/x` `WatchtowerChat/x` `WatchtowerChatText/x`\n"},
			[]string{note + ":1: path `.claude/skills/x`", note + ":1: path `docs/x`", note + ":1: path `packaging/x`", note + ":1: path `scripts/x`", note + ":1: path `streamdeck/x`",
				note + ":2: path `.github/ISSUE_TEMPLATE/x.md`", note + ":2: path `.github/workflows/x.yml`",
				note + ":3: path `WatchtowerDesktop/x`", note + ":3: path `WatchtowerKit/x`", note + ":3: path `WatchtowerMobile/x`",
				note + ":4: path `WatchtowerChat/x`", note + ":4: path `WatchtowerChatText/x`", note + ":4: path `WatchtowerInterface/x`"}},
		{"build outputs", map[string]string{note: "`WatchtowerDesktop/build/x` `WatchtowerKit/.build/x` `WatchtowerMobile/DerivedData/x` `streamdeck/dist/x` `streamdeck/node_modules/x`\n"}, nil},
		{"paths that are fine", map[string]string{
			"WatchtowerKit/Sources/WatchtowerKit/Copy/a.swift": "",
			note: "`internal/db/open.go:3-9` `internal/db/open.go::TestX` `internal/db.Open` `internal/db.(*DB).Open` `cmd/root.go#L1`\n" +
				"`internal/<pkg>/x.go` `internal/db/*.go` `cmd/…` `go test ./internal/...` `internal/{db,db/open.go}` `cmd/r*.go` `internal/**/open.go` `WatchtowerKit/Copy`\n" +
				"`WatchtowerDesktop/.build/x` `WatchtowerMobile/DerivedData` `.claude/worktrees/x` `.claude/skills/watchtower-flow` `other/gone.go`\n" +
				"internal/gone/prose.go\n\n```\ncmd/gone.go\n```\n"}, nil},
		{"a contract's changelog is history", map[string]string{
			"docs/inventory/chat.md": "`cmd/gone.go`\n\n## Changelog\n\n- moved from `internal/gone/`\n"},
			[]string{"docs/inventory/chat.md:1: path `cmd/gone.go`"}},
		{"only a contract has a changelog", map[string]string{note: "## Changelog\n`cmd/gone.go`\n"},
			[]string{note + ":2: path `cmd/gone.go`"}},

		{"note not in the index", map[string]string{"docs/features/beta.md": "# B\n"},
			[]string{"docs/features/beta.md:1: the note has no line in docs/features/README.md"}},
		{"index line with no note", map[string]string{"docs/features/README.md": "- [Alpha](alpha.md): x.\n  - [Beta](beta.md): x.\n"},
			[]string{`docs/features/README.md:2: link "beta.md"`}},
		{"index link out of the folder", map[string]string{"docs/features/README.md": "- [Alpha](alpha.md): x.\n- [Docs](../README.md)\n- [Docs](../README.md)\n"}, nil},
		{"index line in a code block", map[string]string{"docs/features/README.md": "- [Alpha](alpha.md): x, see [it](alpha.md).\n\n```\n- [Alpha](alpha.md)\n```\n"}, nil},
		{"listed twice", map[string]string{"docs/features/README.md": "- [Alpha](alpha.md): x.\n- [Alpha](alpha.md): y.\n"},
			[]string{"docs/features/README.md:2: docs/features/alpha.md is already listed on line 1"}},
		{"no summary", map[string]string{"docs/features/README.md": "- [Alpha](alpha.md)\n"},
			[]string{"docs/features/README.md:1: the line for docs/features/alpha.md has no summary"}},
		{"a mention in prose is not a line", map[string]string{"docs/features/README.md": "- [Alpha](alpha.md): x.\n\nSee [Alpha](alpha.md).\n- The [map](alpha.md) too.\n"}, nil},
		{"note too long", map[string]string{note: strings.Repeat("a", MaxNoteBytes+1)},
			[]string{note + ":1: the note is 25601 bytes, over the limit of 25600"}},
		{"note and index at the limit", map[string]string{note: strings.Repeat("a", MaxNoteBytes),
			"docs/features/README.md": "- [Alpha](alpha.md): x.\n" + strings.Repeat("a", MaxNoteBytes)}, nil},

		{"folder and file with no row", map[string]string{"docs/backlog/a/b.md": "", "docs/backlog/c.md": "", "docs/todo.txt": ""},
			[]string{"docs/README.md:3: docs/backlog has no row", "docs/README.md:3: docs/todo.txt has no row"}},
		{"subfolder rows", map[string]string{
			"docs/README.md":   "| Question | Read |\n|---|---|\n| `x/` | y |\n\n| Folder | Holds |\n|---|---|\n| `features/`, `inventory/` | x |\n| `old/specs/` | `mockups/` |\n",
			"docs/old/specs/a": "", "docs/old/plans/b": ""},
			[]string{"docs/README.md:5: docs/old/plans has no row"}},
		{"row with no folder", map[string]string{"docs/README.md": "| Folder | Holds |\n|---|---|\n| `features/` | x |\n| `inventory/` | x |\n| `gone/` | x |\n"},
			[]string{"docs/README.md:5: the table has a row for docs/gone"}},

		{"dead citation", map[string]string{"cmd/root.go": "package cmd\n\n// See docs/gone.md.\nconst x = \"https://h.example/blob/main/docs/gone/a.md\"\n",
			".github/workflows/ci.yml": "# docs/gone.md\n", "Makefile": "# docs/gone.md\n"},
			[]string{".github/workflows/ci.yml:1: cites docs/gone.md", "Makefile:1: cites docs/gone.md", "cmd/root.go:3: cites docs/gone.md"}},
		{"dead citation in a test's comment", map[string]string{"cmd/root_test.go": "// docs/gone.md\n\n/* docs/block.md */\nvar f = `\n/*\n* docs/string.md\n*/\n`\n", "scripts/tests/a.sh": "x # docs/gone.md\n"},
			[]string{"cmd/root_test.go:1: cites docs/gone.md", "cmd/root_test.go:3: cites docs/block.md", "scripts/tests/a.sh:1: cites docs/gone.md"}},
		{"citation fragments", map[string]string{note: "# Ü\n<a id=\"v1.2\"></a>\n", "a.sh": "# docs/features/alpha.md#v1.2. (docs/features/alpha.md#%C3%BC), docs/features/alpha.md#v1.3.\n" +
			"docs/features/alpha.md#%s docs/features/alpha.md#$ID docs/features/alpha.md#v1.2—then docs/features/alpha.md#v1.2,docs/gone.md\n"},
			[]string{"a.sh:1: cites docs/features/alpha.md#v1.3, a heading", "a.sh:2: cites docs/gone.md"}},
		{"citation in a privacy manifest", map[string]string{"a.xcprivacy": "<!-- docs/gone.md -->\n"}, []string{"a.xcprivacy:1: cites docs/gone.md"}},
		{"citation forms", map[string]string{"a.sh": "cat \"$ROOT/docs/a.html\" \"${ROOT}/docs/b.json\"\n# https://github.com/aiwatchtowers/watchtower/blob/main/docs/c.png docs/d.svg\n# docs/features/alpha.md#gone docs/features/alpha.md#how-it-works\n"},
			[]string{"a.sh:1: cites docs/a.html", "a.sh:1: cites docs/b.json", "a.sh:2: cites docs/c.png", "a.sh:2: cites docs/d.svg", "a.sh:3: cites docs/features/alpha.md#gone"}},
		{"citations that are fine", map[string]string{
			"cmd/root.go":                        "// docs/README.md, docs/features/<name>.md, docs/inventory/*.md, other/docs/gone.md\n",
			"cmd/root_test.go":                   "var f = `\n# docs/gone.md\n`\n",
			"internal/db/migrations/00001_a.sql": "-- docs/gone.md\n",
			"internal/db/testdata/a.json":        "docs/gone.md\n"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := check(t, tt.changes)
			if len(got) != len(tt.want) {
				t.Fatalf("got %d findings, want %d:\n%s", len(got), len(tt.want), strings.Join(got, "\n"))
			}
			for i, want := range tt.want {
				if !strings.HasPrefix(got[i], want) {
					t.Errorf("finding %d = %s\nwant prefix %s", i, got[i], want)
				}
			}
		})
	}
}

// What keeps a rule from doing its work is an error, never a pass.
func TestCheckFailsWhenItCannotRead(t *testing.T) {
	without := func(name string) map[string]string {
		files := fixture(nil)
		delete(files, name)
		return files
	}
	unreadable := func(name string) *Repo {
		r := repoOf(fixture(nil))
		delete(r.fsys.(fstest.MapFS), name)
		return r
	}
	tests := []struct {
		name string
		repo *Repo
		want string
	}{
		{"no files", repoOf(nil), "links: found no files to check"},
		{"no notes", repoOf(without("docs/features/alpha.md")), "feature notes: found no files to check"},
		{"no index", repoOf(without("docs/features/README.md")), "docs/features/README.md"},
		{"no docs README", repoOf(without("docs/README.md")), "docs/README.md"},
		{"no table", repoOf(fixture(map[string]string{"docs/README.md": "# Docs\n\n| Question | Read |\n|---|---|\n| `features/` | x |\n"})), "found no table"},
		{"empty table", repoOf(fixture(map[string]string{"docs/README.md": "| Folder | Holds |\n|---|---|\n"})), "found no table"},
		{"unreadable document", unreadable("docs/inventory/chat.md"), "reading docs/inventory/chat.md"},
		{"unreadable code", unreadable("cmd/root.go"), "reading cmd/root.go"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.repo.Check()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want one with %q", err, tt.want)
			}
		})
	}
}

func TestUnreadableAnchorTarget(t *testing.T) {
	r := NewRepo(fstest.MapFS{"README.md": {Data: []byte("[x](SECURITY.md#a)\n")}}, []string{"README.md", "SECURITY.md"})
	if _, err := r.Links(); err == nil || !strings.Contains(err.Error(), "reading SECURITY.md") {
		t.Fatalf("error = %v, want the unreadable page", err)
	}
}

func TestApply(t *testing.T) {
	found := []Finding{{File: "a.md", Line: 1, Target: "x"}, {File: "a.md", Line: 9, Target: "x"}, {File: "a.md", Target: "x/y"}, {File: "b.md", Line: 1, Target: "x"}}
	left, stale := Apply(found, []Exemption{{"a.md", "x", "why"}, {"a.md", "gone", "why"}})
	if len(left) != 2 || left[0].Target != "x/y" || left[1].File != "b.md" {
		t.Errorf("left = %v, want x/y and b.md's", left)
	}
	if left, _ := Apply([]Finding{{File: "a.md", Target: "x/y"}, {File: "a.md", Target: "xy"}}, []Exemption{{"a.md", "x/...", "why"}}); len(left) != 1 || left[0].Target != "xy" {
		t.Errorf("left = %v, want only xy", left)
	}
	if len(stale) != 1 || stale[0].Target != "gone" {
		t.Errorf("stale = %v, want the entry nothing matches", stale)
	}
}
