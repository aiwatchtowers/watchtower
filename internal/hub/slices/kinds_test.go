package slices

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestRetiredKinds_NeverPublished: a retired kind is not in AllKinds, so no
// source publishes it again and only the wipes walk it (#3058).
func TestRetiredKinds_NeverPublished(t *testing.T) {
	for _, r := range RetiredKinds {
		for _, k := range AllKinds {
			if r == k {
				t.Fatalf("%s is retired and still in AllKinds", r)
			}
		}
	}
}

// kitSliceKindFile is the Kit's SliceKind enum, whose allCases AllKinds is.
const kitSliceKindFile = "../../../WatchtowerKit/Sources/WatchtowerSync/Sync/SliceRecord.swift"

// TestKinds_KitParity: AllKinds is the Kit's SliceKind.allCases, raw values
// in order, so a kind added on one side fails here until the other has it.
func TestKinds_KitParity(t *testing.T) {
	src, err := os.ReadFile(kitSliceKindFile)
	if err != nil {
		t.Fatal(err)
	}
	body := string(src)
	start := strings.Index(body, "public enum SliceKind")
	end := strings.Index(body, "public func recordName")
	if start < 0 || end < start {
		t.Fatal("SliceKind not found in the Kit")
	}
	caseLine := regexp.MustCompile(`(?m)^    case (\w+)(?: = "([a-z_]+)")?$`)
	var kit []string
	for _, m := range caseLine.FindAllStringSubmatch(body[start:end], -1) {
		raw := m[2]
		if raw == "" {
			raw = m[1]
		}
		kit = append(kit, raw)
	}
	var hub []string
	for _, k := range AllKinds {
		hub = append(hub, string(k))
	}
	if strings.Join(kit, ",") != strings.Join(hub, ",") {
		t.Fatalf("AllKinds = %v\nKit SliceKind = %v", hub, kit)
	}
}
