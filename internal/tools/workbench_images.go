package tools

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/workbenchfiles"
)

// maxImagesPerCall caps the image paths one target item or update names;
// db.MaxTargetImages caps what a target carries in all.
const maxImagesPerCall = 10

// validateImagePaths refuses, before any row is written, more than
// maxImagesPerCall paths or a path that is not a small PNG/JPEG/GIF/WebP
// file (workbenchfiles.Check, read-only). Ingest checks the file again when it
// copies it in.
func validateImagePaths(field string, paths []string) error {
	if len(paths) > maxImagesPerCall {
		return &ValidationError{Msg: fmt.Sprintf("%s holds at most %d paths", field, maxImagesPerCall)}
	}
	for _, p := range paths {
		if err := workbenchfiles.Check(strings.TrimSpace(p)); err != nil {
			return &ValidationError{Msg: err.Error()}
		}
	}
	return nil
}

// ingestedImages is what one call copied into the workbench's directory, by
// the argument path it came from.
type ingestedImages struct {
	store  workbenchfiles.Store
	byPath map[string]workbenchfiles.Image
}

// ingestImages copies every path into workbench workbenchID's directory before
// any row is written, so a refused file fails the whole call with nothing
// on the board. A copy already there (same content) is reused.
func ingestImages(d *db.DB, store workbenchfiles.Store, workbenchID int64, paths []string) (*ingestedImages, error) {
	in := &ingestedImages{store: store, byPath: map[string]workbenchfiles.Image{}}
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if _, ok := in.byPath[p]; ok {
			continue
		}
		img, err := store.Ingest(workbenchID, p)
		if err != nil {
			var rej *workbenchfiles.RejectError
			if errors.As(err, &rej) {
				err = &ValidationError{Msg: rej.Error()}
			}
			return nil, in.undo(d, workbenchID, err)
		}
		in.byPath[p] = img
	}
	return in, nil
}

// attach writes the rows attaching paths (already ingested) to target
// targetID inside tx.
func (in *ingestedImages) attach(tx *sql.Tx, workbenchID, targetID int64, paths []string) error {
	for _, p := range paths {
		img := in.byPath[strings.TrimSpace(p)]
		_, err := db.AddWorkbenchTargetImageTx(tx, db.WorkbenchTargetImage{
			WorkbenchID: workbenchID, TargetID: targetID, FileName: img.FileName,
			MIME: img.MIME, Size: img.Size, SHA256: img.SHA256, Path: img.Path,
		})
		if errors.Is(err, db.ErrTooManyImages) {
			return &ValidationError{Msg: err.Error(), Err: err}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// IngestTargetImages is ingestImages for the hub's board_target_create (images
// sent from the phone): call it before the write transaction, Attach inside
// it, and Undo when it failed.
func IngestTargetImages(d *db.DB, store workbenchfiles.Store, workbenchID int64, paths []string) (*ingestedImages, error) {
	return ingestImages(d, store, workbenchID, paths)
}

// Attach is attach: see IngestTargetImages.
func (in *ingestedImages) Attach(tx *sql.Tx, workbenchID, targetID int64, paths []string) error {
	return in.attach(tx, workbenchID, targetID, paths)
}

// Undo is undo: see IngestTargetImages.
func (in *ingestedImages) Undo(d *db.DB, workbenchID int64, writeErr error) error {
	return in.undo(d, workbenchID, writeErr)
}

// undo removes, after the write failed with writeErr, the copies this call
// created that no row names — never a copy it merely reused, which another
// session may be attaching right now. It returns the error to report:
// writeErr, its message extended (and its kind kept) when the cleanup failed
// too, so a leftover copy is never silent.
func (in *ingestedImages) undo(d *db.DB, workbenchID int64, writeErr error) error {
	var created []string
	for _, img := range in.byPath {
		if img.Created {
			created = append(created, img.Path)
		}
	}
	cerr := discardUnreferenced(d, in.store, workbenchID, created)
	if cerr == nil {
		return writeErr
	}
	note := "; also, copied image files could not all be removed: " + cerr.Error()
	var verr *ValidationError
	if errors.As(writeErr, &verr) {
		return &ValidationError{Msg: verr.Msg + note, Err: verr.Err}
	}
	return fmt.Errorf("%w%s", writeErr, note)
}

// discardUnreferenced removes those of paths that no row of the workbench
// names — the copies of detached images, or of a failed write.
func discardUnreferenced(d *db.DB, store workbenchfiles.Store, workbenchID int64, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	keep, err := d.WorkbenchImagePaths(workbenchID)
	if err != nil {
		return err
	}
	return store.Discard(paths, keep)
}
