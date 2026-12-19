import SwiftUI
import XCTest
@testable import WatchtowerCore

/// The Chats panel's width and its first-run visibility.
final class ChatPanelLayoutTests: XCTestCase {
    private let roomy = 2_000.0

    func testTheStoredWidthIsHeldToTheRange() {
        XCTAssertEqual(ChatPanelLayout.defaultWidth, 300)
        XCTAssertEqual(ChatPanelLayout.width(stored: 340, available: roomy), 340)
        XCTAssertEqual(ChatPanelLayout.width(stored: 90, available: roomy), 200)
        XCTAssertEqual(ChatPanelLayout.width(stored: 2_000, available: roomy), 480)
        XCTAssertEqual(ChatPanelLayout.width(stored: .nan, available: roomy), 300)
        XCTAssertEqual(ChatPanelLayout.width(stored: .infinity, available: roomy), 300)
        XCTAssertEqual(ChatPanelLayout.width(stored: 0, available: roomy), 300)
    }

    func testANarrowWindowDrawsItNarrowerAndKeepsTheStoredWidth() throws {
        let suite = "ChatPanelLayoutTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        defaults.set(400.0, forKey: ChatPanelLayout.widthKey)
        let stored = AppStorage(wrappedValue: ChatPanelLayout.defaultWidth, ChatPanelLayout.widthKey, store: defaults)
        XCTAssertEqual(ChatPanelLayout.width(stored: stored.wrappedValue, available: 260), 260)
        XCTAssertEqual(ChatPanelLayout.width(stored: stored.wrappedValue, available: 120), 200)
        XCTAssertEqual(ChatPanelLayout.width(stored: stored.wrappedValue, available: -50), 200)
        XCTAssertEqual(defaults.double(forKey: ChatPanelLayout.widthKey), 400)
        XCTAssertEqual(ChatPanelLayout.width(stored: stored.wrappedValue, available: roomy), 400, "it comes back with the room")
    }

    private func written(_ dragged: Double, stored: Double, available: Double) -> Double? {
        ChatPanelLayout.widthToStore(draggedTo: dragged, stored: stored, available: available)
    }

    /// Stored 400, drawn 260: a drag out finds no more room, and the stored width comes back with the room.
    func testADragToTheRoomKeepsAStoredWidthThatDoesNotFit() {
        XCTAssertNil(written(270, stored: 400, available: 260))
        XCTAssertNil(written(260, stored: 400, available: 260), "the width drawn did not change")
        XCTAssertNil(written(300, stored: 300, available: roomy))
        XCTAssertNil(written(220, stored: 400, available: 120), "no room even for the minimum")
    }

    func testWhatADragWrites() {
        let cases: [(stored: Double, room: Double, dragged: Double, written: Double?)] = [
            (250, 400, 400, 400), (250, 400, 480, 400), (400, 260, 270, nil), (400, 260, 220, 220), (250, 400, 250, nil)
        ]
        for item in cases {
            XCTAssertEqual(written(item.dragged, stored: item.stored, available: item.room), item.written, "\(item)")
        }
    }

    func testADragWithinTheRoomIsTheOwnersWidth() {
        XCTAssertEqual(written(230, stored: 400, available: 260), 230)
        XCTAssertEqual(written(300, stored: 250, available: 400), 300)
        XCTAssertEqual(written(350, stored: 300, available: roomy), 350)
        XCTAssertEqual(written(480, stored: 300, available: roomy), 480, "the widest, with room to spare")
        XCTAssertEqual(written(100, stored: 300, available: roomy), 200)
    }

    func testADragIsBoundedByTheRoom() {
        XCTAssertEqual(ChatPanelLayout.dragRange(available: roomy), 200...480)
        XCTAssertEqual(ChatPanelLayout.dragRange(available: 260), 200...260)
        XCTAssertEqual(ChatPanelLayout.dragRange(available: -50), 200...200)
    }

    /// No stored width, or one that is no number at all, reads as the default.
    func testABrokenStoredWidthIsTheDefault() throws {
        let suite = "ChatPanelLayoutTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        func drawn() -> Double {
            let stored = AppStorage(wrappedValue: ChatPanelLayout.defaultWidth, ChatPanelLayout.widthKey, store: defaults)
            return ChatPanelLayout.width(stored: stored.wrappedValue, available: roomy)
        }
        XCTAssertEqual(drawn(), 300)
        defaults.set("wide", forKey: ChatPanelLayout.widthKey)
        XCTAssertEqual(drawn(), 300)
    }

    func testThePanelShowsUnlessTheOwnerHidIt() throws {
        let suite = "ChatPanelLayoutTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        func visible() -> Bool {
            AppStorage(wrappedValue: ChatPanelLayout.visibleByDefault, ChatPanelLayout.visibleKey, store: defaults).wrappedValue
        }
        XCTAssertEqual(ChatPanelLayout.visibleKey, "chat.historyVisible")
        XCTAssertTrue(visible())
        defaults.set(false, forKey: ChatPanelLayout.visibleKey)
        XCTAssertFalse(visible())
    }

    func testTheProjectNameGoesFirstWhenItIsNarrow() {
        XCTAssertFalse(ChatPanelLayout.showsProject(width: 200))
        XCTAssertFalse(ChatPanelLayout.showsProject(width: 239))
        XCTAssertTrue(ChatPanelLayout.showsProject(width: 240))
    }
}
