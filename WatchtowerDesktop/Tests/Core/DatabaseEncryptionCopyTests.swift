import Foundation
@testable import WatchtowerCore
import XCTest

/// Stage 3's text equals spec §6.5's (canonical); sizes go through
/// `ByteCountFormatter` `.file`, as compaction's.
final class DatabaseEncryptionCopyTests: XCTestCase {
    private func enUS(_ bytes: Int64) -> String {
        bytes.formatted(.byteCount(style: .file).locale(Locale(identifier: "en_US")))
    }

    func testSplash() {
        XCTAssertEqual(
            DatabaseEncryptionCopy.progressLine(bytes: 1_400_000_000, elapsedSeconds: 4, size: enUS),
            "Encrypting your database — 1.4 GB, 0:04"
        )
        XCTAssertEqual(
            DatabaseEncryptionCopy.progressLine(bytes: 1_400_000_000, elapsedSeconds: 75, size: enUS),
            "Encrypting your database — 1.4 GB, 1:15"
        )
        XCTAssertEqual(DatabaseEncryptionCopy.subtitle, "This happens once, after this update.")
    }

    /// A run that only finishes an earlier one (a leftover or a swapped
    /// check says `db_bytes` 0) never shows "Zero KB": the size is left out.
    func testSplashWithNoBytesLeavesTheSizeOut() {
        XCTAssertEqual(DatabaseEncryptionCopy.progressLine(bytes: 0, elapsedSeconds: 4), "Encrypting your database — 0:04")
    }

    func testRestoreText() {
        XCTAssertEqual(DatabaseEncryptionCopy.restoreButton, "Restore Unencrypted Copy…")
        XCTAssertEqual(DatabaseEncryptionCopy.restoringLine, "Restoring…")
        XCTAssertEqual(
            DatabaseEncryptionCopy.commandFailedLine,
            "Watchtower couldn't run the database command. The details are in the log."
        )
    }

    func testNotices() {
        XCTAssertEqual(
            DatabaseEncryptionCopy.diskNotice(needs: 2_800_000_000, available: 1_100_000_000, size: enUS),
            "Watchtower could not encrypt its database: it needs 2.8 GB free, 1.1 GB available."
        )
        XCTAssertEqual(
            DatabaseEncryptionCopy.inUseNotice,
            "Some Claude Code sessions started before this update keep the database open; restart them to finish encryption."
        )
        XCTAssertEqual(
            DatabaseEncryptionCopy.failedNotice,
            "Watchtower could not encrypt its database. It will try again at the next launch."
        )
        XCTAssertEqual(
            DatabaseEncryptionCopy.gaveUpNotice,
            "Watchtower could not encrypt its database after 3 attempts. It will try again after the next update."
        )
        XCTAssertEqual(
            DatabaseEncryptionCopy.unsupportedNotice,
            "Watchtower could not encrypt its database: the disk it is on can't swap files safely."
        )
    }

    func testDefaultSizesUseFileStyle() {
        let needs = ByteCountFormatter.string(fromByteCount: 2_800_000_000, countStyle: .file)
        let available = ByteCountFormatter.string(fromByteCount: 1_100_000_000, countStyle: .file)
        XCTAssertEqual(
            DatabaseEncryptionCopy.diskNotice(needs: 2_800_000_000, available: 1_100_000_000),
            "Watchtower could not encrypt its database: it needs \(needs) free, \(available) available."
        )
        XCTAssertEqual(DatabaseEncryptionCopy.byteText(900_000_000), ByteCountFormatter.string(
            fromByteCount: 900_000_000, countStyle: .file
        ))
    }

    func testDoneNotice() {
        XCTAssertEqual(
            DatabaseEncryptionCopy.doneText,
            "Your database is now encrypted, and its key stays on this Mac. "
                + "Before you replace this Mac, prepare to move to the new one."
        )
        XCTAssertEqual(DatabaseEncryptionCopy.prepareButton, DatabaseKeyCopy.prepareButton)
        XCTAssertEqual(DatabaseEncryptionCopy.prepareButton, "Prepare to move to a new Mac…")
        XCTAssertEqual(
            DatabaseEncryptionCopy.copiesLine(names: ["watchtower.db.bak-1", "watchtower.db.old"]),
            "Older unencrypted copies of your database are still in its folder: watchtower.db.bak-1, watchtower.db.old."
        )
    }

    func testDeleteCopies() {
        XCTAssertEqual(
            DatabaseEncryptionCopy.deleteCopiesButton(count: 2, bytes: 900_000_000, size: enUS),
            "Delete 2 plaintext backups (900 MB)…"
        )
        XCTAssertEqual(
            // Megabytes: the decimal byte-count style spells kilobytes
            // "kB", not the "KB" this case once expected.
            DatabaseEncryptionCopy.deleteCopiesButton(count: 1, bytes: 4_000_000, size: enUS),
            "Delete 1 plaintext backups (4 MB)…"
        )
        XCTAssertEqual(DatabaseEncryptionCopy.deleteConfirmTitle(count: 2), "Delete 2 plaintext backups?")
        XCTAssertEqual(DatabaseEncryptionCopy.deleteConfirmTitle(count: 1), "Delete 1 plaintext backups?", "spec §6.5's wording for every count")
        XCTAssertEqual(
            DatabaseEncryptionCopy.deleteConfirmMessage,
            "They hold your Watchtower data without encryption. They are deleted from this Mac for good."
        )
        XCTAssertEqual(DatabaseEncryptionCopy.deleteButton, "Delete")
    }
}
