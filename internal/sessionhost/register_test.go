package sessionhost_test

// The sessionhost tests reach the Claude, Codex, OpenCode and Copilot harness
// modules through the registry; these imports register them for the whole test
// binary.
import (
	_ "watchtower/internal/harness/claude"
	_ "watchtower/internal/harness/codex"
	_ "watchtower/internal/harness/copilot"
	_ "watchtower/internal/harness/opencode"
)
