package dbkey_test

import (
	"bytes"
	"crypto/rand"
	"errors"
	"regexp"
	"strings"
	"testing"

	"watchtower/internal/dbkey"
)

var phraseShape = regexp.MustCompile(`^[A-Z2-7]{4}(-[A-Z2-7]{4}){5}$`)

func TestPhrase_FormatAndNormalize(t *testing.T) {
	// The reader is what the phrase is drawn from: 15 known bytes give a
	// known phrase.
	known := []byte("watchtower-key!") // 15 bytes
	got, err := dbkey.NewPhrase(bytes.NewReader(known))
	if err != nil {
		t.Fatal(err)
	}
	if want := "O5QX-IY3I-ORXX-OZLS-FVVW-K6JB"; string(got) != want {
		t.Fatalf("NewPhrase(known) = %q, want %q", got, want)
	}
	if _, err := dbkey.NewPhrase(bytes.NewReader(known[:14])); err == nil {
		t.Fatal("NewPhrase on a short reader succeeded")
	}

	for range 50 {
		p, err := dbkey.NewPhrase(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if !phraseShape.Match(p) {
			t.Fatalf("NewPhrase = %q, want six groups of four base32 characters", p)
		}
		norm, err := dbkey.NormalizePhrase(p)
		if err != nil {
			t.Fatalf("NormalizePhrase(%q): %v", p, err)
		}
		if string(norm) != strings.ReplaceAll(string(p), "-", "") {
			t.Fatalf("NormalizePhrase(%q) = %q", p, norm)
		}
	}

	const canon = "O5QXIY3IORXXOZLSFVVWK6JB"
	for _, in := range []string{
		"O5QX-IY3I-ORXX-OZLS-FVVW-K6JB",
		"o5qx-iy3i-orxx-ozls-fvvw-k6jb",
		"o5qx iy3i orxx ozls fvvw k6jb",
		" \tO5QXIY3IORXXOZLSFVVWK6JB\t ",
		"O5-QX-IY3I--ORXXOZLS-fvvwK6JB",
	} {
		norm, err := dbkey.NormalizePhrase([]byte(in))
		if err != nil || string(norm) != canon {
			t.Errorf("NormalizePhrase(%q) = %q, %v; want %q", in, norm, err, canon)
		}
	}

	for name, in := range map[string]string{
		"zero":       "O5QX-IY3I-ORXX-OZLS-FVVW-K6J0",
		"one":        "O5QX-IY3I-ORXX-OZLS-FVVW-K6J1",
		"eight":      "O5QX-IY3I-ORXX-OZLS-FVVW-K6J8",
		"nine":       "O5QX-IY3I-ORXX-OZLS-FVVW-K6J9",
		"23 chars":   "O5QX-IY3I-ORXX-OZLS-FVVW-K6J",
		"25 chars":   "O5QX-IY3I-ORXX-OZLS-FVVW-K6JBA",
		"empty":      "",
		"newline":    "O5QX-IY3I-ORXX-OZLS-FVVW-K6JB\n",
		"underscore": "O5QX_IY3I_ORXX_OZLS_FVVW_K6JB",
		"non-ascii":  "O5QX-IY3I-ORXX-OZLS-FVVW-K6JÉ",
	} {
		norm, err := dbkey.NormalizePhrase([]byte(in))
		if !errors.Is(err, dbkey.ErrNotAPhrase) || norm != nil {
			t.Errorf("%s: NormalizePhrase(%q) = %q, %v; want ErrNotAPhrase", name, in, norm, err)
			continue
		}
		if in != "" && strings.Contains(err.Error(), strings.TrimSpace(in)[:4]) {
			t.Errorf("%s: the error %q echoes the input", name, err)
		}
	}
}
