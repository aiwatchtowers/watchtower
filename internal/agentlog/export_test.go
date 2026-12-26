package agentlog

import "testing"

// StoresNoTextFixture exposes the AGENTLOG-01 sentinel transcript to the
// external tests of this directory (package agentlog_test).
func StoresNoTextFixture(t *testing.T) string { return storesNoTextFixture(t) }
