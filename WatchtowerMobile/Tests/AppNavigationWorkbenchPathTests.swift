import SwiftUI
import XCTest
@testable import WatchtowerMobile

/// The typed Workbench path and its two column views (iPhone Duo spec §2, §4): the list column holds at most the
/// workbench, the detail column the rest, both read and written over the one `workbenchPath`.
@MainActor
final class AppNavigationWorkbenchPathTests: XCTestCase {
    private let w1 = WorkbenchScreen.workbench(WorkbenchRoute(id: 1))
    private let w2 = WorkbenchScreen.workbench(WorkbenchRoute(id: 2))
    private let target = WorkbenchScreen.target(BoardTargetRoute(id: 5))
    private let session = WorkbenchScreen.session(SessionRoute(id: 7))
    private let ask = WorkbenchScreen.ask(AskRoute(id: 9))

    func testListHoldsTheWorkbenchAndDetailTheRest() {
        let navigation = AppNavigation()
        navigation.workbenchPath = [w1, target, session]
        XCTAssertEqual(navigation.workbenchListPath, [w1])
        XCTAssertEqual(navigation.workbenchDetailPath, [target, session])
    }

    func testNoWorkbenchPrefixIsAllDetail() {
        let navigation = AppNavigation()
        navigation.workbenchPath = [session]
        XCTAssertEqual(navigation.workbenchListPath, [])
        XCTAssertEqual(navigation.workbenchDetailPath, [session])
    }

    /// "‹" back to the workbench list keeps what is open on the right.
    func testBackToListKeepsDetail() {
        let navigation = AppNavigation()
        navigation.workbenchPath = [w1, target, session]
        navigation.workbenchListPath = []
        XCTAssertEqual(navigation.workbenchPath, [target, session])
    }

    /// Another workbench in the left column empties the right one.
    func testOtherWorkbenchEmptiesDetail() {
        let navigation = AppNavigation()
        navigation.workbenchPath = [w1, target, session]
        navigation.workbenchListPath = [w2]
        XCTAssertEqual(navigation.workbenchPath, [w2])
    }

    /// The same workbench written back (a stack re-asserting its path) keeps the right column.
    func testSameWorkbenchKeepsDetail() {
        let navigation = AppNavigation()
        navigation.workbenchPath = [w1, target]
        navigation.workbenchListPath = [w1]
        XCTAssertEqual(navigation.workbenchPath, [w1, target])
    }

    /// The detail's setter reads the prefix when it writes, so a pop landing after the left column changed cannot
    /// bring back the old workbench.
    func testDetailSetReadsPrefixAtSetTime() {
        let navigation = AppNavigation()
        navigation.workbenchPath = [w1, target]
        navigation.workbenchListPath = [w2]
        navigation.workbenchDetailPath = [ask]
        XCTAssertEqual(navigation.workbenchPath, [w2, ask])
    }

    func testScreenCastsAPlainRoute() {
        XCTAssertEqual(WorkbenchScreen(SessionRoute(id: 3)), .session(SessionRoute(id: 3)))
        XCTAssertEqual(WorkbenchScreen(WorkbenchRoute(id: 4)), .workbench(WorkbenchRoute(id: 4)))
        XCTAssertEqual(WorkbenchScreen(BoardTargetRoute(id: 5)), .target(BoardTargetRoute(id: 5)))
        XCTAssertEqual(WorkbenchScreen(AskRoute(id: 6)), .ask(AskRoute(id: 6)))
        let chat = SessionChatRoute(sessionID: 1, agentID: nil, toolUseID: nil)
        XCTAssertEqual(WorkbenchScreen(chat), .sessionChat(chat))
        XCTAssertEqual(WorkbenchScreen(WorkbenchScreen.setup(workbenchID: 2)), .setup(workbenchID: 2), "a screen stays itself")
        XCTAssertNil(WorkbenchScreen(UsageRoute()))
    }

    /// An alert's screen with a workbench under it in the list column is still the alert, and stays it after "‹"
    /// back to the list: its depth is the detail's, not the whole path's (2 here, against the alert's 1).
    func testBackToListKeepsAlert() {
        let navigation = AppNavigation()
        let alert = AlertDestination.ask(hubID: "hub-a", askID: 9)
        navigation.show(alert)
        XCTAssertEqual(navigation.workbenchPath, [ask])
        navigation.workbenchPath = [w1, ask]
        XCTAssertEqual(navigation.alertOnScreen, alert, "the workbench in the list column does not count")
        navigation.workbenchListPath = []
        XCTAssertEqual(navigation.workbenchPath, [ask])
        XCTAssertEqual(navigation.alertOnScreen, alert)
    }

    /// Another screen in the alert's place (a list row's `open`) ends it for good, so a new alert for it banners
    /// again; a screen pushed over it hides it only until the pop back.
    func testReplacedDetailEndsTheAlert() {
        let navigation = AppNavigation()
        let alert = AlertDestination.ask(hubID: "hub-a", askID: 9)
        navigation.show(alert)
        navigation.workbenchDetailPath = [ask, session]
        XCTAssertNil(navigation.alertOnScreen, "covered by the session")
        navigation.workbenchDetailPath = [ask]
        XCTAssertEqual(navigation.alertOnScreen, alert, "back on top")
        navigation.open(BoardTargetRoute(id: 5), in: .workbench)
        XCTAssertEqual(navigation.workbenchPath, [target])
        XCTAssertNil(navigation.alertOnScreen, "the target took the ask's place")
        XCTAssertNil(navigation.openedAlert)
        navigation.workbenchPath = [ask]
        XCTAssertNil(navigation.alertOnScreen, "the same ask pushed again later is not the alert's")
    }

    /// A notification tap opens its item with the tab's list overlay closed, not under it.
    func testShowClosesTheListOverlay() {
        let navigation = AppNavigation()
        navigation.listOverlay = [.workbench, .chats, .inbox]
        navigation.show(.ask(hubID: "hub-a", askID: 9))
        XCTAssertEqual(navigation.listOverlay, [.chats, .inbox])
        navigation.show(conversation: 4)
        XCTAssertEqual(navigation.listOverlay, [.inbox])
        navigation.show(.notice(hubID: "hub-a", deeplink: ""))
        XCTAssertFalse(navigation.listOverlay.contains(navigation.tab))
    }

    /// The Apps tab has no list column: `open` there changes nothing.
    func testOpenInAppsChangesNothing() {
        let navigation = AppNavigation()
        navigation.listOverlay = [.apps]
        navigation.open(AppsRoute.recordings, in: .apps)
        XCTAssertTrue(navigation.appsPath.isEmpty)
    }

    /// `open` replaces the detail and closes the tab's list overlay; `isOpen` reads what it opened.
    func testOpenReplacesDetailAndClosesOverlay() {
        let navigation = AppNavigation()
        navigation.workbenchPath = [w1, target, session]
        navigation.listOverlay = [.workbench, .chats]
        navigation.open(AskRoute(id: 9), in: .workbench)
        XCTAssertEqual(navigation.workbenchPath, [w1, ask])
        XCTAssertEqual(navigation.listOverlay, [.chats], "only the tab's own overlay closes")
        XCTAssertTrue(navigation.isOpen(AskRoute(id: 9), in: .workbench))
        XCTAssertTrue(navigation.isOpen(WorkbenchRoute(id: 1), in: .workbench))
        XCTAssertFalse(navigation.isOpen(BoardTargetRoute(id: 5), in: .workbench))

        navigation.open(WorkbenchRoute(id: 2), in: .workbench)
        XCTAssertEqual(navigation.workbenchPath, [w2], "a workbench opens in the list column")

        navigation.open(ChatRoute(id: 4), in: .chats)
        XCTAssertEqual(navigation.chatsPath, [ChatRoute(id: 4)])
        XCTAssertTrue(navigation.isOpen(ChatRoute(id: 4), in: .chats))
        XCTAssertFalse(navigation.isOpen(ChatRoute(id: 5), in: .chats))
    }

    /// The Inbox's opened route is kept beside its opaque path and goes once the path is empty.
    func testInboxOpenedFollowsThePath() {
        let navigation = AppNavigation()
        navigation.open(UsageRoute(), in: .inbox)
        XCTAssertEqual(navigation.inboxPath.count, 1)
        XCTAssertEqual(navigation.inboxOpened, AnyHashable(UsageRoute()))
        XCTAssertTrue(navigation.isOpen(UsageRoute(), in: .inbox))
        navigation.inboxPath = NavigationPath()
        XCTAssertNil(navigation.inboxOpened)
        XCTAssertFalse(navigation.isOpen(UsageRoute(), in: .inbox))
    }

    func testResetStacksEmptiesTheOverlay() {
        let navigation = AppNavigation()
        navigation.listOverlay = [.inbox]
        navigation.workbenchPath = [w1, target]
        navigation.resetStacks()
        XCTAssertTrue(navigation.listOverlay.isEmpty)
        XCTAssertTrue(navigation.workbenchPath.isEmpty)
    }
}
