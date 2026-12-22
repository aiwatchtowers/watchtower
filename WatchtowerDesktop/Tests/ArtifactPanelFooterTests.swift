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
    private func footer(_ kind: String, kept: Int? = nil) throws -> ArtifactPanelFooter {
        ArtifactPanelFooter(model: try model(kind, kept: kept), gmailConnected: true, slackLinks: nil, run: { _ in },
                            laterNotice: { { _ in } }, reloadPage: {})
    }

    /// The second version of an artifact the owner edited; `kept`: the one in Knowledge.
    private func model(_ kind: String, versions: Int = 2, kept: Int? = nil) throws -> ArtifactPanelModel {
        let db = try TestDatabase.create()
        let draft = ArtifactDraft(key: "plan", kind: kind, title: "Launch plan for May", meta: [:], content: "One", isComplete: true)
        let chat = try db.write { db -> Int64 in
            let chat = try TestDatabase.insertChatConversation(db)
            for version in 1...versions {
                let message = try TestDatabase.insertChatMessage(db, conversationID: chat, role: "assistant", text: "")
                _ = try ChatArtifactQueries.saveVersion(db, conversationID: chat, messageID: message, draft: draft, edited: version == 2)
            }
            if let kept { try ChatArtifactQueries.keep(db, conversationID: chat, artifactKey: "plan", version: kept) }
            return chat
        }
        return ArtifactPanelModel(db: db, writer: DatabaseArtifactWriter(db: db), conversationID: chat, key: "plan")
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

    /// "Update in Knowledge" is a menu, the widest of that button's forms.
    func testAnUpdateInKnowledgeFits() throws {
        for kind in ["document", "table", "code", "html"] {
            let footer = try footer(kind, kept: 1)
            XCTAssertEqual(footer.model.knowledgeState, .update)
            XCTAssertLessThanOrEqual(width(footer.row(.none)), ArtifactPanelFooter.narrowestPanel - 2 * Spacing.cozy, kind)
        }
    }

    // MARK: - The header

    /// In the narrowest panel, with every button there is, the name of the artifact is whole up to some twenty letters.
    func testTheNarrowHeaderLeavesRoomForTheTitle() throws {
        let nothing: () -> Void = {}
        let header = ArtifactPanelHeader(model: try model("document"), expand: ChatInspectorExpandButton(isExpanded: false) {},
                                         back: "All 4", onBack: nothing, showComments: .constant(true), onClose: nothing)
        XCTAssertLessThanOrEqual(width(header.narrow), ArtifactPanelFooter.narrowestPanel)
        let narrow = try header.narrow.inspect()
        XCTAssertNoThrow(try narrow.find(text: "v2"))
        XCTAssertNoThrow(try narrow.find(ViewType.Image.self) { try $0.accessibilityLabel().string() == "Edited by you" })
        XCTAssertThrowsError(try narrow.find(text: "edited"))
        XCTAssertNoThrow(try header.row(namesComments: true).inspect().find(text: "edited"))
    }

    func testTheHeaderOffersTheOneVersionWhileTheNextIsWritten() throws {
        let model = try model("document", versions: 1)
        let header = ArtifactPanelHeader(model: model, showComments: .constant(false)) {}
        XCTAssertThrowsError(try header.narrow.inspect().find(ViewType.Picker.self))
        model.applyStreaming([ArtifactDraft(key: "plan", kind: "document", title: "Plan", meta: [:], content: "Tw", isComplete: false)])
        XCTAssertNoThrow(try header.narrow.inspect().find(ViewType.Picker.self).find(text: "v1"))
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
