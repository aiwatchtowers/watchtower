import Foundation

/// The one-time encryption's text, copied from spec §6.5 (canonical: where
/// another source differs, §6.5 wins): the splash, the notices, the done
/// notice and its plaintext backups.
package enum DatabaseEncryptionCopy {
    // MARK: - Splash

    /// "Encrypting your database — <size>, <m:ss>"; with no bytes to
    /// encrypt, "Encrypting your database — <m:ss>".
    package static func progressLine(
        bytes: Int64,
        elapsedSeconds: Int,
        size: (Int64) -> String = byteText
    ) -> String {
        let elapsed = DatabaseCompactionStep.elapsedText(seconds: elapsedSeconds)
        // A run that only finishes an earlier one (a leftover, a swap to
        // retire) has no file to encrypt: its check says 0 bytes, and the
        // line leaves the size out rather than say "Zero KB".
        guard bytes > 0 else { return "Encrypting your database — \(elapsed)" }
        return "Encrypting your database — \(size(bytes)), \(elapsed)"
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

    /// "Delete N plaintext backups (<size>)…", spec §6.5's wording for
    /// every count.
    package static func deleteCopiesButton(count: Int, bytes: Int64, size: (Int64) -> String = byteText) -> String {
        "Delete \(count) plaintext backups (\(size(bytes)))…"
    }

    package static func deleteConfirmTitle(count: Int) -> String {
        "Delete \(count) plaintext backups?"
    }

    package static let deleteConfirmMessage =
        "They hold your Watchtower data without encryption. They are deleted from this Mac for good."
    package static let deleteButton = "Delete"

    // MARK: - The key screen's way back (R9, R13)

    package static let restoreButton = "Restore Unencrypted Copy…"
    package static let restoreConfirmTitle = "Restore the unencrypted copy?"
    package static let restoreConfirmMessage = "Watchtower goes back to your database as it was before encryption. "
        + "The encrypted copy is kept as an unreadable file, and encryption is not tried again until the next update."
    package static let restoreConfirmButton = "Restore"
    package static let restoringLine = "Restoring…"

    // MARK: - A database command that did not run (ask #1303)

    /// On screen when the restore or the plaintext backups' delete gets no
    /// sentence from the CLI (it was not found, timed out, crashed, or
    /// exited without an answer line, or refused without a `message`), and
    /// whenever the plaintext backups' list fails (its `message`, a raw Go
    /// error that may carry a path, is logged only). The details (exit code,
    /// stderr, the error) go to the log only.
    package static let commandFailedLine =
        "Watchtower couldn't run the database command. The details are in the log."

    /// Sizes in the owner's locale, file style (1000-based, as Finder shows),
    /// as compaction's.
    package static func byteText(_ bytes: Int64) -> String {
        DatabaseCompactionStep.byteText(bytes)
    }
}
