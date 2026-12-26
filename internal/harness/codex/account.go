package codex

import (
	"path/filepath"

	"watchtower/internal/providers"
)

// Account: `codex exec` reads CODEX_API_KEY, and the plan sign-in is
// auth.json in the Codex home (CODEX_HOME, else ~/.codex).
func (module) Account() providers.Account {
	return providers.Account{KeyEnv: "CODEX_API_KEY", SignInFile: signInFile}
}

func signInFile(home string, getenv func(string) string) string {
	dir := getenv("CODEX_HOME")
	if dir == "" && home != "" {
		dir = filepath.Join(home, ".codex")
	}
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "auth.json")
}
