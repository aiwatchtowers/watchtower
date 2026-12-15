package sessionstart_test

// The sessionstart tests reach the session adapters through the harness
// registry; these imports register the modules for the whole test binary
// (copilot: the not-launchable fixture of launch_gate_test.go).
import (
	_ "watchtower/internal/harness/claude"
	_ "watchtower/internal/harness/codex"
	_ "watchtower/internal/harness/copilot"
)
