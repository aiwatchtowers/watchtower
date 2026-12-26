package chatsandbox

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// fakeHome is a temp home with a few secret folders on disk, and its list.
func fakeHome(t *testing.T) (string, []SecretPath) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{".ssh", ".config/watchtower", ".local/share/watchtower/chat-work/1", "Documents"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return home, ExpandSecrets([]string{home})
}

// secretAnySpelling is what the gate does: the spelling as written, then
// the walked one.
func secretAnySpelling(list []SecretPath, home, p string) (SecretKind, bool) {
	if k, ok := MatchSecret(list, p); ok {
		return k, true
	}
	if r, err := Walk(p, []string{home}); err == nil {
		return MatchSecret(list, r)
	}
	return 0, false
}

func TestSecrets_Kinds(t *testing.T) {
	home, list := fakeHome(t)
	want := map[string]SecretKind{
		".ssh": SandboxDenied, ".aws": SandboxDenied, ".gnupg": SandboxDenied,
		".netrc": SandboxDenied, ".config/gh": SandboxDenied,
		".docker/config.json": SandboxDenied, ".kube": SandboxDenied,
		".config/watchtower": GateDenied, ".local/share/watchtower": GateDenied,
		"Library/Application Support/Watchtower": GateDenied,
		".claude/.credentials.json":              GateDenied, ".claude.json": GateDenied,
		".codex/auth.json": GateDenied, "Library/Keychains": GateDenied,
	}
	if len(list) != len(want) {
		t.Fatalf("list has %d entries, spec has %d: %+v", len(list), len(want), list)
	}
	for rel, kind := range want {
		p := filepath.Join(home, rel)
		if got, ok := MatchSecret(list, p); !ok || got != kind {
			t.Errorf("%s: got %v, %v; want %v", rel, got, ok, kind)
		}
		if got, ok := MatchSecret(list, filepath.Join(p, "inner")); !ok || got != kind {
			t.Errorf("%s/inner: got %v, %v; want %v", rel, got, ok, kind)
		}
	}
	for _, p := range []string{home, filepath.Join(home, ".config"), filepath.Join(home, ".claude"),
		filepath.Join(home, "src/acme"), filepath.Join(home, ".sshx"), "/etc/hosts"} {
		if k, ok := MatchSecret(list, p); ok {
			t.Errorf("%s is not secret, got %v", p, k)
		}
	}
}

func TestSecrets_Spellings(t *testing.T) {
	home, list := fakeHome(t)
	chat := filepath.Join(home, ".local/share/watchtower/chat-work/1")
	if err := os.Symlink(filepath.Join(home, ".ssh"), filepath.Join(chat, "link")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(home, ".ssh") + "/",
		home + "/src/../.ssh/id_ed25519",
		home + "/.SSH/id_ed25519",
		firmlinkData + home + "/.ssh/id_ed25519",
	} {
		if k, ok := secretAnySpelling(list, home, p); !ok || k != SandboxDenied {
			t.Errorf("%s: got %v, %v; want sandbox", p, k, ok)
		}
	}
	// Through a link in chat-work (itself in the gate-denied data folder):
	// the walked spelling is the key folder.
	for _, p := range []string{filepath.Join(chat, "link", "id_ed25519"), filepath.Join(chat, "link") + "/"} {
		r, err := Walk(p, []string{home})
		if err != nil {
			t.Fatal(err)
		}
		if k, ok := MatchSecret(list, r); !ok || k != SandboxDenied {
			t.Errorf("%s walked to %s: got %v, %v; want sandbox", p, r, k, ok)
		}
	}
	if got := ExpandHome("~/.ssh", home); got != home+"/.ssh" {
		t.Errorf("ExpandHome = %s", got)
	}
	if got := ExpandHome("~other/.ssh", home); got != "~other/.ssh" {
		t.Errorf("ExpandHome(~other) = %s", got)
	}
	if k, ok := ContainsSecret(list, home); !ok || k == 0 {
		t.Error("home holds secrets")
	}
	if _, ok := ContainsSecret(list, filepath.Join(home, "src")); ok {
		t.Error("src holds no secret")
	}
}

// C7: "~/" is replaced as a prefix only, so a ".." after a symlink is
// walked physically, not folded away before the walk.
func TestSecrets_TildeDotDotWalksPhysically(t *testing.T) {
	home, list := fakeHome(t)
	// ~/hop -> ~/.config/watchtower/sub; ~/hop/.. is ~/.config/watchtower.
	sub := filepath.Join(home, ".config/watchtower/sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sub, filepath.Join(home, "hop")); err != nil {
		t.Fatal(err)
	}
	p := ExpandHome("~/hop/../config.yaml", home)
	if _, ok := MatchSecret(list, p); ok {
		t.Fatalf("lexical spelling %s already matches; the case tests nothing", p)
	}
	if k, ok := secretAnySpelling(list, home, p); !ok || k != GateDenied {
		t.Errorf("%s walked: got %v, %v; want gate", p, k, ok)
	}
}

// WalkVisited names every place the walk went through, the links and the
// folders between them included, and ends where Walk does.
func TestWalkVisited_NamesEveryHop(t *testing.T) {
	home, _ := fakeHome(t)
	homes := []string{home}
	for _, d := range []string{"a", "mid/sub", "end"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, "end/f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"a/l": "../mid/hop", "mid/hop": filepath.Join(home, "end")} {
		if err := os.Symlink(target, filepath.Join(home, link)); err != nil {
			t.Fatal(err)
		}
	}
	got, visited, err := WalkVisited(home+"/a/l/f", homes)
	want, werr := Walk(home+"/a/l/f", homes)
	if err != nil || werr != nil || got != want || got != home+"/end/f" {
		t.Fatalf("WalkVisited = %q, %v; Walk = %q, %v", got, err, want, werr)
	}
	for _, p := range []string{"", "/a", "/a/l", "/mid", "/mid/hop", "/end", "/end/f"} {
		if !slices.Contains(visited, home+p) {
			t.Errorf("visited %q lacks %s", visited, home+p)
		}
	}
	if slices.Contains(visited, home+"/mid/sub") {
		t.Errorf("visited %q holds a folder not on the way", visited)
	}
	if got, visited, err := WalkVisited(home+"/a/new/f", homes); err != nil || got != home+"/a/new/f" || !slices.Contains(visited, got) {
		t.Errorf("a missing tail = %q, %q, %v", got, visited, err)
	}
	if _, _, err := WalkVisited(home+"/Documents/f", homes); !errors.Is(err, ErrProtected) {
		t.Errorf("a protected path = %v; want ErrProtected", err)
	}
}

// R1: the data volume's firmlink spelling of a path is the same path.
func TestSecrets_FirmlinkSpelling(t *testing.T) {
	home, list := fakeHome(t)
	data := firmlinkData + home
	if _, err := os.Stat(data); err != nil {
		t.Skipf("no firmlink spelling of the temp dir here: %v", err)
	}
	if k, ok := MatchSecret(list, data+"/.config/watchtower/config.yaml"); !ok || k != GateDenied {
		t.Errorf("lexical firmlink: %v, %v", k, ok)
	}
	r, err := Walk(data+"/src", []string{home})
	if err != nil || r != home+"/src" {
		t.Errorf("Walk folds the firmlink: %q, %v; want %q", r, err, home+"/src")
	}
}

// C5: a TCC-guarded folder is decided lexically and never touched, also
// when a symlink leads there.
func TestSecrets_ProtectedNeverWalked(t *testing.T) {
	home, _ := fakeHome(t)
	homes := []string{home}
	for _, p := range []string{home + "/Documents/a", home + "/documents", "/Volumes/x", firmlinkData + home + "/Desktop/x",
		home + "/Library/Mobile Documents/x"} {
		if !Protected(p, homes) {
			t.Errorf("Protected(%s) = false", p)
		}
		if _, err := Walk(p, homes); !errors.Is(err, ErrProtected) {
			t.Errorf("Walk(%s) = %v; want ErrProtected", p, err)
		}
	}
	if err := os.Symlink(home+"/Documents", home+"/docs"); err != nil {
		t.Fatal(err)
	}
	if _, err := Walk(home+"/docs/a", homes); !errors.Is(err, ErrProtected) {
		t.Errorf("Walk through a link into Documents = %v; want ErrProtected", err)
	}
	if Protected(home+"/src/Documents", homes) {
		t.Error("a Documents folder inside a repo is not protected")
	}
}

// C1: a symlink to a missing target fails the walk; a missing tail under a
// real folder does not.
func TestSecrets_WalkDanglingFailsClosed(t *testing.T) {
	home, _ := fakeHome(t)
	if err := os.Symlink(home+"/nowhere/file", home+"/dangling"); err != nil {
		t.Fatal(err)
	}
	if _, err := Walk(home+"/dangling", []string{home}); !errors.Is(err, ErrDangling) {
		t.Errorf("dangling link: %v", err)
	}
	if r, err := Walk(home+"/new/file", []string{home}); err != nil || r != home+"/new/file" {
		t.Errorf("missing tail: %q, %v", r, err)
	}
}

// IsSecret reads the account's own list: ~ spellings of the spec paths.
func TestSecrets_IsSecretAccountHome(t *testing.T) {
	for p, want := range map[string]SecretKind{
		"~/.ssh/id_ed25519":                SandboxDenied,
		"~/.config/watchtower/config.yaml": GateDenied,
		"~/.claude.json":                   GateDenied,
	} {
		if k, ok := IsSecret(p); !ok || k != want {
			t.Errorf("IsSecret(%s) = %v, %v; want %v", p, k, ok, want)
		}
	}
	if _, ok := IsSecret("/usr/bin/true"); ok {
		t.Error("/usr/bin/true is not secret")
	}
	if k, ok := IsSecret("../../.config/watchtower/config.yaml"); !ok || k != GateDenied {
		t.Errorf("relative spelling: got %v, %v", k, ok)
	}
}

func TestSecrets_MentionsSecret(t *testing.T) {
	for _, s := range []string{"cat $HOME/.ssh/id_rsa", "cat ${X}/.config/watchtower/config.yaml", "CAT ~/.CLAUDE.JSON",
		"ls ~/Library/Keychains"} {
		if !MentionsSecret(s) {
			t.Errorf("MentionsSecret(%q) = false", s)
		}
	}
	if MentionsSecret("git log --oneline") {
		t.Error("git log mentions no secret")
	}
}

// Round 2, finding 5: the firmlink prefix folds in any case.
func TestSecrets_FirmlinkPrefixAnyCase(t *testing.T) {
	if got := Lexical("/SYSTEM/Volumes/DATA/Users/x/.ssh"); got != "/Users/x/.ssh" {
		t.Errorf("Lexical = %q", got)
	}
}

// Round 2, finding 6: a symlinked home guards its protected folders under
// its resolved spelling too.
func TestSecrets_ProtectedSymlinkedHome(t *testing.T) {
	home, _ := fakeHome(t)
	link := filepath.Join(home, "homelink")
	if err := os.Symlink(home, link); err != nil {
		t.Fatal(err)
	}
	if !Protected(home+"/Documents/a", []string{link}) {
		t.Error("the resolved home's Documents is not protected")
	}
	if _, err := Walk(home+"/Documents/a", []string{link}); !errors.Is(err, ErrProtected) {
		t.Errorf("Walk = %v; want ErrProtected", err)
	}
}

// Round 2, finding 7: aliases are read when asked, not when the list was
// built.
func TestSecrets_WithAliasesSeesLaterLinks(t *testing.T) {
	home, list := fakeHome(t)
	dot := filepath.Join(home, "dotfiles", "gh")
	if err := os.MkdirAll(dot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dot, filepath.Join(home, ".config", "gh")); err != nil {
		t.Fatal(err)
	}
	if _, ok := MatchSecret(list, dot+"/hosts.yml"); ok {
		t.Fatal("the base list already names the link's target; the case tests nothing")
	}
	if k, ok := MatchSecret(WithAliases(list, []string{home}), dot+"/hosts.yml"); !ok || k != SandboxDenied {
		t.Errorf("WithAliases: %v, %v", k, ok)
	}
}

// Round 3, R-I: only a trusted folder inside a protected folder opens it;
// a home, "/" or ~/Library opens nothing.
func TestSecrets_ExemptScoped(t *testing.T) {
	home, _ := fakeHome(t)
	wb := filepath.Join(home, "Documents", "acme")
	got := Exempt([]string{home, "/", filepath.Join(home, "Library"), filepath.Join(home, "Documents"), wb}, []string{home})
	if len(got) != 1 || got[0] != wb {
		t.Errorf("Exempt = %v; want only %s", got, wb)
	}
	if _, err := Walk(filepath.Join(home, "Documents", "x"), []string{home}, home); !errors.Is(err, ErrProtected) {
		t.Errorf("Walk with the home allowed = %v; want ErrProtected", err)
	}
}

// Round 3, R-J: a walk may pass a protected ancestor of an allowed folder,
// never end on it.
func TestSecrets_WalkEndOnProtectedAncestor(t *testing.T) {
	home, _ := fakeHome(t)
	wb := filepath.Join(home, "Documents", "acme")
	if err := os.MkdirAll(wb, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "Documents"), filepath.Join(wb, "up")); err != nil {
		t.Fatal(err)
	}
	if r, err := Walk(filepath.Join(wb, "main.go"), []string{home}, wb); err != nil || r != filepath.Join(wb, "main.go") {
		t.Errorf("Walk in the workbench = %q, %v", r, err)
	}
	if _, err := Walk(filepath.Join(wb, "up"), []string{home}, wb); !errors.Is(err, ErrProtected) {
		t.Errorf("Walk onto ~/Documents = %v; want ErrProtected", err)
	}
}

// Round 4, R-N: a trusted folder exempts only as a strict descendant of a
// protected folder that holds no protected folder, root or home itself —
// also when the home sits under /Volumes, or $HOME lies in ~/Documents.
func TestSecrets_ExemptStrictDescendantOnly(t *testing.T) {
	vh := "/Volumes/ExtDisk/Users/u"
	for _, tr := range []string{vh, vh + "/Library", "/Volumes/ExtDisk"} {
		if got := Exempt([]string{tr}, []string{vh}); len(got) != 0 {
			t.Errorf("Exempt(%s) with the home on a volume = %v; want none", tr, got)
		}
	}
	home, _ := fakeHome(t)
	wb := filepath.Join(home, "Documents", "acme")
	if got := Exempt([]string{wb}, []string{home, wb}); len(got) != 0 {
		t.Errorf("Exempt of an overridden $HOME under Documents = %v; want none", got)
	}
	if got := Exempt([]string{wb}, []string{home}); len(got) != 1 || got[0] != wb {
		t.Errorf("Exempt of a workbench under Documents = %v; want [%s]", got, wb)
	}
}

// Round 4, R-O: a workbench is never copied onto another, unrelated home.
func TestSecrets_ExemptOwnHomeSpellingOnly(t *testing.T) {
	a, _ := fakeHome(t)
	b, _ := fakeHome(t)
	wb := filepath.Join(a, "Documents", "acme")
	for _, e := range Exempt([]string{wb}, []string{a, b}) {
		if Within(e, b, false) {
			t.Errorf("Exempt moved the workbench onto another home: %s", e)
		}
	}
}

// Gate fix: Claude's credential store is denied as the .claude/.credentials*
// family, so its backups are secrets too; a sibling file is not.
func TestSecrets_CredentialsFamily(t *testing.T) {
	home, list := fakeHome(t)
	for _, rel := range []string{".claude/.credentials.json", ".claude/.credentials.json.bak", ".claude/.CREDENTIALS.json", ".claude/.credentials"} {
		if k, ok := MatchSecret(list, filepath.Join(home, rel)); !ok || k != GateDenied {
			t.Errorf("%s = %v, %v; want GateDenied", rel, k, ok)
		}
	}
	for _, rel := range []string{".claude/settings.json", ".claude/x.credentials.json", ".credentials.json"} {
		if _, ok := MatchSecret(list, filepath.Join(home, rel)); ok {
			t.Errorf("%s is a secret; want not", rel)
		}
	}
	if !MentionsSecret("cat .claude/.credentials.json.bak") {
		t.Error("a command naming the store's backup is not marked")
	}
}
