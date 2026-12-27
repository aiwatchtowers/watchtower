package codex

import (
	"context"
	"os"
	"strings"

	"watchtower/internal/harness"
	"watchtower/internal/harness/codex/codexrun"
)

// ScreenRelay is `workbench codex-run`: a Codex app-server behind the normal
// Codex screen (package codexrun).
func (module) ScreenRelay() harness.ScreenRelaySpec {
	return harness.ScreenRelaySpec{
		Verb:  "codex-run",
		Use:   "-- <codex> [args...]",
		Short: "Run Codex in this terminal behind its app-server",
		Long: "Starts a Codex app-server on a private socket and the normal Codex screen connected to it, so the\n" +
			"session host can hand the session a message without its prompt. Everything after the first `--` is\n" +
			"the Codex launch line. When the app-server does not start, that line runs as it is. The exit code\n" +
			"is Codex's; 1 when the app-server ends under a running screen.",
		Active: func(getenv func(string) string) bool { return getenv(codexrun.SocketEnv) != "" },
		Run: func(ctx context.Context, line []string, o harness.ScreenRelayOptions) int {
			return codexrun.Run(ctx, line, codexrun.Options{SocketDir: o.SocketDir, Register: o.Register, Log: o.Log})
		},
		GuardFlag: strings.TrimPrefix(codexrun.GuardArg, "--"),
		Guard: func(pid int, pipe *os.File) int {
			return codexrun.Guard(pid, pipe, codexrun.GuardOptions{})
		},
	}
}
