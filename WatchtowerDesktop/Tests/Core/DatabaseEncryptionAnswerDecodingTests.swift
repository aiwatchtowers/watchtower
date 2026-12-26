import Foundation
@testable import WatchtowerCore
import XCTest

/// Every `--json` line `db encrypt` (`--check`, `--if-due`,
/// `--restore-plaintext`) and `db plaintext-copies` print, pinned by Go's
/// goldens under `cmd/testdata/`, decodes into its Swift type. The goldens
/// are enumerated from disk and told apart by their keys, never by file name
/// (`restore_finished_by_if_due.json` is a run's result line): a new golden
/// whose shape no decoder knows fails here.
final class DatabaseEncryptionAnswerDecodingTests: XCTestCase {
    private static let testdata = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()   // Tests/Core
        .deletingLastPathComponent()   // Tests
        .deletingLastPathComponent()   // WatchtowerDesktop
        .deletingLastPathComponent()   // repo root
        .appendingPathComponent("cmd/testdata")

    private enum EncryptShape: Equatable { case check, result, restore }

    // MARK: - db encrypt

    func testEveryEncryptGoldenDecodes() throws {
        var counts: [EncryptShape: Int] = [:]
        for name in try goldenNames("db_encrypt_answers") {
            let data = try golden("db_encrypt_answers", name)
            let shape = try XCTUnwrap(encryptShape(data), "\(name): no decoder knows this line's keys")
            counts[shape, default: 0] += 1
            switch shape {
            case .check:
                XCTAssertNoThrow(try JSONDecoder().decode(EncryptionCheck.self, from: data), name)
            case .result:
                XCTAssertNoThrow(try JSONDecoder().decode(EncryptionRunOutput.self, from: data), name)
            case .restore:
                let answer = try JSONDecoder().decode(RestoreAnswer.self, from: data)
                if !answer.restored {
                    XCTAssertNotEqual(answer.error, .unknown, "\(name): a code this build does not know")
                    XCTAssertFalse(answer.message?.isEmpty ?? true, "\(name): a refusal without its sentence")
                }
            }
        }
        XCTAssertGreaterThanOrEqual(counts[.check] ?? 0, 7)
        XCTAssertGreaterThanOrEqual(counts[.result] ?? 0, 20)
        XCTAssertGreaterThanOrEqual(counts[.restore] ?? 0, 11)
    }

    func testCheckGoldens() throws {
        XCTAssertEqual(try check("check_due.json"), EncryptionCheck(
            due: true, reason: "plaintext", files: ["watchtower.db", "agentlog.db"],
            dbBytes: 1_073_741_824, walBytes: 4_194_304, freeDiskBytes: 107_374_182_400,
            needsDiskBytes: 2_155_872_256, diskOk: true, skipped: "", failures: 0,
            swapped: false, restoreOffered: false
        ))
        let gaveUp = try check("check_gave_up.json")
        XCTAssertFalse(gaveUp.due)
        XCTAssertEqual(gaveUp.skipped, "gave_up")
        XCTAssertEqual(gaveUp.failures, 3)
        XCTAssertEqual(try check("check_no_keychain.json").skipped, "no_keychain")
        XCTAssertEqual(try check("check_restored.json").skipped, "restored")
        let offered = try check("check_swapped_restore_offered.json")
        XCTAssertTrue(offered.swapped)
        XCTAssertTrue(offered.restoreOffered)
        let unavailable = try check("check_swapped_key_unavailable.json")
        XCTAssertTrue(unavailable.swapped)
        XCTAssertFalse(unavailable.restoreOffered)
    }

    /// A failing `--check --json` prints a result line with `error`, not a
    /// check line.
    func testCheckFailedIsAResultLine() throws {
        let data = try golden("db_encrypt_answers", "check_failed.json")
        XCTAssertEqual(encryptShape(data), .result)
        XCTAssertThrowsError(try JSONDecoder().decode(EncryptionCheck.self, from: data))
        let output = try result("check_failed.json")
        XCTAssertFalse(output.encrypted)
        XCTAssertNotNil(output.error)
    }

    func testResultGoldens() throws {
        let encrypted = try result("encrypted_with_copies.json")
        XCTAssertTrue(encrypted.encrypted)
        XCTAssertEqual(encrypted.files, ["watchtower.db", "agentlog.db"])
        XCTAssertEqual(encrypted.keyID, "k-0123456789abcdef")
        XCTAssertEqual(encrypted.bytes, 1_077_936_128)
        XCTAssertEqual(encrypted.durationMs, 42_000)
        XCTAssertEqual(encrypted.plaintextCopies, [PlaintextCopy(name: "watchtower.db.bak-20260101", bytes: 600_064)])
        XCTAssertEqual(try result("encrypted.json").plaintextCopies, [], "absent copies decode as none")

        let interrupted = try result("interrupted_after_watchtower.json")
        XCTAssertEqual(interrupted.skipped, "interrupted")
        XCTAssertEqual(interrupted.files, ["watchtower.db"])
        XCTAssertEqual(interrupted.keyID, "k-0123456789abcdef")

        let gaveUp = try result("gave_up.json")
        XCTAssertTrue(gaveUp.gaveUp)
        XCTAssertEqual(gaveUp.failures, 3)
        XCTAssertNotNil(gaveUp.error)
        XCTAssertFalse(try result("failed.json").gaveUp, "an absent gave_up decodes as false")

        let capped = try result("skipped_gave_up.json")
        XCTAssertEqual(capped.skipped, "gave_up")
        XCTAssertFalse(capped.gaveUp)
        XCTAssertNil(capped.error)

        XCTAssertEqual(try result("restore_finished_by_if_due.json").skipped, "restored")
        XCTAssertEqual(try result("not_due.json").files, [])
    }

    func testRestoreGoldens() throws {
        let restored = try restore("restored.json")
        XCTAssertTrue(restored.restored)
        XCTAssertEqual(restored.files, ["watchtower.db"])
        XCTAssertEqual(restored.setAside.count, 2)
        XCTAssertNil(restored.error)

        let damaged = try restore("restore_copy_damaged.json")
        XCTAssertEqual(damaged.error, .copyDamaged)
        XCTAssertEqual(
            damaged.message,
            "The unencrypted copy is damaged and can't be restored. Send a report with Report a Problem… so we can look into it."
        )
        let afterSetAside = try restore("restore_key_works_after_set_aside.json")
        XCTAssertEqual(afterSetAside.error, .keyWorks)
        XCTAssertEqual(afterSetAside.files, ["agentlog.db"])
        XCTAssertEqual(afterSetAside.setAside, ["agentlog.db.unreadable-20261212T100000Z"])
        XCTAssertEqual(try restore("restore_orphan_temp.json").error, .orphanTemp)
    }

    func testUnknownRestoreCodeDecodesToUnknown() throws {
        let line = #"{"restored":false,"error":"brand_new_code","message":"Something new."}"#
        let answer = try JSONDecoder().decode(RestoreAnswer.self, from: Data(line.utf8))
        XCTAssertEqual(answer.error, .unknown)
        XCTAssertEqual(answer.message, "Something new.")
        XCTAssertEqual(
            try JSONDecoder().decode(RestoreAnswer.self, from: Data(#"{"restored":false,"error":"restore_unfinished"}"#.utf8)).error,
            .restoreUnfinished
        )
    }

    func testUnknownKeysAreIgnored() throws {
        let checkLine = #"{"due":false,"reason":"","files":[],"db_bytes":0,"wal_bytes":0,"free_disk_bytes":0,"#
            + #""needs_disk_bytes":0,"disk_ok":true,"skipped":"","failures":0,"swapped":false,"#
            + #""restore_offered":false,"brand_new":{"x":1}}"#
        XCTAssertFalse(try JSONDecoder().decode(EncryptionCheck.self, from: Data(checkLine.utf8)).due)
        let resultLine = #"{"encrypted":true,"files":["watchtower.db"],"key_id":"k","brand_new":[1],"#
            + #""plaintext_copies":[{"name":"a","bytes":1,"mtime":"x"}]}"#
        let output = try JSONDecoder().decode(EncryptionRunOutput.self, from: Data(resultLine.utf8))
        XCTAssertEqual(output.plaintextCopies, [PlaintextCopy(name: "a", bytes: 1)])
        let restoreLine = #"{"restored":true,"files":[],"set_aside":[],"brand_new":true}"#
        XCTAssertTrue(try JSONDecoder().decode(RestoreAnswer.self, from: Data(restoreLine.utf8)).restored)
        let listLine = #"{"copies":[],"brand_new":0}"#
        XCTAssertEqual(try JSONDecoder().decode(PlaintextCopiesList.self, from: Data(listLine.utf8)).copies, [])
    }

    // MARK: - db plaintext-copies

    func testEveryPlaintextCopiesGoldenDecodes() throws {
        var lists = 0
        var answers = 0
        for name in try goldenNames("plaintext_copies_answers") {
            let data = try golden("plaintext_copies_answers", name)
            let keys = try topLevelKeys(data)
            if keys.contains("copies") {
                XCTAssertNoThrow(try JSONDecoder().decode(PlaintextCopiesList.self, from: data), name)
                lists += 1
            } else if keys.contains("ok") {
                let answer = try JSONDecoder().decode(PlaintextCopiesDeleteAnswer.self, from: data)
                if !answer.ok {
                    XCTAssertNotEqual(answer.error, .unknown, "\(name): a code this build does not know")
                    XCTAssertFalse(answer.message?.isEmpty ?? true, name)
                }
                answers += 1
            } else {
                XCTFail("\(name): no decoder knows this line's keys")
            }
        }
        XCTAssertGreaterThanOrEqual(lists, 2)
        XCTAssertGreaterThanOrEqual(answers, 4)
    }

    func testPlaintextCopiesGoldens() throws {
        let list = try JSONDecoder().decode(PlaintextCopiesList.self, from: golden("plaintext_copies_answers", "list.json"))
        XCTAssertEqual(list.copies, [
            PlaintextCopy(name: "watchtower.db.bak-20260101", bytes: 600_064),
            PlaintextCopy(name: "watchtower.db.old", bytes: 4_096)
        ])
        let deleted = try JSONDecoder().decode(
            PlaintextCopiesDeleteAnswer.self, from: golden("plaintext_copies_answers", "deleted.json")
        )
        XCTAssertTrue(deleted.ok)
        XCTAssertEqual(deleted.deleted, ["watchtower.db.bak-20260101", "watchtower.db.old"])
        let notACopy = try JSONDecoder().decode(
            PlaintextCopiesDeleteAnswer.self, from: golden("plaintext_copies_answers", "not_a_copy.json")
        )
        XCTAssertEqual(notACopy.error, .notACopy)
        XCTAssertEqual(notACopy.deleted, [])
        let unknown = try JSONDecoder().decode(
            PlaintextCopiesDeleteAnswer.self, from: Data(#"{"ok":false,"error":"brand_new","message":"m"}"#.utf8)
        )
        XCTAssertEqual(unknown.error, .unknown)
    }

    // MARK: - Helpers

    private func goldenNames(_ directory: String) throws -> [String] {
        let names = try FileManager.default
            .contentsOfDirectory(atPath: Self.testdata.appendingPathComponent(directory).path)
            .filter { $0.hasSuffix(".json") }
            .sorted()
        XCTAssertFalse(names.isEmpty, "no goldens in \(directory)")
        return names
    }

    private func golden(_ directory: String, _ name: String) throws -> Data {
        try Data(contentsOf: Self.testdata.appendingPathComponent(directory).appendingPathComponent(name))
    }

    private func topLevelKeys(_ data: Data) throws -> Set<String> {
        let object = try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
        return Set(object.keys)
    }

    /// A check line has `due`, a restore line `restored`, a run's result line
    /// `encrypted` and neither of the others.
    private func encryptShape(_ data: Data) -> EncryptShape? {
        guard let keys = try? topLevelKeys(data) else { return nil }
        if keys.contains("due") { return .check }
        if keys.contains("restored") { return .restore }
        if keys.contains("encrypted") { return .result }
        return nil
    }

    private func check(_ name: String) throws -> EncryptionCheck {
        try JSONDecoder().decode(EncryptionCheck.self, from: golden("db_encrypt_answers", name))
    }

    private func result(_ name: String) throws -> EncryptionRunOutput {
        try JSONDecoder().decode(EncryptionRunOutput.self, from: golden("db_encrypt_answers", name))
    }

    private func restore(_ name: String) throws -> RestoreAnswer {
        try JSONDecoder().decode(RestoreAnswer.self, from: golden("db_encrypt_answers", name))
    }
}
