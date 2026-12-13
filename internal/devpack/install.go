package devpack

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// State is what happened (or would happen) to one skill file.
type State string

const (
	StateInstalled State = "installed" // written fresh
	StateUpdated   State = "updated"   // replaced a previously shipped version
	StateUnchanged State = "unchanged" // already byte-identical to what we ship
	StateDrifted   State = "drifted"   // user-edited: left alone (DEV-04)
	StateMissing   State = "missing"   // not present (status only)
	StateForeign   State = "foreign"   // present without our marker: never touched
	StateRemoved   State = "removed"   // deleted by Remove
)

// SkillStatus is one skill's outcome, always with the path so the CLI can
// report exactly which file it touched.
type SkillStatus struct {
	Name  string
	State State
	Path  string
}

// Install writes the pack into skillsDir, one directory per skill. A file we
// did not ship — or one a user has edited since we shipped it — is left
// untouched and reported (DEV-04). Every shipped version's digest is recorded
// in a sidecar so a later run can tell "user edited it" from "we changed it".
//
// On a per-skill failure the statuses gathered for every skill processed so
// far are still returned alongside the error, so a caller (e.g. the CLI) can
// report what actually happened rather than losing that information because
// one later skill failed.
//
// ov holds the owner's overlay lines per skill (nil = none): each skill is
// written rendered with its lines (Render), and its sidecar records the
// rendered digest, so the overlay is never read as drift.
func Install(skillsDir string, ov Overlays) ([]SkillStatus, error) {
	skills := Skills()
	out := make([]SkillStatus, 0, len(skills))
	for _, s := range skills {
		if err := adoptPlainCopy(skillsDir, s); err != nil {
			return out, err
		}
		status, err := installSkill(skillsDir, ov.overlaid(s))
		if err != nil {
			return out, err
		}
		out = append(out, status)
	}
	return out, nil
}

// InstallMissing is Install when the overlays could not be read: a skill
// with no copy is installed plain, an existing copy is only reported
// (StatusSkill), so it never loses the owner's overlay lines over a database
// error.
func InstallMissing(skillsDir string) ([]SkillStatus, error) {
	skills := Skills()
	out := make([]SkillStatus, 0, len(skills))
	for _, s := range skills {
		st, err := StatusSkill(skillsDir, s)
		if err == nil && st.State == StateMissing {
			st, err = installSkill(skillsDir, s)
		}
		if err != nil {
			return out, err
		}
		out = append(out, KeptState(st))
	}
	return out, nil
}

// installSkill applies Install's decision for exactly one skill and returns
// its resulting status. Kept separate from Install's loop so the crash-window
// self-heal below can be exercised directly against a synthetic Skill in
// tests, without needing the embedded pack to have multiple real versions.
func installSkill(skillsDir string, s Skill) (SkillStatus, error) {
	dir := filepath.Join(skillsDir, s.Name)
	file := filepath.Join(dir, "SKILL.md")

	state, err := planFor(file, s)
	if err != nil {
		return SkillStatus{}, err
	}
	switch state {
	case StateInstalled, StateUpdated:
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return SkillStatus{}, fmt.Errorf("creating %s: %w", dir, err)
		}
		if err := writeFileNoFollow(file, []byte(s.Content)); err != nil {
			return SkillStatus{}, err
		}
		if err := writeShippedDigest(dir, s.SHA256); err != nil {
			return SkillStatus{}, err
		}
	case StateUnchanged:
		// The file on disk is already byte-identical to what we ship, so
		// recording its digest here is always safe. This repairs the sidecar
		// whenever it is missing or stale — most notably after a previous
		// Install wrote SKILL.md but crashed before writing the sidecar.
		// Left unrepaired, the NEXT pack upgrade would find no matching
		// sidecar and mislabel this untouched file as user-drifted forever;
		// this closes that window on the very next ordinary Install call,
		// well before another upgrade can land.
		if err := writeShippedDigest(dir, s.SHA256); err != nil {
			return SkillStatus{}, err
		}
	default:
		// Drifted/Foreign: someone else's content, left untouched (DEV-04).
		// Missing/Removed never reach planFor's return here — they belong to
		// Status/Remove's own bookkeeping. Either way, nothing to write.
	}
	return SkillStatus{Name: s.Name, State: state, Path: file}, nil
}

// planFor decides what Install would do to one file, without writing.
func planFor(file string, s Skill) (State, error) {
	existing, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		return StateInstalled, nil
	}
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", file, err)
	}
	content := string(existing)
	if !HasMarker(content) {
		// Someone else's file living under a name we also use.
		//
		// This check decides the REPORTED label, not the safety verdict: a
		// foreign file's bytes can never equal a digest we ever shipped or
		// recorded, because every version we ship carries the marker, so a
		// byte-for-byte match would carry it too. The digest comparison
		// below would already reach the same "leave it alone" outcome
		// (Drifted, not Unchanged/Updated) on its own. Kept anyway because
		// it gives the CLI a truthful label — Foreign vs. Drifted mean
		// different things to a user reading a report — and because it is
		// the cheaper check to fail on.
		return StateForeign, nil
	}
	sum := sha256.Sum256(existing)
	current := hex.EncodeToString(sum[:])
	if current == s.SHA256 {
		return StateUnchanged, nil
	}
	// The file differs from what we ship. If it still matches the digest we
	// recorded when we last wrote it, the difference is ours (a new pack
	// version) and we may update. Otherwise the user edited it.
	shipped, err := readShippedDigest(filepath.Dir(file))
	if err != nil {
		return "", err
	}
	if shipped != "" && shipped == current {
		return StateUpdated, nil
	}
	return StateDrifted, nil
}

// Status reports what Install(skillsDir, ov) would do, writing nothing.
func Status(skillsDir string, ov Overlays) ([]SkillStatus, error) {
	skills := Skills()
	out := make([]SkillStatus, 0, len(skills))
	for _, s := range skills {
		st, err := StatusSkill(skillsDir, ov.overlaid(s))
		if err != nil {
			return out, err
		}
		out = append(out, st)
	}
	return out, nil
}

// StatusSkill is Status's decision for exactly one skill; the project
// install reports its own skill through it too.
func StatusSkill(skillsDir string, s Skill) (SkillStatus, error) {
	file := filepath.Join(skillsDir, s.Name, "SKILL.md")
	if _, err := os.Stat(file); os.IsNotExist(err) {
		return SkillStatus{Name: s.Name, State: StateMissing, Path: file}, nil
	}
	state, err := planFor(file, s)
	if err != nil {
		return SkillStatus{}, err
	}
	if state == StateInstalled {
		state = StateMissing
	}
	return SkillStatus{Name: s.Name, State: state, Path: file}, nil
}

// Remove deletes only the skills we shipped and still own: the file must
// carry our marker. A user-edited copy is kept (it is theirs now) and
// reported as drifted; anything without the marker is left as foreign.
//
// It deletes exactly the two files we ourselves ever write — SKILL.md and
// its shipped-digest sidecar — by name, never the directory as a whole.
// Claude skill directories conventionally hold companion resources
// (scripts/, references/, a user's own notes); those must survive even when
// SKILL.md next to them is ours to remove. The directory itself is dropped
// only as a best-effort tidy-up once it is empty.
func Remove(skillsDir string) ([]SkillStatus, error) {
	skills := Skills()
	out := make([]SkillStatus, 0, len(skills))
	for _, s := range skills {
		st, err := RemoveSkill(skillsDir, s)
		if err != nil {
			return out, err
		}
		out = append(out, st)
	}
	return out, nil
}

// RemoveSkill is Remove's decision for exactly one skill: only a marked,
// un-edited copy is deleted, by name, with its sidecar.
func RemoveSkill(skillsDir string, s Skill) (SkillStatus, error) {
	dir := filepath.Join(skillsDir, s.Name)
	file := filepath.Join(dir, "SKILL.md")

	existing, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		return SkillStatus{Name: s.Name, State: StateMissing, Path: file}, nil
	}
	if err != nil {
		return SkillStatus{}, fmt.Errorf("reading %s: %w", file, err)
	}
	if !HasMarker(string(existing)) {
		return SkillStatus{Name: s.Name, State: StateForeign, Path: file}, nil
	}
	state, err := planFor(file, s)
	if err != nil {
		return SkillStatus{}, err
	}
	if state == StateDrifted {
		return SkillStatus{Name: s.Name, State: StateDrifted, Path: file}, nil
	}

	if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
		return SkillStatus{}, fmt.Errorf("removing %s: %w", file, err)
	}
	if err := os.Remove(filepath.Join(dir, ShippedDigestFile)); err != nil && !os.IsNotExist(err) {
		return SkillStatus{}, fmt.Errorf("removing sidecar in %s: %w", dir, err)
	}
	// Best-effort: only an empty directory is dropped. Any companion
	// file left inside — ours or the user's — keeps the directory alive.
	if entries, err := os.ReadDir(dir); err == nil && len(entries) == 0 {
		_ = os.Remove(dir)
	}
	return SkillStatus{Name: s.Name, State: StateRemoved, Path: file}, nil
}

// ShippedDigestFile is the sidecar beside a skill file. It records the
// digest of what WE last wrote, which is how a pack upgrade is told apart
// from a user edit, and is deleted alongside the skill, by name, in Remove.
const ShippedDigestFile = ".watchtower-shipped"

func writeShippedDigest(dir, digest string) error {
	return writeFileNoFollow(filepath.Join(dir, ShippedDigestFile), []byte(digest+"\n"))
}

// ErrSymlinkInPlace means a file the installer writes (a SKILL.md, its
// sidecar) is a symlink, which it never writes through. Its text is matched
// by the Desktop (WorkbenchesViewModel.createInstallNote, which then drops
// its "use Repair" advice — Repair would refuse the same way); keep the two
// in step (TestInstallErrorTextsTheDesktopMatches).
var ErrSymlinkInPlace = errors.New("is a symlink; not writing through it")

// writeFileNoFollow writes p (mode 0o644 when created) but refuses a symlink
// in its place: a skill folder can come from a cloned repository, and a
// SKILL.md or sidecar linked elsewhere — dangling links included, which read
// as absent — would otherwise land our write outside the skills dir. The link
// is left untouched (DEV-04).
func writeFileNoFollow(p string, data []byte) error {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0o644)
	if errors.Is(err, syscall.ELOOP) {
		return fmt.Errorf("%s %w (remove the link and run the install again)", p, ErrSymlinkInPlace)
	}
	if err != nil {
		return fmt.Errorf("writing %s: %w", p, err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("writing %s: %w", p, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("closing %s: %w", p, err)
	}
	return nil
}

func readShippedDigest(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, ShippedDigestFile))
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading shipped digest: %w", err)
	}
	return string(trimNewline(b)), nil
}

func trimNewline(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return b
}
