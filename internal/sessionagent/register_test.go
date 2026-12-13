package sessionagent_test

// The sessionagent tests that read a Codex session reach the Codex harness module
// through the registry; this import registers it for the whole test binary.
import _ "watchtower/internal/harness/codex"
