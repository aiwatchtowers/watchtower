import Foundation
import XCTest
@testable import WatchtowerCore

/// `DatabaseRecoveryFile.inspect` on a read error (spec §8.1 Stage 3
/// additions, O16 m10): a file that exists but cannot be read is
/// `.unreadable`, as Go's `db key status` says, never `.corrupt` or `.absent`.
final class DatabaseRecoveryFileTests: XCTestCase {
    private var dir: URL?

    override func tearDownWithError() throws {
        if let dir {
            let file = dir.appendingPathComponent(DatabaseRecoveryFile.fileName)
            try? FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: file.path)
            try? FileManager.default.removeItem(at: dir)
        }
        dir = nil
        try super.tearDownWithError()
    }

    func testUnreadableIsNotCorrupt() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("recovery-file-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        self.dir = dir
        let file = dir.appendingPathComponent(DatabaseRecoveryFile.fileName)
        try Data("{}".utf8).write(to: file)
        XCTAssertEqual(DatabaseRecoveryFile.inspect(directory: dir, sidecarKeyID: nil), .corrupt, "readable but broken")

        try FileManager.default.setAttributes([.posixPermissions: 0], ofItemAtPath: file.path)
        try XCTSkipIf(FileManager.default.isReadableFile(atPath: file.path), "root reads a 0000-mode file")
        XCTAssertEqual(DatabaseRecoveryFile.inspect(directory: dir, sidecarKeyID: nil), .unreadable)
    }

    // MARK: - Save and choose

    private static let keyID = String(repeating: "ab", count: 16)

    private func makeDir() throws -> URL {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("recovery-file-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        self.dir = dir
        return dir
    }

    private func recoveryJSON(keyID: String = keyID, createdAt: String = "2026-12-14T10:00:00Z") -> Data {
        let zeros = { (count: Int) in Data(count: count).base64EncodedString() }
        return Data("""
        {"format":1,"key_id":"\(keyID)","kdf":"pbkdf2-sha256","iterations":600000,"salt":"\(zeros(32))",\
        "aead":"aes-256-gcm","nonce":"\(zeros(12))","ciphertext":"\(zeros(48))","created_at":"\(createdAt)"}
        """.utf8)
    }

    private func mode(_ url: URL) throws -> Int? {
        try FileManager.default.attributesOfItem(atPath: url.path)[.posixPermissions] as? Int
    }

    /// Any name goes in; the bytes land as `dbkey.recovery`, 0600, over the
    /// old file, with no temporary file left.
    func testInstallThenSaveKeepTheBytes() throws {
        let dir = try makeDir()
        let workspace = dir.appendingPathComponent("acme")
        try FileManager.default.createDirectory(at: workspace, withIntermediateDirectories: true)
        let source = dir.appendingPathComponent("dbkey 2.recovery.txt")
        try recoveryJSON().write(to: source)
        let installed = workspace.appendingPathComponent(DatabaseRecoveryFile.fileName)
        try Data("damaged".utf8).write(to: installed)

        try DatabaseRecoveryFile.install(from: source, into: workspace, sidecarKeyID: Self.keyID)
        XCTAssertEqual(try Data(contentsOf: installed), recoveryJSON())
        XCTAssertEqual(try mode(installed), 0o600)
        XCTAssertEqual(try FileManager.default.contentsOfDirectory(atPath: workspace.path), [DatabaseRecoveryFile.fileName])

        let saved = dir.appendingPathComponent("saved.recovery")
        try DatabaseRecoveryFile.save(from: workspace, sidecarKeyID: Self.keyID, to: saved)
        XCTAssertEqual(try Data(contentsOf: saved), recoveryJSON())
        XCTAssertEqual(try mode(saved), 0o600)
    }

    /// A usable file is never lost to a pick: it is set aside (also with no
    /// sidecar to compare), until an unlock succeeds. The same bytes again
    /// change nothing.
    func testInstallSetsAUsableFileAside() throws {
        let dir = try makeDir()
        let source = dir.appendingPathComponent("picked")
        let workspace = dir.appendingPathComponent("acme")
        try FileManager.default.createDirectory(at: workspace, withIntermediateDirectories: true)
        let installed = workspace.appendingPathComponent(DatabaseRecoveryFile.fileName)
        let current = recoveryJSON()
        let picks = [
            (Self.keyID as String?, recoveryJSON(createdAt: "2026-12-01T10:00:00Z")),
            (nil, recoveryJSON(keyID: String(repeating: "cd", count: 16)))
        ]
        for (sidecarKeyID, picked) in picks {
            try current.write(to: installed)
            try picked.write(to: source)
            try DatabaseRecoveryFile.install(from: source, into: workspace, sidecarKeyID: sidecarKeyID)
            try DatabaseRecoveryFile.install(from: source, into: workspace, sidecarKeyID: sidecarKeyID)
            XCTAssertEqual(try Data(contentsOf: installed), picked)
            let aside = try FileManager.default.contentsOfDirectory(atPath: workspace.path)
                .filter { $0 != DatabaseRecoveryFile.fileName }
            XCTAssertEqual(aside.count, 1)
            XCTAssertEqual(try Data(contentsOf: workspace.appendingPathComponent(XCTUnwrap(aside.first))), current)

            DatabaseRecoveryFile.discardReplaced(in: workspace)
            XCTAssertEqual(try FileManager.default.contentsOfDirectory(atPath: workspace.path), [DatabaseRecoveryFile.fileName])
        }
    }

    /// A refused file changes nothing in the workspace.
    func testInstallRefusesAWrongFile() throws {
        let dir = try makeDir()
        let source = dir.appendingPathComponent("picked")
        let installed = dir.appendingPathComponent(DatabaseRecoveryFile.fileName)
        try Data("old".utf8).write(to: installed)
        let cases: [(Data, DatabaseRecoveryFile.TransferError)] = [
            (Data("hello".utf8), .notARecoveryFile),
            (Data(count: 70_000), .notARecoveryFile),
            (recoveryJSON(keyID: String(repeating: "cd", count: 16)), .otherDatabase)
        ]
        for (data, expected) in cases {
            try data.write(to: source)
            XCTAssertThrowsError(try DatabaseRecoveryFile.install(from: source, into: dir, sidecarKeyID: Self.keyID)) {
                XCTAssertEqual($0 as? DatabaseRecoveryFile.TransferError, expected)
            }
            XCTAssertEqual(try Data(contentsOf: installed), Data("old".utf8))
        }
    }
}
