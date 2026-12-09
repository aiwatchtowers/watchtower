package actions

import (
	"context"
	"encoding/json"
	"maps"

	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/wire"
)

// Workbench uploads, phone to hub (phone image paste spec §3): an image the
// phone attaches to a workbench action (workchat input, session start, new
// target) travels first as its own record, like chat_attachment. Its plain
// name is wbupload-<upload_id>; its payload {upload_id, workbench_id, name,
// mime, size, device_id, hub_id?, status "pending"} with the image as the
// record's sealed asset. The intake stores the file under the workspace's
// phone_uploads dir and the processor rewrites the record: status applied,
// or failed with reason and error_message. The outcome is ledgered under the
// plain name with the uploading device, so the same upload is stored once
// and an action naming it is checked against that device
// (handlers.ResolveUploads). A stored upload refreshes no slice.

// KindWorkbenchUpload is the upload record's kind.
const KindWorkbenchUpload = "workbench_upload"

// WorkbenchUploadPrefix starts the upload record's plain name.
const WorkbenchUploadPrefix = "wbupload-"

// WorkbenchUploadIntake is one decoded, authenticated workbench upload: the
// phone, its upload id, the workbench, the file's name, the mime and size the
// phone declared, the asset's descriptor (nil = none) and Download, which
// writes the sealed asset to a path (nil = no asset attached). The processor
// has checked the device and the hub before.
type WorkbenchUploadIntake struct {
	Device      secure.ID
	UploadID    string
	WorkbenchID int64
	Name, Mime  string
	Size        int64
	Descriptor  *secure.AssetDescriptor
	Download    func(ctx context.Context, dst string) error
}

// WorkbenchUploadIntaker stores one upload (handlers.Handlers.
// IntakeWorkbenchUpload): applied with result {upload_id}, or failed. The
// processor adds device_id to an applied result before it is ledgered.
type WorkbenchUploadIntaker func(ctx context.Context, in WorkbenchUploadIntake) Outcome

// SetWorkbenchUploads installs the workbench upload intake and the slice
// kinds a stored upload refreshes. Without one an upload stays pending.
func (d *Dispatcher) SetWorkbenchUploads(fn WorkbenchUploadIntaker, nudges []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.wbUploads, d.wbNudges = fn, append([]string(nil), nudges...)
}

func (d *Dispatcher) workbenchUploadIntake() (WorkbenchUploadIntaker, []string) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.wbUploads, d.wbNudges
}

// UploadDevice is the device a stored workbench upload outcome (the ledger's
// echo of wbupload-<id>) names; false when the upload was not applied.
func UploadDevice(stored []byte) (string, bool) {
	out, ok := decodeStored(stored)
	if !ok || out.Status != wire.StatusApplied {
		return "", false
	}
	var dev string
	if raw, ok := out.Result["device_id"].(json.RawMessage); !ok || json.Unmarshal(raw, &dev) != nil {
		return "", false
	}
	return dev, dev != ""
}

// workbenchUpload handles one phone workbench_upload record read from b's
// mailbox.
func (p *Processor) workbenchUpload(ctx context.Context, b mailbox, r record, o secure.Opened, attachment string, ps *pass) error {
	intake, nudges := p.cfg.Dispatcher.workbenchUploadIntake()
	if intake == nil {
		return nil // a hub that cannot take files: the upload stays pending
	}
	return p.sealedUpload(ctx, b, r, o, attachment, ps, uploadRoute{
		kind: KindWorkbenchUpload, prefix: WorkbenchUploadPrefix, what: "workbench upload", nudges: nudges,
		run: func(ctx context.Context, f uploadFile, payload map[string]json.RawMessage) Outcome {
			out := intake(ctx, WorkbenchUploadIntake{
				Device: f.device, UploadID: f.id, WorkbenchID: intField(payload, "workbench_id"),
				Name: f.name, Mime: f.mime, Size: f.size, Descriptor: f.descriptor, Download: f.download,
			})
			if out.Status == wire.StatusApplied {
				// The ledger keeps who uploaded it: an action naming the
				// upload must come from the same phone.
				res := make(map[string]any, len(out.Result)+1)
				maps.Copy(res, out.Result)
				res["device_id"] = f.device.String()
				out.Result = res
			}
			return out
		},
	})
}
