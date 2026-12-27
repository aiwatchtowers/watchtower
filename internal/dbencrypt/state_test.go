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
		// unless a plaintext temp beside it holds the only copy of the data
		// (actOrphan: Inspect fails with ErrOrphanTemp).
		kindNone: {kindNone: ActionNone, kindZero: ActionNone, kindPlaintext: actOrphan, kindEncrypted: ActionNone, kindRetired: ActionNone},
		kindZero: {kindNone: ActionNone, kindZero: ActionNone, kindPlaintext: actOrphan, kindEncrypted: ActionNone, kindRetired: ActionNone},
		// Plaintext main: crashed before the swap when a temp exists (a
		// zero-byte one included), unless the temp is plaintext too: no run
		// leaves that, and either file may hold the data (F40).
		kindPlaintext: {kindNone: ActionEncrypt, kindZero: ActionCleanThenEncrypt, kindPlaintext: ActionRefuse, kindEncrypted: ActionCleanThenEncrypt, kindRetired: ActionCleanThenEncrypt},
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
					if want[mainKind][tempKind] == actOrphan {
						if !errors.Is(err, ErrOrphanTemp) || states != nil {
							t.Fatalf("Inspect = %v, %v; want nil, ErrOrphanTemp", states, err)
						}
						for _, n := range []string{name, name + SuffixEncrypting} {
							if !strings.Contains(err.Error(), n) {
								t.Errorf("error %q does not name %s", err, n)
							}
						}
						return
					}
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

// actOrphan marks a table cell where Inspect must fail with ErrOrphanTemp.
// A var, not a const: it is no member of the Action enum.
var actOrphan = Action(-1)

func TestInspect_OrphanTempNeverRetired(t *testing.T) {
	// A plaintext temp beside no database is the only copy of the data. If
	// Inspect let it through, a later open would create a fresh encrypted
	// main, and the next Inspect would read that pair as ActionRetire and
	// delete the data. Inspect fails instead, under any marker, and gives
	// the caller no state to act on.
	for _, marker := range []string{"", `{"state":"restoring","version":"1.2.3","stamp":"20261215-101500"}`, `{"state":"restored","version":"1.2.3","stamp":"20261215-101500"}`} {
		for _, name := range Files {
			dir := t.TempDir()
			layFile(t, filepath.Join(dir, name+SuffixEncrypting), kindPlaintext)
			if marker != "" {
				writeMarker(t, dir, marker)
			}
			states, err := Inspect(dir)
			if !errors.Is(err, ErrOrphanTemp) {
				t.Fatalf("%s, marker %q: err = %v, want ErrOrphanTemp", name, marker, err)
			}
			for _, s := range states {
				if s.Action() == ActionRetire {
					t.Errorf("%s: a retire follows an orphan temp", s.Name)
				}
			}
			if states != nil {
				t.Errorf("%s: Inspect returned states beside ErrOrphanTemp: %+v", name, states)
			}
			// The temp is untouched.
			if st, err := dbfile.Classify(filepath.Join(dir, name+SuffixEncrypting)); err != nil || st != dbfile.Plaintext {
				t.Errorf("%s: temp = %s, %v after Inspect", name, st, err)
			}
		}
	}

	// Beside the orphan of one file, the other file's state cannot
	// slip through either: the whole Inspect fails.
	dir := t.TempDir()
	layFile(t, filepath.Join(dir, "watchtower.db"), kindEncrypted)
	layFile(t, filepath.Join(dir, "agentlog.db"+SuffixEncrypting), kindPlaintext)
	if _, err := Inspect(dir); !errors.Is(err, ErrOrphanTemp) {
		t.Fatalf("err = %v, want ErrOrphanTemp", err)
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

	t.Run("every present database under a restoring marker finishes the restore", func(t *testing.T) {
		// The restore's resume (Task 4b) decides the step from the files;
		// Action never hands it a retire, a clean-up or an encrypt.
		cases := []struct {
			main, temp fileKind
			want       Action
		}{
			{kindEncrypted, kindPlaintext, ActionFinishRestore}, // swap-back not done yet
			{kindEncrypted, kindEncrypted, ActionFinishRestore},
			{kindEncrypted, kindZero, ActionFinishRestore},
			{kindEncrypted, kindRetired, ActionFinishRestore},
			{kindEncrypted, kindNone, ActionFinishRestore},
			{kindPlaintext, kindEncrypted, ActionFinishRestore}, // swapped back, not set aside yet
			{kindPlaintext, kindNone, ActionFinishRestore},      // set aside already: finish the marker
			{kindPlaintext, kindPlaintext, ActionFinishRestore},
			{kindPlaintext, kindZero, ActionFinishRestore},
			{kindPlaintext, kindRetired, ActionFinishRestore},
			// No database: nothing to restore for this file.
			{kindNone, kindNone, ActionNone},
			{kindNone, kindEncrypted, ActionNone},
			{kindNone, kindZero, ActionNone},
			{kindZero, kindEncrypted, ActionNone},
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
