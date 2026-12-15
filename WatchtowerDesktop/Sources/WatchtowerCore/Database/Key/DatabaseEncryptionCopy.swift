import Foundation

/// The one-time encryption's text, copied from spec §6.5 (canonical: where
/// another source differs, §6.5 wins): the splash, the notices, the done
/// notice and its plaintext backups.
package enum DatabaseEncryptionCopy {
    // MARK: - Splash

    /// "Encrypting your database — <size>, <m:ss>".
    package static func progressLine(
        bytes: Int64,
        elapsedSeconds: Int,
        size: (Int64) -> String = byteText
    ) -> String {
        "Encrypting your database — \(size(bytes)), \(DatabaseCompactionStep.elapsedText(seconds: elapsedSeconds))"
    }

    package static let subtitle = "This happens once, after this update."

    // MARK: - Notices

    package static func diskNotice(needs: Int64, available: Int64, size: (Int64) -> String = byteText) -> String {
        "Watchtower could not encrypt its database: it needs \(size(needs)) free, \(size(available)) available."
    }

    package static let inUseNotice = "Some Claude Code sessions started before this update keep the database open; "
        + "restart them to finish encryption."
    package static let failedNotice = "Watchtower could not encrypt its database. It will try again at the next launch."
    package static let gaveUpNotice = "Watchtower could not encrypt its database after 3 attempts. "
        + "It will try again after the next update."
    package static let unsupportedNotice =
        "Watchtower could not encrypt its database: the disk it is on can't swap files safely."

    // MARK: - Done notice

    package static let doneText = "Your database is now encrypted, and its key stays on this Mac. "
        + "Before you replace this Mac, prepare to move to the new one."
    package static let prepareButton = DatabaseKeyCopy.prepareButton

    package static func copiesLine(names: [String]) -> String {
        "Older unencrypted copies of your database are still in its folder: \(names.joined(separator: ", "))."
    }

    /// "Delete N plaintext backups (<size>)…"; one backup reads singular.
    package static func deleteCopiesButton(count: Int, bytes: Int64, size: (Int64) -> String = byteText) -> String {
        "Delete \(backups(count)) (\(size(bytes)))…"
    }

    package static func deleteConfirmTitle(count: Int) -> String {
        "Delete \(backups(count))?"
    }

    package static let deleteConfirmMessage =
        "They hold your Watchtower data without encryption. They are deleted from this Mac for good."
    package static let deleteButton = "Delete"

    private static func backups(_ count: Int) -> String {
        count == 1 ? "1 plaintext backup" : "\(count) plaintext backups"
    }

    /// Sizes in the owner's locale, file style (1000-based, as Finder shows),
    /// as compaction's.
    package static func byteText(_ bytes: Int64) -> String {
        DatabaseCompactionStep.byteText(bytes)
    }
}
