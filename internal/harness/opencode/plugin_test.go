package opencode

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// awkwardName is a file name every quoting mistake breaks on.
const awkwardName = "it's \"q\" \\ $& ${x} `b`\n__WATCHTOWER_SESSION_ID__"

// runPluginTests runs plugin/plugin_test.ts under bun or, without it, node;
// only narrows the run to one test. No runtime skips the test, unless
// WATCHTOWER_REQUIRE_BUN=1 (CI), which wants bun itself.
func runPluginTests(t *testing.T, only string, env ...string) {
	t.Helper()
	script := filepath.Join("plugin", "plugin_test.ts")
	// Read here so that the go test cache notices a change in them.
	for _, input := range []string{script, filepath.Join("testdata", "l0", "L0-2-plugin-events.jsonl")} {
		if _, err := os.ReadFile(input); err != nil {
			t.Fatal(err)
		}
	}
	var args []string
	bin, err := exec.LookPath("bun")
	if err == nil {
		args = []string{"test", "./" + script}
		if only != "" {
			args = append(args, "-t", only)
		}
	} else {
		if os.Getenv("WATCHTOWER_REQUIRE_BUN") == "1" {
			t.Fatal("WATCHTOWER_REQUIRE_BUN=1 and there is no bun")
		}
		if bin, err = exec.LookPath("node"); err != nil {
			t.Skip("neither bun nor node is installed")
		}
		// A node that cannot import TypeScript (before 22.18) is no runtime.
		if out, _ := exec.Command(bin, "-p", "process.features.typescript").Output(); strings.TrimSpace(string(out)) != "strip" {
			t.Skip("this node does not run TypeScript")
		}
		if only != "" {
			args = append(args, "--test-name-pattern", only)
		}
		args = append(args, script)
	}
	cmd := exec.Command(bin, args...)
	cmd.Env = append(append(os.Environ(), "WATCHTOWER_PLUGIN_TEST_CHILD=1"), env...)
	stdin, err := cmd.StdinPipe() // held open: the script ends when we do
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// The stub hooks have their own groups: the script stops them, also when
	// its stdin ends.
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	if err := cmd.Wait(); err != nil {
		t.Fatalf("%s: %v\n%s", filepath.Base(bin), err, out.String())
	}
	want := only
	if want == "" {
		want = "the plugin rendered by Go" // the last case of the file
	}
	if !strings.Contains(out.String(), want) {
		t.Fatalf("no test named %q ran:\n%s", want, out.String())
	}
}

func TestOpenCodePluginScript(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, awkwardName)
	src, err := renderPlugin(pluginParams{Binary: binary, SessionID: "ses_rendered", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "index.ts")
	if err := os.WriteFile(file, src, 0o600); err != nil {
		t.Fatal(err)
	}
	runPluginTests(t, "", "WATCHTOWER_RENDERED_PLUGIN="+file,
		"WATCHTOWER_RENDERED_BINARY="+binary, "WATCHTOWER_RENDERED_SESSION=ses_rendered")
}

// The plugin's re-prompt call fails: the turn ends unguarded and the guard's
// decision is logged with the session id.
func TestOpenCodeAskGuardRepromptFails(t *testing.T) {
	runPluginTests(t, "ask guard re-prompt fails")
}

func TestOpenCodePluginSubstitution(t *testing.T) {
	want := pluginParams{Binary: "/a/" + awkwardName + "\u2028", SessionID: "ses_x", Dir: "/d/__WATCHTOWER_BINARY__"}
	src, err := renderPlugin(want)
	if err != nil {
		t.Fatal(err)
	}
	value := func(name string) (got string) {
		t.Helper()
		_, rest, ok := strings.Cut(string(src), "\nconst "+name+" = ")
		line, _, _ := strings.Cut(rest, "\n")
		if !ok || json.Unmarshal([]byte(line), &got) != nil {
			t.Fatalf("%s is not one JSON string: %q", name, line)
		}
		return got
	}
	got := pluginParams{Binary: value("BINARY"), SessionID: value("SESSION_ID"), Dir: value("DIR")}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	for _, bad := range []pluginParams{
		{SessionID: "ses_x", Dir: "/d"},
		{Binary: "/b", Dir: "/d"},
		{Binary: "/b", SessionID: "ses_x"},
		{Binary: "/b\xff", SessionID: "ses_x", Dir: "/d"},
	} {
		if _, err := renderPlugin(bad); err == nil {
			t.Errorf("%+v was rendered", bad)
		}
	}
}
