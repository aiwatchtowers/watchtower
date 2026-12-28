package sessionfeed_test

// The sessionfeed tests reach the Claude and Codex harness modules through the
// registry; these imports register them for the whole test binary.
import (
	_ "watchtower/internal/harness/agy"
	_ "watchtower/internal/harness/claude"
	_ "watchtower/internal/harness/codex"
	_ "watchtower/internal/harness/opencode"
)
