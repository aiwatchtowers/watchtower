import DesignKit
import SwiftUI
import ViewInspector
import WatchtowerChatText
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport
import XCTest

/// The actions under an artifact, at every width the right panel has.
@MainActor
final class ArtifactPanelFooterTests: XCTestCase {
    private func footer(_ kind: String) throws -> ArtifactPanelFooter {
        let db = try TestDatabase.create()
        let draft = ArtifactDraft(key: "plan", kind: kind, title: "Plan", meta: [:], content: "One", isComplete: true)
        let chat = try db.write { db -> Int64 in
            let chat = try TestDatabase.insertChatConversation(db)
            for _ in 0..<2 {
                let message = try TestDatabase.insertChatMessage(db, conversationID: chat, role: "assistant", text: "")
                _ = try ChatArtifactQueries.saveVersion(db, conversationID: chat, messageID: message, draft: draft, edited: false)
            }
            return chat
        }
        let model = ArtifactPanelModel(db: db, writer: DatabaseArtifactWriter(db: db), conversationID: chat, key: "plan")
        return ArtifactPanelFooter(model: model, gmailConnected: true, slackLinks: nil, run: { _ in },
                                   laterNotice: { { _ in } }, reloadPage: {})
    }

    private func width(_ view: some View) -> CGFloat { NSHostingView(rootView: view).fittingSize.width }

    /// With the fewest words every action is there, whole.
    func testEveryKindFitsTheNarrowestPanel() throws {
        for kind in ["document", "table", "code", "html", "email", "slack", "event"] {
            let row = width(try footer(kind).row(.none))
            XCTAssertGreaterThan(row, 60, kind)
            XCTAssertLessThanOrEqual(row, ArtifactPanelFooter.narrowestPanel - 2 * Spacing.cozy, kind)
        }
    }

    /// Where there is something to compare, and says that it is on.
    func testShowChangesIsOffered() throws {
        let footer = try footer("document")
        let toggle = try footer.row(.all).inspect().find(ViewType.Toggle.self)
        XCTAssertEqual(try toggle.labelView().find(ViewType.Label.self).title().text().string(), "Show changes")
        try toggle.tap()
        XCTAssertTrue(footer.model.isShowingChanges)
        XCTAssertThrowsError(try self.footer("html").row(.all).inspect().find(ViewType.Toggle.self))
    }

    /// One Export, with the formats by their names; the other kinds have one format and a plain button.
    func testADocumentHasOneExport() throws {
        let row = try footer("document").row(.all).inspect()
        let menu = try row.find(ViewType.Menu.self) { try $0.labelView().find(text: "Export").string() == "Export" }
        XCTAssertNoThrow(try menu.find(button: "Markdown…"))
        XCTAssertNoThrow(try menu.find(button: "Word…"))
        XCTAssertThrowsError(try row.find(button: "Export…"))

        let table = try footer("table").row(.all).inspect()
        XCTAssertNoThrow(try table.find(button: "Export…"))
        XCTAssertThrowsError(try table.find(button: "Word…"))
    }
}
