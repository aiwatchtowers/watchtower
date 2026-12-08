import XCTest
import Observation
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport
import WatchtowerInterface
import ViewInspector

/// Home's snapshot lives on AppState: a read started on Home lands even after
/// the owner switched tabs, and coming back shows it without reading again.
@MainActor
final class HomeCenterSurvivesNavigationTests: XCTestCase {
    func testSnapshotLandsAfterNavigatingAway() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let appState = AppState.isolated()
        appState.databaseManager = manager
        appState.selectedDestination = .home
        appState.homeCenter.beginReading(pool: manager.dbPool)
        defer { appState.homeCenter.endReading() }
        appState.selectedDestination = .targets
        XCTAssertNil(appState.homeCenter.snapshot)

        let landed = expectation(description: "snapshot landed")
        func check() {
            if appState.homeCenter.snapshot != nil {
                landed.fulfill()
                return
            }
            withObservationTracking { _ = appState.homeCenter.snapshot } onChange: {
                Task { @MainActor in check() }
            }
        }
        check()
        await fulfillment(of: [landed], timeout: 5)
        let reads = appState.homeCenter.todayReads

        appState.selectedDestination = .home
        XCTAssertNotNil(appState.homeCenter.snapshot)
        XCTAssertEqual(appState.homeCenter.todayReads, reads)
    }

    /// Home's Dismiss run lives on `HomeInboxCenter` (app-wide): the owner
    /// starts it, leaves Home (the view goes), the steps finish, and Home
    /// shown again draws the run's result.
    func testDismissSurvivesNavigation() async throws {
        let now = Date()
        var cards: [Card] = []
        for (id, days) in [(Int64(1), 40.0), (2, 50)] {
            var card = try InboxListFeeds.olderApproval("a\(id)", title: "Create target “Old \(id)”")
            card.stamp = ISO8601DateFormatter().string(from: now.addingTimeInterval(-days * 86400))
            cards.append(card)
        }
        var feed = InboxListFeeds.counted(InboxListFeeds.feed(cards: cards))
        feed.builtAt = ISO8601DateFormatter().string(from: now)
        var gates: [CheckedContinuation<Void, Never>] = []
        var steps: [HomeDismissStep] = [.done, .failed]
        let center = HomeInboxCenter(
            readFeed: { feed }, readRecords: { _ in [:] }, send: { _ in nil },
            readFresh: { feed },
            reject: { _ in
                await withCheckedContinuation { gates.append($0) }
                return steps.removeFirst()
            },
            refreshAfterDismiss: {})
        await center.refresh()
        await center.planDismiss()

        // On Home: the dialog's Dismiss starts the run, as the view's button does.
        var home: HomeWaitingZoneView? = HomeWaitingZoneView(
            state: center.state(now: now), view: .older, onView: { _ in }, onAct: { _ in }, onOpen: { _ in },
            onRetry: {}, dismiss: center.dismiss, onConfirmDismiss: center.startDismiss)
        XCTAssertNotNil(home)
        home?.onConfirmDismiss(center.dismiss.confirm ?? [])
        let firstHeld = await settles { !gates.isEmpty }
        XCTAssertTrue(firstHeld, "the run sent its first reject")

        // Away: the view is gone; the run goes on.
        home = nil
        XCTAssertEqual(center.dismiss.progressDone, 0)
        gates.removeFirst().resume()
        let secondHeld = await settles { !gates.isEmpty }
        XCTAssertTrue(secondHeld, "the run sent its second reject")
        XCTAssertEqual(center.dismiss.progressDone, 1)
        gates.removeFirst().resume()
        let finished = await settles { center.dismiss.progressDone == nil }
        XCTAssertTrue(finished, "the run finished")

        // Back on Home: the result is there.
        XCTAssertEqual(center.dismiss.resultLine, "Dismissed 1 of 2. 1 couldn't be dismissed.")
        let back = HomeWaitingZoneView(
            state: center.state(now: now), view: .older, onView: { _ in }, onAct: { _ in }, onOpen: { _ in },
            onRetry: {}, dismiss: center.dismiss)
        XCTAssertNoThrow(try back.inspect().find(text: "Dismissed 1 of 2. 1 couldn't be dismissed."))
    }
}
