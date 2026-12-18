import Foundation

/// The done notice after the one-time encryption (db encryption spec §6.5,
/// O11 (a)): shown while the key a run recorded is the one the sidecar
/// names, kept across launches until Prepare to move… or ✕. With plaintext
/// copies beside the database (spec §9) it gains their line and the delete
/// button; a refused or failed delete keeps the line with the CLI's
/// sentence under it. A list that failed (`listFailed`, with or without a
/// CLI `message`) shows `DatabaseEncryptionCopy.commandFailedLine` under the
/// notice text, below the copies line when copies remain (ask #1303).
package struct EncryptionDoneNotice: Equatable {
    package let text: String
    package let copiesLine: String?
    package let deleteButton: String?
    package let deleteError: String?
    /// The failed list's sentence, under the notice text (below the copies
    /// line when copies remain).
    package let listError: String?

    package static let prepareButton = DatabaseEncryptionCopy.prepareButton

    /// Nil unless `pendingKeyID` is stored and the sidecar still names it:
    /// a key replaced since (Start fresh, a recovery unlock) ends the notice.
    package static func make(
        pendingKeyID: String?,
        sidecar: DatabaseKeySidecar?,
        copies: [PlaintextCopy],
        deleteError: String?,
        listFailed: Bool = false
    ) -> Self? {
        guard let pendingKeyID, !pendingKeyID.isEmpty, sidecar?.keyID == pendingKeyID else { return nil }
        let listError = listFailed ? DatabaseEncryptionCopy.commandFailedLine : nil
        guard !copies.isEmpty else {
            return Self(
                text: DatabaseEncryptionCopy.doneText, copiesLine: nil, deleteButton: nil, deleteError: nil,
                listError: listError
            )
        }
        return Self(
            text: DatabaseEncryptionCopy.doneText,
            copiesLine: DatabaseEncryptionCopy.copiesLine(names: copies.map(\.name)),
            deleteButton: DatabaseEncryptionCopy.deleteCopiesButton(
                count: copies.count, bytes: copies.reduce(0) { $0 + $1.bytes }
            ),
            deleteError: deleteError,
            listError: listError
        )
    }

    /// The delete's confirm (spec §6.5): Delete is destructive, Cancel the
    /// default, so one Enter never deletes.
    package struct DeleteConfirm: Equatable, Sendable {
        package enum Button: Equatable, Sendable { case delete, cancel }

        package let title: String
        package let message = DatabaseEncryptionCopy.deleteConfirmMessage
        package let confirmTitle = DatabaseEncryptionCopy.deleteButton
        package let cancelTitle = DatabaseKeyCopy.cancelButton
        package let defaultButton = Button.cancel
        package let destructiveButton = Button.delete
    }

    package static func deleteConfirm(count: Int) -> DeleteConfirm {
        DeleteConfirm(title: DatabaseEncryptionCopy.deleteConfirmTitle(count: count))
    }
}
