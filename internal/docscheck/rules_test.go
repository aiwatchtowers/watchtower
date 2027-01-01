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
		{"dead image, reference and html link", map[string]string{"README.md": "![p](p.png)\n[r]: gone.md\n<img src=\"q.png\">\n"},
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
		{"links in code", map[string]string{note: "`[x](gone.md)` and ``a ` [x](gone.md)``\n\n```md\n[x](gone.md)\n```\n\n- item\n  ~~~\n  [x](gone.md)\n  ~~~\n"}, nil},
		{"link after a lone backtick", map[string]string{note: "a ` b\n\n[x](gone.md) ` c\n"},
			[]string{note + `:3: link "gone.md"`}},
		{"history links into code that moved", map[string]string{
			"docs/README.md":              "| Folder | Holds |\n|---|---|\n| `features/`, `inventory/`, `research/` | x |\n",
			"docs/research/2026-01-01.md": "[code](../../internal/gone.go#L3)\n[doc](../gone.md)\n"},
			[]string{`docs/research/2026-01-01.md:2: link "../gone.md"`}},

		{"dead path", map[string]string{note: "Wraps `go test\n./internal/gone` and `cmd/gone.go:12`.\n"},
			[]string{note + ":2: path `cmd/gone.go` does not exist", note + ":2: path `internal/gone` does not exist"}},
		{"dead path before a placeholder", map[string]string{note: "`internal/gone/<pkg>/x.go`\n"},
			[]string{note + ":1: path `internal/gone` does not exist"}},
		{"an extension is not a symbol", map[string]string{note: "`internal/db.go`\n"},
			[]string{note + ":1: path `internal/db.go` does not exist"}},
		{"dead path in CLAUDE.md", map[string]string{"CLAUDE.md": "`scripts/gone.sh`\n"},
			[]string{"CLAUDE.md:1: path `scripts/gone.sh` does not exist"}},
		{"paths that are fine", map[string]string{
			"WatchtowerKit/Sources/WatchtowerKit/Copy/a.swift": "",
			note: "`internal/db/open.go:3-9` `internal/db/open.go::TestX` `internal/db.Open` `internal/db.(*DB).Open` `cmd/root.go#L1`\n" +
				"`internal/<pkg>/x.go` `internal/db/*.go` `cmd/…` `go test ./internal/...` `internal/{db,gone}` `WatchtowerKit/Copy`\n" +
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
			[]string{`docs/features/README.md:2: link "beta.md"`, "docs/features/README.md:2: the line names docs/features/beta.md"}},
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
			[]string{".github/workflows/ci.yml:1: cites docs/gone.md", "Makefile:1: cites docs/gone.md", "cmd/root.go:3: cites docs/gone.md", "cmd/root.go:4: cites docs/gone/a.md"}},
		{"dead citation in a test's comment", map[string]string{"cmd/root_test.go": "// docs/gone.md\n"},
			[]string{"cmd/root_test.go:1: cites docs/gone.md"}},
		{"citations that are fine", map[string]string{
			"cmd/root.go":                        "// docs/README.md, docs/features/<name>.md, docs/inventory/*.md, other/docs/gone.md\n",
			"cmd/root_test.go":                   "var f = \"docs/gone.md\"\n",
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
	found := []Finding{{File: "a.md", Line: 1, Target: "x"}, {File: "a.md", Line: 9, Target: "x"}, {File: "b.md", Line: 1, Target: "x"}}
	left, stale := Apply(found, []Exemption{{"a.md", "x", "why"}, {"a.md", "gone", "why"}})
	if len(left) != 1 || left[0].File != "b.md" {
		t.Errorf("left = %v, want only b.md's", left)
	}
	if len(stale) != 1 || stale[0].Target != "gone" {
		t.Errorf("stale = %v, want the entry nothing matches", stale)
	}
}
