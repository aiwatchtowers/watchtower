package handlers_test

// The handlers tests reach the session adapters through the harness
// registry; these imports register the modules for the whole test binary.
import (
	_ "watchtower/internal/harness/agy"
	_ "watchtower/internal/harness/claude"
	_ "watchtower/internal/harness/codex"
	_ "watchtower/internal/harness/copilot"
	_ "watchtower/internal/harness/opencode"
)
