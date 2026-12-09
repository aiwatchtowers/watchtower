import Foundation

/// Builds CloudRecords from typed payloads so callers never assemble
/// zone/kind/recordName triples by hand.
public enum CloudRecordFactory {
    public static func record(for action: ActionRequestPayload, modifiedAt: Date) throws -> CloudRecord {
        try relayRecord(name: action.recordName, kind: .action, payload: action, modifiedAt: modifiedAt)
    }

    /// An ordered action (relay client Phase 1): `actionSeq` set in the payload, named `a-<DEVICE_ID>-<action_seq>`.
    public static func orderedRecord(
        for action: ActionRequestPayload, actionSeq: UInt64, deviceID: UUID, modifiedAt: Date
    ) throws -> CloudRecord {
        var ordered = action
        ordered.actionSeq = actionSeq
        return try relayRecord(
            name: ActionRequestPayload.orderedRecordName(deviceID: deviceID, actionSeq: actionSeq), kind: .action,
            payload: ordered, modifiedAt: modifiedAt)
    }

    /// A control record `c-<uuid>` (`ControlPayload`).
    public static func record(for control: ControlPayload, modifiedAt: Date) throws -> CloudRecord {
        try relayRecord(name: control.recordName, kind: .control, payload: control, modifiedAt: modifiedAt)
    }

    /// The phone's link record (spec §5.1), `device-<device_id>` in RelayZone.
    public static func record(for device: DevicePayload, modifiedAt: Date) throws -> CloudRecord {
        try relayRecord(name: device.recordName, kind: .device, payload: device, modifiedAt: modifiedAt)
    }

    /// The phone's hello (mobile E2E spec §2.3), `hello-<device_id>` in RelayZone. The payload is the plain
    /// RelayCoder JSON; sealing it to `hub_kx` is the caller's step.
    public static func record(for hello: DeviceHello, modifiedAt: Date) throws -> CloudRecord {
        try relayRecord(name: hello.recordName, kind: .hello, payload: hello, modifiedAt: modifiedAt)
    }

    /// The heartbeat lives in DataZone (mobile POC spec §4.1): the hub is
    /// that zone's only writer, so a RelayZone share participant cannot
    /// rewrite it. Record name `heartbeat`, kind `SliceKind.heartbeat`,
    /// RelayCoder JSON (snake_case, Unix-second dates, sorted keys).
    public static func record(for heartbeat: HeartbeatPayload, modifiedAt: Date) throws -> CloudRecord {
        CloudRecord(
            recordName: HeartbeatPayload.recordName,
            zone: .data,
            kind: SliceKind.heartbeat.rawValue,
            modifiedAt: modifiedAt,
            payload: try RelayCoder.makeEncoder().encode(heartbeat)
        )
    }

    /// The hub's answer to one phone (spec §4.13), `device_grant-<device_id>`
    /// in DataZone, RelayCoder JSON like the heartbeat.
    public static func record(for grant: DeviceGrant, modifiedAt: Date) throws -> CloudRecord {
        CloudRecord(
            recordName: grant.recordName,
            zone: .data,
            kind: SliceKind.deviceGrant.rawValue,
            modifiedAt: modifiedAt,
            payload: try RelayCoder.makeEncoder().encode(grant)
        )
    }

    /// `assetFileURL` carries the audio as a `CKAsset`: the phone passes its
    /// local `.m4a`; the desktop's status write-back passes nil, which
    /// REMOVES the asset from the record (frees the iCloud storage).
    public static func record(
        for upload: RecordingUploadPayload,
        modifiedAt: Date,
        assetFileURL: URL?
    ) throws -> CloudRecord {
        CloudRecord(
            recordName: upload.recordName,
            zone: .relay,
            kind: RelayRecordKind.recordingUpload.rawValue,
            modifiedAt: modifiedAt,
            payload: try RelayCoder.makeEncoder().encode(upload),
            assetFileURL: assetFileURL
        )
    }

    /// `assetFileURL` carries the file as a `CKAsset` on the phone's upload; the hub's write-back passes nil.
    public static func record(
        for upload: ChatAttachmentUploadPayload,
        modifiedAt: Date,
        assetFileURL: URL?
    ) throws -> CloudRecord {
        CloudRecord(
            recordName: upload.recordName,
            zone: .relay,
            kind: RelayRecordKind.chatAttachment.rawValue,
            modifiedAt: modifiedAt,
            payload: try RelayCoder.makeEncoder().encode(upload),
            assetFileURL: assetFileURL
        )
    }

    /// `assetFileURL` carries the image on the phone's upload; the hub's write-back passes nil.
    public static func record(
        for upload: WorkbenchUploadPayload,
        modifiedAt: Date,
        assetFileURL: URL?
    ) throws -> CloudRecord {
        CloudRecord(
            recordName: upload.recordName,
            zone: .relay,
            kind: RelayRecordKind.workbenchUpload.rawValue,
            modifiedAt: modifiedAt,
            payload: try RelayCoder.makeEncoder().encode(upload),
            assetFileURL: assetFileURL
        )
    }

    public static func record(for slice: SliceRecord) -> CloudRecord {
        CloudRecord(
            recordName: slice.recordName,
            zone: .data,
            kind: slice.kind.rawValue,
            modifiedAt: slice.modifiedAt,
            payload: slice.payload,
            notifyLevel: slice.notifyLevel
        )
    }

    private static func relayRecord<P: Encodable>(
        name: String,
        kind: RelayRecordKind,
        payload: P,
        modifiedAt: Date
    ) throws -> CloudRecord {
        CloudRecord(
            recordName: name,
            zone: .relay,
            kind: kind.rawValue,
            modifiedAt: modifiedAt,
            payload: try RelayCoder.makeEncoder().encode(payload)
        )
    }
}
