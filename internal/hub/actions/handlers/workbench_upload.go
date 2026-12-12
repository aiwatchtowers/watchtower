package handlers

import (
	"context"
	"os"
	"path/filepath"
	"regexp"

	"watchtower/internal/chatstore"
	"watchtower/internal/hub/actions"
)

// wbUploadExt is the file extension of each image kind a workbench upload
// may be (the kind is read from the bytes, never from the declared mime).
var wbUploadExt = map[string]string{
	"image/png": "png", "image/jpeg": "jpg", "image/gif": "gif", "image/webp": "webp",
}

// wbUploadIDRE is a workbench upload id: lowercase only, so two ids never
// name one file on a case-insensitive volume (the phone sends its UUID
// lowercased).
var wbUploadIDRE = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// IntakeWorkbenchUpload stores one phone image for a workbench action as
// <UploadsDir>/<upload_id>.<ext> (0600, written to a temp file and renamed,
// so a crash leaves no half file under the final name): applied
// {upload_id}, or failed. Nothing here logs a name, a path or a key.
func (h *Handlers) IntakeWorkbenchUpload(ctx context.Context, in actions.WorkbenchUploadIntake) actions.Outcome {
	if !wbUploadIDRE.MatchString(in.UploadID) || in.WorkbenchID <= 0 {
		return failed(reasonInvalidParams, "This image has no usable id or workbench.")
	}
	ok, err := h.workbenchExists(ctx, in.WorkbenchID)
	if err != nil {
		return failed(reasonWriteFailed, chatFileWriteFailed)
	}
	if !ok {
		return failed(reasonNotFound, "This workbench is gone.")
	}
	if in.Descriptor == nil || in.Download == nil {
		return failed(reasonNotFound, chatFileMissingMessage)
	}
	d := *in.Descriptor
	defer clear(d.Key[:]) // the asset key never outlives the intake
	if in.Size > chatstore.ImageLimit || d.Header.TotalLength > uint64(chatstore.ImageLimit) {
		rej := chatstore.Rejection{Reason: chatstore.RejectTooLarge, FileName: in.Name, Limit: chatstore.ImageLimit}
		return failed(reasonInvalidParams, rej.Message())
	}
	dir := h.d.UploadsDir
	data, outcome := openSealedUpload(ctx, "hub: the phone uploads folder is unavailable", dir, in.UploadID, in.Download, d,
		chatstore.ImageLimit)
	if outcome != nil {
		return *outcome
	}
	defer clear(data)
	kind, rej := chatstore.ValidateAttachment(data, in.Name)
	if rej != nil {
		return failed(reasonInvalidParams, rej.Message())
	}
	ext, isImage := wbUploadExt[kind.Mime]
	if kind.Class != "image" || !isImage {
		return failed(reasonInvalidParams, "Only images (PNG, JPEG, GIF, WebP) can be attached here.")
	}
	if err := writeUpload(dir, in.UploadID+"."+ext, data); err != nil {
		return failed(reasonWriteFailed, chatFileWriteFailed)
	}
	return applied(map[string]any{"upload_id": in.UploadID})
}

// writeUpload writes data to dir/name through a temp file (.asset-*, swept
// at start by SweepRecordingTemps) renamed into place.
func writeUpload(dir, name string, data []byte) error {
	tmp, err := os.CreateTemp(dir, ".asset-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, name))
}
