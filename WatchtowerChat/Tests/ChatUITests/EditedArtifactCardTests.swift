import ChatWire
import SwiftUI
import WatchtowerChatText
import XCTest
@testable import ChatUI

/// The card of an artifact the answer changed in passages (`artifact_edit`), and the action card of an edit whose end
/// is not known ("Interrupted", the server's flag).
@MainActor
final class EditedArtifactCardTests: XCTestCase {
    private func edited(
        _ key: String = "plan", kind: String = "document", version: Int = 4, passages: Int = 2
    ) -> ChatFeed.EditedArtifact {
        ChatFeed.EditedArtifact(key: key, kind: kind, title: "Launch plan", version: version, passages: passages)
    }

    private func message(status: String = ChatMessageStatus.complete, edited: [ChatFeed.EditedArtifact] = []) -> ChatFeed.Message {
        ChatFeed.Message(id: 1, role: "assistant", text: "Done.", status: status, createdAt: .distantPast, editedArtifacts: edited)
    }

    // MARK: - The line

    func testSubtitleNamesTheVersionAndThePassages() {
        XCTAssertEqual(EditedArtifactCard.subtitle(edited(), stopped: false), "Updated · v4 · 2 passages changed")
        XCTAssertEqual(EditedArtifactCard.subtitle(edited(passages: 1), stopped: false), "Updated · v4 · 1 passage changed")
        XCTAssertEqual(EditedArtifactCard.subtitle(edited(), stopped: true), "Updated · v4 · answer stopped")
        XCTAssertEqual(EditedArtifactCard.subtitle(edited(passages: 0), stopped: false), "Updated · v4", "no count, no claim")
    }

    /// Stopped: not complete, and its turn no longer runs. A reply still being written is neither, also while the screen
    /// draws its live line elsewhere.
    func testStoppedIsAnUnfinishedReplyWithNoRunningTurn() {
        func stopped(_ status: String, reply: Bool = false, any: Bool = false) -> Bool {
            ChatMessageRow.isStopped(status: status, isReplyRunning: reply, isTurnRunning: any)
        }
        XCTAssertFalse(stopped(ChatMessageStatus.complete))
        XCTAssertTrue(stopped(ChatMessageStatus.partial))
        XCTAssertTrue(stopped(ChatMessageStatus.error))
        XCTAssertTrue(stopped(ChatMessageStatus.pending), "the engine went away before the end")
        XCTAssertFalse(stopped(ChatMessageStatus.partial, reply: true, any: true), "the running reply")
        XCTAssertFalse(stopped(ChatMessageStatus.pending, any: true), "its live line is drawn elsewhere")
        XCTAssertTrue(stopped(ChatMessageStatus.partial, any: true), "an older stopped reply while a new turn runs")
    }

    // MARK: - Open

    private func opened(_ artifact: ChatFeed.EditedArtifact, stored: [ChatFeed.Artifact]) -> [ChatArtifactContent] {
        var opened: [ChatArtifactContent] = []
        var actions = ChatPartActions()
        actions.openArtifact = { opened.append($0) }
        var context = ChatPartContext(message: message(edited: [artifact]), provider: "claude")
        context.actions = actions
        context.artifacts = stored
        EditedArtifactCard(artifact: artifact, stopped: false, context: context).open()
        return opened
    }

    func testOpenSendsTheKeyAndTheVersion() {
        let stored = ChatFeed.Artifact(key: "plan", kind: "document", title: "Launch plan", version: 4, content: "# Plan")
        let shown = opened(edited(), stored: [stored])
        XCTAssertEqual(shown.map(\.key), ["plan"])
        XCTAssertEqual(shown.map(\.version), [4])
        XCTAssertEqual(shown.map(\.content), ["# Plan"])
        XCTAssertEqual(shown.map(\.contentCut), [false])
    }

    /// The feed carries only the latest version's text: an older card opens that text, under its own number.
    func testOpenOfAnOlderVersionShowsTheLatestUnderItsOwnNumber() {
        let newer = ChatFeed.Artifact(key: "plan", kind: "table", title: "Launch table", version: 5, content: "# Newer")
        let shown = opened(edited(), stored: [newer])
        XCTAssertEqual(shown, [ChatArtifactContent(key: "plan", kind: "table", title: "Launch table", version: 5, content: "# Newer")])
    }

    /// Too long for the feed, or not in it at all: nothing to show, said as cut, and never another version's number.
    func testOpenWithoutAnyTextSaysItIsCut() {
        let long = ChatFeed.Artifact(key: "plan", kind: "document", title: "Launch plan", version: 5, content: nil, contentCut: true)
        for (stored, version) in [([long], 5), ([], 4)] {
            let shown = opened(edited(), stored: stored)
            XCTAssertEqual(shown.map(\.version), [version])
            XCTAssertEqual(shown.map(\.content), [""])
            XCTAssertEqual(shown.map(\.contentCut), [true])
        }
    }

    /// A host that shows any version (the Mac's panel) is asked for this card's one, whatever the feed carries.
    func testOpenAsksAHostThatShowsVersionsForThisOne() {
        var versions: [String] = []
        var contents = 0
        var context = ChatPartContext(message: message(edited: [edited()]), provider: "claude")
        context.actions.openArtifactVersion = { versions.append("\($0) v\($1)") }
        context.actions.openArtifact = { _ in contents += 1 }
        context.artifacts = [ChatFeed.Artifact(key: "plan", kind: "document", title: "Plan", version: 5, content: "# Newer")]
        EditedArtifactCard(artifact: edited(), stopped: false, context: context).open()
        XCTAssertEqual(versions, ["plan v4"])
        XCTAssertEqual(contents, 0)
    }

    /// Another passage changed in the same version is the same card, not a new one in its place.
    func testACardKeepsItsIdentityWhileItsVersionIsStillChanged() {
        XCTAssertEqual(ChatMessageRow.editedCardID(edited(passages: 1)), ChatMessageRow.editedCardID(edited(passages: 2)))
        let ids = [edited(), edited(version: 5), edited("table")].map(ChatMessageRow.editedCardID)
        XCTAssertEqual(Set(ids).count, 3)
    }

    // MARK: - In the feed

    private func height(_ message: ChatFeed.Message) throws -> Int {
        let row = ChatMessageRow(
            message: message, parts: ChatMessageParts.parts(for: message),
            context: ChatPartContext(message: message, provider: "claude"), rowActions: ChatRowActions(), isTurnRunning: false
        )
        return try XCTUnwrap(ImageRenderer(content: row.frame(width: 480)).cgImage).height
    }

    func testAMessageWithoutEditsDrawsWhatItDrewBefore() throws {
        XCTAssertEqual(ChatMessageRow.editedCards(of: message()), [])
        XCTAssertEqual(ChatMessageRow.editedCards(of: message(edited: [edited(), edited("table")])).map(\.key), ["plan", "table"])
        let plain = try height(message())
        XCTAssertGreaterThan(try height(message(edited: [edited()])), plain)
        XCTAssertGreaterThan(try height(message(edited: [edited(), edited("table")])), try height(message(edited: [edited()])))
    }

    // MARK: - The action card

    private func action(_ status: String, interrupted: Bool = false) -> ChatAgentAction {
        ChatAgentAction(id: 9, tool: "artifact_edit", argsJSON: #"{"key":"plan","base_version":3,"edit_count":2}"#,
                        status: status, interrupted: interrupted)
    }

    private let services = ChatApprovalServices(retry: { _ in }, dismiss: { _ in })

    func testAnInterruptedEditSaysToCheckTheVersionAndOffersNothing() {
        XCTAssertEqual(AgentActionCard.interruptedLine, "Interrupted. Check the artifact's current version.")
        for status in ["approved", "executing"] {
            let stuck = action(status, interrupted: true)
            XCTAssertTrue(stuck.isInterrupted)
            XCTAssertEqual(AgentActionCard.statusLabel(for: stuck, sessionHolds: false), "Interrupted")
            XCTAssertEqual(AgentActionCard.settledOffer(for: stuck), .none, "nothing to run again")
            XCTAssertEqual(AgentActionCard.settledRow(for: stuck, services: services, offersRetry: true, state: nil), .none)
            XCTAssertFalse(stuck.isExecuting, "no spinner on an edit nobody runs")
            XCTAssertNotNil(ImageRenderer(content: AgentActionCard(action: stuck, services: services).frame(width: 480)).cgImage)
        }
        XCTAssertEqual(AgentActionCard.statusLabel(for: action("executing"), sessionHolds: false), "Executing…")
    }

    func testAFailedEditHasNoRetry() {
        XCTAssertFalse(action("failed").canRetry)
        XCTAssertEqual(AgentActionCard.settledOffer(for: action("failed")), .dismiss)
    }
}
