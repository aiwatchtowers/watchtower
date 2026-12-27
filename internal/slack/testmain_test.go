package slack

import (
	"os"
	"testing"

	"watchtower/internal/secretstore"
	"watchtower/internal/secretstore/secretstoretest"
)

func TestMain(m *testing.M) {
	secretstore.SetBackend(secretstoretest.New())
	os.Exit(m.Run())
}
