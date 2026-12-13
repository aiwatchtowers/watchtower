package chat

import (
	"fmt"
	"os"
	"testing"

	"watchtower/internal/auditlog"
	"watchtower/internal/db"
)

// TestMain installs the migrated-schema template so db.OpenTestDB is fast.
func TestMain(m *testing.M) {
	// Read tests' audit lines stay out of the machine's unified log.
	auditlog.SetSinkForTest(func(string) {})
	// The chat gate looks for curl and wget config files through these
	// (connectorpolicy hostPartSafe): the host's must not flip a gate test.
	for _, v := range []string{"CURL_HOME", "XDG_CONFIG_HOME", "WGETRC"} {
		if err := os.Unsetenv(v); err != nil {
			fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
			os.Exit(1)
		}
	}
	if err := db.InitTestTemplate(); err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}
