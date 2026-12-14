// Package nomodule holds the test of a binary built without the Claude
// harness module: the scanner fails a Claude transcript closed there. It is
// its own package because agentlog's own test binary registers the module
// (register_test.go) and internal/harness/nomodule's dependencies do.
package nomodule
