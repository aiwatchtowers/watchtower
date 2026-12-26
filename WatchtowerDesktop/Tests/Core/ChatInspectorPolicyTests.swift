import XCTest
@testable import WatchtowerCore
import WatchtowerChatText

/// The chat inspector's panel choice and its sources selection (Core; the grouping itself is tested in
/// WatchtowerChatText).
final class ChatInspectorPolicyTests: XCTestCase {
    // MARK: - Inspector mode

    /// Open with nothing selected: the list; a tab that is not offered gives way to it.
    func testAnOpenInspectorShowsItsTab() {
        XCTAssertEqual(ChatInspectorPolicy.visibleMode(isOpen: true, preferred: .artifacts, offersBrowser: false), .artifacts)
        XCTAssertEqual(ChatInspectorPolicy.visibleMode(isOpen: true, preferred: .sources, offersBrowser: false), .sources)
        XCTAssertEqual(ChatInspectorPolicy.visibleMode(isOpen: true, preferred: .browser, offersBrowser: true), .browser)
        XCTAssertEqual(ChatInspectorPolicy.visibleMode(isOpen: true, preferred: .browser, offersBrowser: false), .artifacts)
        for mode in ChatInspectorMode.allCases {
            XCTAssertNil(ChatInspectorPolicy.visibleMode(isOpen: false, preferred: mode, offersBrowser: true))
        }
    }

    func testArtifactsAndSourcesAreAlwaysThere() {
        XCTAssertEqual(ChatInspectorPolicy.modes(offersBrowser: false), [.artifacts, .sources])
        XCTAssertEqual(ChatInspectorPolicy.modes(offersBrowser: true), [.artifacts, .sources, .browser])
    }

    /// The header button opens the list, and closes the panel only where the owner already sees the Artifacts tab.
    func testTheHeaderButtonClosesOnlyTheArtifactsTab() {
        XCTAssertTrue(ChatInspectorPolicy.headerButtonCloses(showing: .artifacts))
        for mode in [ChatInspectorMode.sources, .browser, nil] {
            XCTAssertFalse(ChatInspectorPolicy.headerButtonCloses(showing: mode))
        }
    }

    /// Only the Chats tab has the right panel: a target's chat and the embedded ones have no Browser tab.
    func testOnlyTheMainChatHasTheInspector() throws {
        let views = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("Sources")
        let files = try XCTUnwrap(FileManager.default.enumerator(at: views, includingPropertiesForKeys: nil))
            .compactMap { $0 as? URL }
            .filter { $0.pathExtension == "swift" }
        func calling(_ name: String) throws -> [String] {
            let callers = try files.filter { try String(contentsOf: $0, encoding: .utf8).contains("\(name)(") }
            return callers.map(\.lastPathComponent).sorted()
        }
        XCTAssertEqual(try calling("ChatInspectorContent"), ["ChatInspectorContent.swift", "ChatView.swift"])
        XCTAssertEqual(try calling("ChatExpandedInspector"), ["ChatView.swift"])
    }

    func testSelectionDedupesItsSources() {
        let src = ChatSource(kind: "jira", title: "PAY-1", url: nil, ref: "jira:PAY-1")
        XCTAssertEqual(ChatSourcesSelection(messageID: 1, sources: [src, src]).sources.count, 1)
    }
}
