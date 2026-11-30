import XCTest
import GRDB
import SwiftUI
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// The Inbox list panel's keys (Inbox redesign spec §2 "Keys", Task 11):
/// ↑/↓ select as the owner's pick (one read mark, folded rows skipped),
/// ⌘↩ presses the selected row's prominent button on that button's own
/// gated path, Space marks the selected card read (Go has no unread verb).
@MainActor
final class ActionStripViewTests: XCTestCase {
    private var paths: [String] = []
    private var suites: [String] = []

    override func tearDown() {
        paths.forEach { TestDatabase.cleanup(path: $0) }
        suites.forEach { UserDefaults.standard.removePersistentDomain(forName: $0) }
        paths = []
        suites = []
        super.tearDown()
    }

    /// Go's case `name`, every press through the tower.
    private func following(_ name: String) async throws -> (vm: ActionStripViewModel, tower: FeedCaseTransport) {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        let suite = "ActionStripViewTests.\(UUID().uuidString)"
        suites.append(suite)
        let tower = try FeedCaseTransport.seeded(name, pool: pool)
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner(),
                                      defaults: try XCTUnwrap(UserDefaults(suiteName: suite)))
        await vm.followWriting(tower)
        return (vm, tower)
    }

    private func reads(_ tower: FeedCaseTransport) -> [String] {
        tower.acts.filter { $0.verb == .read }.map(\.target)
    }

    // MARK: - The key map

    func testKeyMap() {
        typealias Keys = InboxListKeys
        XCTAssertEqual(Keys.key(.upArrow, modifiers: [], isRepeat: false), .up)
        // macOS sends the arrows with the function and numeric-pad flags.
        XCTAssertEqual(Keys.key(.downArrow, modifiers: [.function, .numericPad], isRepeat: false), .down)
        XCTAssertEqual(Keys.key(.downArrow, modifiers: [], isRepeat: true), .down, "a held arrow keeps moving")
        XCTAssertNil(Keys.key(.upArrow, modifiers: .shift, isRepeat: false))
        XCTAssertNil(Keys.key(.downArrow, modifiers: .command, isRepeat: false))
        XCTAssertEqual(Keys.key(.return, modifiers: .command, isRepeat: false), .primary)
        XCTAssertNil(Keys.key(.return, modifiers: [], isRepeat: false), "a bare Return is not the primary")
        XCTAssertNil(Keys.key(.return, modifiers: .command, isRepeat: true), "a held ⌘↩ presses once")
        XCTAssertEqual(Keys.key(.space, modifiers: [], isRepeat: false), .markRead)
        XCTAssertNil(Keys.key(.space, modifiers: .command, isRepeat: false))
        XCTAssertNil(Keys.key(.space, modifiers: [], isRepeat: true))
        XCTAssertNil(Keys.key("a", modifiers: [], isRepeat: false))
    }

    // MARK: - ↑/↓

    /// Go's case: o6 unread, o5 read, o4 unread, all in Earlier.
    func testArrowKeysSelectAndMarkRead() async throws {
        let (vm, tower) = try await following("desktop_output_lists_open")
        let keys = InboxListKeys(vm: vm)
        XCTAssertFalse(vm.showsEarlier, "Earlier starts folded")
        XCTAssertNil(keys.press(.down), "folded rows are skipped: nothing to move to")
        XCTAssertNil(vm.selectedEntryID)

        vm.earlierFolded = false
        let rows = vm.listEntries.map(\.id)
        XCTAssertEqual(rows, ["o6", "o5", "o4"])

        await keys.press(.down)?.value
        XCTAssertEqual(vm.selectedEntryID, "o6", "nothing selected: ↓ takes the first row")
        XCTAssertEqual(reads(tower), ["o6"], "the owner's pick marks the unread card read")
        await keys.press(.down)?.value
        XCTAssertEqual(vm.selectedEntryID, "o5")
        XCTAssertEqual(reads(tower), ["o6"], "a read card writes nothing")
        await keys.press(.down)?.value
        XCTAssertEqual(vm.selectedEntryID, "o4")
        XCTAssertEqual(reads(tower), ["o6", "o4"], "one read mark per pick")
        XCTAssertNil(keys.press(.down), "the last row stays")
        XCTAssertEqual(vm.selectedEntryID, "o4")
        await keys.press(.up)?.value
        XCTAssertEqual(vm.selectedEntryID, "o5")
        XCTAssertEqual(reads(tower), ["o6", "o4"])

        // Folding Earlier again: its rows are skipped.
        vm.earlierFolded = true
        XCTAssertNil(keys.press(.up))
    }

    // MARK: - ⌘↩

    func testCommandReturnPressesPrimary() async throws {
        let (vm, tower) = try await following("desktop_rows_action_kinds")
        let keys = InboxListKeys(vm: vm)
        let shown = try XCTUnwrap(vm.feedCard("a1")?.approval?.argsSHA256)
        await vm.selectListEntry("a1", byOwner: false)
        let row = try XCTUnwrap(vm.selectedListEntry)
        XCTAssertEqual(InboxRowActions.primaryPress(row, card: vm.feedCard("a1"), vm: vm)?.title, "Approve",
                       "the row's prominent button is what ⌘↩ presses")
        await keys.press(.primary)?.value
        let act = try XCTUnwrap(tower.acts.last)
        XCTAssertEqual(act.verb, .approval)
        XCTAssertEqual(act.params.approvalVerb, .approve)
        XCTAssertEqual(act.params.argsSHA256, shown, "the digest shown, as the inline Approve pins it")

        // A save_automation opens its draft: no Approve inline, none from the key (STRIP-03).
        let sent = tower.acts.count
        await vm.selectListEntry("a5", byOwner: false)
        XCTAssertNil(keys.press(.primary))
        XCTAssertEqual(tower.acts.count, sent)

        // Nothing selected: nothing to press.
        await vm.selectListEntry(nil, byOwner: false)
        XCTAssertNil(keys.press(.primary))
    }

    // MARK: - Space

    /// Go's case: o6 unread, o5 read, o4 unread, all in Earlier.
    func testSpaceMarksRead() async throws {
        let (vm, tower) = try await following("desktop_output_lists_open")
        let keys = InboxListKeys(vm: vm)
        vm.earlierFolded = false
        let id = "o6"
        await vm.selectListEntry(id, byOwner: false)
        XCTAssertTrue(reads(tower).isEmpty, "the selection alone writes nothing")
        let card = try XCTUnwrap(vm.feedCard(id))

        await keys.press(.markRead)?.value
        XCTAssertEqual(reads(tower), [id])
        XCTAssertEqual(tower.acts.last?.params.contentHash, card.contentHash, "at the version shown")

        // A read card: Space does nothing (no unread verb).
        var feed = try XCTUnwrap(vm.towerFeed)
        let index = try XCTUnwrap(feed.cards.firstIndex { $0.id == id })
        feed.cards[index].unread = false
        vm.receiveTowerFeed(feed)
        XCTAssertNil(keys.press(.markRead))
        XCTAssertEqual(reads(tower), [id])
    }
}
