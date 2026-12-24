import GRDB
import SwiftUI
import ViewInspector
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// On This Mac Only (`ai.local_only`) on the button row every Inbox card
/// shares: what a press sends is judged by the setting at the press, not by the
/// one the row was drawn with.
@MainActor
final class InboxCommonRowLocalOnlyTests: XCTestCase {
    /// A mail's place is its subject, cut from the snippet: raw text both.
    private var mail: InboxCardSubject {
        let item = InboxItem(row: Row(["id": 9, "trigger_type": "email_received", "snippet": "Raw subject — raw words"]
            as [String: (any DatabaseValueConvertible)?]))
        return InboxCardSubject(message: HomeFeedInboxRow(item: item, stamp: Date(), who: "Ann", whereText: "Raw subject"))
    }

    /// The texts of a Discuss in Chat press and a Hand to Agent… press on a row
    /// drawn before `atPress` runs.
    private func pressedTexts(atPress: () throws -> Void) throws -> [String] {
        var texts: [String] = []
        let row = InboxCommonRow(subject: mail, link: nil, navScreens: [], workbenches: [], isWriting: false, onCommand: { command in
            switch command {
            case let .chat(_, message): texts.append(message)
            case let .agent(_, task, _): texts.append(task)
            default: XCTFail("\(command)")
            }
        }, trailing: { EmptyView() })
        let discuss = try row.inspect().find(button: "Discuss in Chat")
        let hand = try row.inspect().find(button: "Hand to Agent…")
        try atPress()
        try discuss.tap()
        try hand.tap()
        XCTAssertEqual(texts.count, 2)
        return texts
    }

    func testAPressReadsTheSettingAnew() throws {
        try LocalOnlyConfigFile.with("ai:\n  provider: claude\n") { path in
            for text in try pressedTexts(atPress: {}) {
                XCTAssertTrue(text.contains("Raw subject"), text)
            }
            let ticked = try pressedTexts { try LocalOnlyConfigFile.write(LocalOnlyConfigFile.on("email"), to: path) }
            for text in ticked {
                XCTAssertTrue(text.contains("Ann"), text)
                XCTAssertFalse(text.contains("Raw subject") || text.contains("raw words"), text)
            }
        }
    }

    func testAFileThatWentMissingStillKeepsTheText() throws {
        try LocalOnlyConfigFile.afterTheSwitchWasOn("email") { state in
            for text in try pressedTexts(atPress: {}) {
                XCTAssertFalse(text.contains("Raw subject") || text.contains("raw words"), "\(state): \(text)")
            }
        }
    }
}
