package copilot

import (
	"os"
	"path/filepath"

	"watchtower/internal/harness"
)

// homeDir is the Copilot home: the Env override, else COPILOT_HOME when
// absolute, else ~/.copilot ("" when the user home is unknown). Copilot
// owns everything under it; Watchtower only reads it, except the hook file.
func homeDir(e harness.Env) string {
	if o, ok := e.Overrides[ID]; ok && o.Home != nil {
		return o.Home()
	}
	if v := os.Getenv("COPILOT_HOME"); filepath.IsAbs(v) {
		return v
	}
	h, err := os.UserHomeDir()
	if err != nil || h == "" {
		return ""
	}
	return filepath.Join(h, ".copilot")
}
