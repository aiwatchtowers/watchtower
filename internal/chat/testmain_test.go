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
	// The chat gate reads these for curl and wget parts (connectorpolicy
	// hostEnv: config places, proxies): the host's must not flip a gate test.
	for _, v := range []string{"CURL_HOME", "XDG_CONFIG_HOME", "WGETRC", "SYSTEM_WGETRC", "http_proxy", "HTTP_PROXY",
		"https_proxy", "HTTPS_PROXY", "all_proxy", "ALL_PROXY", "SSLKEYLOGFILE"} {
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
