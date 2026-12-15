package slices

import "testing"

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
