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
    /// A waiting message took these files: they leave the draft (`sendableIDs`) but stay attached.
    func setAside(_ ids: [Int64])
    /// Files set aside come back to the draft in this order, behind `sent` (the files of a turn that has not started)
    /// and ahead of the draft's own.
    func takeBack(_ ids: [Int64], behind sent: [Int64])
    /// The owner dropped the waiting message that holds these files: they are deleted.
    func discardAside(_ ids: [Int64])
}

/// A tray that only lists files has nothing to set aside.
extension EmbeddedAttachmentTray {
    package func setAside(_ ids: [Int64]) {}
    package func takeBack(_ ids: [Int64], behind sent: [Int64]) {}
    package func discardAside(_ ids: [Int64]) {}
}
