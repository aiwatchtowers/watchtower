import CryptoKit
import XCTest
@testable import WatchtowerCore

/// `SaveProposalLink.fileState(atPath:)`: one open of the path, never
/// following a link, never blocking on a FIFO; a missing file is not an
/// unreadable one.
final class SaveProposalLinkFileStateTests: XCTestCase {
    private var dir: URL!

    override func setUpWithError() throws {
        try super.setUpWithError()
        dir = FileManager.default.temporaryDirectory.appendingPathComponent("fileState-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
    }

    override func tearDownWithError() throws {
        if let dir { try? FileManager.default.removeItem(at: dir) }
        try super.tearDownWithError()
    }

    private func path(_ name: String) -> String { dir.appendingPathComponent(name).path }

    func testARegularFileHashesItsBytes() throws {
        let bytes = Data("---\nname: Digest\n---\n".utf8)
        try bytes.write(to: URL(fileURLWithPath: path("digest.md")))
        let want = SHA256.hash(data: bytes).map { String(format: "%02x", $0) }.joined()
        XCTAssertEqual(SaveProposalLink.fileState(atPath: path("digest.md")), .regular(contentHash: want))
    }

    func testAMissingFileOrFolderIsAbsent() {
        XCTAssertEqual(SaveProposalLink.fileState(atPath: path("none.md")), .absent)
        XCTAssertEqual(SaveProposalLink.fileState(atPath: path("none/digest.md")), .absent)
    }

    func testALinkIsNotFollowed() throws {
        try Data("x".utf8).write(to: URL(fileURLWithPath: path("real.md")))
        try FileManager.default.createSymbolicLink(atPath: path("link.md"), withDestinationPath: path("real.md"))
        XCTAssertEqual(SaveProposalLink.fileState(atPath: path("link.md")), .notARegularFile)
    }

    func testAFolderOrAFIFOIsNotARegularFile() throws {
        try FileManager.default.createDirectory(atPath: path("folder.md"), withIntermediateDirectories: false)
        XCTAssertEqual(SaveProposalLink.fileState(atPath: path("folder.md")), .notARegularFile)
        XCTAssertEqual(mkfifo(path("fifo.md"), 0o600), 0)
        XCTAssertEqual(SaveProposalLink.fileState(atPath: path("fifo.md")), .notARegularFile, "and it did not block")
    }

    func testAnUnreadableFileIsNotAbsent() throws {
        try XCTSkipIf(geteuid() == 0, "root reads a mode-0 file")
        try Data("x".utf8).write(to: URL(fileURLWithPath: path("locked.md")))
        XCTAssertEqual(chmod(path("locked.md"), 0), 0)
        defer { chmod(path("locked.md"), 0o600) }
        guard case .unreadable = SaveProposalLink.fileState(atPath: path("locked.md")) else {
            return XCTFail("a file that cannot be opened is unreadable, never absent")
        }
    }
}
