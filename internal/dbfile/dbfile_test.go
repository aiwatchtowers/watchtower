package dbfile_test

import (
	"os"
	"path/filepath"
	"testing"

	"watchtower/internal/dbfile"
)

// encryptedFirstPage stands in for the start of a SQLCipher page 1: a random
// salt and ciphertext, never the plaintext header. A fixed byte string keeps
// the test free of cgo.
var encryptedFirstPage = []byte{
	0x9c, 0x41, 0x07, 0xe2, 0x5b, 0xd8, 0x13, 0x6f, 0xa0, 0x3e, 0x77, 0xc5, 0x28, 0x91, 0x4d, 0xbb,
	0x02, 0xf6, 0x6a, 0x19, 0xe8, 0x55, 0x30, 0xcd, 0x8e, 0x4b, 0x7f, 0x01, 0xd2, 0x66, 0xa9, 0x3c,
}

func TestClassify(t *testing.T) {
	for name, classify := range map[string]func(string) (dbfile.State, error){
		"Classify":          dbfile.Classify,
		"ClassifyTransient": dbfile.ClassifyTransient,
	} {
		t.Run(name, func(t *testing.T) { testClassify(t, classify) })
	}
}

func testClassify(t *testing.T, classify func(string) (dbfile.State, error)) {
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	plaintext := append([]byte("SQLite format 3\x00"), make([]byte, 84)...)

	cases := []struct {
		name string
		path string
		want dbfile.State
	}{
		{"absent", filepath.Join(dir, "missing.db"), dbfile.Absent},
		{"zero bytes", write("empty.db", nil), dbfile.Absent},
		{"plaintext", write("plain.db", plaintext), dbfile.Plaintext},
		{"short non-SQLite", write("short.db", []byte("0123456789")), dbfile.Encrypted},
		{"header prefix only", write("prefix.db", []byte("SQLite format")), dbfile.Encrypted},
		{"encrypted first page", write("enc.db", encryptedFirstPage), dbfile.Encrypted},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := classify(tc.path)
			if err != nil {
				t.Fatalf("Classify: %v", err)
			}
			if got != tc.want {
				t.Fatalf("Classify = %v, want %v", got, tc.want)
			}
		})
	}

	t.Run("unreadable", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads a 0000 file")
		}
		p := write("locked.db", plaintext)
		if err := os.Chmod(p, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(p, 0o600) })
		if _, err := classify(p); err == nil {
			t.Fatal("Classify of an unreadable file: want an error")
		}
	})
}
