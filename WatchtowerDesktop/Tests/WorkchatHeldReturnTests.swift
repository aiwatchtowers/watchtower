import XCTest
import GRDB
import WatchtowerTestSupport
import WatchtowerCore
@testable import WatchtowerDesktop

/// How a Workchat line whose Return the session host holds ends (PROJ-12,
/// #3033): what stays in the bubble, and what comes back into the field.
@MainActor
final class WorkchatHeldReturnTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var folder: URL!
    private var processes: [FakeTerminalSession] = []
    private var center: TerminalCenter!
    private var delivery: SessionLineDelivery!
    private var status: SessionAgentStatus?
    private var sessionID: Int64 = 0
    private var model: WorkchatModel!

    override func setUp() async throws {
        (pool, path) = try TestDatabase.createPool()
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt held \(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        processes = []
        center = TerminalCenter(
            makeProcess: { [weak self] in
                let process = FakeTerminalSession()
                self?.processes.append(process)
                return process
            },
            signaller: ProcessGroupSignaller(signal: { _, _ in }, isAlive: { _ in false }, sleep: { _ in })
        )
        center.shell = { "/bin/zsh" }
        center.copyToClipboard = { _ in }
        center.transcriptExists = { _ in true }
        center.toolCallOpen = { _ in true }
        delivery = SessionLineDelivery(terminalCenter: center)
        delivery.refreshStates = { true }
        delivery.hasHookState = { _ in true }
        let acme = folder.path
        let session = try await pool.write { db -> TerminalSession in
            let project = try TestDatabase.insertWorkbench(db, folder: acme)
            return try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: .claude, title: "Ship it", folderPath: acme,
                agentSessionID: UUID().uuidString.lowercased()
            ))
        }
        sessionID = session.id
        center.start(session, fresh: true)
        status = SessionAgentStatus(
            sessionID: session.id, workbenchID: try XCTUnwrap(session.projectID), workbenchName: "acme", title: "Ship it",
            state: .init(kind: .stopped, live: true), at: SessionAgentStatus.formatStamp(Date())
        )
        let statusOf: SessionControl.Status = { [weak self] _ in self?.status }
        let kind: @MainActor () -> TerminalSession.Kind? = { .claude }
        let control = SessionControl(dbPool: pool, terminalCenter: center, lineDelivery: delivery,
                                     status: statusOf)
        model = WorkchatModel(sessionID: session.id, control: control, lineDelivery: delivery,
                              attachmentStore: WorkchatAttachmentStore(root: folder.appendingPathComponent("att")),
                              kind: kind)
    }

    override func tearDown() async throws {
        try? FileManager.default.removeItem(at: folder)
        TestDatabase.cleanup(path: path)
    }

    /// A line with a file and a pasted text, its Return held by the host.
    private func holdLine() async throws -> String {
        let attached = await model.attach(data: Data("pdf".utf8), name: "spec.pdf")
        XCTAssertTrue(attached)
        let pasted = await model.paste(.text("one\ntwo\nthree"))
        let typed = "Read \(try XCTUnwrap(pasted))"
        model.draft = typed
        await model.send()
        XCTAssertEqual(model.outgoing.map(\.state), [.returnHeld])
        XCTAssertEqual(model.draft, "")
        XCTAssertTrue(model.attachments.isEmpty)
        return typed
    }

    /// The run ends with the pane connected: the line did not go, so all of
    /// it is back — the file and the paste behind its token too.
    func testAHeldLineThatNeverWentComesBackWhole() async throws {
        let typed = try await holdLine()
        processes[0].onExit?(0)

        XCTAssertEqual(model.outgoing.map(\.state), [.notSent])
        XCTAssertEqual(model.draft, typed)
        XCTAssertEqual(model.attachments.map(\.name), ["spec.pdf"])
        guard case let .text(text)? = model.pastes.values.first else { return XCTFail("the token has no payload") }
        XCTAssertEqual(text, "one\ntwo\nthree")
    }

    /// Given up to the owner, the line sits in the prompt for good.
    func testAGivenUpLineIsTyped() async throws {
        _ = try await holdLine()
        processes[0].host.giveUpHeldReturn()
        XCTAssertEqual(model.outgoing.map(\.state), [.typed])
        XCTAssertEqual(model.draft, "")
    }

    /// PROJ-12 (#3033): the owner pressed Return himself while the call was open, which may have answered its prompt:
    /// the bubble is neither sent (its file and paste would be dropped) nor offered as unsent.
    func testProj12_ALineTheOwnerReturnedHimselfIsUnconfirmed() async throws {
        let typed = try await holdLine()
        let held = try XCTUnwrap(center.heldReturns[sessionID])
        center.ownerInput(sessionID, [0x0D])
        processes[0].host.giveUpHeldReturn()

        XCTAssertEqual(model.outgoing.map(\.state), [.unconfirmed])
        XCTAssertEqual(model.draft, "")
        XCTAssertTrue(model.attachments.isEmpty)
        // Nothing of it is dropped: once known not to have gone, all of it comes back.
        center.onHeldReturnEnded?(held, .sessionEnded)
        XCTAssertEqual(model.draft, typed)
        XCTAssertEqual(model.attachments.map(\.name), ["spec.pdf"])
        XCTAssertEqual(model.pastes.count, 1)
    }

    /// The host was away while it held the Return, and the run ended: nobody
    /// here saw whether the line went, so it is not offered as unsent.
    func testALineThatMayHaveGoneIsNotPutBack() async throws {
        _ = try await holdLine()
        center.hostLinkMoved(sessionID, connected: false)
        center.hostLinkMoved(sessionID, connected: true)
        processes[0].onExit?(0)

        XCTAssertEqual(model.outgoing.map(\.state), [.unconfirmed])
        XCTAssertEqual(model.draft, "")
        XCTAssertTrue(model.attachments.isEmpty)
    }

    /// The same run is taken over again and the host presses the Return: the
    /// text put back meanwhile would go twice, so it leaves the field.
    func testTheRestoredTextLeavesOnceTheLineWentAfterAll() async throws {
        let typed = try await holdLine()
        let id = try XCTUnwrap(center.heldReturns[sessionID])
        center.endHeldReturn(sessionID, as: .sessionEnded)
        XCTAssertEqual(model.draft, typed)

        center.onHeldReturnEnded?(id, .submitted)

        XCTAssertEqual(model.outgoing.map(\.state), [.sent])
        XCTAssertEqual(model.draft, "")
        XCTAssertTrue(model.attachments.isEmpty)
        XCTAssertTrue(model.pastes.isEmpty)
    }

    /// Anything the owner changed since is his: nothing leaves the field.
    func testARestoredTextTheOwnerChangedStays() async throws {
        let typed = try await holdLine()
        let id = try XCTUnwrap(center.heldReturns[sessionID])
        center.endHeldReturn(sessionID, as: .sessionEnded)
        model.draft = typed + " again"

        center.onHeldReturnEnded?(id, .submitted)

        XCTAssertEqual(model.outgoing.map(\.state), [.sent])
        XCTAssertEqual(model.draft, typed + " again")
        XCTAssertEqual(model.attachments.map(\.name), ["spec.pdf"])
    }
}
