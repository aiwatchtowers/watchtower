import XCTest
@testable import WatchtowerCore

final class LastChatNoteTests: XCTestCase {
    private var suite = ""
    private var defaults: UserDefaults!

    override func setUpWithError() throws {
        suite = "LastChatNoteTests.\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
    }

    override func tearDown() { UserDefaults().removePersistentDomain(forName: suite) }

    func testACreationTimeStaysWithItsChatOnly() {
        let note = LastChatNote(defaults: defaults, workspace: "/a/watchtower.db")
        let now = Date(timeIntervalSince1970: 5_000)
        note.seen(SavedChat(id: 9, createdAt: 1_234.567_891), now: now)
        XCTAssertEqual(note.id, 9)
        XCTAssertEqual(note.createdAt, 1_234.567_891)
        XCTAssertEqual(note.viewedAt, now)
        note.seen(9, now: now + 60)
        XCTAssertEqual(note.createdAt, 1_234.567_891, "seen again: kept")
        XCTAssertEqual(note.viewedAt, now + 60)
        note.seen(12, now: now)
        XCTAssertEqual(note.id, 12)
        XCTAssertNil(note.createdAt, "never beside another chat's id")
        note.seen(nil, now: now)
        XCTAssertNil(note.id)
    }

    func testANoteOfAnotherWorkspaceIsNone() {
        LastChatNote(defaults: defaults, workspace: "/a/watchtower.db").seen(SavedChat(id: 9, createdAt: 1), now: Date())
        let other = LastChatNote(defaults: defaults, workspace: "/b/watchtower.db")
        XCTAssertNil(other.id)
        XCTAssertNil(other.createdAt)
        XCTAssertNil(other.viewedAt)
        other.seen(9)
        XCTAssertNil(other.createdAt, "the same number in another workspace")
    }

    func testAnEarlierVersionsNoteIsRead() {
        defaults.set(9, forKey: "chat.lastConversationID")
        defaults.set(5_000.0, forKey: "chat.lastViewedAt")
        defaults.set("/a/watchtower.db", forKey: "chat.lastWorkspace")
        let note = LastChatNote(defaults: defaults, workspace: "/a/watchtower.db")
        XCTAssertEqual(note.id, 9)
        XCTAssertNil(note.createdAt)
        XCTAssertEqual(note.viewedAt, Date(timeIntervalSince1970: 5_000))
    }
}
