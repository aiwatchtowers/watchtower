import ChatWire
@testable import ChatUI
import XCTest

/// The draft's files, shared by the main chat's composer and the Mac's Watchman chat (#3001 M1).
@MainActor
final class ChatAttachmentTrayTests: XCTestCase {
    private var client: FakeChatClient!
    private var tray: ChatAttachmentTray!

    override func setUp() async throws {
        client = FakeChatClient()
        tray = ChatAttachmentTray(client: client, conversationID: 7)
    }

    func testAttachAddsAChipOfThatChat() async {
        client.respond { _ in .applied(.attachment(id: 31)) }
        await tray.attach(.path("/tmp/acme-plan.png"))
        XCTAssertEqual(client.ops, [.attach(conversationID: 7, source: .path("/tmp/acme-plan.png"))])
        XCTAssertEqual(tray.attachments.map(\.id), [31])
        XCTAssertEqual(tray.attachments.first?.name, "acme-plan.png")
        XCTAssertTrue(tray.importing.isEmpty)
        XCTAssertNil(tray.notice)
    }

    func testRefusedAttachNamesTheFile() async {
        client.respond { _ in .refused(code: "invalid", message: "This provider reads no PDFs.") }
        await tray.attach(.path("/tmp/acme-report.pdf"))
        XCTAssertTrue(tray.attachments.isEmpty)
        XCTAssertEqual(tray.notice?.hasPrefix("acme-report.pdf: "), true)
    }

    /// The engine (host) closed mid-call: no chip, and the line names the file, never the send.
    func testUnreachableHostNamesTheFile() async {
        client.respond { _ in throw FakeChatClient.Dropped() }
        await tray.attach(.path("/tmp/acme-report.pdf"))
        XCTAssertTrue(tray.attachments.isEmpty)
        XCTAssertTrue(tray.importing.isEmpty)
        XCTAssertEqual(tray.notice, "acme-report.pdf: " + ChatAttachmentTray.attachUnreachableLine)
    }

    func testRemoveDiscardsTheFile() async {
        client.respond { _ in .applied(.attachment(id: 31)) }
        await tray.attach(.path("/tmp/acme-plan.png"))
        await tray.removeAttachment(31)
        XCTAssertEqual(client.ops.last, .attachDiscard(conversationID: 7, attachmentID: 31))
        XCTAssertTrue(tray.attachments.isEmpty)
        XCTAssertTrue(tray.removing.isEmpty)
    }

    /// The turn took the files: the chips go without a discard (the owner message owns them now).
    func testTurnStartedClearsWithoutDiscard() async {
        client.respond { _ in .applied(.attachment(id: 31)) }
        await tray.attach(.path("/tmp/acme-plan.png"))
        client.respond { _ in .applied(.attachment(id: 32)) }
        await tray.attach(.path("/tmp/acme-notes.txt"))
        tray.turnStarted([31])
        XCTAssertEqual(tray.attachments.map(\.id), [32], "a file attached after the send stays")
        XCTAssertEqual(client.ops.count, 2, "no attach_discard")
    }

    func testFilesExpiredDropsTheTurnsChipsAndAsksAgain() async {
        client.respond { _ in .applied(.attachment(id: 31)) }
        client.respond { _ in .applied(.attachment(id: 32)) }
        client.respond { _ in .applied(.attachment(id: 33)) }
        await tray.attach(.path("/tmp/acme-plan.png"))
        await tray.attach(.path("/tmp/acme-notes.txt"))
        await tray.attach(.path("/tmp/acme-later.txt"))
        tray.filesExpired([31, 32])
        XCTAssertEqual(tray.attachments.map(\.id), [33], "a file attached while the send was on its way stays")
        XCTAssertEqual(tray.notice, ChatAttachmentTray.expiredLine)
        var discarded: Set<Int64> = []
        while discarded.count < 2, let op = await client.nextOp() {
            if case let .attachDiscard(conversationID: 7, attachmentID: id) = op { discarded.insert(id) }
        }
        XCTAssertEqual(discarded, [31, 32], "the turn's files are discarded best-effort")
    }

    /// Any started owner turn ends the line, one with no files too.
    func testTurnStartedWithoutFilesClearsTheLine() async {
        client.respond { _ in .applied(.attachment(id: 31)) }
        await tray.attach(.path("/tmp/acme-plan.png"))
        tray.filesExpired([31])
        XCTAssertEqual(tray.notice, ChatAttachmentTray.expiredLine)
        tray.turnStarted([])
        XCTAssertNil(tray.notice)
    }

    /// A paste becomes a temp file the engine copies, removed once attached.
    func testAttachPastedWritesATempFileAndRemovesIt() async throws {
        client.respond { _ in .applied(.attachment(id: 41)) }
        let taken = try await tray.attachPasted(Data("notes".utf8), name: "pasted.md")
        XCTAssertTrue(taken)
        XCTAssertEqual(tray.attachments.map(\.name), ["pasted.md"])
        guard case let .attach(conversationID: 7, source: .path(path))? = client.ops.first else {
            return XCTFail("attached by path: \(client.ops)")
        }
        XCTAssertEqual(URL(fileURLWithPath: path).lastPathComponent, "pasted.md")
        XCTAssertFalse(FileManager.default.fileExists(atPath: path), "the temp file is removed")
        XCTAssertFalse(FileManager.default.fileExists(atPath: URL(fileURLWithPath: path).deletingLastPathComponent().path))
    }

    func testAttachPastedRefusedReportsNotTaken() async throws {
        client.respond { _ in .refused(code: "invalid", message: "Too big.") }
        let taken = try await tray.attachPasted(Data("x".utf8), name: "")
        XCTAssertFalse(taken)
        XCTAssertEqual(tray.notice?.hasPrefix("pasted.txt: "), true, "an unnamed paste is pasted.txt")
    }

    /// A waiting message's file comes back to the draft while a paste uploads: the refused paste is still not taken.
    func testAFileTakenBackDuringARefusedPasteDoesNotCountAsThePaste() async throws {
        client.respond { _ in .applied(.attachment(id: 41)) }
        await tray.attach(.path("/tmp/acme-report.pdf"))
        tray.setAside([41])
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return .refused(code: "invalid", message: "Too big.")
        }
        let paste = Task { try await tray.attachPasted(Data("x".utf8), name: "") }
        while tray.importing.isEmpty { await Task.yield() }
        tray.takeBack([41], behind: [])
        await gate.release()
        let taken = try await paste.value
        XCTAssertFalse(taken)
        XCTAssertEqual(tray.attachments.map(\.id), [41])
    }

    func testSendWaitsForImportsAndGetsTheRefusal() async {
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            throw FakeChatClient.Dropped()
        }
        let attach = Task { await tray.attach(.path("/tmp/acme-report.pdf")) }
        while tray.importing.isEmpty { await Task.yield() }
        XCTAssertTrue(tray.isBusy)
        let wait = Task { await tray.waitForImports() }
        while !tray.isWaitingForAttachments { await Task.yield() }
        await gate.release()
        await attach.value
        let refusal = await wait.value
        XCTAssertEqual(refusal, "acme-report.pdf: " + ChatAttachmentTray.attachUnreachableLine)
        XCTAssertFalse(tray.isBusy)
    }
}
