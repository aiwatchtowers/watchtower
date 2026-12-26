package sessionagent_test

// The sessionagent tests reach the session agent harness modules through
// the registry; these imports register them for the whole test binary.
import (
	"watchtower/internal/harness"

	_ "watchtower/internal/harness/agy"
	_ "watchtower/internal/harness/claude"
	_ "watchtower/internal/harness/codex"
	_ "watchtower/internal/harness/copilot"
	_ "watchtower/internal/harness/opencode"
)

// The display order of internal/harness/all, which this package cannot
// import (a cycle): the modules' init functions run in import-path order.
func init() { harness.Order("claude", "codex", "ollama", "opencode", "agy", "copilot") }
