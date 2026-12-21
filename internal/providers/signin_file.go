package providers

import "path/filepath"

// SignInFile is the file the provider's CLI keeps its plan sign-in in:
// codex's auth.json under codexHome (CODEX_HOME, else home/.codex); ""
// for any other provider or when neither the override nor home is known.
// Claude's sign-in is never looked at (PLANUSAGE-01: no source names its
// credential store); its route comes from its CLI's answer (AuthFromCLI).
// It only names the file; it does not read it.
func SignInFile(provider, home, codexHome string) string {
	if provider != "codex" {
		return ""
	}
	dir := codexHome
	if dir == "" && home != "" {
		dir = filepath.Join(home, ".codex")
	}
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "auth.json")
}

// AuthFromCLI is whether provider's route is learned by asking its CLI
// (claude's `auth status`) instead of from a sign-in file Watchtower may
// look at: Claude's sign-in is never looked at (PLANUSAGE-01).
func AuthFromCLI(provider string) bool { return provider == "claude" }
