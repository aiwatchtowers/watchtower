import Foundation

/// The files of an embedded chat's draft (#3001 M1): the app gives an engine whose surface takes files
/// (`ChatSurfaceSpec.attachments`) the main chat's tray (`ChatAttachmentTray`, ChatUI, which Core cannot import).
@MainActor
package protocol EmbeddedAttachmentTray: AnyObject {
    /// The ids of the files the next owner turn carries (`--attachment`).
    var sendableIDs: [Int64] { get }
    /// A file is attaching or being removed: the owner's send waits.
    var isBusy: Bool { get }
    /// An owner turn's `ai query` reported `started`: these files (maybe none) belong to the owner message now, and
    /// the tray's last line goes.
    func turnStarted(_ sent: [Int64])
    /// The turn was refused with `attachment_missing`: the files it carried go (a file attached meanwhile stays) and
    /// the tray asks to attach them again.
    func filesExpired(_ sent: [Int64])
}
