package guide

import (
	"io/fs"
	"os"
	"path"
	"strings"
	"testing"
)

// Relay ships in the App Store build (ask #2814: make mobile-appstore sets the
// production relay origin). Until then every Relay passage opened with "Relay
// isn't in the current version of Watchtower for iPhone." (ask #1012); no page
// may say so any more.
func TestRelayGuideNoLongerSaysNotYet(t *testing.T) {
	var pages int
	guide := os.DirFS(".")
	err := fs.WalkDir(guide, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || path.Ext(p) != ".md" {
			return nil
		}
		pages++
		b, err := fs.ReadFile(guide, p)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "isn't in the current version of Watchtower for iPhone") {
			t.Errorf("%s still says Relay isn't in the current version: it ships in the App Store build", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if pages < 20 {
		t.Errorf("walked %d guide pages, want the whole guide", pages)
	}
}
