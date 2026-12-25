import AppKit
import GRDB
import SwiftUI
import UserNotifications
import ViewInspector
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The Meetings tab without a calendar, before its state is known, and when a
/// read fails; and what happens there to a link and to a sign-in.
@MainActor
final class MeetingsNoCalendarViewTests: XCTestCase {
    private static let connectLine = "Connect a calendar to see your meetings here."
    private static let connectScreen = "Connect Google Calendar"
    private static let recording = "Acme launch review"
    private static let event = "Acme roadmap sync"

    private var window: NSWindow?
    private let pause = HeldPause()
    private let screen = Screen()

    override func tearDown() async throws {
        window?.close()
        window = nil
        pause.finish()
    }

    // MARK: Links

    /// Nothing is known of the calendars yet: the link waits for the word.
    func testLinkBeforeStatusOpensOnceConnected() async throws {
        let app = try await makeApp(calendar: true, readsAccounts: false)
        let tab = host(app)
        app.state.pendingCalendarEventID = "evt-acme"
        await pause.untilHeld()
        await turnOfTheMainQueue()
        XCTAssertEqual(app.state.pendingCalendarEventID, "evt-acme")
        XCTAssertFalse(isRecordingPaneShown(in: tab))

        app.state.initCalendarAccounts(dbPool: app.pool)
        await until("the event is open", in: tab) { self.isRecordingPaneShown(in: tab) }
        XCTAssertNil(app.state.pendingCalendarEventID)
    }

    /// The account is there before the sign-in ends: the link waits for the end.
    func testLinkDuringAFirstSignInOpensAfterIt() async throws {
        let app = try await makeApp()
        let tab = host(app)
        let signIn = try await startSignIn(app)
        app.state.pendingCalendarEventID = "evt-acme"
        try await landGoogleAccount(app)
        await app.flow.calendar.checkStatusAsync()
        XCTAssertTrue(app.flow.calendar.isConnected)
        await turnOfTheMainQueue()
        tab.layoutSubtreeIfNeeded()
        XCTAssertEqual(app.state.pendingCalendarEventID, "evt-acme")

        await signIn.end(0)
        await until("the event is open", in: tab) { self.isRecordingPaneShown(in: tab) }
        XCTAssertNil(app.state.pendingCalendarEventID)
        XCTAssertEqual(app.state.recordingSearch?.isOpen, false)
    }

    /// A sign-in that brought nothing: the link has nowhere to go.
    func testLinkDuringASignInThatFailsIsDropped() async throws {
        let app = try await makeApp()
        let tab = host(app)
        let signIn = try await startSignIn(app)
        app.state.pendingCalendarEventID = "evt-acme"
        await turnOfTheMainQueue()
        tab.layoutSubtreeIfNeeded()
        XCTAssertEqual(app.state.pendingCalendarEventID, "evt-acme")

        await signIn.end(1)
        await until("the link is dropped", in: tab) { app.state.pendingCalendarEventID == nil }
    }

    func testLinkInNoneIsDropped() async throws {
        let app = try await makeApp()
        let tab = host(app)
        await pause.untilHeld()
        app.state.pendingCalendarEventID = "evt-acme"
        await until("the link is dropped", in: tab) { app.state.pendingCalendarEventID == nil }

        try await app.pool.write { _ = try TestDatabase.insertCalendarAccount($0) }
        pause.endOne()
        await withAccessibility {
            await until("the schedule is shown", in: tab, turns: 5000) { Self.element(Self.event, in: tab) != nil }
            XCTAssertFalse(isRecordingPaneShown(in: tab))
            XCTAssertNil(Self.element("Couldn't open the event.", in: tab))
        }
    }

    /// Settings connected a Google calendar, and the tab has not read it yet:
    /// the link opens instead of being dropped on an old answer.
    func testLinkInNoneReadsTheStatusBeforeItIsDropped() async throws {
        let app = try await makeApp()
        let tab = host(app)
        await pause.untilHeld()
        try await landGoogleAccount(app)
        app.state.pendingCalendarEventID = "evt-acme"
        await until("the event is open", in: tab) { self.isRecordingPaneShown(in: tab) }
        XCTAssertNil(app.state.pendingCalendarEventID)
    }

    /// The tab goes away while the calendars are read once more: the link still
    /// goes, and does not open with a calendar connected later.
    func testALinkIsDroppedWhenTheTabIsLeftDuringTheReread() async throws {
        let app = try await makeApp()
        let tab = host(app)
        await pause.untilHeld()
        let reads = await holdReads(app)
        app.state.pendingCalendarEventID = "evt-acme"
        await settleScreen(tab)
        await leaveTab(tab)
        XCTAssertEqual(app.state.pendingCalendarEventID, "evt-acme")

        await reads.release()
        await until("the link is dropped", in: tab) { app.state.pendingCalendarEventID == nil }

        try await app.pool.write { _ = try TestDatabase.insertCalendarAccount($0) }
        await app.state.calendarAccountsViewModel?.refreshAsync()
        screen.showsTab = true
        await withAccessibility {
            await until("the schedule is shown", in: tab, turns: 5000) { Self.element(Self.event, in: tab) != nil }
        }
        XCTAssertFalse(isRecordingPaneShown(in: tab))
    }

    /// The sign-in brought a calendar, and the tab went away before it was
    /// read: the link waits for the tab instead of opening on the one that is gone.
    func testALinkWaitsWhenTheTabIsLeftAfterASignIn() async throws {
        let app = try await makeApp()
        let tab = host(app)
        await pause.untilHeld()
        let signIn = try await startSignInElsewhere(app)
        app.state.pendingCalendarEventID = "evt-acme"
        await settleScreen(tab)
        try await landGoogleAccount(app)

        let reads = await holdReads(app)
        await signIn.end(0)
        await settleScreen(tab)
        await leaveTab(tab)
        await reads.release()
        await finishReads(app)
        XCTAssertTrue(app.flow.calendar.isConnected, "the read did land")
        XCTAssertEqual(app.state.pendingCalendarEventID, "evt-acme")

        screen.showsTab = true
        await until("the event is open", in: tab) { self.isRecordingPaneShown(in: tab) }
        XCTAssertNil(app.state.pendingCalendarEventID)
    }

    /// The same with a sign-in that brought nothing: the link has nowhere to go.
    func testALinkIsDroppedWhenTheTabIsLeftAfterAFailedSignIn() async throws {
        let app = try await makeApp()
        let tab = host(app)
        await pause.untilHeld()
        let signIn = try await startSignInElsewhere(app)
        app.state.pendingCalendarEventID = "evt-acme"
        await settleScreen(tab)

        let reads = await holdReads(app)
        await signIn.end(1)
        await settleScreen(tab)
        await leaveTab(tab)
        XCTAssertEqual(app.state.pendingCalendarEventID, "evt-acme")
        await reads.release()
        await until("the link is dropped", in: tab) { app.state.pendingCalendarEventID == nil }
    }

    /// The tab is left before its sign-in ends without a calendar: the link does
    /// not wait for one that Settings connects later.
    func testALinkIsDroppedWhenASignInFailsAfterTheTabWasLeft() async throws {
        let app = try await makeApp()
        let tab = host(app)
        await pause.untilHeld()
        let signIn = try await startSignIn(app)
        app.state.pendingCalendarEventID = "evt-acme"
        await settleScreen(tab)
        await leaveTab(tab)
        XCTAssertEqual(app.state.pendingCalendarEventID, "evt-acme")

        await signIn.end(1)
        XCTAssertNil(app.state.pendingCalendarEventID)
    }

    /// It ended with a calendar: the link still opens when the tab is back.
    func testALinkWaitsWhenASignInSucceedsAfterTheTabWasLeft() async throws {
        let app = try await makeApp()
        let tab = host(app)
        await pause.untilHeld()
        let signIn = try await startSignIn(app)
        app.state.pendingCalendarEventID = "evt-acme"
        await settleScreen(tab)
        await leaveTab(tab)
        try await landGoogleAccount(app)
        await signIn.end(0)
        XCTAssertEqual(app.state.pendingCalendarEventID, "evt-acme")

        screen.showsTab = true
        await until("the event is open", in: tab) { self.isRecordingPaneShown(in: tab) }
        XCTAssertNil(app.state.pendingCalendarEventID)
    }

    /// The same for a sign-in of Settings, the Inbox or Reconnect.
    func testALinkIsDroppedWhenASignInElsewhereFailsAfterTheTabWasLeft() async throws {
        let app = try await makeApp()
        let tab = host(app)
        await pause.untilHeld()
        let signIn = try await startSignInElsewhere(app)
        app.state.pendingCalendarEventID = "evt-acme"
        await settleScreen(tab)
        await leaveTab(tab)
        XCTAssertEqual(app.state.pendingCalendarEventID, "evt-acme")

        await signIn.end(1)
        await until("the link is dropped", in: tab) { app.state.pendingCalendarEventID == nil }
    }

    func testALinkWaitsWhenASignInElsewhereSucceedsAfterTheTabWasLeft() async throws {
        let app = try await makeApp()
        let tab = host(app)
        await pause.untilHeld()
        let signIn = try await startSignInElsewhere(app)
        app.state.pendingCalendarEventID = "evt-acme"
        await settleScreen(tab)
        await leaveTab(tab)
        try await landGoogleAccount(app)
        await signIn.end(0)
        await finishReads(app)
        XCTAssertEqual(app.state.pendingCalendarEventID, "evt-acme")

        screen.showsTab = true
        await until("the event is open", in: tab) { self.isRecordingPaneShown(in: tab) }
        XCTAssertNil(app.state.pendingCalendarEventID)
    }

    /// A tap on a meeting reminder shows its meeting, also over an open search.
    func testAReminderTapOverTheSearchShowsItsEvent() async throws {
        let app = try await makeApp(calendar: true)
        let search = try XCTUnwrap(app.state.recordingSearch)
        let tab = host(app)
        search.open()
        await until("the search is shown", in: tab) { !Self.views(PlainTextField.self, in: tab).isEmpty }
        XCTAssertFalse(isRecordingPaneShown(in: tab))

        await NotificationDelegate.route(
            actionID: UNNotificationDefaultActionIdentifier,
            userInfo: ["type": "meeting_reminder", "eventId": "evt-acme"],
            appState: app.state, forwarded: false)
        XCTAssertEqual(app.state.selectedDestination, .calendar)
        await until("the event is open", in: tab) { self.isRecordingPaneShown(in: tab) }
        XCTAssertFalse(search.isOpen)
        await search.settle()
    }

    // MARK: Sign-ins

    /// Another calendar works, so the schedule shows with the banner of the broken
    /// account. The search takes the banner away: what it said moves to the top.
    func testReconnectKeepsItsProgressAndItsErrorInTheSearch() async throws {
        let app = try await makeApp(calendar: true)
        _ = try await app.pool.write {
            try TestDatabase.insertGoogleAccount(
                $0, email: "anna@example.com", calendarEnabled: true, status: "error", error: "token expired")
        }
        let accounts = addAccounts(to: app)
        let search = try XCTUnwrap(app.state.recordingSearch)
        let tab = host(app)
        let line = SignInWaitCopy.google.line
        try await withAccessibility {
            await until("the banner", in: tab, turns: 5000) { Self.element("Reconnect", exactly: true, in: tab) != nil }
            try press("Reconnect", in: tab)
            let reconnect = try await signIn(of: accounts, in: app)
            await until("the banner waits", in: tab, turns: 5000) { Self.count(line, in: tab) > 0 }
            XCTAssertEqual(Self.count(line, in: tab), 1)

            search.open()
            await until("the search is shown", in: tab) { !Self.views(PlainTextField.self, in: tab).isEmpty }
            await settleScreen(tab)
            XCTAssertEqual(Self.count(line, in: tab), 1)
            XCTAssertEqual(Self.count(SignInWaitCopy.google.cancelTitle, in: tab), 1)

            await reconnect.end(1)
            let error = try XCTUnwrap(accounts.error)
            await until("the wait is over", in: tab, turns: 5000) { Self.count(line, in: tab) == 0 }
            XCTAssertEqual(Self.count(error, in: tab), 1)

            search.close()
            await until("the banner is back", in: tab, turns: 5000) {
                Self.element("Reconnect", exactly: true, in: tab) != nil
            }
            XCTAssertEqual(Self.count(error, in: tab), 1)
        }
        await search.settle()
    }

    /// A first Google calendar changes no row of `calendar_accounts`, yet Home
    /// shows its calendar items and the owner is known at once.
    func testASignInFromTheTabConnectsTheSources() async throws {
        let app = try await makeApp()
        _ = host(app)
        await pause.untilHeld()
        let signIn = try await startSignIn(app)
        XCTAssertFalse(app.state.homeFeedSourcesAllowed.contains(.calendar))
        try await landGoogleAccount(app)
        await signIn.end(0)

        XCTAssertTrue(app.state.featureVisibility.connectedSources.calendar)
        XCTAssertTrue(app.state.homeFeedSourcesAllowed.contains(.calendar))
        XCTAssertEqual(app.state.owner.id, "google:anna@example.com")
        XCTAssertEqual(app.state.calendarAccountsViewModel?.accounts, [])
    }

    func testASignInConnectsTheSourcesWhenTheTabWasLeft() async throws {
        let app = try await makeApp()
        let tab = host(app)
        await pause.untilHeld()
        let signIn = try await startSignIn(app)
        await leaveTab(tab)
        try await landGoogleAccount(app)
        XCTAssertFalse(app.state.featureVisibility.connectedSources.calendar)
        await signIn.end(0)

        XCTAssertTrue(app.state.featureVisibility.connectedSources.calendar)
        XCTAssertEqual(app.state.owner.id, "google:anna@example.com")
    }

    /// Cancel came when the account was saved already.
    func testACancelledSignInThatSavedItsAccountConnectsTheSources() async throws {
        let app = try await makeApp()
        let tab = host(app)
        await pause.untilHeld()
        _ = try await startSignIn(app)
        try await landGoogleAccount(app)
        app.flow.cancel()
        await until("the sources are read", in: tab) { app.state.featureVisibility.connectedSources.calendar }
        XCTAssertEqual(app.state.owner.id, "google:anna@example.com")
    }

    /// The tab's own sign-in failed, and Reconnect starts another one: the
    /// reason of the old one goes.
    func testReconnectClearsTheErrorOfTheSignInBefore() async throws {
        let app = try await makeApp()
        _ = try await app.pool.write {
            try TestDatabase.insertGoogleAccount(
                $0, email: "anna@example.com", calendarEnabled: true, status: "error", error: "token expired")
        }
        let accounts = addAccounts(to: app)
        let tab = host(app)
        try await withAccessibility {
            let failed = try await startSignIn(app)
            await failed.end(1)
            let error = try XCTUnwrap(app.flow.error)
            await until("why the sign-in failed", in: tab, turns: 5000) { Self.element(error, in: tab) != nil }

            try press("Reconnect", in: tab)
            let reconnect = try await signIn(of: accounts, in: app)
            XCTAssertNil(app.flow.error)
            await until("the old reason goes", in: tab, turns: 5000) { Self.element(error, in: tab) == nil }
            await reconnect.end(0)
        }
    }

    /// The Inbox or Settings signs in through the accounts, not through the
    /// tab's own flow: the first calendar and a link wait for its end too.
    func testASignInThroughTheAccountsHoldsTheFirstCalendarAndALink() async throws {
        let app = try await makeApp()
        let tab = host(app)
        let signIn = try await startSignInElsewhere(app)
        XCTAssertFalse(app.flow.isRunning)
        app.state.pendingCalendarEventID = "evt-acme"
        try await landGoogleAccount(app)
        await app.flow.calendar.checkStatusAsync()
        XCTAssertTrue(app.flow.calendar.isConnected)
        await settleScreen(tab)
        XCTAssertEqual(app.state.calendarPresence, CalendarPresence.none)
        XCTAssertEqual(app.state.pendingCalendarEventID, "evt-acme")

        await signIn.end(0)
        await until("the event is open", in: tab) { self.isRecordingPaneShown(in: tab) }
        XCTAssertEqual(app.state.calendarPresence, .connected)
        XCTAssertNil(app.state.pendingCalendarEventID)
    }

    /// A broken account and no recordings: the sign-in started on the connect
    /// screen keeps its progress and Cancel when a first recording brings the list.
    func testTheListKeepsTheSignInOfTheConnectScreen() async throws {
        let app = try await makeApp(recordings: false)
        _ = try await app.pool.write {
            try TestDatabase.insertGoogleAccount(
                $0, email: "anna@example.com", calendarEnabled: true, status: "error", error: "token expired")
        }
        let tab = host(app)
        try await withAccessibility {
            await until("the connect screen", in: tab, turns: 5000) {
                Self.element("Google Calendar can't sync", in: tab) != nil
            }
            let signIn = try await startSignIn(app)
            try await app.pool.write { try TestDatabase.insertMeetingTranscript($0, id: 7, title: "Voice note") }
            app.state.meetingRecorderCenter.transcriptSaved()
            await until("the list", in: tab, turns: 5000) { Self.element("Voice note", in: tab) != nil }
            XCTAssertNotNil(Self.element("Connecting Google...", in: tab))
            XCTAssertNotNil(Self.element("Cancel", in: tab))

            await signIn.end(1)
            await until("the reason", in: tab, turns: 5000) {
                Self.element("Google Calendar for anna@example.com can't sync", in: tab) != nil
            }
            let error = try XCTUnwrap(app.flow.error)
            XCTAssertNotNil(Self.element(error, in: tab), "why the sign-in failed")
        }
    }

    /// The Inbox or Settings runs a Google sign-in: the calendar that is
    /// connected already stays on screen, with everything open in it.
    func testSignInElsewhereKeepsScheduleSearchAndOpenRecording() async throws {
        let app = try await makeApp(calendar: true)
        let search = try XCTUnwrap(app.state.recordingSearch)
        let tab = host(app)
        let signIn = try await startSignIn(app)
        await withAccessibility {
            await until("the schedule is shown", in: tab, turns: 5000) { Self.element(Self.event, in: tab) != nil }
            XCTAssertNil(Self.element(Self.connectScreen, in: tab))
        }
        search.open()
        search.text = "launch"
        search.openRecordingID = 1
        await until("the recording is open", in: tab) { self.isRecordingPaneShown(in: tab) }
        let pane = try XCTUnwrap(self.pane(in: tab))

        try await landGoogleAccount(app)
        await signIn.end(0)
        await until("the calendar is connected", in: tab) { app.flow.calendar.isConnected }
        await turnOfTheMainQueue()
        tab.layoutSubtreeIfNeeded()
        XCTAssertTrue(search.isOpen)
        XCTAssertEqual(search.text, "launch")
        XCTAssertEqual(search.openRecordingID, 1)
        XCTAssertTrue(self.pane(in: tab) === pane, "the recording's screen was never built anew")
        await search.settle()
    }

    /// The recording read without a calendar stays open in the search.
    func testFirstCalendarKeepsTheOpenRecording() async throws {
        let app = try await makeApp()
        let search = try XCTUnwrap(app.state.recordingSearch)
        search.openRecordingID = 1
        let tab = host(app)
        await until("the recording is open", in: tab) { self.isRecordingPaneShown(in: tab) }
        let pane = try XCTUnwrap(self.pane(in: tab))
        XCTAssertFalse(search.isOpen)

        let signIn = try await startSignIn(app)
        try await landGoogleAccount(app)
        await app.flow.calendar.checkStatusAsync()
        await turnOfTheMainQueue()
        tab.layoutSubtreeIfNeeded()
        XCTAssertFalse(search.isOpen, "the sign-in still runs")

        await signIn.end(0)
        await until("the search is open", in: tab) { search.isOpen }
        await search.settle()
        await until("its field is shown", in: tab) { !Self.views(PlainTextField.self, in: tab).isEmpty }
        await turnOfTheMainQueue()
        XCTAssertEqual(search.openRecordingID, 1)
        XCTAssertTrue(self.pane(in: tab) === pane, "the recording's screen was never built anew")
        XCTAssertFalse(window?.firstResponder is NSText, "nobody asked for the search field")
    }

    func testAWaitingLinkWinsOverTheOpenRecording() async throws {
        let app = try await makeApp()
        let search = try XCTUnwrap(app.state.recordingSearch)
        search.openRecordingID = 1
        let tab = host(app)
        let signIn = try await startSignIn(app)
        app.state.pendingCalendarEventID = "evt-acme"
        try await landGoogleAccount(app)
        await signIn.end(0)
        await until("the link is taken", in: tab) { app.state.pendingCalendarEventID == nil }
        await until("the event is open", in: tab) { self.isRecordingPaneShown(in: tab) }
        XCTAssertFalse(search.isOpen)
        XCTAssertNil(search.openRecordingID)
        await search.settle()
    }

    /// Its row was pressed on the tab, so its progress and Cancel are there too.
    func testTheConnectLineStartsAndCancelsASignIn() async throws {
        let app = try await makeApp()
        let tab = view(app)
        try tab.inspect().find(button: "Google Calendar").tap()
        XCTAssertTrue(app.flow.isRunning)
        XCTAssertTrue(app.flow.includeCalendar)
        XCTAssertFalse(app.flow.includeGmail)
        XCTAssertThrowsError(try tab.inspect().find(button: "Google Calendar"))
        XCTAssertNoThrow(try tab.inspect().find(text: "Connecting Google..."))

        try tab.inspect().find(button: "Cancel").tap()
        XCTAssertFalse(app.flow.isRunning)
        app.flow.error = "Login failed (exit 1)"
        XCTAssertNoThrow(try tab.inspect().find(text: "Login failed (exit 1)"))
        XCTAssertNoThrow(try tab.inspect().find(button: "iCloud / CalDAV / ICS"))
    }

    // MARK: Without a calendar

    func testModelDownloadIsAskedForWithoutACalendar() async throws {
        let app = try await makeApp()
        XCTAssertNil(app.state.transcriptionModelAutoDownloader.pendingRun)
        _ = host(app)
        XCTAssertNotNil(app.state.transcriptionModelAutoDownloader.pendingRun)
    }

    func testNoneWithRecordingsShowsConnectLineAndList() async throws {
        let app = try await makeApp()
        let tab = host(app)
        await withAccessibility {
            await until("the recordings are shown", in: tab, turns: 5000) {
                Self.element(Self.recording, in: tab) != nil
            }
            XCTAssertNotNil(Self.element(Self.connectLine, in: tab))
            XCTAssertNotNil(Self.element("Search recordings", in: tab))
            XCTAssertNil(Self.element(Self.connectScreen, in: tab))
        }
        XCTAssertTrue(Self.views(PlainTextField.self, in: tab).isEmpty)
    }

    func testNoneWithoutRecordingsShowsTheConnectScreenAndRecordButNoMagnifier() async throws {
        let app = try await makeApp(recordings: false)
        let tab = view(app)
        XCTAssertNoThrow(try tab.inspect().find(button: Self.connectScreen))
        XCTAssertNoThrow(try tab.inspect().find(button: "Connect iCloud / CalDAV / ICS calendar"))
        XCTAssertNoThrow(try tab.inspect().find(MeetingRecordButton.self))
        XCTAssertThrowsError(try tab.inspect().find(ViewType.Button.self) {
            try $0.accessibilityLabel().string() == "Search recordings"
        })
        XCTAssertThrowsError(try tab.inspect().find(text: Self.connectLine))
    }

    /// The first recording, made on the connect screen, brings the list; the
    /// last one that goes brings the screen back.
    func testTheListComesWithTheFirstRecordingAndGoesWithTheLast() async throws {
        let app = try await makeApp(recordings: false)
        let search = try XCTUnwrap(app.state.recordingSearch)
        let tab = host(app)
        try await withAccessibility {
            await until("the connect screen", in: tab, turns: 5000) { Self.element(Self.connectScreen, in: tab) != nil }
            try await app.pool.write { try TestDatabase.insertMeetingTranscript($0, id: 7, title: "Voice note") }
            app.state.meetingRecorderCenter.transcriptSaved()
            await until("the list", in: tab, turns: 5000) { Self.element("Voice note", in: tab) != nil }

            search.open()
            try await app.pool.write { try $0.execute(sql: "DELETE FROM meeting_transcripts") }
            await search.refresh(quietly: true)
            await until("the connect screen", in: tab, turns: 5000) { Self.element(Self.connectScreen, in: tab) != nil }
        }
        XCTAssertFalse(search.isOpen, "a search with no way to close it")
    }

    func testBrokenGoogleAccountShowsReconnectInsteadOfTheConnectLine() async throws {
        let app = try await makeApp()
        _ = try await app.pool.write {
            try TestDatabase.insertGoogleAccount(
                $0, email: "anna@example.com", calendarEnabled: true, status: "error", error: "token expired")
        }
        let tab = host(app)
        await withAccessibility {
            await until("the reason", in: tab, turns: 5000) {
                Self.element("Google Calendar for anna@example.com can't sync", in: tab) != nil
            }
            XCTAssertNotNil(Self.element("Reconnect", in: tab))
            XCTAssertNotNil(Self.element(Self.recording, in: tab))
            XCTAssertNil(Self.element(Self.connectLine, in: tab))
        }
    }

    func testEventNameIsPlainTextWithoutACalendar() async throws {
        let none = try await makeApp()
        none.state.recordingSearch?.openRecordingID = 1
        let list = try view(none).inspect().find(RecordingSearchView.self).actualView()
        XCTAssertNil(list.onOpenEvent)

        let connected = try await makeApp(calendar: true)
        connected.state.recordingSearch?.open()
        let search = try view(connected).inspect().find(RecordingSearchView.self).actualView()
        XCTAssertNotNil(search.onOpenEvent)
        await connected.state.recordingSearch?.settle()
    }

    // MARK: Failed reads

    func testCheckingShowsThatItLoads() async throws {
        let app = try await makeApp(readsAccounts: false)
        let tab = view(app)
        XCTAssertNoThrow(try tab.inspect().find(text: "Checking your calendars…"))
        XCTAssertThrowsError(try tab.inspect().find(button: Self.connectScreen))
    }

    func testFailedRecordingReadIsNeverNoRecordings() async throws {
        let app = try await makeApp(readsRecordings: false)
        try await rename("meeting_transcripts", to: "moved", in: app)
        let tab = host(app)
        try await withAccessibility {
            await until("the failure", in: tab, turns: 5000) {
                Self.element("Couldn't load recordings", in: tab) != nil
            }
            XCTAssertNil(Self.element("No recordings yet", in: tab))
            XCTAssertNil(Self.element(Self.connectScreen, in: tab))

            try await rename("moved", to: "meeting_transcripts", in: app)
            try press("Try again", in: tab)
            await until("the recordings are shown", in: tab, turns: 5000) {
                Self.element(Self.recording, in: tab) != nil
            }
        }
    }

    /// "No recordings" was read once; the read that would show the first one fails.
    func testAFailedReadAfterAnEmptyOneIsNotNoRecordings() async throws {
        let app = try await makeApp(recordings: false)
        let tab = host(app)
        try await withAccessibility {
            await until("the connect screen", in: tab, turns: 5000) { Self.element(Self.connectScreen, in: tab) != nil }
            // One write, so that no read sees the recording before reads fail.
            try await app.pool.write { db in
                try TestDatabase.insertMeetingTranscript(db, id: 7, title: "Voice note")
                try db.execute(sql: "ALTER TABLE meeting_transcripts RENAME TO moved")
            }
            app.state.meetingRecorderCenter.transcriptSaved()
            await until("the failure", in: tab, turns: 5000) {
                Self.element("Couldn't load recordings", in: tab) != nil
            }
            XCTAssertNil(Self.element(Self.connectScreen, in: tab))

            try await rename("moved", to: "meeting_transcripts", in: app)
            try press("Try again", in: tab)
            await until("the recording is shown", in: tab, turns: 5000) {
                XCTAssertNil(Self.element(Self.connectScreen, in: tab), "not while it tries again")
                return Self.element("Voice note", in: tab) != nil
            }
        }
    }

    /// There were no recordings before the first calendar. One was made since,
    /// and the calendar goes while the tab is open.
    func testRemovingTheCalendarShowsARecordingMadeSince() async throws {
        let app = try await makeApp(recordings: false)
        let tab = host(app)
        try await withAccessibility {
            await until("the connect screen", in: tab, turns: 5000) { Self.element(Self.connectScreen, in: tab) != nil }
            await pause.untilHeld()
            try await app.pool.write { _ = try TestDatabase.insertCalendarAccount($0) }
            await app.state.calendarAccountsViewModel?.refreshAsync()
            await until("the schedule is shown", in: tab, turns: 5000) { Self.element(Self.event, in: tab) != nil }
            try await app.pool.write { db in
                try TestDatabase.insertMeetingTranscript(db, id: 7, title: "Voice note")
                try db.execute(sql: "DELETE FROM calendar_accounts")
            }

            // No pass of the tab runs: the change alone brings the list.
            await app.state.calendarAccountsViewModel?.refreshAsync()
            var sawConnectScreen = false
            await until("the list", in: tab, turns: 5000) {
                sawConnectScreen = sawConnectScreen || Self.element(Self.connectScreen, in: tab) != nil
                return Self.element(Self.connectLine, in: tab) != nil && Self.element("Voice note", in: tab) != nil
            }
            XCTAssertFalse(sawConnectScreen)
        }
    }

    func testCheckFailedOffersTryAgain() async throws {
        let app = try await makeApp(readsAccounts: false)
        try await rename("calendar_accounts", to: "moved", in: app)
        app.state.initCalendarAccounts(dbPool: app.pool)
        let tab = host(app)
        app.state.pendingCalendarEventID = "evt-acme"
        try await withAccessibility {
            await until("the failure", in: tab, turns: 5000) {
                Self.element("Couldn't check your calendars", in: tab) != nil
            }
            XCTAssertNil(Self.element(Self.connectScreen, in: tab))
            XCTAssertEqual(app.state.pendingCalendarEventID, "evt-acme", "the link waits")
            await pause.untilHeld()

            try await rename("moved", to: "calendar_accounts", in: app)
            try press("Try again", in: tab)
            await until("the recordings are shown", in: tab, turns: 5000) {
                Self.element(Self.recording, in: tab) != nil
            }
        }
        await until("the link is dropped", in: tab) { app.state.pendingCalendarEventID == nil }
    }

    func testFailedCalDAVReadRecoversOnTheNextLoopPass() async throws {
        let app = try await makeApp(calendar: true, readsAccounts: false)
        try await rename("calendar_accounts", to: "moved", in: app)
        app.state.initCalendarAccounts(dbPool: app.pool)
        let tab = host(app)
        await until("the failure", in: tab) { app.state.calendarPresence == .checkFailed }
        await pause.untilHeld()
        XCTAssertTrue(app.flow.calendar.hasRead)
        XCTAssertFalse(app.flow.calendar.isConnected)

        try await rename("moved", to: "calendar_accounts", in: app)
        pause.endOne()
        await until("the schedule", in: tab) { app.state.calendarPresence == .connected }
    }

    /// A read that fails later changes nothing on screen.
    func testAFailedReadKeepsTheSchedule() async throws {
        let app = try await makeApp(calendar: true)
        let tab = host(app)
        await until("connected", in: tab) { app.state.calendarPresence == .connected }
        await pause.untilHeld()
        try await rename("calendar_accounts", to: "moved", in: app)
        pause.endOne()
        await pause.untilHeld()
        await until("the read failed", in: tab) { app.state.calendarAccountsViewModel?.readError != nil }
        XCTAssertEqual(app.state.calendarPresence, .connected)
    }

    // MARK: Helpers

    private struct App {
        let state: AppState
        let flow: GoogleConnectFlow
        let pool: DatabasePool
        let stub: GatedLoginStub
    }

    /// A sign-in that waits in the browser until the test ends it.
    private struct SignIn {
        let stub: GatedLoginStub
        let run: Task<Void, Never>
        let pid: pid_t

        func end(_ exitCode: Int32) async {
            await stub.release(pid, exitCode: exitCode, or: run)
            await run.value
        }
    }

    /// The tab with one event, one recording of it and, with `calendar`, a
    /// connected account. The sources are read unless a flag says otherwise.
    private func makeApp(
        calendar: Bool = false, recordings: Bool = true, readsAccounts: Bool = true, readsRecordings: Bool = true
    ) async throws -> App {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        addTeardownBlock { TestDatabase.cleanup(path: path) }
        let start = Date().addingTimeInterval(3600)
        let iso = ISO8601DateFormatter()
        let pool = manager.dbPool
        try await pool.write { db in
            if calendar { try TestDatabase.insertCalendarAccount(db) }
            try TestDatabase.insertCalendarEvent(
                db, id: "evt-acme", title: Self.event,
                startTime: iso.string(from: start), endTime: iso.string(from: start.addingTimeInterval(1800)))
            if recordings {
                try TestDatabase.insertMeetingTranscript(db, id: 1, eventID: "evt-acme", title: Self.recording)
            }
        }
        let stub = try GatedLoginStub()
        addTeardownBlock { stub.reap() }
        let flow = GoogleConnectFlow(cliPath: { stub.path }, restartDaemon: {}, loginEnvironment: { [:] })
        addTeardownBlock { @MainActor in flow.cancel() }
        let state = AppState.isolated()
        state.databaseManager = manager
        state.adopt(flow, dbPool: pool)
        await flow.calendar.checkStatusAsync()

        state.initCalendar(dbPool: pool)
        addTeardownBlock { @MainActor in state.calendarViewModel?.stopObserving() }
        if readsAccounts {
            state.initCalendarAccounts(dbPool: pool)
            await state.calendarAccountsViewModel?.refreshTask?.value
            if readsRecordings { await state.recordingSearch?.refresh() }
        }
        return App(state: state, flow: flow, pool: pool, stub: stub)
    }

    private func startSignIn(_ app: App) async throws -> SignIn {
        app.flow.includeGmail = false
        app.flow.connect()
        let run = try XCTUnwrap(app.flow.connectTask)
        let pid = try await app.stub.nextRun(or: run)
        return SignIn(stub: app.stub, run: run, pid: pid)
    }

    /// The Inbox's and Settings' sign-in, which the tab did not start.
    private func startSignInElsewhere(_ app: App) async throws -> SignIn {
        let accounts = addAccounts(to: app)
        XCTAssertTrue(accounts.addAccount(calendar: true, gmail: false, clientID: "", clientSecret: ""))
        return try await signIn(of: accounts, in: app)
    }

    private func addAccounts(to app: App) -> GoogleAccountsViewModel {
        let path = app.stub.path
        let accounts = GoogleAccountsViewModel(dbPool: app.pool, daemon: FakeDaemonRestarter()) { path }
        accounts.loginEnvironment = { [:] }
        app.state.googleAccountsViewModel = accounts
        app.state.adopt(app.flow, dbPool: app.pool)
        addTeardownBlock { @MainActor in accounts.cancelConnect() }
        return accounts
    }

    private func signIn(of accounts: GoogleAccountsViewModel, in app: App) async throws -> SignIn {
        let run = try XCTUnwrap(accounts.signInTask)
        let pid = try await app.stub.nextRun(or: run)
        return SignIn(stub: app.stub, run: run, pid: pid)
    }

    /// Reads that wait until the test lets them go.
    private struct HeldReads {
        let gate: DispatchSemaphore
        let barrier: Task<Void, Error>

        func release() async {
            gate.signal()
            _ = await barrier.result
        }
    }

    /// Every read of the database that begins after this waits for `release`.
    private func holdReads(_ app: App) async -> HeldReads {
        let pool = app.pool
        let gate = DispatchSemaphore(value: 0)
        let (held, hold) = AsyncStream<Void>.makeStream()
        let barrier = Task.detached {
            try pool.barrierWriteWithoutTransaction { _ in
                hold.yield()
                gate.wait()
            }
        }
        for await _ in held { break }
        return HeldReads(gate: gate, barrier: barrier)
    }

    /// Lets the reads under way, and those that follow them, end.
    private func finishReads(_ app: App) async {
        for _ in 0..<20 {
            await turnOfTheMainQueue()
            try? await app.pool.barrierWriteWithoutTransaction { _ in }
        }
        await turnOfTheMainQueue()
    }

    /// Lets the screen take in a change, and start what it asks for.
    private func settleScreen(_ tab: NSView) async {
        for _ in 0..<5 {
            tab.layoutSubtreeIfNeeded()
            await turnOfTheMainQueue()
        }
    }

    private func leaveTab(_ tab: NSView) async {
        let before = screen.timesLeft
        screen.showsTab = false
        await until("the tab is left", in: tab) { self.screen.timesLeft == before + 1 }
    }

    private func landGoogleAccount(_ app: App) async throws {
        _ = try await app.pool.write {
            try TestDatabase.insertGoogleAccount($0, email: "anna@example.com", calendarEnabled: true)
        }
    }

    /// A read of a table that is not there fails.
    private func rename(_ table: String, to name: String, in app: App) async throws {
        try await app.pool.write { try $0.execute(sql: "ALTER TABLE \(table) RENAME TO \(name)") }
    }

    private func view(_ app: App) -> some View {
        CalendarEventsView(google: app.flow, pause: pause.pause).environment(app.state)
    }

    /// Mounts the tab in a window that is never shown.
    private func host(_ app: App) -> NSView {
        let host = NSHostingView(rootView: Shell(screen: screen, tab: AnyView(view(app))))
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 900, height: 600), styleMask: [.borderless],
                              backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        self.window = window
        host.layoutSubtreeIfNeeded()
        return host
    }

    /// The Recap, Notes, Transcript and Chat tabs of a recording's screen.
    private func pane(in host: NSView) -> NSView? {
        Self.views(NSSegmentedControl.self, in: host).first { $0.segmentCount == 4 }
    }

    private func isRecordingPaneShown(in host: NSView) -> Bool { pane(in: host) != nil }

    private func press(_ label: String, in tab: NSView) throws {
        XCTAssertEqual(try XCTUnwrap(Self.element(label, exactly: true, in: tab)).accessibilityPerformPress?(), true)
    }

    private func turnOfTheMainQueue() async {
        await withCheckedContinuation { turn in DispatchQueue.main.async { turn.resume() } }
    }

    /// Lets the main actor run until `condition` holds. It counts turns, not time.
    private func until(
        _ name: String, in host: NSView, turns: Int = 200_000, line: UInt = #line, _ condition: () -> Bool
    ) async {
        for _ in 0..<turns {
            if condition() { return }
            host.layoutSubtreeIfNeeded()
            await Task.yield()
        }
        XCTFail("never happened: \(name)", line: line)
    }

    /// SwiftUI builds its accessibility tree only for an assistive client, which
    /// the app-wide switch stands in for.
    private func withAccessibility(_ body: () async throws -> Void) async rethrows {
        func set(_ isOn: Bool) {
            (NSApplication.shared as AnyObject).accessibilitySetValue?(
                isOn, forAttribute: NSAccessibility.Attribute(rawValue: "AXEnhancedUserInterface"))
        }
        set(true)
        defer { set(false) }
        try await body()
    }

    /// The first element whose label or value holds `text`, or is it.
    private static func element(_ text: String, exactly: Bool = false, in root: AnyObject) -> AnyObject? {
        let label: String? = root.accessibilityLabel?()
        // Two protocols declare `accessibilityValue()`, so it is called by name.
        let read = #selector(NSAccessibilityProtocol.accessibilityValue)
        let value = root.responds(to: read) ? root.perform(read)?.takeUnretainedValue() as? String : nil
        let isFound = [label, value].contains { exactly ? $0 == text : $0?.contains(text) == true }
        if isFound { return root }
        for child in root.accessibilityChildren?() ?? [] {
            if let found = element(text, exactly: exactly, in: child as AnyObject) { return found }
        }
        return nil
    }

    /// How many texts or buttons say exactly `text`. An element that says it is
    /// not looked into: its children only repeat it.
    private static func count(_ text: String, in root: AnyObject) -> Int {
        if element(text, exactly: true, in: root) === root { return 1 }
        return (root.accessibilityChildren?() ?? []).reduce(0) { $0 + count(text, in: $1 as AnyObject) }
    }

    private static func views<V: NSView>(_ type: V.Type, in view: NSView) -> [V] {
        (view as? V).map { [$0] } ?? view.subviews.flatMap { views(type, in: $0) }
    }
}

/// Whether the Meetings tab is the one on screen.
@MainActor
@Observable
private final class Screen {
    var showsTab = true
    var timesLeft = 0
}

private struct Shell: View {
    let screen: Screen
    let tab: AnyView

    var body: some View {
        if screen.showsTab {
            tab.onDisappear { screen.timesLeft += 1 }
        }
    }
}

/// The pause between two passes of the tab: it lasts until the test ends it.
private final class HeldPause: @unchecked Sendable {
    private let lock = NSLock()
    private let signal = StateSignal()
    private var held: [CheckedContinuation<Void, Error>] = []
    private var isOver = false

    @Sendable func pause() async throws {
        try await withCheckedThrowingContinuation { (waiting: CheckedContinuation<Void, Error>) in
            let isOver = lock.withLock {
                if !self.isOver { held.append(waiting) }
                return self.isOver
            }
            if isOver { waiting.resume(throwing: CancellationError()) }
            signal.changed()
        }
    }

    func untilHeld() async { await signal.until { self.lock.withLock { !self.held.isEmpty } } }

    func endOne() { take().forEach { $0.resume() } }

    /// No pause starts or lasts after the test.
    func finish() {
        lock.withLock { isOver = true }
        take().forEach { $0.resume(throwing: CancellationError()) }
    }

    private func take() -> [CheckedContinuation<Void, Error>] {
        lock.withLock {
            defer { held = [] }
            return held
        }
    }
}
