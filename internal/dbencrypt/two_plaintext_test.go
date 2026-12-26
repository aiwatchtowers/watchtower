package dbencrypt

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"watchtower/internal/dbfile"
)

// A plaintext temp beside a plaintext database (F40): a person put one of the
// files there, and nothing says which one holds the data.

// layPlaintextTemp puts another plaintext database at name's temp and returns
// its content.
func (w *ws) layPlaintextTemp(name string) []byte {
	w.t.Helper()
	data, err := os.ReadFile(w.path(name))
	if err != nil {
		w.t.Fatal(err)
	}
	data = append(data, "another file"...)
	if err := os.WriteFile(w.path(name+SuffixEncrypting), data, 0o600); err != nil {
		w.t.Fatal(err)
	}
	return data
}

func assertTwoPlaintext(t *testing.T, err error, name string) {
	t.Helper()
	var two *TwoPlaintextError
	if !errors.As(err, &two) || !errors.Is(err, ErrTwoPlaintext) || two.Name != name {
		t.Fatalf("error %v; want ErrTwoPlaintext for %s", err, name)
	}
	if msg := err.Error(); !strings.Contains(msg, name+" and "+name+SuffixEncrypting) {
		t.Errorf("error text %q does not name both files", msg)
	}
}

func TestRun_TwoPlaintextFilesRefused(t *testing.T) {
	for _, name := range Files {
		for _, keep := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/keep the lost key %v", name, keep), func(t *testing.T) {
				w := devWorkspace(t)
				w.layPlaintextTemp(name)
				before := snapshot(t, w.dir)
				run := w.run
				if keep {
					run = w.runKeeping
				}
				for range 2 {
					res, err := run()
					assertTwoPlaintext(t, err, name)
					if res.Error == "" || res.Encrypted || res.Failures != 0 || res.GaveUp || len(res.Files) != 0 {
						t.Errorf("Run = %+v", res)
					}
					assertSnapshot(t, w.dir, before)
					c, err := CheckDir(w.dir, w.opts())
					assertTwoPlaintext(t, err, name)
					if c.Due {
						t.Error("CheckDir is due beside the refused pair")
					}
				}
				if n := w.failures(); n != 0 {
					t.Errorf("%d failures counted", n)
				}
				w.assertRowsIntact()

				// The owner keeps the right file: the next run encrypts it.
				if err := os.Remove(w.path(name + SuffixEncrypting)); err != nil {
					t.Fatal(err)
				}
				if _, err := run(); err != nil {
					t.Fatal(err)
				}
				w.assertAllEncrypted()
				w.assertRowsIntact()
			})
		}
	}
}

// A database restored under this version is left alone before the pair is
// looked at.
func TestRun_TwoPlaintextFilesUnderARestoredMarker(t *testing.T) {
	w := plainWorkspace(t)
	w.layPlaintextTemp(Files[0])
	writeMarker(t, w.dir, `{"state":"restored","version":"`+testVersion+`","stamp":"20261201T000000Z"}`)
	before := snapshot(t, w.dir)
	if res, err := w.run(); err != nil || res.Skipped != "restored" {
		t.Errorf("Run = %+v, %v; want restored", res, err)
	}
	if c, err := CheckDir(w.dir, w.opts()); err != nil || c.Skipped != "restored" {
		t.Errorf("CheckDir = %+v, %v; want restored", c, err)
	}
	assertSnapshot(t, w.dir, before)
}

// A plaintext temp that appears while the run works is refused where the run
// meets it, not removed as the run's own copy.
func TestRun_PlaintextTempAppearsDuringTheRun(t *testing.T) {
	for _, tc := range []struct {
		at    stage
		of    string // the file the run works on then
		name  string // whose temp appears
		first dbfile.State
	}{
		{stageDeleteMode, Files[0], Files[0], dbfile.Plaintext},
		{stageVerified, Files[0], Files[1], dbfile.Encrypted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := plainWorkspace(t)
			var laid []byte
			setHook(t, func(s stage, n string) error {
				if s == tc.at && n == tc.of && laid == nil {
					laid = w.layPlaintextTemp(tc.name)
				}
				return nil
			})
			for range 2 {
				res, err := w.run()
				assertTwoPlaintext(t, err, tc.name)
				if res.Failures != 0 {
					t.Errorf("a failure was counted: %+v", res)
				}
				got, err := os.ReadFile(w.path(tc.name + SuffixEncrypting))
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != string(laid) {
					t.Error("the file that appeared changed")
				}
				w.assertState(Files[0], tc.first)
				w.assertState(tc.name, dbfile.Plaintext)
			}
			if n := w.failures(); n != 0 {
				t.Errorf("%d failures counted", n)
			}
			w.assertRowsIntact()
		})
	}
}
