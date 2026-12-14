package handlers

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/state"
)

// Phone uploads (phone image paste spec §3): IntakeWorkbenchUpload stores
// each image as <dir>/<upload_id>.<ext>; the workbench actions that name
// upload ids read the paths through ResolveUploads. Nothing moves or
// consumes a file: it stays until SweepPhoneUploads drops it after
// PhoneUploadsKeptFor.

// MaxUploadsPerAction is how many images one action may name.
const MaxUploadsPerAction = 4

// PhoneUploadsKeptFor is how long a stored phone upload is kept. The
// ledger row that names its device lives longer (state.LedgerRetention).
const PhoneUploadsKeptFor = 7 * 24 * time.Hour

// ErrUploadPending is returned when an upload the action names is not stored yet (its record
// has not been read, or is being stored); the action is answered with the
// retryable reason upload_pending.
var ErrUploadPending = errors.New("upload not stored yet")

// ErrUploadUnknown is returned when an upload the action names is unusable:
// a bad id, more ids than MaxUploadsPerAction, a failed upload, another
// phone's upload, or a file already swept.
var ErrUploadUnknown = errors.New("unknown upload")

// UploadLedger is the ledger ResolveUploads reads (state.Store.Phase).
type UploadLedger interface {
	Phase(record string) (phase, outcome string, echo []byte, err error)
}

// ResolveUploads maps the upload ids an action from device names to the
// stored files' paths, in order. An upload counts only when it was applied
// for the same device and its file is still there.
func ResolveUploads(ledger UploadLedger, dir string, device secure.ID, ids []string) ([]string, error) {
	if len(ids) > MaxUploadsPerAction {
		return nil, fmt.Errorf("%w: more than %d images", ErrUploadUnknown, MaxUploadsPerAction)
	}
	paths := make([]string, 0, len(ids))
	for _, id := range ids {
		if !wbUploadIDRE.MatchString(id) {
			return nil, ErrUploadUnknown
		}
		phase, _, echo, err := ledger.Phase(actions.WorkbenchUploadPrefix + id)
		if err != nil {
			return nil, err
		}
		if phase != state.PhaseDone {
			return nil, ErrUploadPending
		}
		if dev, ok := actions.UploadDevice(echo); !ok || dev != device.String() {
			return nil, ErrUploadUnknown
		}
		path, err := uploadFile(dir, id)
		if err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, nil
}

// uploadRefusal is the answer to an action whose uploads ResolveUploads
// refused with err: upload_pending (the phone sends the action again) or
// invalid_params.
func uploadRefusal(err error) actions.Outcome {
	switch {
	case errors.Is(err, ErrUploadPending):
		return failed(reasonUploadPending, "An image has not reached your Mac yet. Send it again.")
	case errors.Is(err, ErrUploadUnknown):
		return failed(reasonInvalidParams, "An image is no longer on your Mac. Attach it again.")
	}
	return failed(reasonWriteFailed, "Your Mac could not read the attached images.")
}

// uploadFile is the stored file of upload id in dir: ErrUploadUnknown when
// there is none, any other error when dir cannot be read.
func uploadFile(dir, id string) (string, error) {
	for _, ext := range wbUploadExt {
		p := filepath.Join(dir, id+"."+ext)
		st, err := os.Lstat(p)
		switch {
		case os.IsNotExist(err):
			continue
		case err != nil:
			return "", fmt.Errorf("reading an upload: %w", err)
		case st.Mode().IsRegular():
			return p, nil
		}
	}
	return "", ErrUploadUnknown
}

// SweepPhoneUploads removes the files in dir last changed before cutoff (a
// missing dir is nothing to sweep). It returns how many went.
func SweepPhoneUploads(dir string, cutoff time.Time) (int, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n := 0
	var firstErr error
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() || !info.ModTime().Before(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			if firstErr == nil && !os.IsNotExist(err) {
				firstErr = err
			}
			continue
		}
		n++
	}
	return n, firstErr
}
