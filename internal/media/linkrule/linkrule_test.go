package linkrule

import "testing"

func TestNormalizeHostSet(t *testing.T) {
	m := NormalizeHostSet([]string{" Corp.Example. ", "bücher.example", "", "a..b"})
	if !m["corp.example"] || !m["xn--bcher-kva.example"] || len(m) != 2 {
		t.Fatalf("%v", m)
	}
}

// TestNormalizeHostSet_KeepsInvalidPunycodeAsGiven: IDNA refuses an invalid
// xn-- label; the entry stays as given instead of being dropped. Non-host
// junk is still dropped.
func TestNormalizeHostSet_KeepsInvalidPunycodeAsGiven(t *testing.T) {
	if _, ok := asciiHost("xn--a.example.com"); ok {
		t.Fatal("precondition: IDNA must refuse xn--a")
	}
	m := NormalizeHostSet([]string{" XN--A.Example.com. ", "https://x/", "*", "a b.example", "xn--a..example"})
	if !m["xn--a.example.com"] || len(m) != 1 {
		t.Fatalf("%v", m)
	}
}
