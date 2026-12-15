package dbencrypt

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"watchtower/internal/dbfile"
)

// fileKind is how a test lays a database file down. Only the header
// matters: Inspect never opens SQLite.
type fileKind int

const (
	kindNone      fileKind = iota // no file
	kindZero                      // a zero-byte file
	kindPlaintext                 // the SQLite header
	kindEncrypted                 // random-looking bytes
	kindRetired                   // one zeroed page (a retired temp)
)

func (k fileKind) String() string {
	return [...]string{"none", "zero", "plaintext", "encrypted", "retired"}[k]
}

func layFile(t *testing.T, path string, k fileKind) {
	t.Helper()
	var data []byte
	switch k {
	case kindNone:
		return
	case kindZero:
		data = nil
	case kindPlaintext:
		data = append([]byte("SQLite format 3\x00"), make([]byte, 4080)...)
	case kindEncrypted:
		data = make([]byte, 4096)
		for i := range data {
			data[i] = byte(i*7 + 13)
		}
	case kindRetired:
		data = make([]byte, 4096)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeMarker(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, RestoreMarker), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func stateFor(t *testing.T, states []FileState, name string) FileState {
	t.Helper()
	for _, s := range states {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("Inspect reported no %s", name)
	return FileState{}
}

func TestInspect_Actions(t *testing.T) {
	// want[main][temp]: every pair of (main, temp) states.
	all := []fileKind{kindNone, kindZero, kindPlaintext, kindEncrypted, kindRetired}
	want := map[fileKind]map[fileKind]Action{
		// A missing or zero-byte main is a new database: nothing to do,
		// whatever sits beside it.
		kindNone: {kindNone: ActionNone, kindZero: ActionNone, kindPlaintext: ActionNone, kindEncrypted: ActionNone, kindRetired: ActionNone},
		kindZero: {kindNone: ActionNone, kindZero: ActionNone, kindPlaintext: ActionNone, kindEncrypted: ActionNone, kindRetired: ActionNone},
		// Plaintext main: crashed before the swap when a temp exists, of
		// any content (a zero-byte one included).
		kindPlaintext: {kindNone: ActionEncrypt, kindZero: ActionCleanThenEncrypt, kindPlaintext: ActionCleanThenEncrypt, kindEncrypted: ActionCleanThenEncrypt, kindRetired: ActionCleanThenEncrypt},
		// Encrypted main: a plaintext temp is the swapped state; any other
		// temp (zero-byte, retired, a copy) is a leftover of the retire.
		kindEncrypted: {kindNone: ActionNone, kindZero: ActionCleanTemp, kindPlaintext: ActionRetire, kindEncrypted: ActionCleanTemp, kindRetired: ActionCleanTemp},
		// A retired page reads as encrypted (not the SQLite header).
		kindRetired: {kindNone: ActionNone, kindZero: ActionCleanTemp, kindPlaintext: ActionRetire, kindEncrypted: ActionCleanTemp, kindRetired: ActionCleanTemp},
	}

	for _, name := range Files {
		for _, mainKind := range all {
			for _, tempKind := range all {
				t.Run(fmt.Sprintf("%s/main=%s/temp=%s", name, mainKind, tempKind), func(t *testing.T) {
					dir := t.TempDir()
					layFile(t, filepath.Join(dir, name), mainKind)
					layFile(t, filepath.Join(dir, name+SuffixEncrypting), tempKind)

					states, err := Inspect(dir)
					if err != nil {
						t.Fatal(err)
					}
					if len(states) != len(Files) {
						t.Fatalf("Inspect gave %d states, want %d", len(states), len(Files))
					}
					s := stateFor(t, states, name)
					if s.TempExists != (tempKind != kindNone) {
						t.Errorf("TempExists = %v for temp %s", s.TempExists, tempKind)
					}
					if s.Restoring {
						t.Error("Restoring set with no marker")
					}
					if got := s.Action(); got != want[mainKind][tempKind] {
						t.Errorf("Action = %s, want %s", got, want[mainKind][tempKind])
					}
					// The other file is absent: nothing to do there.
					for _, o := range states {
						if o.Name != name && o.Action() != ActionNone {
							t.Errorf("%s (absent) Action = %s", o.Name, o.Action())
						}
					}
				})
			}
		}
	}
}

func TestInspect_OrderAndNames(t *testing.T) {
	states, err := Inspect(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 2 || states[0].Name != "watchtower.db" || states[1].Name != "agentlog.db" {
		t.Fatalf("states = %+v, want watchtower.db then agentlog.db", states)
	}
}

func TestInspect_UnreadableIsAnError(t *testing.T) {
	dir := t.TempDir()
	// A directory where the temp should be: Classify cannot read it.
	if err := os.Mkdir(filepath.Join(dir, "watchtower.db"+SuffixEncrypting), 0o700); err != nil {
		t.Fatal(err)
	}
	layFile(t, filepath.Join(dir, "watchtower.db"), kindPlaintext)
	if _, err := Inspect(dir); err == nil {
		t.Fatal("Inspect over an unreadable temp: want an error")
	}
}

func TestInspect_RestoringMarkerNeverCleans(t *testing.T) {
	for _, name := range Files {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			layFile(t, filepath.Join(dir, name), kindPlaintext)
			layFile(t, filepath.Join(dir, name+SuffixEncrypting), kindEncrypted)
			writeMarker(t, dir, `{"state":"restoring","version":"1.2.3","stamp":"20261215-101500"}`)

			states, err := Inspect(dir)
			if err != nil {
				t.Fatal(err)
			}
			s := stateFor(t, states, name)
			if !s.Restoring {
				t.Fatal("Restoring not set under a restoring marker")
			}
			if got := s.Action(); got != ActionFinishRestore {
				t.Errorf("Action = %s, want %s (never %s)", got, ActionFinishRestore, ActionCleanThenEncrypt)
			}
		})
	}

	t.Run("a restored marker changes nothing", func(t *testing.T) {
		dir := t.TempDir()
		layFile(t, filepath.Join(dir, "watchtower.db"), kindPlaintext)
		layFile(t, filepath.Join(dir, "watchtower.db"+SuffixEncrypting), kindEncrypted)
		writeMarker(t, dir, `{"state":"restored","version":"1.2.3","stamp":"20261215-101500"}`)

		states, err := Inspect(dir)
		if err != nil {
			t.Fatal(err)
		}
		s := stateFor(t, states, "watchtower.db")
		if s.Restoring || s.Action() != ActionCleanThenEncrypt {
			t.Errorf("Restoring = %v, Action = %s; want false, %s", s.Restoring, s.Action(), ActionCleanThenEncrypt)
		}
	})

	t.Run("other states under a restoring marker keep their action", func(t *testing.T) {
		cases := []struct {
			main, temp fileKind
			want       Action
		}{
			{kindEncrypted, kindPlaintext, ActionRetire}, // swap-back not done yet: Task 4b reads the marker first
			{kindPlaintext, kindNone, ActionEncrypt},     // set aside already
			{kindPlaintext, kindPlaintext, ActionCleanThenEncrypt},
			{kindPlaintext, kindZero, ActionCleanThenEncrypt},
			{kindNone, kindEncrypted, ActionNone},
		}
		for _, c := range cases {
			dir := t.TempDir()
			layFile(t, filepath.Join(dir, "agentlog.db"), c.main)
			layFile(t, filepath.Join(dir, "agentlog.db"+SuffixEncrypting), c.temp)
			writeMarker(t, dir, `{"state":"restoring","version":"1.2.3","stamp":"20261215-101500"}`)
			states, err := Inspect(dir)
			if err != nil {
				t.Fatal(err)
			}
			if got := stateFor(t, states, "agentlog.db").Action(); got != c.want {
				t.Errorf("main=%s temp=%s: Action = %s, want %s", c.main, c.temp, got, c.want)
			}
		}
	})

	t.Run("a torn marker fails Inspect", func(t *testing.T) {
		dir := t.TempDir()
		layFile(t, filepath.Join(dir, "watchtower.db"), kindPlaintext)
		layFile(t, filepath.Join(dir, "watchtower.db"+SuffixEncrypting), kindEncrypted)
		writeMarker(t, dir, `{"state":"resto`)
		if _, err := Inspect(dir); err == nil {
			t.Fatal("Inspect with a torn marker: want an error")
		}
	})
}

func TestReadRestore_Absent(t *testing.T) {
	r, err := ReadRestore(t.TempDir())
	if err != nil || r != nil {
		t.Fatalf("ReadRestore on no marker = %+v, %v; want nil, nil", r, err)
	}
}

func TestReadRestore_Reads(t *testing.T) {
	for _, state := range []string{RestoreRestoring, RestoreRestored} {
		dir := t.TempDir()
		writeMarker(t, dir, `{"state":"`+state+`","version":"1.2.3","stamp":"20261215-101500"}`)
		r, err := ReadRestore(dir)
		if err != nil {
			t.Fatal(err)
		}
		want := Restore{State: state, Version: "1.2.3", Stamp: "20261215-101500"}
		if r == nil || *r != want {
			t.Errorf("ReadRestore = %+v, want %+v", r, want)
		}
	}
}

func TestReadRestore_TornIsAnError(t *testing.T) {
	cases := map[string]string{
		"empty":         ``,
		"cut short":     `{"state":"restoring","vers`,
		"not json":      `restoring`,
		"unknown state": `{"state":"halfway","version":"1.2.3","stamp":"20261215-101500"}`,
		"no state":      `{"version":"1.2.3","stamp":"20261215-101500"}`,
		"no version":    `{"state":"restoring","stamp":"20261215-101500"}`,
		"no stamp":      `{"state":"restoring","version":"1.2.3"}`,
		"json null":     `null`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeMarker(t, dir, body)
			r, err := ReadRestore(dir)
			if err == nil {
				t.Fatalf("ReadRestore = %+v, nil; want an error", r)
			}
			if r != nil {
				t.Errorf("ReadRestore returned %+v beside the error", r)
			}
			if !strings.Contains(err.Error(), RestoreMarker) {
				t.Errorf("error %q does not name %s", err, RestoreMarker)
			}
		})
	}
}

func TestDue(t *testing.T) {
	st := func(name string, main dbfile.State, tempExists bool, temp dbfile.State) FileState {
		return FileState{Name: name, Main: main, TempExists: tempExists, Temp: temp}
	}
	encrypted := []FileState{
		st("watchtower.db", dbfile.Encrypted, false, dbfile.Absent),
		st("agentlog.db", dbfile.Encrypted, false, dbfile.Absent),
	}
	cases := []struct {
		name    string
		states  []FileState
		pending bool
		want    bool
	}{
		{"all encrypted, no temp, no pending", encrypted, false, false},
		{"pending beside an encrypted watchtower.db", encrypted, true, true},
		{"fresh install", []FileState{st("watchtower.db", dbfile.Absent, false, dbfile.Absent), st("agentlog.db", dbfile.Absent, false, dbfile.Absent)}, false, false},
		{"pending beside no watchtower.db", []FileState{st("watchtower.db", dbfile.Absent, false, dbfile.Absent), st("agentlog.db", dbfile.Absent, false, dbfile.Absent)}, true, false},
		{"plaintext agentlog.db", []FileState{st("watchtower.db", dbfile.Encrypted, false, dbfile.Absent), st("agentlog.db", dbfile.Plaintext, false, dbfile.Absent)}, false, true},
		{"plaintext watchtower.db with pending", []FileState{st("watchtower.db", dbfile.Plaintext, false, dbfile.Absent), st("agentlog.db", dbfile.Absent, false, dbfile.Absent)}, true, true},
		{"swapped agentlog.db", []FileState{st("watchtower.db", dbfile.Encrypted, false, dbfile.Absent), st("agentlog.db", dbfile.Encrypted, true, dbfile.Plaintext)}, false, true},
		{"zero-byte leftover temp", []FileState{st("watchtower.db", dbfile.Encrypted, true, dbfile.Absent), st("agentlog.db", dbfile.Absent, false, dbfile.Absent)}, false, true},
		{"restore to finish", []FileState{{Name: "watchtower.db", Main: dbfile.Plaintext, TempExists: true, Temp: dbfile.Encrypted, Restoring: true}, st("agentlog.db", dbfile.Absent, false, dbfile.Absent)}, false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Due(c.states, c.pending); got != c.want {
				t.Errorf("Due = %v, want %v", got, c.want)
			}
		})
	}
}

func TestReadRestore_UnreadableIsAnError(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, RestoreMarker), 0o700); err != nil {
		t.Fatal(err)
	}
	r, err := ReadRestore(dir)
	if err == nil || r != nil {
		t.Fatalf("ReadRestore on a directory = %+v, %v; want an error", r, err)
	}
	if errors.Is(err, os.ErrNotExist) {
		t.Errorf("an unreadable marker read as absent: %v", err)
	}
}
