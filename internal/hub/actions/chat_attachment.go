package actions

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"

	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/wire"
)

// Chat attachments, phone to hub (iPhone chat spec §4.5): the upload record
// is no action, like recording_upload. Its plain name is
// chatupload-<upload_id>; its payload the descriptor {upload_id,
// conversation_id, name, mime, size, device_id, hub_id?, status "pending"}
// with the file as the record's sealed asset. The Dispatcher's chat
// attachment intake opens and stores the file, and the processor rewrites
// the same record with the outcome: status applied with attachment_id, or
// failed with reason and error_message (no asset). An outcome is ledgered
// under the plain name, so the same upload read again after it was stored
// gets the same echo and is never stored twice (a failed one, written again
// by the phone's Retry, is tried again). Nothing is held: a hub that cannot take the
// file answers failed, and the phone keeps the file and offers Retry.

// KindChatAttachment is the upload record's kind.
const KindChatAttachment = "chat_attachment"

// ChatUploadPrefix starts the upload record's plain name.
const ChatUploadPrefix = "chatupload-"

// ChatAttachmentIntake is one decoded, authenticated chat_attachment upload:
// the phone, its upload id, the conversation, the file's name, the mime and
// size the phone declared, the hub it addressed (nil = unchecked), the
// asset's descriptor (nil = the record carried none) and Download, which
// writes the sealed asset to a path (nil = no asset attached).
type ChatAttachmentIntake struct {
	Device         secure.ID
	UploadID       string
	ConversationID int64
	Name, Mime     string
	Size           int64
	TargetHub      *secure.ID
	ThisHub        secure.ID
	Descriptor     *secure.AssetDescriptor
	Download       func(ctx context.Context, dst string) error
}

// ChatAttachmentIntaker stores one upload (handlers.Handlers.
// IntakeChatAttachment): applied with result attachment_id, or failed.
type ChatAttachmentIntaker func(ctx context.Context, in ChatAttachmentIntake) Outcome

// SetChatAttachments installs the chat attachment intake and the slice kinds
// a stored upload refreshes. Without one an upload stays pending.
func (d *Dispatcher) SetChatAttachments(fn ChatAttachmentIntaker, nudges []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.chatFiles, d.chatNudges = fn, append([]string(nil), nudges...)
}

func (d *Dispatcher) chatAttachmentIntake() (ChatAttachmentIntaker, []string) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.chatFiles, d.chatNudges
}

// chatAttachment handles one phone chat_attachment record read from b's
// mailbox.
func (p *Processor) chatAttachment(ctx context.Context, b mailbox, r record, o secure.Opened, attachment string, ps *pass) error {
	intake, nudges := p.cfg.Dispatcher.chatAttachmentIntake()
	if intake == nil {
		return nil // a hub that cannot take files: the upload stays pending
	}
	return p.sealedUpload(ctx, b, r, o, attachment, ps, uploadRoute{
		kind: KindChatAttachment, prefix: ChatUploadPrefix, what: "chat attachment", resultKey: "attachment_id", nudges: nudges,
		run: func(ctx context.Context, f uploadFile, payload map[string]json.RawMessage) Outcome {
			return intake(ctx, ChatAttachmentIntake{
				Device: f.device, UploadID: f.id, ConversationID: intField(payload, "conversation_id"),
				Name: f.name, Mime: f.mime, Size: f.size, TargetHub: f.target, ThisHub: f.hub,
				Descriptor: f.descriptor, Download: f.download,
			})
		},
	})
}

// uploadRoute is one sealed-upload record kind (chat_attachment,
// workbench_upload): its kind and plain-name prefix, the log's word for it,
// the applied result key copied into the echo ("" = none), the slices a
// stored upload refreshes, and run, which hands the file to the kind's
// intake.
type uploadRoute struct {
	kind, prefix, what, resultKey string
	nudges                        []string
	run                           func(ctx context.Context, f uploadFile, payload map[string]json.RawMessage) Outcome
}

// uploadFile is what every sealed upload carries: the phone, the upload id,
// the declared name, mime and size, the hub it addressed (nil = unchecked),
// this hub, the asset's descriptor (nil = none) and its download (nil = no
// asset attached).
type uploadFile struct {
	device         secure.ID
	id, name, mime string
	size           int64
	target         *secure.ID
	hub            secure.ID
	descriptor     *secure.AssetDescriptor
	download       func(ctx context.Context, dst string) error
}

// sealedUpload handles one phone upload record of route u read from b's
// mailbox: the same checks for every kind (the record names its sender and
// itself, the device is linked and not relinked, the payload's device and
// hub, the relay's delivery), the intake once per upload (ledgered under
// the plain name: an upload stored before gets its stored answer again),
// and the echo.
func (p *Processor) sealedUpload(ctx context.Context, b mailbox, r record, o secure.Opened, attachment string, ps *pass, u uploadRoute) error {
	var payload map[string]json.RawMessage
	if !decodes(o.Frame.Payload, &payload) {
		log.Printf("hub: undecodable %s of device %s dropped", u.what, b.id)
		return nil
	}
	id := strField(payload, "upload_id")
	if !uploadIDOK(id) || o.Sender != b.id || o.Frame.ID != u.prefix+id {
		log.Printf("hub: %s of device %s names another record: dropped", u.what, b.id)
		return nil
	}
	if strField(payload, "status") != wire.StatusPending {
		return nil
	}
	plain := u.prefix + id
	dev, linked, err := p.cfg.Store.Device(b.id.String())
	if err != nil || !linked {
		return err
	}
	if dev.LinkNonce != b.link {
		return errRelinked
	}
	_, _, stored, err := p.cfg.Store.Phase(plain)
	if err != nil {
		return err
	}
	hub := p.cfg.Keys.HubID()
	var target *secure.ID
	if raw := strField(payload, "hub_id"); raw != "" {
		if t, perr := secure.ParseID(raw); perr == nil {
			target = &t
		} else {
			target = &secure.ID{}
		}
	}
	var out Outcome
	if prev, ok := decodeStored(stored); ok && prev.Status == wire.StatusApplied {
		out = prev // the same upload again: the same answer, nothing stored twice
	} else {
		switch {
		case !sameDevice(payload, b.id):
			out = failed(reasonDeviceNotLinked, notLinkedMessage)
		case target != nil && *target != hub:
			out = failed(reasonWrongHub, wrongHubMessage)
		case p.uploadNotDelivered(b, r.at):
			out = failed(reasonNotDelivered, notDeliveredUploadMessage)
		default:
			f := uploadFile{device: b.id, id: id, target: target, hub: hub,
				name: strField(payload, "name"), mime: strField(payload, "mime"), size: intField(payload, "size")}
			if d := o.Frame.Asset; d != nil {
				c := *d
				f.descriptor = &c
				defer clear(c.Key[:])
			}
			if attachment != "" {
				zone := b.zone
				f.download = func(ctx context.Context, dst string) error {
					return p.cfg.Transport.Download(ctx, zone, attachment, dst)
				}
			}
			out = u.run(ctx, f, payload)
		}
	}
	out = normalize(out)
	return p.echoSealedUpload(ctx, b, r, o, payload, plain, out, ps, u)
}

// echoSealedUpload rewrites the upload record with out (no asset) and ledgers it,
// in one transaction with the record's mark.
func (p *Processor) echoSealedUpload(ctx context.Context, b mailbox, r record, o secure.Opened,
	in map[string]json.RawMessage, plain string, out Outcome, ps *pass, u uploadRoute,
) error {
	payload := make(map[string]json.RawMessage, len(in)+3)
	for k, v := range in {
		if k != "error_message" && k != "reason" && (u.resultKey == "" || k != u.resultKey) {
			payload[k] = v
		}
	}
	payload["status"], _ = json.Marshal(out.Status)
	if out.Status == wire.StatusFailed {
		if out.Reason != "" {
			payload["reason"], _ = json.Marshal(out.Reason)
		}
		if out.Message != "" {
			payload["error_message"], _ = json.Marshal(out.Message)
		}
	}
	if v, ok := out.Result[u.resultKey]; ok && u.resultKey != "" && out.Status == wire.StatusApplied {
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		payload[u.resultKey] = raw
	}
	body, err := wire.Marshal(payload)
	if err != nil {
		return err
	}
	rec, err := p.cfg.Sealer.ToPhone(b.zone, b.id, r.name, u.kind, plain, body)
	if err != nil {
		return err
	}
	q := queued{rec: rec, kind: queueEcho, expect: r.expect}
	echo, err := encodeStored(out)
	if err != nil {
		return err
	}
	now := p.cfg.Clock()
	if err := p.decide(ctx, b, func(tx *sql.Tx) error {
		if err := state.MarkDone(tx, plain, ledgerOutcome(out), echo, nil, now); err != nil {
			return err
		}
		if err := mark(tx, b, r.name, o); err != nil {
			return err
		}
		return state.Enqueue(tx, q.control(b.queue))
	}); err != nil {
		return err
	}
	ps.budget--
	ps.report.Applied++
	ps.report.Echoed++
	if out.Status == wire.StatusApplied {
		ps.nudges = append(ps.nudges, u.nudges...)
	}
	return nil
}

// intField is m[k] as an integer (0 when missing or not one).
func intField(m map[string]json.RawMessage, k string) int64 {
	var v int64
	if raw, ok := m[k]; ok && json.Unmarshal(raw, &v) == nil {
		return v
	}
	return 0
}

// uploadIDOK keeps an upload id usable in a record name: the phone's UUID.
func uploadIDOK(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}
