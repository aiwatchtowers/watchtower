package gitpush

import (
	"log"
	"os"
	"testing"

	"watchtower/internal/db"
	"watchtower/internal/gittest"
)

func TestMain(m *testing.M) {
	gittest.DisableBackgroundGit()
	// Once for the process: t.Setenv would forbid parallel tests.
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "Test", "GIT_AUTHOR_EMAIL": "test@example.com",
		"GIT_COMMITTER_NAME": "Test", "GIT_COMMITTER_EMAIL": "test@example.com",
	} {
		if err := os.Setenv(k, v); err != nil {
			log.Fatal(err)
		}
	}
	// Without the template every test database runs all migrations.
	if err := db.InitTestTemplate(); err != nil {
		log.Fatal(err)
	}
	os.Exit(m.Run())
}
