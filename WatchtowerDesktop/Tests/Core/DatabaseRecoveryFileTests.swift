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
}
