import Foundation

/// Canonical CloudRecord.kind strings for RelayZone records.
/// rawValues are wire format — never rename existing cases.
public enum RelayRecordKind: String, CaseIterable {
    case action
    /// Wire compatibility only: the heartbeat moved to DataZone (mobile POC
    /// spec §4.1), so no current writer emits a relay-zone heartbeat.
    case heartbeat
    case recordingUpload = "recording_upload"
    /// A chat attachment the phone uploads to the hub (`chatupload-<upload_id>`, iPhone chat spec §4.5).
    case chatAttachment = "chat_attachment"
    /// An image the phone attaches to a workbench action (`wbupload-<upload_id>`, phone image paste spec §3).
    case workbenchUpload = "workbench_upload"
    /// The phone's link record (`device-<device_id>`, spec §5.1). Only the
    /// phone writes it; the Mac answers through the `device_grant` slice.
    case device
    /// The phone's link record sealed to `hub_kx` (`hello-<device_id>`, mobile E2E spec §2.3).
    case hello
    /// A control record `c-<uuid>` (`ControlPayload`): the order's resend/skip and transport messages. Accepted
    /// only in the phone role; the Desktop hub drops it as an unknown kind.
    case control
}

/// Cross-platform CloudKit constants.
public enum WatchtowerCloud {
    /// Single source of truth for the CloudKit container. Packaging must
    /// provision exactly this identifier in the app's entitlements.
    public static let containerID = "iCloud.com.aiwatchtowers.watchtower"
}
