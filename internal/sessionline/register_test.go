package sessionline_test

// The gate tests read the real Claude and Codex adapters' capabilities.
import (
	_ "watchtower/internal/harness/claude"
	_ "watchtower/internal/harness/codex"
	_ "watchtower/internal/harness/opencode"
)
