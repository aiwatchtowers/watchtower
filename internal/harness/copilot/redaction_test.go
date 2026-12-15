package copilot

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// syntheticUUID is the only UUID shape the fixtures may carry: the capture
// reducer numbers every live id as 00000000-0000-4000-8000-<n>.
var syntheticUUID = regexp.MustCompile(`^00000000-0000-4000-8000-\d{12}$`)

var (
	uuidShape = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	email     = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	token     = regexp.MustCompile(`\b(ghp|gho|ghu|ghs|github_pat)_[A-Za-z0-9_]+`)
	// A hex run long enough to be an account or content hash.
	longHex = regexp.MustCompile(`(?i)\b[0-9a-f]{12,}\b`)
)

// localPaths are path prefixes that only a live machine would put in a
// fixture.
var localPaths = []string{"/Users/", "/home/", "/private/", "/var/folders/", "/tmp/", `C:\Users`, "~/"}

// numberKeysAllowed may hold a number other than 0 or 1: JSON-RPC ids and
// the protocol version are part of the shape, not live data.
var numberKeysAllowed = map[string]bool{"id": true, "protocolVersion": true}

// TestCopilotGoldensRedacted fails when a capture fixture carries a live
// value: a non-synthetic UUID or hash, an email, a GitHub token, a local
// path, or any number other than 0 or 1 (usage, credits, sizes, durations).
func TestCopilotGoldensRedacted(t *testing.T) {
	err := filepath.WalkDir("testdata", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path) //nolint:gosec // G122: a read-only scan of the package's own testdata
		if err != nil {
			return err
		}
		checkText(t, path, string(raw))
		switch filepath.Ext(path) {
		case ".json":
			checkJSON(t, path, raw)
		case ".jsonl":
			sc := bufio.NewScanner(bytes.NewReader(raw))
			sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
			for sc.Scan() {
				if line := bytes.TrimSpace(sc.Bytes()); len(line) > 0 {
					checkJSON(t, path, line)
				}
			}
			if err := sc.Err(); err != nil {
				t.Errorf("%s: %v", path, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func checkText(t *testing.T, path, text string) {
	t.Helper()
	// Failures name the rule, never the matched value: a live secret must
	// not reach a CI log.
	for _, id := range uuidShape.FindAllString(text, -1) {
		if !syntheticUUID.MatchString(id) {
			t.Errorf("%s: non-synthetic UUID", path)
		}
	}
	if email.MatchString(text) {
		t.Errorf("%s: email address", path)
	}
	if token.MatchString(text) {
		t.Errorf("%s: GitHub token", path)
	}
	for _, h := range longHex.FindAllString(text, -1) {
		if strings.Trim(h, "0123456789") != "" {
			t.Errorf("%s: hash-like hex value", path)
		}
	}
	for _, p := range localPaths {
		if strings.Contains(text, p) {
			t.Errorf("%s: carries a local path (%s)", path, p)
		}
	}
}

func checkJSON(t *testing.T, path string, raw []byte) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Errorf("%s: not JSON: %v", path, err)
		return
	}
	walkNumbers(v, "", func(key string, n json.Number) {
		if numberKeysAllowed[key] || n == "0" || n == "1" {
			return
		}
		t.Errorf("%s: %q holds number %s, want 0 or 1", path, key, n)
	})
}

// walkNumbers calls fn for every number in v with the key it sits under
// (an array element inherits its array's key).
func walkNumbers(v any, key string, fn func(string, json.Number)) {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			walkNumbers(e, k, fn)
		}
	case []any:
		for _, e := range x {
			walkNumbers(e, key, fn)
		}
	case json.Number:
		fn(key, x)
	}
}
