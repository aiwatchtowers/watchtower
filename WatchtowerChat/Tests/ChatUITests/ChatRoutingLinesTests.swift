import ChatWire
import SwiftUI
import XCTest
@testable import ChatUI

/// The routing lines over the phone's field (#3691): one only when something is off, none while the chat runs on the
/// provider it asked for.
@MainActor
final class ChatRoutingLinesTests: XCTestCase {
    nonisolated private static let healthy = """
        {"preferred_provider":"claude","enabled":true,"revision":"r",
         "providers":[{"provider":"claude","state":"available"}]}
        """
    /// Claude is still at its limit.
    nonisolated private static let limited = healthy.replacingOccurrences(of: "available", with: "quota_exhausted")
    nonisolated private static let everything = ChatProviderCaps(
        images: true, pdfs: true, readFolder: true, assistantConnectors: true, chatGate: true
    )

    /// Claude and Codex, each the other's reserve; both can do everything unless the test says otherwise.
    private func catalog(
        claude: ChatProviderCaps = ChatRoutingLinesTests.everything,
        codex: ChatProviderCaps = ChatRoutingLinesTests.everything,
        status: String? = ChatRoutingLinesTests.healthy,
        statusError: String? = nil
    ) throws -> ChatRoutingCatalog {
        ChatRoutingCatalog(providers: [
            .init(id: "claude", displayName: "Claude", reservePeer: "codex", models: ["opus"], caps: claude),
            .init(id: "codex", displayName: "Codex", reservePeer: "claude", models: ["gpt-5.6-sol"], caps: codex)
        ], status: try status.map { try ChatRoutingStatus.parse(Data($0.utf8)) }, statusError: statusError)
    }

    private struct Rig {
        let client: FakeChatClient
        let composer: ChatComposerModel
        let routing: ChatRoutingModel
    }

    /// Saved chat 7 with its own routing, the provider of its last reply and why it answered.
    private func rig(
        _ catalog: ChatRoutingCatalog?,
        saved: ChatFeed.Routing = .init(mode: "auto"),
        actual: String = "claude",
        reason: String = ""
    ) -> Rig {
        let client = FakeChatClient()
        let composer = ChatComposerModel(conversation: ChatConversationModel(client: client, conversationID: 7))
        composer.conversation.store.apply(.snapshot(ChatFeed(
            conversation: ChatFeed.Conversation(id: 7, title: "Plan", routing: saved, actualProvider: actual,
                                                actualModel: actual.isEmpty ? "" : "sample-model", routingReason: reason),
            messages: [ChatUIFixtures.message(1, role: "user", text: "Hi")]
        )))
        let routing = ChatRoutingModel(client: client) { composer }
        routing.catalog = catalog
        return Rig(client: client, composer: composer, routing: routing)
    }

    // MARK: - The provider

    func testSameProviderGivesNoLine() throws {
        let rig = rig(try catalog())
        XCTAssertNotNil(rig.routing.presentation?.actual, "the Mac still names the provider")
        XCTAssertEqual(rig.routing.phoneLines, [])
    }

    func testNoReplyYetGivesNoLine() throws {
        XCTAssertEqual(rig(try catalog(), actual: "").routing.phoneLines, [])
    }

    func testAnotherProviderGivesItsLine() throws {
        let other = rig(try catalog(), actual: "codex")
        XCTAssertEqual(other.routing.phoneLines, [.actual("Current provider: Codex · sample-model")])
        XCTAssertEqual(other.routing.presentation?.actual, "Current provider: Codex · sample-model")

        let pinned = rig(try catalog(), saved: .init(mode: "pinned", provider: "codex"), actual: "codex")
        XCTAssertEqual(pinned.routing.askedProvider, "codex")
        XCTAssertEqual(pinned.routing.phoneLines, [], "a pinned chat got the provider it asked for")

        let missed = rig(try catalog(), saved: .init(mode: "pinned", provider: "codex"), actual: "claude")
        XCTAssertEqual(missed.routing.phoneLines, [.actual("Current provider: Claude · sample-model")])
    }

    /// A pick is for the next question: it says nothing about the reply on screen.
    func testPendingPickRaisesNoLine() throws {
        let rig = rig(try catalog())
        rig.routing.selectProvider("codex")
        XCTAssertEqual(rig.routing.provider, "codex", "the pick is held")
        XCTAssertEqual(rig.routing.askedProvider, "claude")
        XCTAssertEqual(rig.routing.phoneLines, [])
    }

    func testPendingPickKeepsTheLineOfTheLastReply() throws {
        let rig = rig(try catalog(), actual: "codex")
        rig.routing.selectProvider("codex")
        XCTAssertEqual(rig.routing.phoneLines, [.actual("Current provider: Codex · sample-model")])
    }

    /// Without a status the preferred provider is not known (it may well be Codex): an automatic chat claims nothing.
    func testUnknownPreferredClaimsNothing() throws {
        let older = rig(try catalog(status: nil), actual: "codex")
        XCTAssertNil(older.routing.askedProvider)
        XCTAssertEqual(older.routing.phoneLines, [], "no status at all")
        XCTAssertEqual(older.routing.preferredProvider, "claude", "the menu keeps its guess")

        let failed = rig(try catalog(status: nil, statusError: "Couldn't read provider availability"), actual: "codex")
        XCTAssertEqual(failed.routing.phoneLines, [.statusError("Couldn't read provider availability")])
    }

    func testPinnedChatComparesWithoutAStatus() throws {
        let missed = rig(try catalog(status: nil), saved: .init(mode: "pinned", provider: "codex"), actual: "claude")
        XCTAssertEqual(missed.routing.phoneLines, [.actual("Current provider: Claude · sample-model")])
    }

    func testConfiguredPreferenceStandsInForTheStatus() throws {
        let rig = rig(try catalog(status: nil), actual: "codex")
        rig.routing.configuredPreferred = "claude"
        XCTAssertEqual(rig.routing.phoneLines, [.actual("Current provider: Codex · sample-model")])
        rig.routing.configuredPreferred = "codex"
        XCTAssertEqual(rig.routing.phoneLines, [])
    }

    // MARK: - What is off

    func testMissingCapabilityGivesItsLine() throws {
        var caps = Self.everything
        caps.pdfs = false
        XCTAssertEqual(rig(try catalog(claude: caps)).routing.phoneLines, [.missing("No PDFs with this provider.")])
    }

    func testBuiltinsNeedClaudeGivesItsLine() throws {
        var caps = Self.everything
        caps.chatGate = false
        XCTAssertEqual(rig(try catalog(claude: caps)).routing.phoneLines,
                       [.builtinsUnavailable(ChatRoutingPresentation.builtinsUnavailable)])
    }

    /// The card says which provider answers and carries the claude.ai-tools notice: no second line repeats it.
    func testFallbackCardGivesItsLine() throws {
        try assertCardLine(status: Self.limited, state: .fallback)
    }

    func testRecoveredCardGivesItsLine() throws {
        try assertCardLine(status: Self.healthy, state: .recovered)
    }

    private func assertCardLine(status: String, state: ProviderFallbackPreview.State, line: UInt = #line) throws {
        var caps = Self.everything
        caps.assistantConnectors = false
        let rig = rig(try catalog(codex: caps, status: status), actual: "codex", reason: "quota_exhausted")
        XCTAssertEqual(rig.routing.presentation?.preview?.state, state, line: line)
        XCTAssertEqual(rig.routing.phoneLines, [.fallback], line: line)
        XCTAssertNotNil(rig.routing.presentation?.nativeToolsNotice, "drawn in the card's line", line: line)
    }

    func testUnsupportedCardGivesItsLine() throws {
        let rig = rig(try catalog(), reason: "required_capability_missing")
        XCTAssertEqual(rig.routing.presentation?.preview?.state, .unsupported)
        XCTAssertEqual(rig.routing.phoneLines, [.fallback])
    }

    func testStatusErrorGivesItsLine() throws {
        let rig = rig(try catalog(status: nil, statusError: "Couldn't read provider availability"))
        XCTAssertEqual(rig.routing.phoneLines, [.statusError("Couldn't read provider availability")])
    }

    func testFailedUsePreferredGivesItsLine() async throws {
        let rig = rig(try catalog())
        rig.client.respond { _ in .refused(code: "busy", message: "This chat is already answering.") }
        await rig.routing.usePreferred()
        XCTAssertEqual(rig.routing.phoneLines, [.notice("Couldn't change provider choice: This chat is already answering.")])
    }

    func testNoListGivesNoLine() {
        XCTAssertEqual(rig(nil, actual: "codex", reason: "quota_exhausted").routing.phoneLines, [])
    }

    // MARK: - What is drawn

    #if os(macOS)
    /// The recovered card under its notice, with a working **Use preferred**, then the status error as a warning.
    func testDrawsTheCardAndTheStatusError() async throws {
        var caps = Self.everything
        caps.assistantConnectors = false
        let rig = rig(try catalog(codex: caps, statusError: "Couldn't read provider availability"),
                      actual: "codex", reason: "quota_exhausted")
        rig.client.respond { _ in .refused(code: "busy", message: "This chat is already answering.") }
        let presentation = try XCTUnwrap(rig.routing.presentation)
        let preview = try XCTUnwrap(presentation.preview)
        XCTAssertEqual(preview.state, .recovered)
        let style = RecordingLinesStyle()
        let host = NSHostingView(rootView: ChatRoutingLines(model: rig.routing, lines: rig.routing.phoneLines)
            .environment(\.chatUIStyle, style))
        XCTAssertGreaterThan(host.fittingSize.height, 0)

        // The body may be evaluated more than once; each evaluation draws the same.
        let notice = try XCTUnwrap(presentation.nativeToolsNotice)
        XCTAssertEqual(Set(style.log.captions), [.init(text: notice, warning: true),
                                                 .init(text: "Couldn't read provider availability", warning: true)])
        let card = try XCTUnwrap(style.log.cards.last)
        XCTAssertEqual(card.copy, preview.copy)
        XCTAssertTrue(card.enabled)

        try XCTUnwrap(card.action)()
        for _ in 0..<1_000 where rig.routing.notice == nil { await Task.yield() }
        XCTAssertEqual(rig.routing.notice, "Couldn't change provider choice: This chat is already answering.",
                       "the button asks the engine")
    }

    func testFallbackCardHasNoAction() throws {
        let rig = rig(try catalog(status: Self.limited), actual: "codex", reason: "quota_exhausted")
        let style = RecordingLinesStyle()
        let host = NSHostingView(rootView: ChatRoutingLines(model: rig.routing, lines: rig.routing.phoneLines)
            .environment(\.chatUIStyle, style))
        XCTAssertGreaterThan(host.fittingSize.height, 0)
        let card = try XCTUnwrap(style.log.cards.last)
        XCTAssertEqual(card.copy.title, "Using Codex")
        XCTAssertNil(card.action, "nothing to go back to yet")
    }
    #endif
}

#if os(macOS)
/// A plain style that records the routing captions and cards it draws.
private struct RecordingLinesStyle: ChatUIStyle {
    struct Caption: Hashable {
        let text: String
        let warning: Bool
    }
    struct Card {
        let copy: ProviderFallbackPreview.Copy
        let enabled: Bool
        let action: (() -> Void)?
    }
    final class Log {
        var captions: [Caption] = []
        var cards: [Card] = []
    }
    let log = Log()
    private let plain = PlainChatUIStyle()

    func primaryButton(_ title: String, action: @escaping () -> Void) -> AnyView { plain.primaryButton(title, action: action) }
    func secondaryButton(_ title: String, action: @escaping () -> Void) -> AnyView { plain.secondaryButton(title, action: action) }
    func card<C: View>(@ViewBuilder _ content: () -> C) -> AnyView { plain.card(content) }
    func chip(_ title: String) -> AnyView { plain.chip(title) }
    func routingCaption(_ text: String, warning: Bool) -> AnyView {
        log.captions.append(Caption(text: text, warning: warning))
        return AnyView(Text(text))
    }
    func routingStatusCard(_ copy: ProviderFallbackPreview.Copy, actionEnabled: Bool, onAction: (() -> Void)?) -> AnyView {
        log.cards.append(Card(copy: copy, enabled: actionEnabled, action: onAction))
        return AnyView(Text(copy.title))
    }
}
#endif
