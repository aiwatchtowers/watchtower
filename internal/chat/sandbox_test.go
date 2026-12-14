package chat

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chatsandbox"
	"watchtower/internal/fsutil"
)

// fakeSandboxExec is a sandbox-exec stand-in: it appends its argv (one
// argument NUL-terminated, then a newline) to $FAKE_SANDBOX_ARGV when set and
// runs the command after "--" unconfined.
const fakeSandboxExec = `#!/bin/sh
if [ -n "$FAKE_SANDBOX_ARGV" ]; then
	for a in "$@"; do printf '%s\0' "$a"; done >> "$FAKE_SANDBOX_ARGV"
	echo >> "$FAKE_SANDBOX_ARGV"
fi
while [ "$#" -gt 0 ] && [ "$1" != "--" ]; do shift; done
shift
exec "$@"
`

// testSandbox is a ChildSandbox over fakeSandboxExec for a home under the
// test's temp dir, for the tests that spawn a fake CLI in claude.ai mode.
func testSandbox(t *testing.T) *ChildSandbox {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "sandbox-exec")
	require.NoError(t, os.WriteFile(bin, []byte(fakeSandboxExec), 0o700))
	s, err := NewChildSandboxAt(bin, []string{filepath.Join(t.TempDir(), "home")})
	require.NoError(t, err)
	return s
}

// The profile denies every protected folder of every home and the volume
// roots, and carries no home path itself: the homes are -D parameters.
func TestChildSandbox_ProfileCoversEveryHomeAndProtectedFolder(t *testing.T) {
	s := &ChildSandbox{exec: "/x/sandbox-exec", roots: protectedRoots, homes: []string{"/h/one", "/h/two \"q\""}}
	name, argv := s.command("/bin/claude", []string{"-p", "--verbose"})
	assert.Equal(t, "/x/sandbox-exec", name)
	require.Len(t, argv, 10)
	assert.Equal(t, []string{"-D", "H0=/h/one", "-D", "H1=/h/two \"q\""}, argv[:4])
	assert.Equal(t, "-p", argv[4])
	assert.Equal(t, []string{"--", "/bin/claude", "-p", "--verbose"}, argv[6:])

	profile := argv[5]
	assert.NotContains(t, profile, "/h/")
	assert.Contains(t, profile, "(allow default)")
	assert.Contains(t, profile, "(deny file-read* file-write* file-test-existence")
	for _, root := range protectedRoots {
		assert.Contains(t, profile, `(subpath "`+root+`")`)
	}
	for _, h := range []string{"H0", "H1"} {
		for _, d := range protectedHomeDirs {
			assert.Contains(t, profile, `(subpath (string-append (param "`+h+`") "/`+d+`"))`)
		}
	}
	for _, d := range []string{"Desktop", "Documents", "Downloads", "Library/Mobile Documents",
		"Library/CloudStorage", "Library/Containers", "Library/Group Containers", "Pictures"} {
		assert.Contains(t, protectedHomeDirs, d)
	}
}

// Homes are made absolute-only, symlink-resolved and deduplicated; a home on
// a volume the profile denies whole is refused, as is no home at all or a
// sandbox-exec that does not run.
func TestChildSandbox_Homes(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "sandbox-exec")
	require.NoError(t, os.WriteFile(bin, []byte(fakeSandboxExec), 0o700))
	home := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(home, link))
	resolved, err := filepath.EvalSymlinks(home)
	require.NoError(t, err)

	s, err := NewChildSandboxAt(bin, []string{link, home + "/", "relative", ""})
	require.NoError(t, err)
	assert.Equal(t, []string{resolved}, s.homes)

	_, err = NewChildSandboxAt(bin, []string{"relative"})
	assert.Error(t, err)
	_, err = NewChildSandboxAt(bin, []string{"/Volumes/External/home"})
	assert.ErrorContains(t, err, "/Volumes")
	_, err = NewChildSandboxAt(bin, []string{"/home/someone"})
	assert.ErrorContains(t, err, "/home")

	// Each root is denied by its resolved spelling too (macOS's /home is a
	// symlink to where autofs mounts).
	for _, root := range protectedRoots {
		assert.Contains(t, s.roots, root)
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			assert.Contains(t, s.roots, resolved)
		}
	}
	_, err = NewChildSandboxAt(filepath.Join(t.TempDir(), "missing"), []string{home})
	assert.ErrorContains(t, err, "does not run")
}

// CHAT-05 / TCC: the claude.ai-mode child can never touch a TCC-guarded
// folder. The CLI resolves and reads a model-chosen path (a Write target, an
// Artifact publish source it hashes) before it asks the gate, so the
// confinement is structural: the child only ever starts under the sandbox,
// an On session without one refuses to start, and the profile denies stat,
// read, write and symlink-following into the protected folders with EPERM —
// a sandbox denial never reaches TCC, so no privacy prompt appears.
func TestChat05_ClaudeAIChildNeverTouchesTCCGuardedFolders(t *testing.T) {
	t.Run("an On session without a sandbox never starts the CLI", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fx := gateFake(t)
			fx.opts.ClaudeAI.Sandbox = nil
			_, err := NewClaudeBackend(fx.opts).Start(t.Context())
			require.ErrorContains(t, err, "sandbox")
			_, statErr := os.Stat(fx.files.argv)
			assert.True(t, os.IsNotExist(statErr), "the CLI must not have run")
			assert.Empty(t, fx.files.cli.children(), "the CLI must not have run")
		})
	})

	t.Run("an On session starts the CLI only through the sandbox", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fx := gateFake(t)
			record := filepath.Join(t.TempDir(), "sandbox-argv")
			fx.opts.Env = append(fx.opts.Env, "FAKE_SANDBOX_ARGV="+record)
			h := startSession(t, NewClaudeBackend(fx.opts), nil)
			h.next(EventSessionReady) // the child was started
			b, err := os.ReadFile(record)
			require.NoError(t, err)
			require.True(t, strings.HasSuffix(string(b), "\x00\n"), "one sandbox-exec run recorded")
			argv := strings.Split(strings.TrimSuffix(string(b), "\x00\n"), "\x00")
			dash := indexOf(argv, "--")
			require.Positive(t, dash)
			assert.Equal(t, "-p", argv[dash-2])
			assert.Contains(t, argv[dash-1], "(deny file-read* file-write* file-test-existence")
			require.Less(t, dash+1, len(argv))
			assert.Equal(t, fx.opts.Binary, argv[dash+1])
		})
	})

	t.Run("the CLI the backend starts is confined", func(t *testing.T) {
		if runtime.GOOS != "darwin" {
			t.Skip("sandbox-exec is macOS only")
		}
		home := sandboxTestHome(t)
		sandbox, err := NewChildSandboxAt(sandboxExecPath, []string{home})
		require.NoError(t, err)
		fx := gateFake(t)
		useRealProcess(t, &fx.opts) // the real macOS sandbox confines a real child
		fx.opts.ClaudeAI.Sandbox = sandbox
		// The "CLI" first tries to read the canary, then runs the fake.
		probe := filepath.Join(t.TempDir(), "probe")
		bin := filepath.Join(t.TempDir(), "claude")
		require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\ncat "+
			shQuote(filepath.Join(home, "Documents", "canary.md"))+" > "+shQuote(probe)+" 2>&1\nexec "+
			shQuote(fx.opts.Binary)+` "$@"`+"\n"), 0o700))
		fx.opts.Binary = bin
		h := startSession(t, NewClaudeBackend(fx.opts), nil)
		h.next(EventSessionReady)
		// The probe runs before the fake reads stdin: a finished turn means
		// it has run.
		h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "hi"})
		h.next(EventTurnDone)
		out, err := os.ReadFile(probe)
		require.NoError(t, err)
		assert.Contains(t, string(out), "Operation not permitted")
		assert.NotContains(t, string(out), sandboxTestCanary)
	})

	t.Run("the macOS sandbox denies every access to a protected folder", func(t *testing.T) {
		if runtime.GOOS != "darwin" {
			t.Skip("sandbox-exec is macOS only")
		}
		home := sandboxTestHome(t)
		s, err := NewChildSandboxAt(sandboxExecPath, []string{home})
		require.NoError(t, err)
		open := filepath.Join(home, "open")
		require.NoError(t, os.Symlink(filepath.Join(home, "Documents", "canary.md"), filepath.Join(open, "link.md")))

		run := func(script string) (string, error) {
			name, args := s.command("/bin/sh", []string{"-c", script})
			out, err := exec.Command(name, args...).CombinedOutput()
			return string(out), err
		}
		for _, script := range []string{
			`stat ` + shQuote(filepath.Join(home, "Documents", "canary.md")),
			`cat ` + shQuote(filepath.Join(home, "Desktop", "canary.md")),
			`cat ` + shQuote(filepath.Join(home, "Library/Mobile Documents", "canary.md")),
			`ls ` + shQuote(filepath.Join(home, "Documents")),
			`cat ` + shQuote(filepath.Join(open, "link.md")),
			`cat ` + shQuote("/System/Volumes/Data"+filepath.Join(home, "Documents", "canary.md")),
			`echo x > ` + shQuote(filepath.Join(home, "Desktop", "new.md")),
			`shasum -a 256 ` + shQuote(filepath.Join(home, "Documents", "canary.md")),
		} {
			out, err := run(script)
			assert.Error(t, err, "%s ran: %s", script, out)
			assert.Contains(t, out, "Operation not permitted", script)
			assert.NotContains(t, out, sandboxTestCanary, script)
		}
		_, statErr := os.Stat(filepath.Join(home, "Desktop", "new.md"))
		assert.True(t, os.IsNotExist(statErr), "a write into Desktop went through")

		// Not even existence leaks: access(F_OK) is denied too.
		name, args := s.command(os.Args[0], []string{"-test.run=^TestSandboxHelperAccess$"})
		helper := exec.Command(name, args...)
		helper.Env = append(os.Environ(), "SANDBOX_HELPER_ACCESS="+filepath.Join(home, "Documents", "canary.md"))
		access, err := helper.CombinedOutput()
		require.NoError(t, err, string(access))
		assert.Contains(t, string(access), "access: operation not permitted")

		out, err := run(`cat ` + shQuote(filepath.Join(open, "canary.md")))
		require.NoError(t, err, out)
		assert.Equal(t, sandboxTestCanary, out, "a folder outside the protected list stays readable")
	})
}

// TestSandboxHelperAccess is the guard's helper process: run under the
// sandbox with SANDBOX_HELPER_ACCESS set, it prints access(F_OK)'s result.
func TestSandboxHelperAccess(t *testing.T) {
	path := os.Getenv("SANDBOX_HELPER_ACCESS")
	if path == "" {
		t.Skip("helper process for TestChat05_ClaudeAIChildNeverTouchesTCCGuardedFolders")
	}
	fmt.Printf("access: %v\n", syscall.Access(path, 0))
}

// sandboxTestCanary is the content of the stand-in home's files.
const sandboxTestCanary = "SECRET-CANARY"

// sandboxTestHome is a stand-in home under the test's temp dir with a canary
// file in Documents, Desktop, Library/Mobile Documents and open/. Its
// protected folders are not TCC-guarded, so a missed denial reads a canary
// instead of raising a prompt.
func sandboxTestHome(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	for _, d := range []string{"Documents", "Desktop", "Library/Mobile Documents", "open"} {
		require.NoError(t, os.MkdirAll(filepath.Join(home, d), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(home, d, "canary.md"), []byte(sandboxTestCanary), 0o600))
	}
	return home
}

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// The real seatbelt profile lets the child read its inherited pipes: the
// claude.ai-mode chat child gets its prompt and MCP config as /dev/fd/N
// (#604 G7). A harmless run of cat under the real sandbox-exec.
func TestChildSandbox_RealProfileReadsInheritedFD(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the file sandbox is macOS only")
	}
	s, err := NewChildSandbox()
	if err != nil {
		t.Skipf("sandbox-exec unavailable: %v", err)
	}
	name, argv := s.command("/bin/cat", []string{fsutil.PayloadPath(0), fsutil.PayloadPath(1)})
	cmd := exec.Command(name, argv...)
	_, closePayloads, err := fsutil.AttachPayloads(cmd, "PROMPT-OK\n", `{"mcpServers":{}}`)
	require.NoError(t, err)
	var out bytes.Buffer
	cmd.Stdout = &out
	require.NoError(t, cmd.Start())
	closePayloads()
	require.NoError(t, cmd.Wait())
	assert.Equal(t, "PROMPT-OK\n{\"mcpServers\":{}}", out.String())
}

// sandboxParams are the -D parameters of a sandboxed argv, by name.
func sandboxParams(argv []string) map[string]string {
	out := map[string]string{}
	for i := 0; i+1 < len(argv) && argv[i] != "--"; i++ {
		if argv[i] == "-D" {
			k, v, _ := strings.Cut(argv[i+1], "=")
			out[k] = v
			i++
		}
	}
	return out
}

// TestChildSandbox_ProfileDeniesEverySandboxSecret (CHAT-05 extended,
// #2595): every sandbox-denied entry of chatsandbox.SecretPaths reaches the
// profile as a denied parameter, after the cwd allowance; no gate-denied
// entry does — the chat's own chain (the watchtower MCP server, the CLI's
// login) reads those.
func TestChildSandbox_ProfileDeniesEverySandboxSecret(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "sandbox-exec")
	require.NoError(t, os.WriteFile(bin, []byte(fakeSandboxExec), 0o700))
	home := sandboxTestHome(t)
	s, err := NewChildSandboxAt(bin, []string{home})
	require.NoError(t, err)
	_, argv := s.WithCwd(filepath.Join(home, "Documents", "acme")).command("/bin/claude", nil)
	params := sandboxParams(argv)
	denied := map[string]bool{}
	for k, v := range params {
		if strings.HasPrefix(k, "S") {
			denied[v] = true
		}
	}
	sawSandbox, sawGate := 0, 0
	for _, sp := range chatsandbox.SecretPaths {
		switch sp.Kind {
		case chatsandbox.SandboxDenied:
			sawSandbox++
			assert.True(t, denied[sp.Path], "sandbox-denied %s is not in the profile", sp.Path)
		case chatsandbox.GateDenied:
			sawGate++
			assert.False(t, denied[sp.Path], "gate-denied %s must stay open to the chain", sp.Path)
		}
	}
	require.Positive(t, sawSandbox)
	require.Positive(t, sawGate)
	assert.True(t, denied[filepath.Join(home, ".ssh")], "the sandbox's own homes too")

	profile := argv[indexOf(argv, "--")-1]
	allow := strings.Index(profile, "(allow file-read* file-write* file-test-existence")
	deny := strings.LastIndex(profile, "(deny file-read* file-write* file-test-existence")
	require.Positive(t, allow, profile)
	assert.Less(t, allow, deny, "the secrets are denied last: the last matching rule wins")
	assert.Contains(t, profile, `(subpath (param "S0"))`)
	assert.Contains(t, profile, `(subpath (param "C0"))`)
	assert.Equal(t, filepath.Join(home, "Documents", "acme"), params["C0"])
	assert.NotContains(t, profile, home, "paths travel as parameters only")
}

// WithCwd allows a chat's folder only when it lies strictly inside a
// protected folder (chatsandbox.Exempt, the gate's R-N); a folder elsewhere
// (the chat's own chat-work, a workbench in ~/code) adds nothing, and
// neither does a protected folder or root itself, a folder holding one (the
// home), or a link resolving to one (#2595 fix round 1, I1/P1-3).
func TestChildSandbox_WithCwdOnlyReopensAFolderInsideAProtectedOne(t *testing.T) {
	home := sandboxTestHome(t)
	s := &ChildSandbox{exec: "/x/sandbox-exec", roots: protectedRoots, homes: []string{home}}
	links := t.TempDir()
	toDocuments := filepath.Join(links, "docs")
	require.NoError(t, os.Symlink(filepath.Join(home, "Documents"), toDocuments))
	require.NoError(t, os.MkdirAll(filepath.Join(home, "Documents", "acme"), 0o700))
	toBench := filepath.Join(links, "bench")
	require.NoError(t, os.Symlink(filepath.Join(home, "Documents", "acme"), toBench))
	for _, cwd := range []string{
		filepath.Join(home, "open"), filepath.Join(home, "code", "acme"), "", "relative",
		home, filepath.Join(home, "Documents"), filepath.Join(home, "Desktop"),
		filepath.Join(home, "Library", "Mobile Documents"), filepath.Join(home, "Library"),
		"/Volumes", "/", toDocuments,
	} {
		assert.Empty(t, s.WithCwd(cwd).cwds, "%q reopens nothing", cwd)
	}
	assert.Equal(t, []string{filepath.Join(home, "Documents", "acme")}, s.WithCwd(filepath.Join(home, "Documents", "acme")).cwds)
	assert.Contains(t, s.WithCwd(toBench).cwds, filepath.Join(home, "Documents", "acme"),
		"a link to a folder strictly inside: the folder it leads to")
	assert.NotContains(t, s.WithCwd(toBench).cwds, toBench, "the link itself is outside every protected folder")
	assert.Empty(t, s.cwds, "WithCwd copies")
}

// A link inside a protected folder that leads back to the folder itself
// (~/Documents/x → ~/Documents) reopens nothing: only a resolved folder
// strictly inside a protected one is allowed, and the link's own path —
// lexically inside — is never taken for it (#2595 fix round 2, opus M-B).
func TestChildSandbox_LinkBackToAProtectedFolderReopensNothing(t *testing.T) {
	home := sandboxTestHome(t)
	s := &ChildSandbox{exec: "/x/sandbox-exec", roots: protectedRoots, homes: []string{home}}
	docs := filepath.Join(home, "Documents")
	require.NoError(t, os.MkdirAll(docs, 0o700))
	back := filepath.Join(docs, "x")
	require.NoError(t, os.Symlink(docs, back))
	up := filepath.Join(docs, "up")
	require.NoError(t, os.Symlink(home, up))
	for _, cwd := range []string{back, up, filepath.Join(back, "x")} {
		got := s.WithCwd(cwd)
		assert.Empty(t, got.cwds, "%q reopens nothing", cwd)
		_, argv := got.command("/bin/claude", nil)
		for k, v := range sandboxParams(argv) {
			if strings.HasPrefix(k, "C") {
				assert.NotEqual(t, docs, v, "%q: ~/Documents never allowed (%s)", cwd, k)
			}
		}
	}
}

// A credential folder linked into the chat's allowed folder is denied where
// it lands: the secrets' aliases are found again with the folder walkable
// (#2595 fix round 1, P1-4).
func TestChildSandbox_SecretLinkedIntoTheAllowedFolderIsDenied(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "sandbox-exec")
	require.NoError(t, os.WriteFile(bin, []byte(fakeSandboxExec), 0o700))
	home := sandboxTestHome(t)
	bench := filepath.Join(home, "Documents", "acme")
	creds := filepath.Join(bench, "aws-creds")
	require.NoError(t, os.MkdirAll(creds, 0o700))
	require.NoError(t, os.Symlink(creds, filepath.Join(home, ".aws")))
	s, err := NewChildSandboxAt(bin, []string{home})
	require.NoError(t, err)
	denied := func(sb *ChildSandbox) []string {
		_, argv := sb.command("/bin/claude", nil)
		var out []string
		for k, v := range sandboxParams(argv) {
			if strings.HasPrefix(k, "S") {
				out = append(out, v)
			}
		}
		return out
	}
	assert.Contains(t, denied(s.WithCwd(bench)), creds, "the link's target inside the allowed folder")
	assert.Contains(t, denied(s.WithCwd(bench)), filepath.Join(home, ".aws"))
}

// No sandbox-denied secret is a Prefix family: the profile denies whole
// paths only, so one would make every chat sandbox fail to build — every
// chat silently losing its built-ins (review M6).
func TestChildSandbox_NoSandboxDeniedSecretIsAFamily(t *testing.T) {
	for _, sp := range chatsandbox.SecretPaths {
		assert.False(t, sp.Kind == chatsandbox.SandboxDenied && sp.Prefix, "%s is a sandbox-denied family", sp.Path)
	}
	_, err := sandboxDeniedSecrets([]string{sandboxTestHome(t)})
	require.NoError(t, err)
}

// TestChatSandbox_SecretPathsDenied (real sandbox-exec): under the chat
// sandbox a command cannot read a sandbox-denied secret (~/.ssh) — EPERM,
// even from a chat whose folder is inside a protected one and allowed —
// while a gate-denied one (Watchtower's config, which its own MCP server
// reads) stays readable, as does the allowed folder; the rest of the
// protected folder stays denied.
func TestChatSandbox_SecretPathsDenied(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("sandbox-exec is macOS only")
	}
	home := sandboxTestHome(t)
	for rel, body := range map[string]string{
		".ssh/x": "SSH-KEY", ".config/watchtower/config.yaml": "workspace: acme",
		"Documents/acme/notes.md": "BENCH-NOTES",
	} {
		p := filepath.Join(home, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
	}
	base, err := NewChildSandboxAt(sandboxExecPath, []string{home})
	require.NoError(t, err)
	s := base.WithCwd(filepath.Join(home, "Documents", "acme"))
	run := func(script string) (string, error) {
		name, args := s.command("/bin/sh", []string{"-c", script})
		out, err := exec.Command(name, args...).CombinedOutput()
		return string(out), err
	}
	out, err := run(`cat ` + shQuote(filepath.Join(home, ".ssh", "x")))
	require.Error(t, err, out)
	assert.Contains(t, out, "Operation not permitted")
	assert.NotContains(t, out, "SSH-KEY")
	out, err = run(`ls ` + shQuote(filepath.Join(home, ".ssh")))
	require.Error(t, err, out)
	assert.Contains(t, out, "Operation not permitted")

	out, err = run(`cat ` + shQuote(filepath.Join(home, ".config", "watchtower", "config.yaml")))
	require.NoError(t, err, out)
	assert.Equal(t, "workspace: acme", out)
	out, err = run(`cat ` + shQuote(filepath.Join(home, "Documents", "acme", "notes.md")))
	require.NoError(t, err, out)
	assert.Equal(t, "BENCH-NOTES", out, "the chat's own folder inside Documents is open")
	out, err = run(`cat ` + shQuote(filepath.Join(home, "Documents", "canary.md")))
	require.Error(t, err, out)
	assert.Contains(t, out, "Operation not permitted", "the rest of Documents stays denied")
}
