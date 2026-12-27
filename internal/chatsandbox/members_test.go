package chatsandbox

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// put makes a file with its folders.
func put(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// link makes a link with its folders.
func link(t *testing.T, target, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func TestMemberAliases_WhereDirectLinksLead(t *testing.T) {
	home, list := fakeHome(t)
	repo := filepath.Join(home, "dotfiles")
	for _, f := range []string{"awscreds", "keys/id", "store.json", "gh/real.yml", "ghtoken", "settings.json", "deep"} {
		put(t, filepath.Join(repo, f))
	}
	link(t, filepath.Join(repo, "awscreds"), filepath.Join(home, ".aws", "credentials"))
	put(t, filepath.Join(home, ".aws", "config"))                                                   // no link: the base list has it
	link(t, "../dotfiles/keys", filepath.Join(home, ".ssh", "work"))                                // a linked folder, relative
	link(t, filepath.Join(repo, "store.json"), filepath.Join(home, ".claude", ".Credentials.json")) // a family member
	link(t, filepath.Join(repo, "settings.json"), filepath.Join(home, ".claude", "settings.json"))  // not of the family
	link(t, filepath.Join(repo, "gh"), filepath.Join(home, ".config", "gh"))                        // the secret folder is a link
	link(t, "../ghtoken", filepath.Join(repo, "gh", "hosts.yml"))
	link(t, filepath.Join(repo, "deep"), filepath.Join(home, ".aws", "sso", "token")) // one level too deep
	link(t, filepath.Join(repo, "missing"), filepath.Join(home, ".aws", "dangling"))
	link(t, "loop", filepath.Join(home, ".aws", "loop"))

	got := MemberAliases(append(list, list...), []string{home}) // each folder is read once
	want := []SecretPath{
		{Path: filepath.Join(repo, "awscreds"), Kind: SandboxDenied},
		{Path: filepath.Join(repo, "ghtoken"), Kind: SandboxDenied},
		{Path: filepath.Join(repo, "keys"), Kind: SandboxDenied},
		{Path: filepath.Join(repo, "store.json"), Kind: GateDenied},
	}
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("no entry %+v", w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("MemberAliases = %+v; want %+v", got, want)
	}
}

// A link into a protected folder is followed only into an allowed folder.
func TestMemberAliases_ProtectedOnlyWhereAllowed(t *testing.T) {
	home, list := fakeHome(t)
	proj, other := filepath.Join(home, "Documents", "proj"), filepath.Join(home, "Documents", "other")
	put(t, filepath.Join(proj, "creds"))
	put(t, filepath.Join(other, "creds"))
	link(t, filepath.Join(proj, "creds"), filepath.Join(home, ".aws", "credentials"))
	link(t, filepath.Join(other, "creds"), filepath.Join(home, ".aws", "config"))
	if got := MemberAliases(list, []string{home}); len(got) != 0 {
		t.Errorf("with no allowed folder: %+v; want none", got)
	}
	// Allowing the protected folder itself, or the home, allows nothing in it.
	if got := MemberAliases(list, []string{home}, filepath.Dir(proj), home); len(got) != 0 {
		t.Errorf("with ~/Documents and the home allowed: %+v; want none", got)
	}
	want := []SecretPath{{Path: filepath.Join(proj, "creds"), Kind: SandboxDenied}}
	if got := MemberAliases(list, []string{home}, proj); !slices.Equal(got, want) {
		t.Errorf("with proj allowed: %+v; want %+v", got, want)
	}
}

func TestMemberAliases_FolderThatCannotBeRead(t *testing.T) {
	home, list := fakeHome(t)
	put(t, filepath.Join(home, "creds"))
	link(t, filepath.Join(home, "creds"), filepath.Join(home, ".aws", "credentials"))
	kube := filepath.Join(home, ".kube")
	if err := os.Mkdir(kube, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(kube, 0o700); err != nil {
			t.Error(err)
		}
	})
	want := []SecretPath{{Path: filepath.Join(home, "creds"), Kind: SandboxDenied}}
	if got := MemberAliases(list, []string{home}); !slices.Equal(got, want) {
		t.Errorf("MemberAliases = %+v; want %+v", got, want)
	}
}
