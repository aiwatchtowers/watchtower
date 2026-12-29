import CryptoKit
import XCTest
import UserNotifications
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

@MainActor
final class AutomationPushNotifierTests: XCTestCase {
    /// Notices and marks in the order they happened.
    private var events: [String] = []
    private var notices: [AutomationPushNotifier.Notice] = []
    private var marked: [String] = []
    private var markFails = false

    private let folder = "/w/acme-app/.watchtower/automations"

    private func makeNotifier() -> AutomationPushNotifier {
        AutomationPushNotifier { [weak self] notice in
            self?.notices.append(notice)
            self?.events.append("notice")
        }
    }

    private func mark(_ path: String, _ generation: Int64) throws {
        if markFails { throw CLIRunnerError.nonZeroExit(code: 1, stderr: "database is locked") }
        marked.append("\((path as NSString).lastPathComponent)@\(generation)")
        events.append("mark")
    }

    private func notify(
        _ notifier: AutomationPushNotifier, _ recipes: [PushStatusFixture], queuedAt: [String: String] = [:]
    ) async throws {
        await notifier.notify(try PushStatusFixture.decoded(recipes), queuedAt: queuedAt) { try self.mark($0, $1) }
    }

    /// First 12 hex digits of the path's SHA-256, computed here by hand.
    private func hash(_ path: String) -> String {
        String(SHA256.hash(data: Data(path.utf8)).map { String(format: "%02x", $0) }.joined().prefix(12))
    }

    func testOneNoticePerGeneration() async throws {
        let notifier = makeNotifier()
        let path = "\(folder)/a.md"
        try await notify(notifier, [.refused(path)])
        XCTAssertEqual(notices.map(\.key), ["automation.not_pushed:\(hash(path)):refused_hook:1"])
        XCTAssertEqual(marked, ["a.md@1"])

        // Marked: Go says needs_notice false.
        var told = PushStatusFixture.refused(path)
        told.needsNotice = false
        try await notify(notifier, [told])
        XCTAssertEqual(notices.count, 1)

        // The owner saved a new version, refused again.
        try await notify(notifier, [.refused(path, generation: 2)])
        XCTAssertEqual(notices.last?.key, "automation.not_pushed:\(hash(path)):refused_hook:2")
        XCTAssertEqual(notices.count, 2)
        XCTAssertEqual(marked, ["a.md@1", "a.md@2"])
    }

    func testStatesThatNeedNobodyAreSilent() async throws {
        var edited = PushStatusFixture(path: "\(folder)/edited.md", state: "")
        edited.hasBanner = true
        var parked = PushStatusFixture.refused("\(folder)/new.md", "parked")
        parked.hasBanner = true
        try await notify(makeNotifier(), [
            PushStatusFixture(path: "\(folder)/a.md"), PushStatusFixture(path: "\(folder)/b.md", state: "waiting_network"),
            PushStatusFixture(path: "\(folder)/c.md", state: "pushed"), edited, parked
        ])
        XCTAssertEqual(notices, [])
        XCTAssertEqual(marked, [])
    }

    func testOneNoticePerFolderForRemoteAndSetup() async throws {
        for state in ["refused_remote", "refused_setup"] {
            notices = []
            marked = []
            let paths = ["c", "a", "b"].map { "\(folder)/\($0).md" }
            let queued = [paths[0]: "2026-10-01T09:00:02Z", paths[1]: "2026-10-01T09:00:03Z",
                          paths[2]: "2026-10-01T09:00:01Z"]
            try await notify(makeNotifier(), paths.map { .refused($0, state, generation: 4) }, queuedAt: queued)
            XCTAssertEqual(notices.map(\.key), ["automation.not_pushed:folder:1:\(state):\(hash(paths[2])):4"],
                           "the oldest queued recipe names it")
            XCTAssertEqual(Set(marked), ["a.md@4", "b.md@4", "c.md@4"])
            XCTAssertTrue(try XCTUnwrap(notices.first).body.contains("acme-app"))
        }
    }

    /// The hook's and the conflict's reasons are the recipe's own, not the folder's.
    func testHookAndConflictAreOneNoticeEach() async throws {
        try await notify(makeNotifier(), [
            .refused("\(folder)/a.md"), .refused("\(folder)/b.md"), .refused("\(folder)/c.md", "conflict")
        ])
        XCTAssertEqual(notices.count, 3)
    }

    func testTwoFoldersAreTwoNotices() async throws {
        var other = PushStatusFixture.refused("/w/other/.watchtower/automations/a.md", "refused_remote")
        other.folderID = 2
        try await notify(makeNotifier(), [.refused("\(folder)/a.md", "refused_remote"), other])
        XCTAssertEqual(notices.count, 2)
    }

    func testTheBodyHasNoHookOutput() async throws {
        for state in ["refused_hook", "conflict", "refused_remote", "refused_setup"] {
            for op in ["write", "delete"] {
                notices = []
                var recipe = PushStatusFixture.refused("\(folder)/a.md", state)
                recipe.op = op
                try await notify(makeNotifier(), [recipe])
                let body = try XCTUnwrap(notices.first).body
                XCTAssertTrue(body.contains("Morning digest"), "\(state): the recipe is named")
                XCTAssertFalse(body.contains("secret hook output"), state)
                XCTAssertFalse(body.contains("check said"), state)
            }
        }
        XCTAssertEqual(AutomationPushNotifier.title, "Automation not pushed")
    }

    /// Sign-in fixed, broken again two days later: Go cleared the mark with
    /// the new save, so the row asks again and its key is another one.
    func testANewFailureInTheSameFolderGetsANewKey() async throws {
        let notifier = makeNotifier()
        let path = "\(folder)/a.md"
        try await notify(notifier, [.refused(path, "refused_remote")])
        try await notify(notifier, [PushStatusFixture(path: path, state: "pushed")])
        try await notify(notifier, [.refused(path, "refused_remote", generation: 2)])
        XCTAssertEqual(notices.count, 2)
        XCTAssertEqual(Set(notices.map(\.key)).count, 2)
    }

    func testARowJoiningANotifiedFolderIsOnlyMarked() async throws {
        var told = PushStatusFixture.refused("\(folder)/a.md", "refused_remote")
        told.needsNotice = false
        try await notify(makeNotifier(), [told, .refused("\(folder)/b.md", "refused_remote")])
        XCTAssertEqual(notices, [])
        XCTAssertEqual(marked, ["b.md@1"])
    }

    /// One of the folder's marks failed and the row that named its notice is
    /// gone since: the owner knows about the other one, which is only marked.
    func testAMarkThatFailedForOneOfAFolderIsNoSecondNotice() async throws {
        for state in ["refused_remote", "refused_setup"] {
            (notices, marked) = ([], [])
            let notifier = makeNotifier()
            let first = PushStatusFixture.refused("\(folder)/a.md", state), other = PushStatusFixture.refused("\(folder)/b.md", state)
            markFails = true
            try await notify(notifier, [first, other])
            XCTAssertEqual(notices.count, 1)
            markFails = false
            try await notify(notifier, [PushStatusFixture(path: first.path, state: "pushed"), other])
            XCTAssertEqual(notices.count, 1, state)
            XCTAssertEqual(marked, ["b.md@1"])

            // Saved again and refused again: that is news.
            try await notify(notifier, [.refused(other.path, state, generation: 2)])
            XCTAssertEqual(notices.count, 2, state)
        }
    }

    /// A retry of the same save is refused for another reason: Go cleared the
    /// mark for exactly that, so the owner hears the new reason, also when
    /// the old one comes back.
    func testANewStateOfTheSameSaveIsNews() async throws {
        let path = "\(folder)/a.md"
        for states in [["refused_setup", "refused_remote", "refused_setup"], ["refused_hook", "conflict", "refused_hook"],
                       ["refused_hook", "refused_remote", "conflict"]] {
            (notices, marked) = ([], [])
            let notifier = makeNotifier()
            for state in states { try await notify(notifier, [.refused(path, state)]) }
            XCTAssertEqual(notices.count, 3, "\(states)")
            XCTAssertEqual(marked, ["a.md@1", "a.md@1", "a.md@1"])
        }
    }

    /// The phone hears each key once, so a new reason for the same save needs
    /// a key of its own; the same reason told again (a relaunch) needs none.
    func testThePhoneHearsANewStateOfTheSameSave() async throws {
        let path = "\(folder)/a.md"
        for (states, heard) in [(["refused_hook", "conflict"], 2), (["refused_hook", "refused_hook"], 1)] {
            let emitter = RecordingNoticeEmitter(), center = RecordingNotificationCenter()
            let service = NotificationService(routes: TestNotificationRoutes().store, center: center, emitter: emitter)
            for state in states {
                try await notify(AutomationPushNotifier(send: service.sendAutomationNotPushed), [.refused(path, state)])
                await service.emitsSettled()
            }
            XCTAssertEqual(emitter.emits.count, heard, "\(states)")
            XCTAssertEqual(center.requests.count, 2, "\(states)")
        }
    }

    /// The Mac banner's place for each step of `steps`, one notice a step.
    private func banners(_ steps: [[PushStatusFixture]]) async throws -> [String] {
        let emitter = RecordingNoticeEmitter(), center = RecordingNotificationCenter()
        let service = NotificationService(routes: TestNotificationRoutes().store, center: center, emitter: emitter)
        let notifier = AutomationPushNotifier(send: service.sendAutomationNotPushed)
        for step in steps {
            try await notify(notifier, step)
            await service.emitsSettled()
        }
        XCTAssertEqual(emitter.emits.count, steps.count, "the phone hears each")
        XCTAssertEqual(center.requests.count, steps.count)
        return center.requests.map(\.identifier)
    }

    /// The reason changed: the Mac's banner is replaced, as the old one would
    /// open the wrong place, while the phone hears both.
    func testANewReasonReplacesTheMacBanner() async throws {
        let path = "\(folder)/a.md"
        let own = try await banners([[.refused(path)], [.refused(path, "conflict")],
                                     [.refused(path, "conflict", generation: 2)]])
        XCTAssertEqual(own[0], own[1])
        XCTAssertNotEqual(own[1], own[2], "another save is another banner")
        // A folder has one banner, whatever the reason and the save.
        let wide = try await banners([[.refused(path, "refused_remote")], [.refused(path, "refused_setup")],
                                      [.refused(path, "refused_setup", generation: 2)]])
        XCTAssertEqual(Set(wide).count, 1)
        XCTAssertNotEqual(own[0], wide[0])
    }

    /// The folder's banner speaks for every recipe in it, so one recipe's own
    /// notice does not take its place; the folder's next one does.
    func testARecipesNoticeKeepsTheFoldersBanner() async throws {
        let a = "\(folder)/a.md", b = "\(folder)/b.md"
        var other = PushStatusFixture.refused("/w/other/.watchtower/automations/a.md", "refused_remote")
        other.folderID = 2
        let places = try await banners([
            [.refused(a, "refused_remote"), .refused(b, "refused_remote")],
            [.refused(a, "conflict")],
            [.refused(b, "refused_remote", generation: 2)],
            [other]
        ])
        XCTAssertNotEqual(places[0], places[1])
        XCTAssertEqual(places[0], places[2])
        XCTAssertNotEqual(places[0], places[3], "another folder")
        // Twelve hex digits name a recipe there, so no recipe's banner can be a folder's.
        XCTAssertEqual(places[0], "automation.not_pushed:folder:1")
        XCTAssertEqual(places[1], "automation.not_pushed:\(hash(a)):1")
    }

    /// The app dies between the notice and the mark: the next launch's notice
    /// has the same key, so it takes the first one's place.
    func testMarksAfterTheNoticeIsEmitted() async throws {
        let recipe = PushStatusFixture.refused("\(folder)/a.md")
        markFails = true
        let first = makeNotifier()
        try await notify(first, [recipe])
        XCTAssertEqual(events, ["notice"])
        // The same app: the mark alone is tried again.
        markFails = false
        try await notify(first, [recipe])
        XCTAssertEqual(events, ["notice", "mark"])
        // Another launch, the mark never having landed.
        try await notify(makeNotifier(), [recipe])
        XCTAssertEqual(events, ["notice", "mark", "notice", "mark"])
        XCTAssertEqual(Set(notices.map(\.key)).count, 1)
    }

    // MARK: - The click

    func testAClickOpensItsPlace() async throws {
        let expected: [(String, AutomationPushPlace)] = [
            ("refused_hook", .card), ("refused_setup", .card), ("conflict", .compare), ("refused_remote", .projectSetup)
        ]
        for (state, place) in expected {
            notices = []
            let path = "\(folder)/a.md"
            var recipe = PushStatusFixture.refused(path, state)
            recipe.workbenchID = 3
            try await notify(makeNotifier(), [recipe])
            let notice = try XCTUnwrap(notices.first)
            XCTAssertEqual(notice.place, place, state)

            // Through the click of a second copy of the app too: the same request.
            let info = AutomationPushNotifier.userInfo(notice)
            let wire = NotificationForwarding.encode(actionID: UNNotificationDefaultActionIdentifier, userInfo: info)
            let forwarded = try XCTUnwrap(wire.flatMap(NotificationForwarding.decode)).userInfo
            for userInfo in [info as [AnyHashable: Any], forwarded] {
                XCTAssertEqual(NotificationDelegate.automationPushTarget(userInfo),
                               AutomationPushTarget(place: place, path: path, automationID: 6, workbenchID: 3))
            }
        }
    }

    func testAClickWithoutItsKeysOpensTheTab() async {
        let appState = AppState.isolated()
        await NotificationDelegate.route(actionID: UNNotificationDefaultActionIdentifier,
                                         userInfo: ["type": AutomationPushNotifier.pushType],
                                         appState: appState, forwarded: false) { _ in true }
        XCTAssertEqual(appState.selectedDestination, .automations)
        XCTAssertNil(NotificationDelegate.automationPushTarget(["place": "somewhere", "recipePath": "/w/a.md"]))
    }

    /// The Automations page takes the request when it opens: the recipe's
    /// card, the comparison, or the card of a recipe deleted here.
    func testThePageTakesTheRequest() async throws {
        let (pool, dbPath) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: dbPath) }
        let vm = AutomationsViewModel(dbPool: pool, cli: AutomationsCLI(runner: UnresolvedCLIRunner()))
        defer { vm.stop() }
        vm.pendingPushRequest = AutomationPushRequest(path: "/w/a.md", automationID: 6, workbenchID: 1, place: .card)
        vm.consumePendingPushRequest()
        XCTAssertNil(vm.pendingPushRequest)
        XCTAssertEqual(vm.panel, .card(6))

        vm.pendingPushRequest = AutomationPushRequest(path: "/w/b.md", automationID: 7, workbenchID: 1, place: .compare)
        vm.consumePendingPushRequest()
        XCTAssertEqual(vm.panel, .compare(path: "/w/b.md", workbenchID: 1))

        vm.pendingPushRequest = AutomationPushRequest(path: "/w/c.md", automationID: 0, workbenchID: 1, place: .card)
        vm.consumePendingPushRequest()
        XCTAssertNil(vm.pendingPushRequest)
        XCTAssertEqual(vm.panel, .deletedRecipe("/w/c.md"))
        XCTAssertNil(vm.selectedID)
    }

    /// A deleted recipe's card stays until its statuses were read and it is
    /// not among those that wait; then the list's first row takes its place.
    func testADeletedRecipesCardGoesWithItsRow() async throws {
        let (pool, dbPath) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: dbPath) }
        let vm = AutomationsViewModel(dbPool: pool, cli: AutomationsCLI(runner: UnresolvedCLIRunner()))
        defer { vm.stop() }
        vm.toggleSection(AutomationListSections.workbenchID(1))
        defer { if vm.collapse.collapsed.contains(AutomationListSections.workbenchID(1)) {
            vm.toggleSection(AutomationListSections.workbenchID(1))
        } }
        vm.showDeletedRecipe(path: "/w/c.md", workbenchID: 1)
        XCTAssertFalse(vm.collapse.collapsed.contains(AutomationListSections.workbenchID(1)), "its group opens")
        vm.autoSelect(first: 6)
        XCTAssertEqual(vm.panel, .deletedRecipe("/w/c.md"), "nothing was read yet")
        vm.autoSelect(first: 6, deleted: ["/w/c.md"])
        XCTAssertEqual(vm.panel, .deletedRecipe("/w/c.md"))
        vm.autoSelect(first: 6, deleted: [])
        XCTAssertEqual(vm.panel, .card(6))
    }
}
