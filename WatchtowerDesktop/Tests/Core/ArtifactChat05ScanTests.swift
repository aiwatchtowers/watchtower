import XCTest
import WatchtowerChatText

/// CHAT-05 — artifacts never send. Every source on the artifact path may only
/// build URLs, copy to the pasteboard, open URLs and write local chat rows;
/// none may reach a process, the CLI, the network or the provider session.
///
/// Since unified chat T12 every chat draws its artifact cards, rows and
/// published-link cards with ChatUI (`ArtifactPartView`, `ChatMessageRow`,
/// `PublishedLinkPartView`); those are scanned once, by ChatUI's
/// `testChat05FallbackAndArtifactActionsOnlyOpenOrCopy` (ruling F18). This
/// test scans what is left of the artifact path in the app.
final class ArtifactChat05ScanTests: XCTestCase {
    /// BEHAVIOR CHAT-05 — see docs/inventory/chat.md
    func testChat05ArtifactSurfacesNeverWrite() throws {
        let files = [
            "../../WatchtowerChatText/Sources/WatchtowerChatText/ArtifactParser.swift",
            // The artifact links both apps resolve in a reply (iPhone chat).
            "../../WatchtowerChatText/Sources/WatchtowerChatText/ArtifactLinks.swift",
            "../../WatchtowerChatText/Sources/WatchtowerChatText/ArtifactActions.swift",
            "../../WatchtowerChatText/Sources/WatchtowerChatText/ChatArtifactActions.swift",
            "WatchtowerCore/Services/Chat/ArtifactActions+Slack.swift",
            "WatchtowerCore/Services/Chat/ArtifactPanelModel.swift",
            "WatchtowerCore/Services/Chat/KeptArtifactEdits.swift",
            "WatchtowerCore/Services/Chat/ArtifactAnswerChoice.swift",
            "Views/Chat/ArtifactPanelView.swift",
            "Views/Chat/ArtifactPanelHeader.swift",
            "Views/Chat/ArtifactPanelFooter.swift",
            // Show changes: it reads two stored versions.
            "WatchtowerCore/Services/Chat/ArtifactDiff.swift",
            "WatchtowerCore/Services/Chat/ArtifactChanges.swift",
            "WatchtowerCore/Services/Chat/ArtifactDiffPresentation.swift",
            "WatchtowerCore/Services/Chat/ArtifactField.swift",
            "Views/Chat/ArtifactDiffView.swift",
            "Views/Chat/ArtifactActionPerformer.swift",
            // Print… / Export as Word: the print panel and a local file only.
            "WatchtowerCore/Services/Chat/ArtifactPrint.swift",
            "Views/Chat/ArtifactPrinter.swift",
            "Views/Chat/ChatInspectorContent.swift",
            // The list of the chat's artifacts: it reads, and a click opens the panel.
            "Views/Chat/ArtifactListView.swift",
            "WatchtowerCore/Services/Chat/ArtifactListPresentation.swift",
            "WatchtowerCore/Services/Chat/ChatArtifactListModel.swift",
            "WatchtowerCore/Database/Queries/ChatArtifactQueries.swift",
            // The embedded chats' artifact sheet (ChatUI's viewer) and the Mac's hooks under ChatUI's cards.
            "Views/Chat/Embedded/EmbeddedArtifactSheet.swift",
            "Views/Chat/DesignKitChatStyle.swift",
            // Artifact comments (projects POC phase 6): comments reach the
            // assistant only as the owner's own message, sent by the chat.
            "WatchtowerCore/Services/Chat/ArtifactCommentsModel.swift",
            "WatchtowerCore/Services/Chat/ArtifactCommentMessage.swift",
            "WatchtowerCore/Services/Chat/ArtifactCommentReanchor.swift",
            "WatchtowerCore/Services/Chat/ArtifactCommentText.swift",
            "../../WatchtowerChatText/Sources/WatchtowerChatText/CommentBatchComposer.swift",
            "WatchtowerCore/Database/Queries/ArtifactCommentQueries.swift",
            "Views/Chat/ArtifactCommentsView.swift",
            // The selection-comment affordance the artifact panel shares with
            // project documents (#84).
            "Views/Comments/CommentableDocumentText.swift",
            "Views/Comments/DocumentTextView.swift",
            // Split out of / added beside them by #178–#181.
            "Views/Comments/DocumentAttributedString.swift",
            "Views/Comments/CommentTextEditor.swift",
            // The sandboxed web view an html artifact renders in (#535): its
            // controls are view-only, and it never reaches the loopback
            // server (workbench files only) or any socket.
            "Views/Common/SandboxedHTMLView.swift",
            "../../WatchtowerChatText/Sources/WatchtowerChatText/HTMLPreviewPolicy.swift",
            // The in-app preview's file scheme handler (#563): read-only
            // from disk, no socket or URL loading of its own.
            "Views/Common/SandboxedHTMLSchemeHandler.swift"
        ]
        try assertNeverWrites(files)
    }

    /// CHAT-05 on the "Published on claude.ai" card (#737): the card and its
    /// model only open the claude.ai link or copy it — the same forbidden
    /// list as the artifact side. Publishing itself happens in the session,
    /// behind the gate; the card never sends. The card is ChatUI's
    /// `PublishedLinkPartView` since T12, scanned by ChatUI's CHAT-05 test.
    /// BEHAVIOR CHAT-05 — see docs/inventory/chat.md
    func testChat05PublishedLinkCardOnlyOpensOrCopies() throws {
        try assertNeverWrites([
            "../../WatchtowerChatText/Sources/WatchtowerChatText/PublishedLink.swift"
        ])
    }

    private static let forbidden = [
        "Process(", "CLIRunner", "URLSession", "findCLIPath", "WatchtowerAIService", "ChatSessionPool",
        ".send(", "sendDraft", "startTurn",
        // Nothing on the artifact side hands content to the
        // loopback server or opens a socket (#535).
        "LocalPreviewServer", "HTMLBrowserOpener", "NWConnection", "NWListener"
    ]

    private func assertNeverWrites(_ files: [String]) throws {
        let sources = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Core
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .appendingPathComponent("Sources")
        for file in files {
            let text = try String(contentsOf: sources.appendingPathComponent(file), encoding: .utf8)
            for token in Self.forbidden {
                XCTAssertFalse(text.contains(token), "\(file) must not reference \(token) (CHAT-05)")
            }
        }
    }

    /// CHAT-05 on the loopback server's own path (#535): it answers local
    /// requests on connections it accepted and never opens one — no
    /// outbound connection, no URL loading, no process.
    /// BEHAVIOR CHAT-05 — see docs/inventory/chat.md
    func testChat05LoopbackServerNeverConnectsOut() throws {
        let file = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Core
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .appendingPathComponent("Sources/WatchtowerCore/Services/LocalPreview/LocalPreviewServer.swift")
        let text = try String(contentsOf: file, encoding: .utf8)
        for token in ["URLSession", "NWConnection(to:", "NWConnection(host:", "NWConnection(", "Process(", "CLIRunner"] {
            XCTAssertFalse(text.contains(token), "LocalPreviewServer.swift must not reference \(token) (CHAT-05)")
        }
    }
}
