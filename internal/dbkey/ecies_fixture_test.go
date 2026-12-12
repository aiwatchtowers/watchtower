package dbkey

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
)

// update regenerates the Go↔Swift fixtures (testdata/ecies_fixture.json on
// a Mac, testdata/recovery_fixture.json anywhere).
var update = flag.Bool("update", false, "regenerate the fixtures in testdata")

// fixturePath is the Go↔Swift ECIES contract: Go writes it (go test
// ./internal/dbkey -run TestECIESFixture -update, on a Mac), the Swift
// DatabaseKeyStore tests read it. Generated test material, never a real key.
var fixturePath = filepath.Join("testdata", "ecies_fixture.json")

type eciesFixture struct {
	Service           string  `json:"service"`
	SETagPrefix       string  `json:"se_tag_prefix"`
	PrivateKeyX963Hex string  `json:"private_key_x963_hex"`
	WrappedHex        string  `json:"wrapped_hex"`
	DBKeyHex          string  `json:"db_key_hex"`
	Sidecar           Sidecar `json:"sidecar"`
}

func readFixture(t *testing.T) eciesFixture {
	t.Helper()
	data, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var f eciesFixture
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	return f
}

func TestECIESFixture_ItemNames(t *testing.T) {
	f := readFixture(t)
	if f.Service != Service {
		t.Errorf("fixture service = %q, want %q", f.Service, Service)
	}
	if f.SETagPrefix != SETagPrefix {
		t.Errorf("fixture se_tag_prefix = %q, want %q", f.SETagPrefix, SETagPrefix)
	}
	raw, err := json.Marshal(f.Sidecar)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := parseSidecar(raw)
	if err != nil {
		t.Fatalf("fixture sidecar does not parse: %v", err)
	}
	if sc.Kind != KindMac {
		t.Errorf("fixture sidecar kind = %q, want %q", sc.Kind, KindMac)
	}
}
