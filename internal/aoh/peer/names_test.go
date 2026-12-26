package peer

import (
	"strings"
	"testing"
)

const (
	baseline = "6f1c2a4e-0000-4000-8000-000000000001"
	macHost  = "mac-host-1"
	piHost   = "pi-host-1"
)

// TestAOHRecordNamesCarryWriterHost is Review Focus 3: both hosts ship batch
// seq 1 under the same baseline; the writer host in the name keeps the two
// apart, so neither record overwrites the other, and each parses back.
func TestAOHRecordNamesCarryWriterHost(t *testing.T) {
	k := NewWorkspaceKey()
	tag := AcctTag(k, "slack:T0001:U0001", 1)
	for _, acct := range []string{tag, ""} {
		mac := JournalName(baseline, macHost, 1, acct)
		pi := JournalName(baseline, piHost, 1, acct)
		if mac == pi {
			t.Fatalf("both hosts' seq 1 share the name %q", mac)
		}
		for host, name := range map[string]string{macHost: mac, piHost: pi} {
			b, h, seq, gotTag, err := ParseJournalName(name)
			if err != nil {
				t.Fatalf("parse %q: %v", name, err)
			}
			wantTag := acct
			if acct == "" {
				wantTag = NoAccountTag
			}
			if b != baseline || h != host || seq != 1 || gotTag != wantTag {
				t.Fatalf("parse %q: %s %s %d %s", name, b, h, seq, gotTag)
			}
			if !strings.HasPrefix(name, JournalPrefix) || !strings.HasSuffix(name, "/"+wantTag) {
				t.Fatalf("%q: not jr/…/<tag>", name)
			}
		}
	}
	if got := JournalName("b", "h", 42, ""); got != "jr/b/h/42/none" {
		t.Fatalf("layout: %q", got)
	}
}

func TestParseJournalNameRejects(t *testing.T) {
	tag := strings.Repeat("ab", 16)
	for name, in := range map[string]string{
		"empty":             "",
		"other prefix":      "xx/b/h/1/none",
		"too few segments":  "jr/b/h/1",
		"too many segments": "jr/b/h/1/none/x",
		"empty baseline":    "jr//h/1/none",
		"empty host":        "jr/b//1/none",
		"empty seq":         "jr/b/h//none",
		"empty tag":         "jr/b/h/1/",
		"leading zero":      "jr/b/h/01/none",
		"signed seq":        "jr/b/h/+1/none",
		"negative seq":      "jr/b/h/-1/none",
		"hex seq":           "jr/b/h/0x1/none",
		"seq overflow":      "jr/b/h/18446744073709551616/none",
		"short tag":         "jr/b/h/1/" + tag[:30],
		"long tag":          "jr/b/h/1/" + tag + "00",
		"uppercase tag":     "jr/b/h/1/" + strings.ToUpper(tag),
		"non-hex tag":       "jr/b/h/1/" + strings.Repeat("zz", 16),
		"NONE":              "jr/b/h/1/NONE",
		"control in host":   "jr/b/h\x01/1/none",
		"invalid utf-8":     "jr/b\xff/h/1/none",
		"trailing slash":    "jr/b/h/1/none/",
	} {
		if _, _, _, _, err := ParseJournalName(in); err == nil {
			t.Errorf("%s: %q parsed", name, in)
		}
	}
	for _, ok := range []string{"jr/b/h/0/none", "jr/b/h/18446744073709551615/" + tag} {
		if _, _, _, _, err := ParseJournalName(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
}

func TestPeerNames(t *testing.T) {
	if got := KeyboxName("dev-1", 3); got != "kb/dev-1/3" {
		t.Fatalf("keybox: %q", got)
	}
	// MemManifestPrefix sits under MemPrefix: a reader of mem/ sees the manifests.
	if !strings.HasPrefix(MemManifestPrefix, MemPrefix) {
		t.Fatal("mem/manifest/ is not under mem/")
	}
	for _, c := range []string{LeaseName, ConfigName, PurgePrefix, ActionPrefix, OAuthPrefix, AppliedPrefix,
		MemPrefix, ReseedPrefix, KeyboxPrefix, RotatePrefix, RemovedPrefix, MemManifestPrefix, JournalPrefix} {
		if c == "" {
			t.Fatal("empty name constant")
		}
	}
}

func FuzzParseJournalName(f *testing.F) {
	f.Add("jr/b/h/1/none")
	f.Add("jr/b/h/01/none")
	f.Add("jr/" + baseline + "/" + piHost + "/7/" + strings.Repeat("0f", 16))
	f.Fuzz(func(t *testing.T, in string) {
		b, h, seq, tag, err := ParseJournalName(in)
		if err != nil {
			return
		}
		// Canonical: whatever parses is exactly the name JournalName writes.
		if out := JournalName(b, h, seq, tag); out != in {
			t.Fatalf("%q parsed but rebuilds as %q", in, out)
		}
	})
}
