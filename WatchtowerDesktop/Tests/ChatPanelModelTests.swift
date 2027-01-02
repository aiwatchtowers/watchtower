import ChatUI
import ChatWire
import ViewInspector
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// The Chats panel's window state over the engine's list.
@MainActor
final class ChatPanelModelTests: XCTestCase {
    private var panel: ChatPanelModel!
    private var client: RecordingChatClient!
    private var suite: String!
    private let now = Date()

    override func setUp() async throws {
        suite = "ChatPanelModelTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        client = RecordingChatClient()
        panel = ChatPanelModel(list: ChatListModel(client: client), workspace: "/tmp/acme.db",
                               defaults: defaults)
        panel.now = { self.now }
        let acme = ChatList.Project(id: 1, name: "Acme")
        func chat(
            _ id: Int64,
            _ title: String,
            daysAgo: Double,
            pinned: Bool = false,
            project: ChatList.Project? = nil,
            state: ChatList.State = .read
        ) -> ChatList.Conversation {
            ChatList.Conversation(id: id, title: title, pinned: pinned, updatedAt: now.addingTimeInterval(-daysAgo * 86_400),
                                  project: project, state: state)
        }
        panel.list.store.apply(.snapshot(ChatList(conversations: [
            chat(1, "pinned", daysAgo: 40, pinned: true),
            chat(2, "fresh", daysAgo: 0.1, project: acme),
            chat(3, "answering", daysAgo: 0.2, state: .answering),
            chat(4, "old", daysAgo: 30)
        ], projects: [acme])))
    }

    override func tearDown() {
        UserDefaults().removePersistentDomain(forName: suite)
    }

    func testSectionsFoldTheOlderGroupAndTheLevelFilters() {
        XCTAssertEqual(panel.sections.map(\.kind), [.pinned, .recent, .older])
        XCTAssertEqual(panel.visibleRowIDs, [1, 2, 3], "the folded group shows nothing until its chat is on screen")
        panel.selectedConversationID = 4
        XCTAssertEqual(panel.visibleRowIDs, [1, 2, 3, 4])
        panel.olderExpanded = true
        panel.selectedConversationID = nil
        XCTAssertEqual(panel.visibleRowIDs, [1, 2, 3, 4])

        var levels: [ChatPanelLevel] = []
        panel.onLevelChanged = { levels.append($0) }
        panel.selectLevel(.project(1))
        XCTAssertEqual(panel.rows.map(\.id), [2])
        XCTAssertEqual(levels, [.project(1)])
        XCTAssertFalse(panel.olderExpanded, "remembered per level")
    }

    func testTheCursorStartsOnTheChatOnScreenAndMovesWithoutOpening() {
        panel.selectedConversationID = 3
        panel.enterPanelKeyboard()
        XCTAssertEqual(panel.panelCursor, 3)
        panel.movePanelCursor(-1)
        XCTAssertEqual(panel.panelCursor, 2)
        XCTAssertEqual(panel.selectedConversationID, 3, "moving opens nothing")
        XCTAssertEqual(panel.rowID(atShortcut: 1), 1)
        XCTAssertNil(panel.rowID(atShortcut: 9))
    }

    func testQuickDeleteHasUndoAndSparesAnAnsweringChat() {
        XCTAssertFalse(panel.deleteWithUndo(3), "an answering chat asks first")
        panel.panelCursor = 2
        XCTAssertTrue(panel.deleteWithUndo(2))
        XCTAssertEqual(panel.panelCursor, 3, "the cursor moves to the neighbour")
        XCTAssertFalse(panel.rows.contains { $0.id == 2 })
        XCTAssertEqual(panel.pendingDeleteToast, "Chat deleted: “fresh”")
        XCTAssertEqual(panel.switcherRows.first { $0.id == 1 }?.lastActivity, .distantPast,
                       "a chat in the Undo window counts for nothing")
        XCTAssertEqual(panel.undoPendingDelete(), 2)
        XCTAssertTrue(panel.rows.contains { $0.id == 2 })
        XCTAssertNil(panel.pendingDeleteToast)
    }

    func testAGoneProjectFallsBackToAllChats() {
        panel.selectLevel(.project(77))
        XCTAssertEqual(panel.resolvedLevel, .all)
        XCTAssertEqual(panel.rows.count, 4)
    }

    // MARK: - Frozen under the pointer

    private func chat(
        _ id: Int64,
        _ title: String,
        minutesAgo: Double,
        pinned: Bool = false,
        state: ChatList.State = .read,
        pendingMinutesAgo: Double? = nil,
        artifacts: Int = 0
    ) -> ChatList.Conversation {
        ChatList.Conversation(id: id, title: title, pinned: pinned, updatedAt: now.addingTimeInterval(-minutesAgo * 60),
                              state: state, pendingAt: pendingMinutesAgo.map { now.addingTimeInterval(-$0 * 60) },
                              pendingTitle: pendingMinutesAgo == nil ? nil : "Send a message", artifactCount: artifacts)
    }

    private func show(_ chats: [ChatList.Conversation]) {
        panel.list.store.apply(.snapshot(ChatList(conversations: chats)))
    }

    /// Waiting 10; pinned 1; recent 2, 3.
    private func showFour() {
        show([chat(10, "waits", minutesAgo: 30, state: .waiting, pendingMinutesAgo: 5),
              chat(1, "pinned", minutesAgo: 60, pinned: true),
              chat(2, "two", minutesAgo: 1), chat(3, "three", minutesAgo: 2)])
    }

    func testAnUpdateUnderThePointerKeepsTheOrderAndTheSections() {
        showFour()
        panel.pointerInside = true
        show([chat(10, "waits", minutesAgo: 30, state: .waiting, pendingMinutesAgo: 5),
              chat(1, "pinned", minutesAgo: 60),
              chat(2, "two", minutesAgo: 1, state: .waiting, pendingMinutesAgo: 9),
              chat(3, "renamed", minutesAgo: 0, artifacts: 4)])
        XCTAssertEqual(panel.sections.map(\.kind), [.waiting, .pinned, .recent])
        XCTAssertEqual(panel.visibleRowIDs, [10, 1, 2, 3])
        XCTAssertEqual(panel.sections.last?.items.last?.title, "renamed")
        XCTAssertEqual(panel.sections.last?.items.last?.artifactCount, 4)

        show([chat(10, "waits", minutesAgo: 30, state: .waiting, pendingMinutesAgo: 5),
              chat(1, "pinned", minutesAgo: 60), chat(3, "renamed", minutesAgo: 0)])
        XCTAssertEqual(panel.visibleRowIDs, [10, 1, 3], "a deleted chat leaves at once")

        panel.pointerInside = false
        XCTAssertEqual(panel.visibleRowIDs, [10, 3, 1])
        XCTAssertEqual(panel.sections.map(\.kind), [.waiting, .recent])
    }

    func testAnApprovalAnsweredElsewhereKeepsItsCardUntilThePointerLeaves() {
        showFour()
        panel.pointerInside = true
        XCTAssertFalse(panel.isAnswered(10))
        show([chat(10, "waits", minutesAgo: 0, state: .answering), chat(1, "pinned", minutesAgo: 60, pinned: true)])
        XCTAssertEqual(panel.sections.first?.items.map(\.id), [10])
        XCTAssertEqual(panel.sections.first?.kind, .waiting)
        XCTAssertTrue(panel.isAnswered(10))
        XCTAssertFalse(panel.isAnswered(1))

        show([chat(1, "pinned", minutesAgo: 60, pinned: true)])
        XCTAssertFalse(panel.isAnswered(10), "the chat was deleted with its card on screen")
        XCTAssertEqual(panel.visibleRowIDs, [1])

        showFour()
        panel.pointerInside = false
        XCTAssertFalse(panel.isAnswered(10))
    }

    func testANewChatWaitsForThePointerToLeaveUnlessTheOwnerMadeIt() {
        showFour()
        panel.pointerInside = true
        let before = [chat(10, "waits", minutesAgo: 30, state: .waiting, pendingMinutesAgo: 5),
                      chat(1, "pinned", minutesAgo: 60, pinned: true), chat(2, "two", minutesAgo: 1),
                      chat(3, "three", minutesAgo: 2)]
        show(before + [chat(20, "from the phone", minutesAgo: 0)])
        XCTAssertEqual(panel.visibleRowIDs, [10, 1, 2, 3])

        // The owner's: selected as it is made, before the list names it.
        panel.selectedConversationID = 21
        show(before + [chat(20, "from the phone", minutesAgo: 0), chat(21, "", minutesAgo: 0)])
        XCTAssertEqual(panel.visibleRowIDs, [10, 1, 21, 2, 3])
        panel.selectedConversationID = 2
        show(before + [chat(20, "from the phone", minutesAgo: 0), chat(21, "mine", minutesAgo: 0)])
        XCTAssertEqual(panel.visibleRowIDs, [10, 1, 21, 2, 3], "it stays once another chat is opened")

        panel.pointerInside = false
        XCTAssertTrue(panel.visibleRowIDs.contains(20))
    }

    /// Recent 2 and 3, with the owner's untitled draft 21.
    private func draftList(_ title: String = "", draftMinutesAgo: Double = 1.5) -> [ChatList.Conversation] {
        [chat(2, "two", minutesAgo: 1), chat(21, title, minutesAgo: draftMinutesAgo), chat(3, "three", minutesAgo: 2)]
    }

    func testTheSelectedDraftStaysWhenThePointerComes() {
        panel.selectedConversationID = 21
        show(draftList())
        XCTAssertEqual(panel.visibleRowIDs, [2, 21, 3])
        panel.pointerInside = true
        XCTAssertEqual(panel.visibleRowIDs, [2, 21, 3])

        show(draftList("sent", draftMinutesAgo: 0))
        XCTAssertEqual(panel.visibleRowIDs, [2, 21, 3], "sent under the pointer, it stays in its place")

        panel.releaseFreeze()
        XCTAssertEqual(panel.visibleRowIDs, [21, 2, 3])
        show(draftList())
        panel.pointerInside = true
        XCTAssertEqual(panel.visibleRowIDs, [2, 21, 3], "a second freeze keeps it too")
        show(draftList("sent", draftMinutesAgo: 0))
        XCTAssertEqual(panel.visibleRowIDs, [2, 21, 3])
    }

    func testASelectedChatTheListDoesNotCarryYetShowsWhenItComes() {
        let others = [chat(2, "two", minutesAgo: 1), chat(3, "three", minutesAgo: 2)]
        show(others)
        panel.selectedConversationID = 21
        panel.pointerInside = true
        show(draftList())
        XCTAssertEqual(panel.visibleRowIDs, [2, 21, 3])

        show(others)
        panel.releaseFreeze()
        panel.pointerInside = true
        show(draftList())
        XCTAssertEqual(panel.visibleRowIDs, [2, 21, 3], "after a release and a new freeze too")
    }

    /// A first turn with only an attachment: no title, no answer, and it waits for the owner.
    func testAnUntitledWaitingChatIsListed() throws {
        let others = [chat(2, "two", minutesAgo: 1)]
        let waiting = chat(30, "", minutesAgo: 1, state: .waiting, pendingMinutesAgo: 3)
        show(others + [waiting])
        XCTAssertEqual(panel.sections.map(\.kind), [.waiting, .recent])
        XCTAssertEqual(panel.visibleRowIDs, [30, 2])
        XCTAssertEqual(ChatWaitingCardContent(waiting, answered: false, now: now).title, "New Chat")

        panel.pointerInside = true
        XCTAssertEqual(panel.visibleRowIDs, [30, 2])
        show(others + [chat(30, "", minutesAgo: 1, state: .answering)])
        XCTAssertEqual(panel.visibleRowIDs, [30, 2], "answered elsewhere, its card stays under the pointer")
        XCTAssertTrue(panel.isAnswered(30))

        // One that starts to wait under the pointer comes with the release, as any other chat.
        panel.releaseFreeze()
        show(others)
        panel.pointerInside = true
        show(others + [waiting])
        XCTAssertEqual(panel.visibleRowIDs, [2])
        panel.releaseFreeze()
        XCTAssertEqual(panel.visibleRowIDs, [30, 2])
    }

    /// Two recent chats, 3 pinned or not.
    private func showPair(pinned: Bool) {
        show([chat(2, "two", minutesAgo: 1), chat(3, "three", minutesAgo: 2, pinned: pinned)])
    }

    func testAPinMadeBeforeTheFreezeAppliesUnderThePointer() async {
        showPair(pinned: false)
        await panel.pin(3)
        panel.pointerInside = true
        XCTAssertEqual(panel.visibleRowIDs, [2, 3], "the list does not say so yet")
        showPair(pinned: true)
        XCTAssertEqual(panel.visibleRowIDs, [3, 2])
    }

    /// The menu over the panel ends the hover, and the owner's pin outlives the freeze it was made in.
    func testAPinSurvivesAReleaseAndANewFreeze() async {
        showPair(pinned: false)
        panel.pointerInside = true
        await panel.pin(3)
        panel.releaseFreeze()
        panel.pointerInside = true
        showPair(pinned: true)
        XCTAssertEqual(panel.visibleRowIDs, [3, 2])
    }

    func testTheOwnersPinAppliesOnceAndThenKeepsItsPlace() async {
        showPair(pinned: false)
        panel.pointerInside = true
        await panel.pin(3)
        showPair(pinned: true)
        XCTAssertEqual(panel.visibleRowIDs, [3, 2])
        showPair(pinned: false)
        XCTAssertEqual(panel.visibleRowIDs, [3, 2], "unpinned on the phone: it moves once the pointer left")
        panel.releaseFreeze()
        XCTAssertEqual(panel.visibleRowIDs, [2, 3])

        // Used up: the next hover holds the row against the phone's pin.
        panel.pointerInside = true
        showPair(pinned: true)
        XCTAssertEqual(panel.visibleRowIDs, [2, 3])
    }

    func testARefusedPinMovesNothing() async {
        client.answer = { _ in .refused(code: "busy", message: "") }
        showPair(pinned: false)
        panel.pointerInside = true
        await panel.pin(3)
        XCTAssertEqual(panel.visibleRowIDs, [2, 3])
        showPair(pinned: true)
        XCTAssertEqual(panel.visibleRowIDs, [2, 3], "a pin from the phone waits for the pointer to leave")
    }

    func testTheKeyboardFollowsTheFrozenOrder() {
        showFour()
        panel.pointerInside = true
        panel.panelCursor = 2
        show([chat(10, "waits", minutesAgo: 30, state: .waiting, pendingMinutesAgo: 5),
              chat(1, "pinned", minutesAgo: 60, pinned: true),
              chat(2, "two", minutesAgo: 3), chat(3, "three", minutesAgo: 0)])
        panel.movePanelCursor(1)
        XCTAssertEqual(panel.panelCursor, 3)
        panel.movePanelCursor(-1)
        panel.movePanelCursor(-1)
        XCTAssertEqual(panel.panelCursor, 1)
        XCTAssertEqual(panel.rowID(atShortcut: 4), 3)
    }

    func testTheOwnersOwnWritesApplyAtOnce() async {
        showFour()
        panel.pointerInside = true
        await panel.pin(3)
        XCTAssertEqual(panel.visibleRowIDs, [10, 1, 2, 3], "nothing moves before the engine took it")
        // The engine's list comes later, with another chat's update in it.
        let pinned = [chat(10, "waits", minutesAgo: 30, state: .waiting, pendingMinutesAgo: 5),
                      chat(1, "pinned", minutesAgo: 0), chat(2, "two", minutesAgo: 1),
                      chat(3, "three", minutesAgo: 2, pinned: true)]
        show(pinned)
        XCTAssertEqual(panel.sections.map { $0.items.map(\.id) }, [[10], [3, 1], [2]], "only the owner's row moves")

        XCTAssertTrue(panel.deleteWithUndo(2))
        XCTAssertEqual(panel.visibleRowIDs, [10, 3, 1])
        panel.undoPendingDelete()
        XCTAssertEqual(panel.visibleRowIDs, [10, 3, 1, 2])
    }

    func testUndoBringsBackAChatDeletedBeforeThePointerCame() {
        showFour()
        XCTAssertTrue(panel.deleteWithUndo(2))
        panel.pointerInside = true
        panel.undoPendingDelete()
        XCTAssertEqual(panel.visibleRowIDs, [10, 1, 2, 3])
    }

    /// The window resigned key, closed or hid with the pointer still over the panel: no exit event ever comes.
    func testFreezeEndsWithoutPointerExit() {
        showFour()
        panel.pointerInside = true
        show([chat(2, "two", minutesAgo: 3), chat(3, "three", minutesAgo: 0), chat(20, "new", minutesAgo: 1)])
        XCTAssertEqual(panel.visibleRowIDs, [2, 3])
        panel.releaseFreeze()
        XCTAssertEqual(panel.visibleRowIDs, [3, 20, 2])
        XCTAssertFalse(panel.pointerInside, "the next pointer move over the panel freezes it again")
        panel.pointerInside = true
        show([chat(2, "two", minutesAgo: 0), chat(3, "three", minutesAgo: 1), chat(20, "new", minutesAgo: 2)])
        XCTAssertEqual(panel.visibleRowIDs, [3, 20, 2])
    }

    /// The engine restarts under the pointer: the list goes stale, then arrives again in full.
    func testAnEngineRestartKeepsTheFrozenOrder() {
        showFour()
        panel.pointerInside = true
        panel.list.store.apply(.resync)
        XCTAssertEqual(panel.visibleRowIDs, [10, 1, 2, 3])
        show([chat(3, "three", minutesAgo: 0), chat(2, "two", minutesAgo: 1),
              chat(1, "pinned", minutesAgo: 60, pinned: true),
              chat(10, "waits", minutesAgo: 30, state: .waiting, pendingMinutesAgo: 5)])
        XCTAssertEqual(panel.visibleRowIDs, [10, 1, 2, 3])
    }

    /// The level is a project's id, so it belongs to one database: Start fresh's new one, and one with no scope, start
    /// at All chats.
    func testTheLevelIsRememberedForItsDatabaseOnly() throws {
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        func open(_ scope: String?) -> ChatPanelModel {
            ChatPanelModel(list: ChatListModel(client: RecordingChatClient()), workspace: scope, defaults: defaults)
        }
        let old = open("/tmp/a.db@1")
        old.selectLevel(.project(1))
        old.olderExpanded = true
        XCTAssertEqual(open("/tmp/a.db@1").level, .project(1))
        XCTAssertTrue(open("/tmp/a.db@1").olderExpanded)
        XCTAssertEqual(open("/tmp/a.db@2").level, .all)

        let before = Set(defaults.dictionaryRepresentation().keys)
        let unscoped = open(nil)
        unscoped.selectLevel(.project(1))
        unscoped.olderExpanded = true
        XCTAssertEqual(unscoped.level, .project(1), "works for this open")
        XCTAssertEqual(Set(defaults.dictionaryRepresentation().keys), before, "nothing is written")
        XCTAssertEqual(open(nil).level, .all)
    }

    /// The pointer rested over the panel before the first list came: the list shows, and the next move freezes it.
    func testAListThatWasNotThereIsNotFrozenEmpty() {
        panel = ChatPanelModel(list: ChatListModel(client: RecordingChatClient()), workspace: "/tmp/acme.db",
                               defaults: UserDefaults(suiteName: suite) ?? .standard)
        panel.now = { self.now }
        panel.pointerInside = true
        showFour()
        XCTAssertEqual(panel.visibleRowIDs, [10, 1, 2, 3])
        panel.pointerInside = true
        show([chat(2, "two", minutesAgo: 5), chat(3, "three", minutesAgo: 0)])
        XCTAssertEqual(panel.visibleRowIDs, [2, 3])
    }

    func testMidnightUnderThePointerMovesNothingToOlder() {
        showFour()
        panel.pointerInside = true
        panel.now = { self.now.addingTimeInterval(30 * 86_400) }
        XCTAssertEqual(panel.sections.map(\.kind), [.waiting, .pinned, .recent])
        panel.releaseFreeze()
        XCTAssertEqual(panel.sections.map(\.kind), [.waiting, .pinned, .older])
    }

    // MARK: - The row's and the card's words

    func testARowCountsHelpersOnlyWhileItAnswers() {
        func counts(_ state: ChatList.State, helpers: Int, artifacts: Int) -> ChatRowCounts {
            ChatRowCounts(ChatList.Conversation(id: 1, title: "T", updatedAt: now, state: state,
                                                artifactCount: artifacts, agentsRunning: helpers))
        }
        XCTAssertEqual(counts(.answering, helpers: 2, artifacts: 3).labels, ["2 helpers working", "3 artifacts"])
        XCTAssertEqual(counts(.answering, helpers: 1, artifacts: 1).labels, ["1 helper working", "1 artifact"])
        XCTAssertEqual(counts(.read, helpers: 2, artifacts: 1).labels, ["1 artifact"],
                       "a turn that was given up can leave its helpers' count behind")
        XCTAssertEqual(counts(.waiting, helpers: 2, artifacts: 0).labels, [])
    }

    func testAWaitingCardSaysWhatWaitsAndForHowLong() {
        let full = ChatWaitingCardContent(chat(1, "T", minutesAgo: 1, state: .waiting, pendingMinutesAgo: 3),
                                          answered: false, now: now)
        XCTAssertEqual(full.line, "Send a message")
        XCTAssertEqual(full.age, "3m")
        XCTAssertTrue(full.offersOpen)

        let olderEngine = ChatWaitingCardContent(
            ChatList.Conversation(id: 1, title: "", updatedAt: now, state: .waiting, pendingTool: "send_slack_message"),
            answered: false, now: now)
        XCTAssertEqual(olderEngine.title, "New Chat")
        XCTAssertEqual(olderEngine.line, ReactionToolCatalog.info(for: "send_slack_message")?.title)
        XCTAssertNil(olderEngine.age)

        let unknown = ChatWaitingCardContent(
            ChatList.Conversation(id: 1, title: "T", updatedAt: now, state: .waiting, pendingTool: "acme_tool"),
            answered: false, now: now)
        XCTAssertEqual(unknown.line, "Waiting for approval", "never a raw tool id")

        let answered = ChatWaitingCardContent(chat(1, "T", minutesAgo: 0, state: .answering), answered: true, now: now)
        XCTAssertFalse(answered.offersOpen)
        XCTAssertEqual(answered.line, "Answering…")
        XCTAssertNil(answered.age)
    }

    func testTheCardDrawsOpenThenAnswered() throws {
        let conv = chat(1, "Vendor comparison", minutesAgo: 1, state: .waiting, pendingMinutesAgo: 3)
        var opened = 0
        let card = ChatWaitingCard(content: ChatWaitingCardContent(conv, answered: false, now: now), isSelected: false) {
            opened += 1
        }
        try card.inspect().find(button: "Open").tap()
        XCTAssertEqual(opened, 1)
        XCTAssertThrowsError(try card.inspect().find(text: "Answered"))
        XCTAssertEqual(try card.inspect().findAll(ViewType.Button.self).count, 1, "no approve, no reject")

        let done = ChatWaitingCard(content: ChatWaitingCardContent(conv, answered: true, now: now), isSelected: false) {}
        XCTAssertNoThrow(try done.inspect().find(text: "Answered"))
        XCTAssertThrowsError(try done.inspect().find(button: "Open"))
    }
}
