package repl_test

// The REPL's Claude fallback builds its client through transport.For, which
// finds the constructors on the registered module.
import _ "watchtower/internal/harness/all"
