package cmd

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"watchtower/internal/providers"
)

const aohTestKey = "sk-aoh-test-key-0123456789" // leak-check:allow (fake key)

// runSetKey runs `aoh llm set-key --provider <p>` with stdin in a fresh HOME.
func runSetKey(t *testing.T, provider string, stdin io.Reader) (stdout, stderr string, err error) {
	t.Helper()
	var out, errOut bytes.Buffer
	rootCmd.SetArgs([]string{"aoh", "llm", "set-key", "--provider", provider})
	rootCmd.SetIn(stdin)
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&errOut)
	t.Cleanup(func() {
		rootCmd.SetArgs(nil)
		rootCmd.SetIn(nil)
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		aohLLMFlagProvider = ""
	})
	err = rootCmd.Execute()
	return out.String(), errOut.String(), err
}

func aohTestDir(t *testing.T) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	dir, err := providers.APIKeyDir()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestAOHSetKeyWrites0600NoEcho: the key from stdin lands in
// <data root>/.aoh/llm/<provider>.key with mode 0600 and is never printed;
// on a terminal it is read without echo.
func TestAOHSetKeyWrites0600NoEcho(t *testing.T) {
	dir := aohTestDir(t)
	stdout, stderr, err := runSetKey(t, "claude", strings.NewReader(aohTestKey+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stdout+stderr, aohTestKey) {
		t.Fatalf("the key was echoed: %q %q", stdout, stderr)
	}
	path := providers.APIKeyPath(dir, "claude")
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", fi.Mode().Perm())
	}
	if got, _ := os.ReadFile(path); string(got) != aohTestKey {
		t.Fatalf("stored %q", got)
	}
	if !strings.Contains(stdout, "next AI run") {
		t.Fatalf("stdout %q does not say when the key takes effect", stdout)
	}

	// On a terminal the no-echo reader is used, never the raw stdin.
	prev := aohKeyTerminal
	t.Cleanup(func() { aohKeyTerminal = prev })
	used := false
	aohKeyTerminal = func(io.Reader) (func() ([]byte, error), bool) {
		return func() ([]byte, error) { used = true; return []byte(aohTestKey + "-tty"), nil }, true
	}
	stdout, stderr, err = runSetKey(t, "codex", strings.NewReader("not this"))
	if err != nil {
		t.Fatal(err)
	}
	if !used || strings.Contains(stdout+stderr, aohTestKey) {
		t.Fatalf("tty: used=%v out=%q err=%q", used, stdout, stderr)
	}
	if got, _ := os.ReadFile(providers.APIKeyPath(dir, "codex")); string(got) != aohTestKey+"-tty" {
		t.Fatalf("tty stored %q", got)
	}
}

func TestAOHSetKeyRefuses(t *testing.T) {
	dir := aohTestDir(t)
	if _, _, err := runSetKey(t, "ollama", strings.NewReader(aohTestKey)); err == nil {
		t.Fatal("a provider with no key was accepted")
	}
	if _, _, err := runSetKey(t, "claude", strings.NewReader("\n")); err == nil {
		t.Fatal("an empty key was accepted")
	}
	if _, err := os.Stat(providers.APIKeyPath(dir, "claude")); !os.IsNotExist(err) {
		t.Fatalf("a refused key left a file: %v", err)
	}
}

// TestAOHKeyPassedToChildEnvNeverLogged (FILES-01): a provider child gets
// the stored key appended after the inherited environment (so it wins over
// a stale exported one), an ordinary child of this process does not get it
// at all, and the daemon's start check names the variable, never the key. A
// key file with the wrong mode is refused with a chmod hint. The provider
// spawn sites' own tests (internal/ai, internal/digest, internal/harness/codex,
// internal/chat) pin that each of them appends providers.ChildAPIKeyEnv.
func TestAOHKeyPassedToChildEnvNeverLogged(t *testing.T) {
	dir := aohTestDir(t)
	if err := providers.WriteAPIKey(dir, "claude", []byte(aohTestKey)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(providers.APIKeyPath(dir, "codex"), []byte(aohTestKey+"-codex"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(providers.APIKeyPath(dir, "codex"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTHROPIC_API_KEY", "stale-exported")
	t.Setenv("CODEX_API_KEY", "")

	var logBuf bytes.Buffer
	checkAOHLLMKeys(log.New(&logBuf, "", 0))

	printKeys := `printf '%s|%s' "$ANTHROPIC_API_KEY" "$CODEX_API_KEY"`
	provider := exec.Command("sh", "-c", printKeys)
	provider.Env = append(os.Environ(), providers.ChildAPIKeyEnv("claude")...)
	provider.Env = append(provider.Env, providers.ChildAPIKeyEnv("codex")...)
	got, err := provider.Output()
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != aohTestKey+"|" {
		t.Fatalf("provider child env %q", got)
	}
	other, err := exec.Command("sh", "-c", printKeys).Output()
	if err != nil {
		t.Fatal(err)
	}
	if string(other) != "stale-exported|" {
		t.Fatalf("an ordinary child saw %q: the key left the provider children", other)
	}

	logs := logBuf.String()
	if strings.Contains(logs, aohTestKey) {
		t.Fatalf("the key reached the log: %q", logs)
	}
	if !strings.Contains(logs, "ANTHROPIC_API_KEY") {
		t.Fatalf("the log does not name the used variable: %q", logs)
	}
	if !strings.Contains(logs, "codex API key is not used (wrong_mode)") || !strings.Contains(logs, "chmod 600") {
		t.Fatalf("the wrong mode is not named with its fix: %q", logs)
	}
}

// TestAOHKeyMissingKeepsLogin: no key folder (a host without set-key, the
// Mac) adds nothing to a provider child and logs nothing.
func TestAOHKeyMissingKeepsLogin(t *testing.T) {
	aohTestDir(t)
	var logBuf bytes.Buffer
	checkAOHLLMKeys(log.New(&logBuf, "", 0))
	if env := providers.ChildAPIKeyEnv("claude"); env != nil {
		t.Fatalf("child env %q", env)
	}
	if logBuf.Len() != 0 {
		t.Fatalf("logged %q", logBuf.String())
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("HOME"), ".local", "share", "watchtower", ".aoh")); !os.IsNotExist(err) {
		t.Fatalf("the check created the key folder: %v", err)
	}
}

// TestRunSyncDaemonChecksAOHKeys pins the daemon's start check (runSyncDaemon
// cannot run in a test, so its body is parsed, as in
// TestSyncDaemon_MovesBeforeDaemonStarts).
func TestRunSyncDaemonChecksAOHKeys(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "sync.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != "runSyncDaemon" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "checkAOHLLMKeys" {
					found = true
				}
			}
			return true
		})
	}
	if !found {
		t.Fatal("runSyncDaemon must call checkAOHLLMKeys")
	}
}
