package secretstoretest

import (
	"testing"
	"time"

	"watchtower/internal/secretstore"
)

func TestMemoryPutUnlessNewer(t *testing.T) {
	b := New()
	const k = secretstore.SlackToken
	value := []byte("one")
	if stored, err := b.Put("acme", k, 1, value, time.Now()); err != nil || !stored {
		t.Fatalf("Put with no row = %v, %v; want stored", stored, err)
	}
	value[0] = 'X' // the backend holds its own copy
	got, at, err := b.Get("acme/", k, 1)
	if err != nil || string(got) != "one" {
		t.Fatalf("Get = %q, %v; want one", got, err)
	}
	if stored, err := b.Put("acme", k, 1, []byte("two"), at); err != nil || stored {
		t.Fatalf("Put over an equal row = %v, %v; want kept", stored, err)
	}
	if stored, err := b.Put("acme", k, 1, []byte("two"), at.Add(time.Millisecond)); err != nil || !stored {
		t.Fatalf("Put over an older row = %v, %v; want stored", stored, err)
	}
	if got, _, err := b.Get("acme", k, 1); err != nil || string(got) != "two" {
		t.Fatalf("Get = %q, %v; want two", got, err)
	}
}
