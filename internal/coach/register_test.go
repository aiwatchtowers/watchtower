package coach_test

// The Codex rules destination reaches its dialect through the harness
// registry; the test binary registers the module the way main does.
import (
	_ "watchtower/internal/harness/codex"
	_ "watchtower/internal/harness/opencode"
)
