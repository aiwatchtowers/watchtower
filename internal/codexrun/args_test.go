package codexrun

import (
	"slices"
	"testing"
)

func TestParseArgs(t *testing.T) {
	flags := []string{"-c", "check_for_update_on_startup=false", "-c", `mcp_servers.x.args=["mcp","--workbench","1"]`}
	prompt := "-- line one\n  line two, `code` $HOME "
	for _, c := range []struct {
		name string
		rest []string
	}{
		{"neither", nil},
		{"resume", []string{"resume", "id-1"}},
		{"prompt", []string{"--", prompt}},
		{"prompt that starts with a dash", []string{"--", "-c looks like a flag"}},
		{"resume and prompt", []string{"resume", "id-1", "--", prompt}},
	} {
		t.Run(c.name, func(t *testing.T) {
			args := slices.Concat([]string{"/bin/codex"}, flags, c.rest)
			p, ok := ParseArgs(args)
			if !ok {
				t.Fatalf("ParseArgs(%q) refused", args)
			}
			if p.Codex != "/bin/codex" || !slices.Equal(p.ServerFlags, flags) || !slices.Equal(p.Screen, c.rest) {
				t.Fatalf("plan = %+v", p)
			}
			wantServer := slices.Concat([]string{"app-server", "--listen", "unix:///run/cx-1"}, flags)
			if got := p.serverArgs("/run/cx-1"); !slices.Equal(got, wantServer) {
				t.Errorf("server args = %q, want %q", got, wantServer)
			}
			wantScreen := slices.Concat([]string{"--remote", "unix:///run/cx-1", "-c", "check_for_update_on_startup=false"}, c.rest)
			if got := p.screenArgs("/run/cx-1"); !slices.Equal(got, wantScreen) {
				t.Errorf("screen args = %q, want %q", got, wantScreen)
			}
		})
	}
	for _, args := range [][]string{
		nil,
		{"/bin/codex", "-c"},
		{"/bin/codex", "--search"},
		{"/bin/codex", "-c", "a=1", "--sandbox", "read-only", "resume", "id-1"},
		{"/bin/codex", "-c", "a=1", "-m", "x", "--", "prompt"},
		{"/bin/codex", "--config", "a=1", "--", "prompt"},
		{"/bin/codex", "-ca=1"},
		{"/bin/codex", "-c", "a=1", "exec", "prompt"},
		{"/bin/codex", "a prompt without the dashes"},
		{"/bin/codex", "resume"},
		{"/bin/codex", "resume", ""},
		{"/bin/codex", "resume", "--last"},
		{"/bin/codex", "resume", "--", "prompt"},
		{"/bin/codex", "resume", "id-1", "--remote", "unix:///other"},
		{"/bin/codex", "resume", "id-1", "prompt"},
		{"/bin/codex", "resume", "id-1", "--"},
		{"/bin/codex", "--"},
		{"/bin/codex", "--", "prompt", "more"},
	} {
		if p, ok := ParseArgs(args); ok {
			t.Errorf("ParseArgs(%q) = %+v, want it refused", args, p)
		}
	}
}
