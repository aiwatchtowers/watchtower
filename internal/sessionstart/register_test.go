package sessionstart_test

// The sessionstart tests reach the session adapters through the harness
// registry; these imports register the modules for the whole test binary
// (copilot: the agent whose flags are made per session).
import (
	_ "watchtower/internal/harness/agy"
	_ "watchtower/internal/harness/claude"
	_ "watchtower/internal/harness/codex"
	_ "watchtower/internal/harness/copilot"
	_ "watchtower/internal/harness/opencode"
)
