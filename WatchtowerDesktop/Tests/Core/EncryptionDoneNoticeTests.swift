import Foundation
@testable import WatchtowerCore
import XCTest

/// The done notice after the one-time encryption (db encryption spec §6.5,
/// O11 (a)): shown for the key the run recorded while the sidecar still
/// names it; the plaintext backups' line and button only with copies.
final class EncryptionDoneNoticeTests: XCTestCase {
    private let copies = [
        PlaintextCopy(name: "watchtower.db.bak-1", bytes: 600_000_000),
        PlaintextCopy(name: "watchtower.db.old", bytes: 300_000_000)
    ]

    private func sidecar(_ keyID: String) -> DatabaseKeySidecar {
        DatabaseKeySidecar(format: DatabaseKeySidecar.currentFormat, keyID: keyID, kind: .mac,
                           createdAt: "2026-12-01T00:00:00Z", restoredAt: nil)
    }

    func testShownForTheStoredKey() throws {
        let notice = try XCTUnwrap(EncryptionDoneNotice.make(
            pendingKeyID: "k1", sidecar: sidecar("k1"), copies: [], deleteError: nil
        ))
        XCTAssertEqual(notice.text, "Your database is now encrypted, and its key stays on this Mac. "
            + "Before you replace this Mac, prepare to move to the new one.")
        XCTAssertNil(notice.copiesLine)
        XCTAssertNil(notice.deleteButton)
        XCTAssertNil(notice.deleteError)
        XCTAssertEqual(EncryptionDoneNotice.prepareButton, "Prepare to move to a new Mac…")
    }

    func testHiddenForAnotherKeyOrNone() {
        XCTAssertNil(EncryptionDoneNotice.make(pendingKeyID: "k1", sidecar: sidecar("k2"), copies: copies, deleteError: nil))
        XCTAssertNil(EncryptionDoneNotice.make(pendingKeyID: "k1", sidecar: nil, copies: copies, deleteError: nil))
        XCTAssertNil(EncryptionDoneNotice.make(pendingKeyID: nil, sidecar: sidecar("k1"), copies: copies, deleteError: nil))
        XCTAssertNil(EncryptionDoneNotice.make(pendingKeyID: "", sidecar: sidecar(""), copies: [], deleteError: nil))
    }

    func testCopiesLineAndButtonOnlyWithCopies() throws {
        let notice = try XCTUnwrap(EncryptionDoneNotice.make(
            pendingKeyID: "k1", sidecar: sidecar("k1"), copies: copies, deleteError: nil
        ))
        XCTAssertEqual(notice.copiesLine, "Older unencrypted copies of your database are still in its folder: "
            + "watchtower.db.bak-1, watchtower.db.old.")
        let size = DatabaseEncryptionCopy.byteText(900_000_000)
        XCTAssertEqual(notice.deleteButton, "Delete 2 plaintext backups (\(size))…")
        XCTAssertNil(notice.deleteError)
    }

    /// Spec §6.5's wording for every count (Task 8 review ruling).
    func testOneCopyKeepsThePluralWording() throws {
        let notice = try XCTUnwrap(EncryptionDoneNotice.make(
            pendingKeyID: "k1", sidecar: sidecar("k1"), copies: [copies[0]], deleteError: nil
        ))
        XCTAssertEqual(notice.deleteButton, "Delete 1 plaintext backups (\(DatabaseEncryptionCopy.byteText(600_000_000)))…")
    }

    func testErrorLineUnderTheCopies() throws {
        let sentence = "watchtower.db.old is not a plaintext copy of the database any more; nothing was deleted."
        let notice = try XCTUnwrap(EncryptionDoneNotice.make(
            pendingKeyID: "k1", sidecar: sidecar("k1"), copies: copies, deleteError: sentence
        ))
        XCTAssertEqual(notice.deleteError, sentence)
        XCTAssertNotNil(notice.copiesLine, "a refusal keeps the line")
        // No copies left, no line to show the sentence under.
        let none = try XCTUnwrap(EncryptionDoneNotice.make(
            pendingKeyID: "k1", sidecar: sidecar("k1"), copies: [], deleteError: sentence
        ))
        XCTAssertNil(none.deleteError)
    }

    /// A list that did not run shows the fixed sentence in the copies
    /// line's place, with or without copies (ask #1303); a list that
    /// succeeded shows none.
    func testListFailedShowsTheFixedSentence() throws {
        let sentence = "Watchtower couldn't run the database command. The details are in the log."
        let empty = try XCTUnwrap(EncryptionDoneNotice.make(
            pendingKeyID: "k1", sidecar: sidecar("k1"), copies: [], deleteError: nil, listFailed: true
        ))
        XCTAssertEqual(empty.listError, sentence)
        XCTAssertNil(empty.copiesLine)
        XCTAssertNil(empty.deleteButton)
        let kept = try XCTUnwrap(EncryptionDoneNotice.make(
            pendingKeyID: "k1", sidecar: sidecar("k1"), copies: copies, deleteError: nil, listFailed: true
        ))
        XCTAssertEqual(kept.listError, sentence)
        XCTAssertNotNil(kept.copiesLine)
        let listed = try XCTUnwrap(EncryptionDoneNotice.make(
            pendingKeyID: "k1", sidecar: sidecar("k1"), copies: [], deleteError: nil
        ))
        XCTAssertNil(listed.listError)
    }

    /// The view's alert: Cancel is the default (one Enter never deletes),
    /// Delete is destructive; the title counts the copies.
    func testDeleteConfirmDefaultIsCancel() {
        let confirm = EncryptionDoneNotice.deleteConfirm(count: 2)
        XCTAssertEqual(confirm.title, "Delete 2 plaintext backups?")
        XCTAssertEqual(confirm.message,
                       "They hold your Watchtower data without encryption. They are deleted from this Mac for good.")
        XCTAssertEqual(confirm.confirmTitle, "Delete")
        XCTAssertEqual(confirm.cancelTitle, "Cancel")
        XCTAssertEqual(confirm.defaultButton, .cancel)
        XCTAssertEqual(confirm.destructiveButton, .delete)
    }
}
